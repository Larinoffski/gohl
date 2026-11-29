package store

import (
	"math/big"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"metering/internal/event"
	"metering/internal/testdb"
)

func utc(year int, month time.Month, day, hour, minute int) time.Time {
	return time.Date(year, month, day, hour, minute, 0, 0, time.UTC)
}

// seed stores events through WriteBatch: the read side is tested on what ingest wrote.
func seed(t *testing.T, s *Store, events ...event.Event) {
	t.Helper()
	if _, err := s.WriteBatch(t.Context(), events); err != nil {
		t.Fatal(err)
	}
}

type want struct {
	start    time.Time
	quantity string
	events   int64
}

func checkBuckets(t *testing.T, got []event.Bucket, wants []want) {
	t.Helper()
	if len(got) != len(wants) {
		t.Fatalf("got %d buckets %+v, want %d %+v", len(got), got, len(wants), wants)
	}
	for i, w := range wants {
		g := got[i]
		if !g.Start.Equal(w.start) || g.Start.Location() != time.UTC || g.Quantity != w.quantity || g.Events != w.events {
			t.Errorf("bucket %d = {%v %s %d}, want {%v %s %d}", i, g.Start, g.Quantity, g.Events, w.start, w.quantity, w.events)
		}
	}
}

func TestUsageHourDayMonth(t *testing.T) {
	s, _ := newStore(t)
	tenant := testdb.Tenant(t)
	seed(t, s,
		ev(tenant, "m", 1, utc(2026, 10, 31, 23, 59)), // last minute of October
		ev(tenant, "m", 2, utc(2026, 11, 1, 0, 0)),    // exactly on the month, day and hour boundary
		ev(tenant, "m", 4, utc(2026, 11, 1, 0, 30)),
		ev(tenant, "m", 8, utc(2026, 11, 1, 1, 0)),  // exactly on the next hour boundary
		ev(tenant, "m", 16, utc(2026, 11, 2, 0, 0)), // exactly on the next day boundary
		ev(tenant, "m", 32, utc(2026, 12, 1, 0, 0)), // exactly on the next month boundary
	)
	from, to := utc(2026, 10, 1, 0, 0), utc(2027, 1, 1, 0, 0)

	tests := []struct {
		name string
		g    event.Granularity
		from time.Time
		to   time.Time
		want []want
	}{
		{"hour", event.Hour, utc(2026, 10, 31, 0, 0), utc(2026, 11, 2, 1, 0), []want{
			{utc(2026, 10, 31, 23, 0), "1", 1},
			{utc(2026, 11, 1, 0, 0), "6", 2},
			{utc(2026, 11, 1, 1, 0), "8", 1},
			{utc(2026, 11, 2, 0, 0), "16", 1},
		}},
		{"day", event.Day, from, to, []want{
			{utc(2026, 10, 31, 0, 0), "1", 1},
			{utc(2026, 11, 1, 0, 0), "14", 3},
			{utc(2026, 11, 2, 0, 0), "16", 1},
			{utc(2026, 12, 1, 0, 0), "32", 1},
		}},
		{"month", event.Month, from, to, []want{
			{utc(2026, 10, 1, 0, 0), "1", 1},
			{utc(2026, 11, 1, 0, 0), "30", 4},
			{utc(2026, 12, 1, 0, 0), "32", 1},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.Usage(t.Context(), tenant, "m", tt.from, tt.to, tt.g)
			if err != nil {
				t.Fatal(err)
			}
			checkBuckets(t, got, tt.want)
		})
	}
}

func TestUsageFromInclusiveToExclusive(t *testing.T) {
	s, _ := newStore(t)
	tenant := testdb.Tenant(t)
	seed(t, s,
		ev(tenant, "m", 1, utc(2026, 11, 1, 10, 0)),
		ev(tenant, "m", 2, utc(2026, 11, 1, 11, 0)),
		ev(tenant, "m", 4, utc(2026, 11, 1, 12, 0)),
	)
	got, err := s.Usage(t.Context(), tenant, "m", utc(2026, 11, 1, 11, 0), utc(2026, 11, 1, 12, 0), event.Hour)
	if err != nil {
		t.Fatal(err)
	}
	checkBuckets(t, got, []want{{utc(2026, 11, 1, 11, 0), "2", 1}})
}

func TestUsageEmptyRange(t *testing.T) {
	s, _ := newStore(t)
	tenant := testdb.Tenant(t)
	seed(t, s, ev(tenant, "m", 1, utc(2026, 11, 1, 10, 0)))
	for _, g := range []event.Granularity{event.Hour, event.Day, event.Month} {
		got, err := s.Usage(t.Context(), tenant, "m", utc(2026, 1, 1, 0, 0), utc(2026, 2, 1, 0, 0), g)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Errorf("%s: got %+v, want no buckets", g, got)
		}
	}
}

func TestUsageIsolatesTenantAndMeter(t *testing.T) {
	s, _ := newStore(t)
	a, b := testdb.Tenant(t), testdb.Tenant(t)
	at := utc(2026, 11, 1, 10, 0)
	seed(t, s,
		ev(a, "m", 1, at),
		ev(a, "other", 100, at),
		ev(b, "m", 1000, at),
	)
	got, err := s.Usage(t.Context(), a, "m", utc(2026, 11, 1, 0, 0), utc(2026, 11, 2, 0, 0), event.Day)
	if err != nil {
		t.Fatal(err)
	}
	checkBuckets(t, got, []want{{utc(2026, 11, 1, 0, 0), "1", 1}})
}

func TestUsageSumAboveInt64IsExact(t *testing.T) {
	s, _ := newStore(t)
	tenant := testdb.Tenant(t)
	// 2^53-1 each; 2^11 + 2 events pass 2^64, far above int64 and float64 precision.
	const n = 2<<11 + 2
	var events []event.Event
	for range n {
		events = append(events, ev(tenant, "m", maxQuantity, utc(2026, 11, 1, 10, 0)))
	}
	seed(t, s, events...)
	wantSum := new(big.Int).Mul(big.NewInt(maxQuantity), big.NewInt(n))
	if wantSum.Cmp(new(big.Int).Lsh(big.NewInt(1), 64)) <= 0 {
		t.Fatal("test sum must exceed 2^64")
	}
	for _, g := range []event.Granularity{event.Hour, event.Day, event.Month} {
		got, err := s.Usage(t.Context(), tenant, "m", utc(2026, 11, 1, 0, 0), utc(2026, 12, 1, 0, 0), g)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].Quantity != wantSum.String() || got[0].Events != n {
			t.Errorf("%s: got %+v, want quantity %s events %d", g, got, wantSum, n)
		}
	}
}

func TestUsageIgnoresSessionTimeZone(t *testing.T) {
	_, pool := newStore(t)
	tenant := testdb.Tenant(t)
	seed(t, New(pool, pool),
		ev(tenant, "m", 1, utc(2026, 10, 31, 23, 30)),
		ev(tenant, "m", 2, utc(2026, 11, 1, 0, 0)),
		ev(tenant, "m", 4, utc(2026, 11, 30, 23, 59)),
	)
	for _, zone := range []string{"UTC", "America/Los_Angeles", "Pacific/Kiritimati", "Asia/Kolkata"} {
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
			from, to := utc(2026, 10, 1, 0, 0), utc(2026, 12, 1, 0, 0)

			month, err := s.Usage(t.Context(), tenant, "m", from, to, event.Month)
			if err != nil {
				t.Fatal(err)
			}
			checkBuckets(t, month, []want{{utc(2026, 10, 1, 0, 0), "1", 1}, {utc(2026, 11, 1, 0, 0), "6", 2}})

			day, err := s.Usage(t.Context(), tenant, "m", from, to, event.Day)
			if err != nil {
				t.Fatal(err)
			}
			checkBuckets(t, day, []want{
				{utc(2026, 10, 31, 0, 0), "1", 1}, {utc(2026, 11, 1, 0, 0), "2", 1}, {utc(2026, 11, 30, 0, 0), "4", 1},
			})
		})
	}
}

func TestUsageRangeEdgesForDayAndMonth(t *testing.T) {
	s, _ := newStore(t)
	tenant := testdb.Tenant(t)
	seed(t, s,
		ev(tenant, "m", 1, utc(2026, 11, 1, 0, 0)), // exactly on from
		ev(tenant, "m", 2, utc(2026, 11, 15, 12, 0)),
		ev(tenant, "m", 4, utc(2026, 12, 1, 0, 0)),    // exactly on to
		ev(tenant, "m", 8, utc(2026, 10, 31, 23, 59)), // just before from
	)
	tests := []struct {
		name     string
		g        event.Granularity
		from, to time.Time
		want     []want
	}{
		{"day", event.Day, utc(2026, 11, 1, 0, 0), utc(2026, 12, 1, 0, 0), []want{
			{utc(2026, 11, 1, 0, 0), "1", 1}, {utc(2026, 11, 15, 0, 0), "2", 1},
		}},
		{"month", event.Month, utc(2026, 11, 1, 0, 0), utc(2026, 12, 1, 0, 0), []want{
			{utc(2026, 11, 1, 0, 0), "3", 2},
		}},
		{"day to the first instant of the next day", event.Day, utc(2026, 11, 30, 0, 0), utc(2026, 12, 1, 0, 0), nil},
		{"day including the event on to", event.Day, utc(2026, 11, 30, 0, 0), utc(2026, 12, 2, 0, 0), []want{
			{utc(2026, 12, 1, 0, 0), "4", 1},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.Usage(t.Context(), tenant, "m", tt.from, tt.to, tt.g)
			if err != nil {
				t.Fatal(err)
			}
			checkBuckets(t, got, tt.want)
		})
	}
}
