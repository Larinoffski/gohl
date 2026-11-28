package main

// End-to-end tests of POST /v1/events: the routed handler, the ingester and the
// store against the compose PostgreSQL (ADR 0025).

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"metering/internal/config"
	"metering/internal/ingest"
	"metering/internal/store"
	"metering/internal/testdb"
)

const testToken = "test-token-0123456789abcdef0123456789abcdef" //nolint:gosec // fake credential of a test fixture

func testConfig() config.Config {
	return config.Config{
		APITokens:        []string{testToken},
		MaxBodyBytes:     1048576,
		OccurredAtFuture: 5 * time.Minute,
		OccurredAtPast:   31 * 24 * time.Hour,
		Ingest: ingest.Config{
			QueueSize:      256,
			BatchMaxEvents: 1000,
			FlushInterval:  5 * time.Millisecond,
			CommitWait:     10 * time.Second,
			WriteTimeout:   10 * time.Second,
		},
	}
}

// newServer serves the full handler with an ingester writing to pool.
func newServer(t *testing.T, pool *pgxpool.Pool) *httptest.Server {
	t.Helper()
	cfg := testConfig()
	st := store.New(pool)
	in := ingest.New(st.WriteBatch, cfg.Ingest)
	t.Cleanup(func() {
		if err := in.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	srv := httptest.NewServer(newHandler(cfg, in, st.Usage))
	t.Cleanup(srv.Close)
	return srv
}

// at lies inside the occurred_at window and inside one UTC hour.
var at = time.Now().UTC().Add(-time.Hour).Truncate(time.Hour).Add(30 * time.Minute)

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

type ev struct {
	EventID    string    `json:"event_id"`
	TenantID   string    `json:"tenant_id"`
	Meter      string    `json:"meter"`
	Quantity   int64     `json:"quantity"`
	OccurredAt time.Time `json:"occurred_at"`
}

func newEv(tenant, meter string, qty int64) ev {
	return ev{EventID: newUUID(), TenantID: tenant, Meter: meter, Quantity: qty, OccurredAt: at}
}

func eventsBody(t *testing.T, events ...ev) string {
	t.Helper()
	b, err := json.Marshal(map[string][]ev{"events": events})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type response struct {
	status     int
	body       string
	retryAfter string
}

func post(t *testing.T, srv *httptest.Server, token, body string) response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/events", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{resp.StatusCode, strings.TrimSpace(string(b)), resp.Header.Get("Retry-After")}
}

func wantAccepted(t *testing.T, r response, n int) {
	t.Helper()
	if want := fmt.Sprintf(`{"accepted":%d}`, n); r.status != http.StatusOK || r.body != want {
		t.Fatalf("got %d %s, want 200 %s", r.status, r.body, want)
	}
}

// usage returns "meter=quantity/events" of a tenant's hourly rows, and its stored event count.
func usage(t *testing.T, pool *pgxpool.Pool, tenant string) (map[string]string, int) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		SELECT meter, bucket, quantity::text, events FROM usage_hourly WHERE tenant_id = $1`, tenant)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var (
			meter, qty string
			bucket     time.Time
			n          int64
		)
		if err := rows.Scan(&meter, &bucket, &qty, &n); err != nil {
			t.Fatal(err)
		}
		if !bucket.Equal(at.Truncate(time.Hour)) {
			t.Errorf("bucket %v, want %v", bucket, at.Truncate(time.Hour))
		}
		got[meter] = fmt.Sprintf("%s/%d", qty, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM events WHERE tenant_id = $1`, tenant).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return got, count
}

func wantUsage(t *testing.T, pool *pgxpool.Pool, tenant string, want map[string]string, events int) {
	t.Helper()
	got, count := usage(t, pool, tenant)
	if count != events {
		t.Errorf("events = %d, want %d", count, events)
	}
	if len(got) != len(want) {
		t.Fatalf("usage = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("usage[%s] = %s, want %s", k, got[k], v)
		}
	}
}

func TestIngestIsDurableWhenAnswered(t *testing.T) {
	pool := testdb.Pool(t)
	srv := newServer(t, pool)
	tenant := testdb.Tenant(t)
	body := eventsBody(t, newEv(tenant, "search_request", 1), newEv(tenant, "search_request", 1), newEv(tenant, "llm_tokens", 1830))

	wantAccepted(t, post(t, srv, testToken, body), 3)
	// Checked right after the response: a 200 means committed.
	wantUsage(t, pool, tenant, map[string]string{"search_request": "2/2", "llm_tokens": "1830/1"}, 3)

	// A repeat of the same request is accepted and changes nothing.
	wantAccepted(t, post(t, srv, testToken, body), 3)
	wantUsage(t, pool, tenant, map[string]string{"search_request": "2/2", "llm_tokens": "1830/1"}, 3)
}

func TestIngestDuplicatesInsideOneRequest(t *testing.T) {
	pool := testdb.Pool(t)
	srv := newServer(t, pool)
	tenant := testdb.Tenant(t)
	e := newEv(tenant, "m", 5)
	changed := e
	changed.Quantity = 100

	wantAccepted(t, post(t, srv, testToken, eventsBody(t, e, e, changed, newEv(tenant, "m", 1))), 4)
	wantUsage(t, pool, tenant, map[string]string{"m": "6/2"}, 2)
}

func TestIngestConcurrentRequestsWithTheSameEvents(t *testing.T) {
	pool := testdb.Pool(t)
	srv := newServer(t, pool)
	tenant := testdb.Tenant(t)
	var events []ev
	for i := range 10 {
		events = append(events, newEv(tenant, fmt.Sprintf("m%d", i%3), int64(i+1)))
	}
	body := eventsBody(t, events...)

	const requests = 32
	results := make(chan response, requests)
	var wg sync.WaitGroup
	for range requests {
		wg.Go(func() { results <- post(t, srv, testToken, body) })
	}
	wg.Wait()
	close(results)
	for r := range results {
		wantAccepted(t, r, 10)
	}
	// m0: 1+4+7+10, m1: 2+5+8, m2: 3+6+9
	wantUsage(t, pool, tenant, map[string]string{"m0": "22/4", "m1": "15/3", "m2": "18/3"}, 10)
}

func TestIngestSameEventIDUnderTwoTenants(t *testing.T) {
	pool := testdb.Pool(t)
	srv := newServer(t, pool)
	a, b := testdb.Tenant(t), testdb.Tenant(t)
	ea := newEv(a, "m", 3)
	eb := newEv(b, "m", 4)
	eb.EventID = ea.EventID

	wantAccepted(t, post(t, srv, testToken, eventsBody(t, ea, eb)), 2)
	wantUsage(t, pool, a, map[string]string{"m": "3/1"}, 1)
	wantUsage(t, pool, b, map[string]string{"m": "4/1"}, 1)
}

func TestIngestUnauthorizedWritesNothing(t *testing.T) {
	pool := testdb.Pool(t)
	srv := newServer(t, pool)
	tenant := testdb.Tenant(t)
	body := eventsBody(t, newEv(tenant, "m", 1))

	for name, token := range map[string]string{"no token": "", "wrong token": testToken + "x"} {
		if r := post(t, srv, token, body); r.status != http.StatusUnauthorized || !strings.Contains(r.body, `"unauthorized"`) {
			t.Errorf("%s: got %d %s, want 401 unauthorized", name, r.status, r.body)
		}
	}
	time.Sleep(50 * time.Millisecond) // longer than the flush interval
	wantUsage(t, pool, tenant, map[string]string{}, 0)
}

func TestIngestInvalidRequestWritesNothing(t *testing.T) {
	pool := testdb.Pool(t)
	srv := newServer(t, pool)
	tenant := testdb.Tenant(t)
	bad := newEv(tenant, "m", 1)
	bad.Meter = "Not-A-Meter"

	r := post(t, srv, testToken, eventsBody(t, newEv(tenant, "m", 1), bad))
	if r.status != http.StatusBadRequest || !strings.Contains(r.body, `"validation_failed"`) {
		t.Fatalf("got %d %s, want 400 validation_failed", r.status, r.body)
	}
	time.Sleep(50 * time.Millisecond) // longer than the flush interval
	wantUsage(t, pool, tenant, map[string]string{}, 0)
}

func TestIngestStoreUnavailable(t *testing.T) {
	// A pool of its own, closed before the request: every write fails.
	closed, err := pgxpool.New(t.Context(), testdb.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	srv := newServer(t, closed)

	r := post(t, srv, testToken, eventsBody(t, newEv(testdb.Tenant(t), "m", 1)))
	if r.status != http.StatusServiceUnavailable || r.retryAfter != "1" ||
		r.body != `{"error":{"code":"store_unavailable","message":"database is unavailable, retry later"}}` {
		t.Fatalf("got %d %s (Retry-After %q), want 503 store_unavailable", r.status, r.body, r.retryAfter)
	}
}
