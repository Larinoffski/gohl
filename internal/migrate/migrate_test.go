package migrate

import (
	"testing"

	"metering/internal/testdb"
)

func TestUpIsIdempotentAndCreatesSchema(t *testing.T) {
	url := testdb.URL(t)
	for range 2 {
		if err := Up(t.Context(), url); err != nil {
			t.Fatalf("Up: %v", err)
		}
	}
	pool := testdb.Pool(t)
	for _, table := range []string{"events", "usage_hourly"} {
		var exists bool
		err := pool.QueryRow(t.Context(), `SELECT to_regclass($1) IS NOT NULL`, "public."+table).Scan(&exists)
		if err != nil || !exists {
			t.Errorf("table %s: exists=%v err=%v", table, exists, err)
		}
	}
}

func TestEventsConstraints(t *testing.T) {
	url := testdb.URL(t)
	if err := Up(t.Context(), url); err != nil {
		t.Fatal(err)
	}
	pool := testdb.Pool(t)
	_, err := pool.Exec(t.Context(), `
		INSERT INTO events (tenant_id, event_id, meter, quantity, occurred_at)
		VALUES ($1, gen_random_uuid(), 'm', -1, now())`, testdb.Tenant(t))
	if err == nil {
		t.Error("negative quantity: want a check violation")
	}
	_, err = pool.Exec(t.Context(), `
		INSERT INTO events (tenant_id, event_id, meter, quantity, occurred_at)
		VALUES ($1, gen_random_uuid(), 'm', 9007199254740992, now())`, testdb.Tenant(t))
	if err == nil {
		t.Error("quantity above 2^53-1: want a check violation")
	}
}
