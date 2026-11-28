// Package testdb gives integration tests access to the compose PostgreSQL
// (ADR 0025). Migrations are applied by `make test` before the tests run.
package testdb

import (
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// URL returns DATABASE_URL, failing the test when it is not set.
func URL(t testing.TB) string {
	t.Helper()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Fatal("DATABASE_URL is not set: run the tests through `make test`")
	}
	return url
}

// Pool opens a pool on the test database and closes it when the test ends.
func Pool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), URL(t))
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

var seq atomic.Int64

// Tenant returns a tenant id unique to this call, so tests isolate their data
// without truncating tables. It matches the tenant_id pattern of the contract.
func Tenant(t testing.TB) string {
	t.Helper()
	return fmt.Sprintf("t%d-%d", time.Now().UnixNano(), seq.Add(1))
}
