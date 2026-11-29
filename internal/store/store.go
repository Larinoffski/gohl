// Package store writes usage events and aggregates to PostgreSQL and reads usage back (ADR 0030, ADR 0031).
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"metering/internal/event"
)

// Store is the PostgreSQL-backed event store. Batch writes and reads use separate
// pools, so that usage reads, however many, never make the single writer wait for a
// connection (ADR 0043).
type Store struct {
	reads, writes *pgxpool.Pool
}

// New wraps open pools: reads serves Usage and Ping, writes serves WriteBatch; they
// may be the same pool. The caller owns the pools unless it uses Open.
func New(reads, writes *pgxpool.Pool) *Store { return &Store{reads: reads, writes: writes} }

// writeConns is the size of the write pool: there is one writer (ADR 0029).
const writeConns = 1

// Open connects to the database at databaseURL with a read pool of the default size
// (or pool_max_conns of the URL) and a write pool of writeConns. Close releases both.
func Open(ctx context.Context, databaseURL string) (*Store, error) {
	reads, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open read pool: %w", err)
	}
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		reads.Close()
		return nil, fmt.Errorf("open write pool: %w", err)
	}
	cfg.MaxConns = writeConns
	writes, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		reads.Close()
		return nil, fmt.Errorf("open write pool: %w", err)
	}
	return New(reads, writes), nil
}

// Close closes the pools. It waits until every acquired connection is released.
func (s *Store) Close() {
	s.reads.Close()
	if s.writes != s.reads {
		s.writes.Close()
	}
}

// Ping checks that the database is reachable (for readiness), on the read pool.
func (s *Store) Ping(ctx context.Context) error { return s.reads.Ping(ctx) }

// Verify checks both pools: it pings the read pool and acquires the write connection
// and pings it, so that a broken write side fails at startup, not on the first batch.
// /readyz uses Ping only: a ping on the write pool would queue behind the single
// writer (ADR 0043).
func (s *Store) Verify(ctx context.Context) error {
	if err := s.reads.Ping(ctx); err != nil {
		return fmt.Errorf("read pool: %w", err)
	}
	conn, err := s.writes.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("write pool: %w", err)
	}
	defer conn.Release()
	if err := conn.Conn().Ping(ctx); err != nil {
		return fmt.Errorf("write pool: %w", err)
	}
	return nil
}

// writeBatchSQL is one statement, hence one transaction, per batch:
//  1. input: the events of the batch, the first occurrence of a (tenant_id, event_id) wins;
//     rows are ordered by key so concurrent batches take row locks in the same order;
//  2. inserted: rows actually inserted; conflicts with stored events are skipped (ADR 0030);
//  3. upserted adds the sums of inserted rows only, per (tenant_id, meter, UTC hour), ordered by key.
//
// The statement returns the number of inserted rows. upserted is not read, but a
// data-modifying CTE always runs to completion.
//
// The hour is truncated with an explicit UTC zone, whatever the session time zone is (ADR 0033).
const writeBatchSQL = `
WITH input AS (
	SELECT DISTINCT ON (tenant_id, event_id) tenant_id, event_id, subject_id, meter, quantity, occurred_at
	FROM unnest($1::text[], $2::uuid[], $3::text[], $4::text[], $5::bigint[], $6::timestamptz[])
		WITH ORDINALITY AS t(tenant_id, event_id, subject_id, meter, quantity, occurred_at, ord)
	ORDER BY tenant_id, event_id, ord
), inserted AS (
	INSERT INTO events (tenant_id, event_id, subject_id, meter, quantity, occurred_at)
	SELECT tenant_id, event_id, NULLIF(subject_id, ''), meter, quantity, occurred_at
	FROM input
	ORDER BY tenant_id, event_id
	ON CONFLICT (tenant_id, event_id) DO NOTHING
	RETURNING tenant_id, meter, quantity, occurred_at
), sums AS (
	SELECT tenant_id, meter, date_trunc('hour', occurred_at, 'UTC') AS bucket,
		sum(quantity) AS quantity, count(*) AS events
	FROM inserted
	GROUP BY tenant_id, meter, date_trunc('hour', occurred_at, 'UTC')
), upserted AS (
	INSERT INTO usage_hourly (tenant_id, meter, bucket, quantity, events)
	SELECT tenant_id, meter, bucket, quantity, events FROM sums
	ORDER BY tenant_id, meter, bucket
	ON CONFLICT (tenant_id, meter, bucket) DO UPDATE
	SET quantity = usage_hourly.quantity + EXCLUDED.quantity,
		events = usage_hourly.events + EXCLUDED.events
)
SELECT count(*) FROM inserted`

// WriteBatch stores the events and updates the hourly aggregates in one
// transaction. Events already stored, and repeats inside the batch, are skipped
// and never change an aggregate. It retries deadlocks and serialization
// failures a bounded number of times. It returns the number of events actually inserted.
func (s *Store) WriteBatch(ctx context.Context, events []event.Event) (int, error) {
	if len(events) == 0 {
		return 0, nil
	}
	n := len(events)
	var (
		tenants  = make([]string, n)
		ids      = make([][16]byte, n)
		subjects = make([]string, n)
		meters   = make([]string, n)
		qtys     = make([]int64, n)
		times    = make([]time.Time, n)
	)
	for i, e := range events {
		tenants[i], ids[i], subjects[i], meters[i], qtys[i], times[i] =
			e.TenantID, e.ID, e.SubjectID, e.Meter, e.Quantity, e.OccurredAt
	}
	var inserted int
	err := withRetry(ctx, func() error {
		return s.writes.QueryRow(ctx, writeBatchSQL, tenants, ids, subjects, meters, qtys, times).Scan(&inserted)
	})
	if err != nil {
		return 0, err
	}
	return inserted, nil
}

const (
	maxAttempts  = 4
	retryBackoff = 5 * time.Millisecond
)

// retryable reports a deadlock (40P01) or a serialization failure (40001).
func retryable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "40P01" || pgErr.Code == "40001")
}

// withRetry runs fn up to maxAttempts times while it fails with a retryable error.
func withRetry(ctx context.Context, fn func() error) error {
	var err error
	for attempt := 1; ; attempt++ {
		if err = fn(); err == nil || !retryable(err) || attempt == maxAttempts {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(time.Duration(attempt) * retryBackoff):
		}
	}
}

// usageSQL reads the hourly rows of [from, to) of one tenant and meter, a range scan of
// the primary key (tenant_id, meter, bucket), and regroups them by the UTC hour, day or
// month. The unit is explicit and the zone is UTC, so the session time zone is irrelevant
// (ADR 0033). quantity stays numeric until the end and leaves as text, never as a float.
const usageSQL = `
SELECT date_trunc($5::text, bucket, 'UTC') AS start, sum(quantity)::text, sum(events)::bigint
FROM usage_hourly
WHERE tenant_id = $1 AND meter = $2 AND bucket >= $3 AND bucket < $4
GROUP BY start
ORDER BY start`

// Usage returns the non-empty buckets of granularity g covering [from, to) for one
// tenant and meter, ordered by start. Day and month buckets are computed here from the
// hourly aggregates (ADR 0031). from and to must lie on a boundary of g (the caller validates).
func (s *Store) Usage(ctx context.Context, tenant, meter string, from, to time.Time, g event.Granularity) ([]event.Bucket, error) {
	rows, err := s.reads.Query(ctx, usageSQL, tenant, meter, from, to, string(g))
	if err != nil {
		return nil, fmt.Errorf("query usage: %w", err)
	}
	defer rows.Close()
	buckets := []event.Bucket{}
	for rows.Next() {
		var b event.Bucket
		if err := rows.Scan(&b.Start, &b.Quantity, &b.Events); err != nil {
			return nil, fmt.Errorf("scan usage: %w", err)
		}
		b.Start = b.Start.UTC()
		buckets = append(buckets, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read usage: %w", err)
	}
	return buckets, nil
}
