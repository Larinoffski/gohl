package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"metering/internal/event"
	"metering/internal/testdb"
)

const maxQuantity = 9007199254740991

// newID returns a random event id.
func newID() [16]byte {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return id
}

func ev(tenant, meter string, qty int64, at time.Time) event.Event {
	return event.Event{TenantID: tenant, ID: newID(), Meter: meter, Quantity: qty, OccurredAt: at}
}

func newStore(t *testing.T) (*Store, *pgxpool.Pool) {
	t.Helper()
	pool := testdb.Pool(t)
	return New(pool, pool), pool
}

type bucket struct {
	quantity string
	events   int64
}

// usage returns usage_hourly rows of a tenant keyed by "meter@bucket in UTC".
func usage(t *testing.T, pool *pgxpool.Pool, tenant string) map[string]bucket {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		SELECT meter, bucket AT TIME ZONE 'UTC', quantity::text, events
		FROM usage_hourly WHERE tenant_id = $1`, tenant)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]bucket{}
	for rows.Next() {
		var (
			meter string
			at    time.Time
			b     bucket
		)
		if err := rows.Scan(&meter, &at, &b.quantity, &b.events); err != nil {
			t.Fatal(err)
		}
		got[meter+"@"+at.Format("2006-01-02T15:04")] = b
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func countEvents(t *testing.T, pool *pgxpool.Pool, tenant string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM events WHERE tenant_id = $1`, tenant).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func assertUsage(t *testing.T, got, want map[string]bucket) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("usage = %v, want %v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("usage[%s] = %v, want %v", k, got[k], w)
		}
	}
}

var hour = time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)

func TestWriteBatchNewEvents(t *testing.T) {
	s, pool := newStore(t)
	tenant := testdb.Tenant(t)
	batch := []event.Event{
		ev(tenant, "m", 5, hour.Add(10*time.Minute)),
		ev(tenant, "m", 7, hour.Add(50*time.Minute)),
		ev(tenant, "other", 1, hour.Add(time.Minute)),
	}
	batch[0].SubjectID = "key_1"
	if _, err := s.WriteBatch(t.Context(), batch); err != nil {
		t.Fatal(err)
	}
	assertUsage(t, usage(t, pool, tenant), map[string]bucket{
		"m@2026-11-28T09:00":     {"12", 2},
		"other@2026-11-28T09:00": {"1", 1},
	})
	if n := countEvents(t, pool, tenant); n != 3 {
		t.Errorf("events = %d, want 3", n)
	}
	var subject *string
	err := pool.QueryRow(t.Context(), `SELECT subject_id FROM events WHERE tenant_id=$1 AND event_id=$2`, tenant, batch[0].ID).Scan(&subject)
	if err != nil || subject == nil || *subject != "key_1" {
		t.Errorf("subject_id = %v, %v", subject, err)
	}
	err = pool.QueryRow(t.Context(), `SELECT subject_id FROM events WHERE tenant_id=$1 AND event_id=$2`, tenant, batch[1].ID).Scan(&subject)
	if err != nil || subject != nil {
		t.Errorf("empty subject must be NULL, got %v, %v", subject, err)
	}
}

func TestWriteBatchEmpty(t *testing.T) {
	s, _ := newStore(t)
	if _, err := s.WriteBatch(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestWriteBatchRepeatDoesNotChangeAggregates(t *testing.T) {
	s, pool := newStore(t)
	tenant := testdb.Tenant(t)
	batch := []event.Event{ev(tenant, "m", 5, hour), ev(tenant, "m", 7, hour.Add(time.Minute))}
	for range 3 {
		if _, err := s.WriteBatch(t.Context(), batch); err != nil {
			t.Fatal(err)
		}
	}
	assertUsage(t, usage(t, pool, tenant), map[string]bucket{"m@2026-11-28T09:00": {"12", 2}})
	if n := countEvents(t, pool, tenant); n != 2 {
		t.Errorf("events = %d, want 2", n)
	}
}

func TestWriteBatchDuplicateInsideBatchFirstWins(t *testing.T) {
	s, pool := newStore(t)
	tenant := testdb.Tenant(t)
	first := ev(tenant, "m", 5, hour)
	second := first
	second.Quantity = 100
	second.Meter = "other"
	if _, err := s.WriteBatch(t.Context(), []event.Event{first, second, ev(tenant, "m", 1, hour)}); err != nil {
		t.Fatal(err)
	}
	assertUsage(t, usage(t, pool, tenant), map[string]bucket{"m@2026-11-28T09:00": {"6", 2}})
	var qty int64
	var meter string
	if err := pool.QueryRow(t.Context(), `SELECT quantity, meter FROM events WHERE tenant_id=$1 AND event_id=$2`, tenant, first.ID).Scan(&qty, &meter); err != nil {
		t.Fatal(err)
	}
	if qty != 5 || meter != "m" {
		t.Errorf("stored (%d, %s), want the first occurrence (5, m)", qty, meter)
	}
}

func TestWriteBatchSameEventIDUnderTwoTenants(t *testing.T) {
	s, pool := newStore(t)
	a, b := testdb.Tenant(t), testdb.Tenant(t)
	id := newID()
	_, err := s.WriteBatch(t.Context(), []event.Event{
		{TenantID: a, ID: id, Meter: "m", Quantity: 3, OccurredAt: hour},
		{TenantID: b, ID: id, Meter: "m", Quantity: 4, OccurredAt: hour},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertUsage(t, usage(t, pool, a), map[string]bucket{"m@2026-11-28T09:00": {"3", 1}})
	assertUsage(t, usage(t, pool, b), map[string]bucket{"m@2026-11-28T09:00": {"4", 1}})
}

func TestWriteBatchRepeatWithDifferentPayloadKeepsFirst(t *testing.T) {
	s, pool := newStore(t)
	tenant := testdb.Tenant(t)
	first := ev(tenant, "m", 5, hour)
	if _, err := s.WriteBatch(t.Context(), []event.Event{first}); err != nil {
		t.Fatal(err)
	}
	changed := first
	changed.Quantity = 999
	changed.OccurredAt = hour.Add(5 * time.Hour)
	changed.Meter = "other"
	if _, err := s.WriteBatch(t.Context(), []event.Event{changed}); err != nil {
		t.Fatal(err)
	}
	assertUsage(t, usage(t, pool, tenant), map[string]bucket{"m@2026-11-28T09:00": {"5", 1}})
}

func TestWriteBatchBucketsAreUTCHours(t *testing.T) {
	kolkata := time.FixedZone("IST", 5*3600+1800)
	tests := []struct {
		name string
		at   time.Time
		want string
	}{
		{"just before the hour", time.Date(2026, 11, 28, 9, 59, 59, 999999000, time.UTC), "2026-11-28T09:00"},
		{"on the hour", time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC), "2026-11-28T10:00"},
		{"day boundary", time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC), "2026-11-29T00:00"},
		{"offset +05:30 is converted", time.Date(2026, 11, 28, 14, 45, 0, 0, kolkata), "2026-11-28T09:00"},
		{"offset +05:30 crossing midnight", time.Date(2026, 11, 29, 3, 29, 0, 0, kolkata), "2026-11-28T21:00"},
	}
	// The session time zone must not matter: use zones whose offsets are not whole hours too.
	for _, zone := range []string{"UTC", "America/Los_Angeles", "Asia/Kolkata"} {
		t.Run(zone, func(t *testing.T) {
			cfg, err := pgxpool.ParseConfig(testdb.URL(t))
			if err != nil {
				t.Fatal(err)
			}
			cfg.ConnConfig.RuntimeParams["timezone"] = zone
			pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			s := New(pool, pool)
			for _, tt := range tests {
				tenant := testdb.Tenant(t)
				if _, err := s.WriteBatch(t.Context(), []event.Event{ev(tenant, "m", 2, tt.at)}); err != nil {
					t.Fatal(err)
				}
				assertUsage(t, usage(t, pool, tenant), map[string]bucket{"m@" + tt.want: {"2", 1}})
			}
		})
	}
}

func TestWriteBatchHugeSumDoesNotOverflow(t *testing.T) {
	s, pool := newStore(t)
	tenant := testdb.Tenant(t)
	// 2000 events of 2^53-1 sum to more than 2^63-1 (it takes about 1024 of them).
	const n = 1000
	for range 2 {
		batch := make([]event.Event, n)
		for i := range batch {
			batch[i] = ev(tenant, "m", maxQuantity, hour)
		}
		if _, err := s.WriteBatch(t.Context(), batch); err != nil {
			t.Fatal(err)
		}
	}
	want := new(big.Int).Mul(big.NewInt(maxQuantity), big.NewInt(2*n))
	if want.IsInt64() {
		t.Fatal("test does not exceed int64")
	}
	assertUsage(t, usage(t, pool, tenant), map[string]bucket{"m@2026-11-28T09:00": {want.String(), 2 * n}})
}

func TestWriteBatchConcurrentOverlap(t *testing.T) {
	s, pool := newStore(t)
	tenant := testdb.Tenant(t)
	// Both writers send the shared events and some of their own, in opposite orders,
	// over the same aggregate keys.
	var shared, onlyA, onlyB []event.Event
	for i := range 200 {
		m := fmt.Sprintf("m%d", i%7)
		at := hour.Add(time.Duration(i%5) * time.Hour)
		shared = append(shared, ev(tenant, m, 1, at))
		onlyA = append(onlyA, ev(tenant, m, 10, at))
		onlyB = append(onlyB, ev(tenant, m, 100, at))
	}
	reverse := func(in []event.Event) []event.Event {
		out := make([]event.Event, len(in))
		for i, e := range in {
			out[len(in)-1-i] = e
		}
		return out
	}
	batchA := append(append([]event.Event{}, shared...), onlyA...)
	batchB := append(reverse(shared), reverse(onlyB)...)

	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for range 3 {
		for _, b := range [][]event.Event{batchA, batchB} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := s.WriteBatch(context.Background(), b)
				errs <- err
			}()
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	if n := countEvents(t, pool, tenant); n != 600 {
		t.Errorf("events = %d, want 600", n)
	}
	var sum string
	var cnt int64
	err := pool.QueryRow(t.Context(), `SELECT sum(quantity)::text, sum(events) FROM usage_hourly WHERE tenant_id=$1`, tenant).Scan(&sum, &cnt)
	if err != nil {
		t.Fatal(err)
	}
	if want := 200*1 + 200*10 + 200*100; sum != fmt.Sprint(want) || cnt != 600 {
		t.Errorf("total = %s over %d events, want %d over 600", sum, cnt, want)
	}
	// Aggregates equal the sums over the stored events.
	var mismatches int
	err = pool.QueryRow(t.Context(), `
		SELECT count(*) FROM (
			SELECT meter, date_trunc('hour', occurred_at, 'UTC') AS b, sum(quantity) AS q, count(*) AS n
			FROM events WHERE tenant_id=$1 GROUP BY 1, 2
		) e FULL JOIN (SELECT * FROM usage_hourly WHERE tenant_id=$1) u ON u.meter=e.meter AND u.bucket=e.b
		WHERE e.q IS DISTINCT FROM u.quantity OR e.n IS DISTINCT FROM u.events`, tenant).Scan(&mismatches)
	if err != nil || mismatches != 0 {
		t.Errorf("aggregates differ from events in %d buckets (%v)", mismatches, err)
	}
}

func TestPing(t *testing.T) {
	s, _ := newStore(t)
	if err := s.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyChecksBothPools(t *testing.T) {
	good := testdb.Pool(t)
	if err := New(good, good).Verify(t.Context()); err != nil {
		t.Fatal(err)
	}
	// A write pool that cannot connect fails the check, whatever the read pool does.
	cfg, err := pgxpool.ParseConfig("postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	bad, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bad.Close)
	if err := New(good, bad).Verify(t.Context()); err == nil || !strings.Contains(err.Error(), "write pool") {
		t.Fatalf("Verify with a broken write pool: %v", err)
	}
}

func TestRetryable(t *testing.T) {
	for code, want := range map[string]bool{"40P01": true, "40001": true, "23505": false} {
		err := fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: code})
		if got := retryable(err); got != want {
			t.Errorf("retryable(%s) = %v, want %v", code, got, want)
		}
	}
	if retryable(errors.New("plain")) {
		t.Error("a plain error must not be retried")
	}
}

func TestWithRetryIsBounded(t *testing.T) {
	deadlock := &pgconn.PgError{Code: "40P01"}

	calls := 0
	err := withRetry(t.Context(), func() error {
		calls++
		if calls < 3 {
			return deadlock
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Errorf("err = %v after %d calls, want success on the 3rd", err, calls)
	}

	calls = 0
	err = withRetry(t.Context(), func() error { calls++; return deadlock })
	if !errors.Is(err, deadlock) || calls != maxAttempts {
		t.Errorf("err = %v after %d calls, want the deadlock after %d", err, calls, maxAttempts)
	}

	calls = 0
	plain := errors.New("boom")
	if err := withRetry(t.Context(), func() error { calls++; return plain }); !errors.Is(err, plain) || calls != 1 {
		t.Errorf("a non-retryable error: err = %v, calls = %d", err, calls)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := withRetry(ctx, func() error { return deadlock }); err == nil {
		t.Error("a cancelled context must stop the retries")
	}
}

func TestWriteBatchReturnsTheInsertedCount(t *testing.T) {
	s, _ := newStore(t)
	tenant := testdb.Tenant(t)
	a, b, dup := ev(tenant, "m", 1, hour), ev(tenant, "m", 2, hour), ev(tenant, "m", 3, hour)
	tests := []struct {
		name  string
		batch []event.Event
		want  int
	}{
		{"all new", []event.Event{a}, 1},
		{"stored duplicate and a new one", []event.Event{a, b}, 1},
		{"only stored duplicates", []event.Event{a, b}, 0},
		{"repeat inside the batch", []event.Event{dup, dup, a}, 1},
	}
	for _, tt := range tests {
		n, err := s.WriteBatch(t.Context(), tt.batch)
		if err != nil || n != tt.want {
			t.Errorf("%s: inserted %d, err %v, want %d", tt.name, n, err, tt.want)
		}
	}
}

// Usage reads share no connection with the single writer: a flood of reads that
// holds every read connection does not make batch writes wait (commit_timeout).
func TestWriterNeverWaitsForReadConnections(t *testing.T) {
	s, err := Open(t.Context(), testdb.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	for range s.reads.Config().MaxConns {
		c, err := s.reads.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Release)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if n, err := s.WriteBatch(ctx, []event.Event{ev(testdb.Tenant(t), "m", 1, hour)}); err != nil || n != 1 {
		t.Fatalf("write with every read connection taken: inserted %d, err %v", n, err)
	}
}
