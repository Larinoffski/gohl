package main

// Tests of the probes, the metrics, the internal server and the request log
// through the real wiring (newApp) against the compose PostgreSQL (ADR 0025).

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"metering/internal/logging"
	"metering/internal/store"
	"metering/internal/testdb"
)

// syncBuffer is a log destination that is safe to write from handler goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// testApp wires the service on pool with a log at debug level in the returned buffer.
func testApp(t *testing.T, pool *pgxpool.Pool) (*app, *syncBuffer, *atomic.Bool) {
	t.Helper()
	logs := &syncBuffer{}
	down := new(atomic.Bool)
	a := newApp(testConfig(), store.New(pool, pool), logging.New(logs, slog.LevelDebug), down)
	t.Cleanup(func() {
		if err := a.ingester.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return a, logs, down
}

func serveGET(t *testing.T, h http.Handler, target string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestReadyzStates(t *testing.T) {
	closed, err := pgxpool.New(t.Context(), testdb.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()

	t.Run("ready", func(t *testing.T) {
		a, _, _ := testApp(t, testdb.Pool(t))
		rec := serveGET(t, a.public, "/readyz", nil)
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
			t.Fatalf("got %d %q", rec.Code, rec.Body.String())
		}
	})
	t.Run("database down", func(t *testing.T) {
		a, _, _ := testApp(t, closed)
		rec := serveGET(t, a.public, "/readyz", nil)
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "" ||
			!strings.Contains(rec.Body.String(), `"code":"store_unavailable"`) {
			t.Fatalf("got %d %q, Retry-After %q", rec.Code, rec.Body.String(), rec.Header().Get("Retry-After"))
		}
	})
	t.Run("shutting down", func(t *testing.T) {
		a, _, down := testApp(t, testdb.Pool(t))
		down.Store(true)
		rec := serveGET(t, a.public, "/readyz", nil)
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "" ||
			!strings.Contains(rec.Body.String(), `"code":"shutting_down"`) {
			t.Fatalf("got %d %q, Retry-After %q", rec.Code, rec.Body.String(), rec.Header().Get("Retry-After"))
		}
		// /healthz stays 200: the process is alive while it drains.
		if rec := serveGET(t, a.public, "/healthz", nil); rec.Code != http.StatusOK {
			t.Errorf("/healthz = %d", rec.Code)
		}
	})
	t.Run("needs no token", func(t *testing.T) {
		a, _, _ := testApp(t, testdb.Pool(t))
		if rec := serveGET(t, a.public, "/readyz", http.Header{"Authorization": {"Bearer wrong"}}); rec.Code != http.StatusOK {
			t.Errorf("got %d", rec.Code)
		}
	})
}

func TestPublicServerDoesNotExposeMetricsOrPprof(t *testing.T) {
	a, _, _ := testApp(t, testdb.Pool(t))
	auth := http.Header{"Authorization": {"Bearer " + testToken}}
	for _, path := range []string{"/metrics", "/debug/pprof/", "/debug/pprof/cmdline", "/debug/pprof/heap", "/debug/vars"} {
		for _, h := range []http.Header{nil, auth} {
			rec := serveGET(t, a.public, path, h)
			if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"code":"not_found"`) {
				t.Errorf("%s: got %d %q, want the 404 envelope", path, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestInternalServerServesMetricsAndPprofOnly(t *testing.T) {
	a, _, _ := testApp(t, testdb.Pool(t))
	if rec := serveGET(t, a.internal, "/metrics", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "go_goroutines") {
		t.Errorf("/metrics: %d", rec.Code)
	}
	for _, path := range []string{"/debug/pprof/", "/debug/pprof/cmdline", "/debug/pprof/heap?debug=1", "/debug/pprof/goroutine?debug=1"} {
		if rec := serveGET(t, a.internal, path, nil); rec.Code != http.StatusOK {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	for _, path := range []string{"/", "/healthz", "/v1/usage", "/v1/events"} {
		if rec := serveGET(t, a.internal, path, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s on the internal server: %d, want 404", path, rec.Code)
		}
	}
}

func TestMetricsAfterRequests(t *testing.T) {
	pool := testdb.Pool(t)
	a, _, _ := testApp(t, pool)
	srv := httptest.NewServer(a.public)
	t.Cleanup(srv.Close)
	tenant := testdb.Tenant(t)

	events := []ev{newEv(tenant, "m", 1), newEv(tenant, "m", 2), newEv(tenant, "m", 3)}
	wantAccepted(t, post(t, srv, testToken, eventsBody(t, events...)), 3)
	// A retry of two stored events, and an event twice in one request.
	wantAccepted(t, post(t, srv, testToken, eventsBody(t, events[0], events[1])), 2)
	fresh := newEv(tenant, "m", 4)
	wantAccepted(t, post(t, srv, testToken, eventsBody(t, fresh, fresh)), 2)
	if r := post(t, srv, "", eventsBody(t, events[0])); r.status != http.StatusUnauthorized {
		t.Fatalf("status %d", r.status)
	}

	// Counters are process-wide for this app only: the registry is dedicated.
	expected := `
# HELP metering_events_duplicates_total Events skipped as duplicates of a stored event or of another event of the batch (received minus written).
# TYPE metering_events_duplicates_total counter
metering_events_duplicates_total 3
# HELP metering_events_received_total Events of committed batches, duplicates included.
# TYPE metering_events_received_total counter
metering_events_received_total 7
# HELP metering_events_written_total Events actually inserted into the events table.
# TYPE metering_events_written_total counter
metering_events_written_total 4
`
	if err := testutil.GatherAndCompare(a.metrics.Registry, strings.NewReader(expected),
		"metering_events_received_total", "metering_events_written_total", "metering_events_duplicates_total"); err != nil {
		t.Error(err)
	}

	expected = `
# HELP metering_http_requests_total HTTP requests by route pattern, method and status code.
# TYPE metering_http_requests_total counter
metering_http_requests_total{code="200",method="POST",route="/v1/events"} 3
metering_http_requests_total{code="401",method="POST",route="/v1/events"} 1
`
	if err := testutil.GatherAndCompare(a.metrics.Registry, strings.NewReader(expected), "metering_http_requests_total"); err != nil {
		t.Error(err)
	}
	if n := testutil.CollectAndCount(a.metrics.Registry, "metering_requests_rejected_total"); n == 0 {
		t.Error("no rejection series")
	}
	body := scrape(t, a)
	for _, want := range []string{
		`metering_requests_rejected_total{code="unauthorized"} 1`,
		`metering_requests_rejected_total{code="overloaded"} 0`,
		`metering_ingest_batches_total{result="ok"}`,
		`metering_ingest_queue_capacity 256`,
		"metering_ingest_queue_depth 0",
		"metering_ingest_flush_duration_seconds_count",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}
	if strings.Contains(body, tenant) || strings.Contains(body, "tenant_id") {
		t.Error("a tenant reached the metrics")
	}
}

func TestMetricsCountFailedBatchesAndStoreErrors(t *testing.T) {
	closed, err := pgxpool.New(t.Context(), testdb.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	a, _, _ := testApp(t, closed)
	srv := httptest.NewServer(a.public)
	t.Cleanup(srv.Close)
	if r := post(t, srv, testToken, eventsBody(t, newEv(testdb.Tenant(t), "m", 1))); r.status != http.StatusServiceUnavailable {
		t.Fatalf("status %d", r.status)
	}
	body := scrape(t, a)
	for _, want := range []string{
		`metering_ingest_batches_total{result="failed"} 1`,
		`metering_requests_rejected_total{code="store_unavailable"} 1`,
		"metering_events_received_total 0",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}
}

func TestUsageReadIsTimed(t *testing.T) {
	a, _, _ := testApp(t, testdb.Pool(t))
	srv := httptest.NewServer(a.public)
	t.Cleanup(srv.Close)
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet,
		srv.URL+"/v1/usage?tenant_id=x&meter=m&from=2026-11-01T00:00:00Z&to=2026-11-02T00:00:00Z&granularity=day", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if body := scrape(t, a); !strings.Contains(body, "metering_usage_read_duration_seconds_count 1") ||
		!strings.Contains(body, `metering_http_requests_total{code="200",method="GET",route="/v1/usage"} 1`) {
		t.Errorf("usage metrics missing:\n%s", body)
	}
}

func scrape(t *testing.T, a *app) string {
	t.Helper()
	return serveGET(t, a.internal, "/metrics", nil).Body.String()
}

func TestRequestLogCarriesRequestIDAndTenantNeverSecrets(t *testing.T) {
	a, logs, _ := testApp(t, testdb.Pool(t))
	srv := httptest.NewServer(a.public)
	t.Cleanup(srv.Close)
	tenant := testdb.Tenant(t)
	const marker = "log_body_marker"
	e := newEv(tenant, marker, 1)

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/events?secret=query-secret", strings.NewReader(eventsBody(t, e)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Request-Id", "client-request-0001")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.Header.Get("X-Request-Id") != "client-request-0001" {
		t.Errorf("X-Request-Id = %q", resp.Header.Get("X-Request-Id"))
	}
	// A rejected request leaves a line as well, with its error code.
	if r := post(t, srv, "wrong-token", eventsBody(t, e)); r.status != http.StatusUnauthorized {
		t.Fatal(r.status)
	}

	out := logs.String()
	for _, secret := range []string{testToken, "wrong-token", "Bearer", marker, "query-secret", e.EventID} {
		if strings.Contains(out, secret) {
			t.Errorf("the log leaks %q:\n%s", secret, out)
		}
	}
	var lines []map[string]any
	dec := json.NewDecoder(strings.NewReader(out))
	for dec.More() {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatalf("log is not JSON: %v\n%s", err, out)
		}
		lines = append(lines, m)
	}
	if len(lines) != 2 {
		t.Fatalf("want one line per request, got %d:\n%s", len(lines), out)
	}
	ok, denied := lines[0], lines[1]
	if ok["request_id"] != "client-request-0001" || ok["tenant_id"] != tenant || ok["status"] != float64(200) || ok["route"] != "/v1/events" {
		t.Errorf("line = %v", ok)
	}
	if denied["status"] != float64(401) || denied["error_code"] != "unauthorized" || denied["request_id"] == "" {
		t.Errorf("line = %v", denied)
	}
	if _, has := denied["tenant_id"]; has {
		t.Errorf("an unauthenticated request must not log a tenant: %v", denied)
	}
}
