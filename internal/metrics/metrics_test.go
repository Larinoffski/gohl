package metrics

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"metering/internal/event"
	"metering/internal/httpapi"
	"metering/internal/ingest"
)

func TestBatchHookCountsEventsAndBatches(t *testing.T) {
	m := New()
	h := m.IngestHooks().OnBatch
	h(ingest.BatchStats{Requests: 2, Events: 5, Inserted: 4, Duration: 3 * time.Millisecond})
	h(ingest.BatchStats{Requests: 1, Events: 3, Inserted: 0, Duration: 20 * time.Millisecond, Failed: true})
	h(ingest.BatchStats{Requests: 1, Events: 2, Inserted: 0, Duration: time.Millisecond})

	// Only committed batches count events: received - written = duplicates.
	want := map[string]float64{
		"metering_events_received_total":   7,
		"metering_events_written_total":    4,
		"metering_events_duplicates_total": 3,
	}
	for name, v := range want {
		if got := value(t, m, name, nil); got != v {
			t.Errorf("%s = %v, want %v", name, got, v)
		}
	}
	if got := value(t, m, "metering_ingest_batches_total", map[string]string{"result": "ok"}); got != 2 {
		t.Errorf("ok batches = %v", got)
	}
	if got := value(t, m, "metering_ingest_batches_total", map[string]string{"result": "failed"}); got != 1 {
		t.Errorf("failed batches = %v", got)
	}
	for name, n := range map[string]uint64{
		"metering_ingest_batch_events":           3,
		"metering_ingest_batch_requests":         3,
		"metering_ingest_flush_duration_seconds": 3,
	} {
		if got := histogramCount(t, m, name, nil); got != n {
			t.Errorf("%s count = %d, want %d", name, got, n)
		}
	}
	if sum := histogramSum(t, m, "metering_ingest_batch_events"); sum != 10 {
		t.Errorf("batch events sum = %v, want 10 (failed batches are sized too)", sum)
	}
}

func TestQueueGauges(t *testing.T) {
	m := New()
	depth := 3
	m.ObserveQueue(func() int { return depth }, 256)
	if got := value(t, m, "metering_ingest_queue_depth", nil); got != 3 {
		t.Errorf("depth = %v", got)
	}
	depth = 7
	if got := value(t, m, "metering_ingest_queue_depth", nil); got != 7 {
		t.Errorf("depth = %v, want the live value", got)
	}
	if got := value(t, m, "metering_ingest_queue_capacity", nil); got != 256 {
		t.Errorf("capacity = %v", got)
	}
}

func TestObserveRequest(t *testing.T) {
	m := New()
	m.ObserveRequest(httpapi.RequestInfo{Method: "POST", Route: "/v1/events", Status: 200, Duration: 8 * time.Millisecond})
	m.ObserveRequest(httpapi.RequestInfo{Method: "POST", Route: "/v1/events", Status: 503, Duration: time.Millisecond, ErrorCode: "overloaded"})
	m.ObserveRequest(httpapi.RequestInfo{Method: "POST", Route: "/v1/events", Status: 503, ErrorCode: "overloaded"})
	m.ObserveRequest(httpapi.RequestInfo{Method: "PROPFIND", Route: httpapi.UnmatchedRoute, Status: 404, ErrorCode: "not_found"})
	m.ObserveRequest(httpapi.RequestInfo{Method: "GET", Route: "/readyz", Status: 503, ErrorCode: "shutting_down", Probe: true})

	if got := value(t, m, "metering_http_requests_total", map[string]string{"route": "/v1/events", "method": "POST", "code": "503"}); got != 2 {
		t.Errorf("503s = %v", got)
	}
	if got := value(t, m, "metering_http_requests_total", map[string]string{"route": "unmatched", "method": "other", "code": "404"}); got != 1 {
		t.Errorf("an unknown method must collapse into other: %v", got)
	}
	if got := histogramCount(t, m, "metering_http_request_duration_seconds", map[string]string{"route": "/v1/events", "method": "POST", "code": "200"}); got != 1 {
		t.Errorf("duration count = %d", got)
	}
	if got := value(t, m, "metering_requests_rejected_total", map[string]string{"code": "overloaded"}); got != 2 {
		t.Errorf("rejected overloaded = %v", got)
	}
	if got := value(t, m, "metering_requests_rejected_total", map[string]string{"code": "not_found"}); got != 1 {
		t.Errorf("rejected not_found = %v", got)
	}
	if got := value(t, m, "metering_requests_rejected_total", map[string]string{"code": "shutting_down"}); got != 0 {
		t.Errorf("a probe answer is not a rejected request: %v", got)
	}
}

func TestRejectedSeriesExistForEveryCode(t *testing.T) {
	m := New()
	for _, code := range httpapi.AllErrorCodes {
		if got := value(t, m, "metering_requests_rejected_total", map[string]string{"code": string(code)}); got != 0 {
			t.Errorf("%s = %v", code, got)
		}
	}
}

func TestTimeUsageObservesSuccessAndFailure(t *testing.T) {
	m := New()
	fail := false
	read := m.TimeUsage(func(context.Context, string, string, time.Time, time.Time, event.Granularity) ([]event.Bucket, error) {
		if fail {
			return nil, errors.New("boom")
		}
		return []event.Bucket{{}}, nil
	})
	if b, err := read(t.Context(), "t", "m", time.Time{}, time.Time{}, event.Day); err != nil || len(b) != 1 {
		t.Fatalf("the reader result must pass through: %v %v", b, err)
	}
	fail = true
	if _, err := read(t.Context(), "t", "m", time.Time{}, time.Time{}, event.Day); err == nil {
		t.Fatal("the error must pass through")
	}
	if got := histogramCount(t, m, "metering_usage_read_duration_seconds", nil); got != 2 {
		t.Errorf("count = %d, want 2", got)
	}
}

// Labels come from small fixed sets; a tenant, an id or a raw path must never become one.
func TestNoUnboundedLabels(t *testing.T) {
	m := New()
	m.ObserveRequest(httpapi.RequestInfo{Method: "GET", Route: "/v1/usage", Status: 200, TenantID: "acme"})
	m.IngestHooks().OnBatch(ingest.BatchStats{Requests: 1, Events: 1, Inserted: 1})
	allowed := []string{"route", "method", "code", "result", "le", "quantile"}
	families, err := m.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if !strings.HasPrefix(f.GetName(), "metering_") {
			continue
		}
		for _, metric := range f.GetMetric() {
			for _, l := range metric.GetLabel() {
				if !slices.Contains(allowed, l.GetName()) {
					t.Errorf("%s has label %q", f.GetName(), l.GetName())
				}
				if strings.Contains(l.GetValue(), "acme") {
					t.Errorf("%s label %s carries a tenant: %q", f.GetName(), l.GetName(), l.GetValue())
				}
			}
		}
	}
}

func TestRegistryIsDedicatedWithGoAndProcessCollectors(t *testing.T) {
	m := New()
	names := map[string]bool{}
	families, err := m.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		names[f.GetName()] = true
	}
	for _, want := range []string{"go_goroutines", "process_resident_memory_bytes", "metering_events_received_total"} {
		if !names[want] {
			t.Errorf("%s is not exposed", want)
		}
	}
	// A second instance does not collide with the first: nothing is global.
	if New().Registry == m.Registry {
		t.Error("registries are shared")
	}
}

func TestHandlerServesTheTextFormat(t *testing.T) {
	m := New()
	m.IngestHooks().OnBatch(ingest.BatchStats{Requests: 1, Events: 2, Inserted: 2})
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "metering_events_received_total 2\n") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if _, err := testutil.GatherAndLint(m.Registry, "metering_events_received_total"); err != nil {
		t.Error(err)
	}
}

func TestShuttingDownGauge(t *testing.T) {
	m := New()
	var down atomic.Bool
	m.ObserveShuttingDown(&down)
	if got := value(t, m, "metering_shutting_down", nil); got != 0 {
		t.Errorf("before shutdown: %v", got)
	}
	down.Store(true)
	if got := value(t, m, "metering_shutting_down", nil); got != 1 {
		t.Errorf("during shutdown: %v", got)
	}
}
