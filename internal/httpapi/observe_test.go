package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"metering/internal/event"
	"metering/internal/ingest"
	"metering/internal/logging"
)

const (
	secretToken = "secret-token-0123456789abcdef0123456789" //nolint:gosec // fake credential of a test fixture
	bodyMarker  = "body_marker_meter"
)

// observed is the routed handler wrapped in Observe, with its log and its RequestInfo records.
type observed struct {
	h     http.Handler
	log   *bytes.Buffer
	mu    sync.Mutex
	infos []RequestInfo
}

func (o *observed) last(t *testing.T) RequestInfo {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.infos) == 0 {
		t.Fatal("no request was observed")
	}
	return o.infos[len(o.infos)-1]
}

func newObserved(t *testing.T, level slog.Level) *observed {
	t.Helper()
	o := &observed{log: new(bytes.Buffer)}
	in := ingest.New(func(_ context.Context, events []event.Event) (int, error) { return len(events), nil }, ingestConfig())
	t.Cleanup(func() { _ = in.Shutdown(context.Background()) })
	read := func(context.Context, string, string, time.Time, time.Time, event.Granularity) ([]event.Bucket, error) {
		return nil, nil
	}
	auth := Authenticate([]string{secretToken})
	mux := http.NewServeMux()
	mux.Handle("POST /v1/events", auth(IngestHandler(in, handlerLimits)))
	mux.Handle("GET /v1/usage", auth(UsageHandler(read, time.Second)))
	mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	mux.Handle("GET /readyz", ReadyzHandler(func(context.Context) error { return nil }, new(atomic.Bool), time.Second))
	o.h = Observe(logging.New(o.log, level), func(i RequestInfo) {
		o.mu.Lock()
		o.infos = append(o.infos, i)
		o.mu.Unlock()
	})(EnvelopeRouting(mux))
	return o
}

func (o *observed) do(t *testing.T, method, target, bodyText string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(bodyText))
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	o.h.ServeHTTP(rec, req)
	return rec
}

func authed(extra ...string) http.Header {
	h := http.Header{"Authorization": {"Bearer " + secretToken}, "Content-Type": {"application/json"}}
	for i := 0; i+1 < len(extra); i += 2 {
		h.Set(extra[i], extra[i+1])
	}
	return h
}

func logLines(t *testing.T, o *observed) []map[string]any {
	t.Helper()
	var out []map[string]any
	dec := json.NewDecoder(bytes.NewReader(o.log.Bytes()))
	for dec.More() {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatalf("log is not JSON: %v\n%s", err, o.log.String())
		}
		out = append(out, m)
	}
	return out
}

func eventFor(tenant string) string {
	return evJSON("tenant_id", `"`+tenant+`"`, "meter", `"`+bodyMarker+`"`, "occurred_at", nowJSON())
}

func TestObserveIngestLogLine(t *testing.T) {
	o := newObserved(t, slog.LevelInfo)
	rec := o.do(t, http.MethodPost, "/v1/events?api_key=query-secret", body(eventFor("acme")), authed())
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	lines := logLines(t, o)
	if len(lines) != 1 {
		t.Fatalf("lines = %v", lines)
	}
	l := lines[0]
	id := rec.Header().Get("X-Request-Id")
	if id == "" || l["request_id"] != id {
		t.Errorf("request id: header %q, log %v", id, l["request_id"])
	}
	if l["method"] != "POST" || l["route"] != "/v1/events" || l["status"] != float64(200) || l["tenant_id"] != "acme" {
		t.Errorf("line = %v", l)
	}
	if _, ok := l["duration_ms"].(float64); !ok {
		t.Errorf("duration_ms missing: %v", l)
	}
	if b, _ := l["bytes"].(float64); int(b) != rec.Body.Len() {
		t.Errorf("bytes = %v, body %d", l["bytes"], rec.Body.Len())
	}
	if _, ok := l["tenants"]; ok {
		t.Errorf("one tenant: no count expected: %v", l)
	}
	out := o.log.String()
	for _, secret := range []string{secretToken, "Bearer", bodyMarker, "query-secret", "api_key"} {
		if strings.Contains(out, secret) {
			t.Errorf("the log leaks %q:\n%s", secret, out)
		}
	}
}

func TestObserveIngestWithSeveralTenantsLogsTheirCount(t *testing.T) {
	o := newObserved(t, slog.LevelInfo)
	e1 := evJSON("tenant_id", `"a"`, "occurred_at", nowJSON())
	e2 := evJSON("tenant_id", `"b"`, "event_id", `"019a0000-0000-7000-8000-000000000002"`, "occurred_at", nowJSON())
	e3 := evJSON("tenant_id", `"a"`, "event_id", `"019a0000-0000-7000-8000-000000000003"`, "occurred_at", nowJSON())
	if rec := o.do(t, http.MethodPost, "/v1/events", body(e1, e2, e3), authed()); rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	l := logLines(t, o)[0]
	if _, ok := l["tenant_id"]; ok || l["tenants"] != float64(2) {
		t.Errorf("line = %v", l)
	}
}

func TestObserveUsageLogsTheTenantOfTheQueryNotTheQuery(t *testing.T) {
	o := newObserved(t, slog.LevelInfo)
	rec := o.do(t, http.MethodGet, "/v1/usage?"+usageQuery("tenant_id", "globex")+"&token=query-secret", "", authed())
	if rec.Code != http.StatusBadRequest { // the unknown parameter is rejected; its value must not be logged
		t.Fatalf("status %d", rec.Code)
	}
	rec = o.do(t, http.MethodGet, "/v1/usage?"+usageQuery("tenant_id", "globex"), "", authed())
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	l := logLines(t, o)[1]
	if l["tenant_id"] != "globex" || l["route"] != "/v1/usage" {
		t.Errorf("line = %v", l)
	}
	if out := o.log.String(); strings.Contains(out, "query-secret") || strings.Contains(out, "granularity") {
		t.Errorf("the log leaks the query string:\n%s", out)
	}
}

func TestObserveRejectedRequestsCarryTheErrorCode(t *testing.T) {
	o := newObserved(t, slog.LevelInfo)
	tests := []struct {
		method, target string
		header         http.Header
		status         int
		code           ErrorCode
		route          string
	}{
		{http.MethodPost, "/v1/events", nil, 401, CodeUnauthorized, "/v1/events"},
		{http.MethodGet, "/nope/with/a/secret/path", nil, 404, CodeNotFound, "unmatched"},
		{http.MethodDelete, "/v1/usage", nil, 405, CodeMethodNotAllowed, "unmatched"},
		{http.MethodPost, "/v1/events", authed("Content-Type", "text/plain"), 415, CodeUnsupportedMediaType, "/v1/events"},
	}
	for _, tt := range tests {
		rec := o.do(t, tt.method, tt.target, "x", tt.header)
		info := o.last(t)
		if rec.Code != tt.status || info.Status != tt.status || info.ErrorCode != string(tt.code) || info.Route != tt.route {
			t.Errorf("%s %s: status %d, info %+v", tt.method, tt.target, rec.Code, info)
		}
	}
	if strings.Contains(o.log.String(), "secret/path") {
		t.Errorf("the raw path reached the log:\n%s", o.log.String())
	}
}

func TestObserveSuccessHasNoErrorCode(t *testing.T) {
	o := newObserved(t, slog.LevelInfo)
	o.do(t, http.MethodPost, "/v1/events", body(eventFor("acme")), authed())
	if info := o.last(t); info.ErrorCode != "" || info.Status != 200 || info.Method != "POST" || info.Probe {
		t.Errorf("info = %+v", info)
	}
}

func TestObserveProbesLogAtDebug(t *testing.T) {
	for _, path := range []string{"/healthz", "/readyz"} {
		quiet := newObserved(t, slog.LevelInfo)
		quiet.do(t, http.MethodGet, path, "", nil)
		if quiet.log.Len() != 0 {
			t.Errorf("%s logged at info: %s", path, quiet.log.String())
		}
		if !quiet.last(t).Probe {
			t.Errorf("%s is not marked as a probe", path)
		}
		loud := newObserved(t, slog.LevelDebug)
		loud.do(t, http.MethodGet, path, "", nil)
		if l := logLines(t, loud); len(l) != 1 || l[0]["level"] != "DEBUG" || l[0]["route"] != path {
			t.Errorf("%s at debug: %v", path, l)
		}
	}
}

func TestObserveServerErrorsLogAtWarn(t *testing.T) {
	o := newObserved(t, slog.LevelInfo)
	// A failing store answers 503 to the ingest request.
	in := ingest.New(func(context.Context, []event.Event) (int, error) { return 0, context.DeadlineExceeded }, ingestConfig())
	defer func() { _ = in.Shutdown(context.Background()) }()
	h := Observe(logging.New(o.log, slog.LevelInfo), nil)(IngestHandler(in, handlerLimits))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/events", strings.NewReader(body(eventFor("acme"))))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if l := logLines(t, o); len(l) != 1 || l[0]["level"] != "WARN" || l[0]["status"] != float64(503) || l[0]["route"] != "unmatched" {
		t.Errorf("line = %v", l)
	}
}

func TestObserveAbortedRequestIsStillReported(t *testing.T) {
	o := &observed{log: new(bytes.Buffer)}
	var info RequestInfo
	h := Observe(logging.New(o.log, slog.LevelInfo), func(i RequestInfo) { info = i })(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	func() {
		defer func() {
			if r := recover(); r != http.ErrAbortHandler { //nolint:errorlint // a panic value, not an error chain
				t.Error("the abort panic must propagate")
			}
		}()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", nil))
	}()
	if info.Status != 0 || !info.Aborted {
		t.Errorf("info = %+v", info)
	}
	if l := logLines(t, o); len(l) != 1 || l[0]["aborted"] != true {
		t.Errorf("log = %v", l)
	}
}

func TestRequestIDHeader(t *testing.T) {
	tests := []struct {
		name   string
		header []string
		keep   bool
	}{
		{"uuid", []string{"0195a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"}, true},
		{"plain token", []string{"req_ABC-123.xyz"}, true},
		{"minimum length", []string{"abcdefgh"}, true},
		{"maximum length", []string{strings.Repeat("a", 64)}, true},
		{"too short", []string{"abc"}, false},
		{"too long", []string{strings.Repeat("a", 65)}, false},
		{"space", []string{"abcd efgh"}, false},
		{"quote", []string{`abcdefgh"`}, false},
		{"newline", []string{"abcdefgh\nINJECTED"}, false},
		{"non-ASCII", []string{"abcdefgh-é"}, false},
		{"brace", []string{"${jndi:ldap}"}, false},
		{"empty", []string{""}, false},
		{"repeated header", []string{"abcdefgh01", "abcdefgh02"}, false},
	}
	o := newObserved(t, slog.LevelInfo)
	for _, tt := range tests {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil)
		req.Header["X-Request-Id"] = tt.header
		rec := httptest.NewRecorder()
		o.h.ServeHTTP(rec, req)
		got := rec.Header().Get("X-Request-Id")
		if tt.keep && got != tt.header[0] {
			t.Errorf("%s: echoed %q, want the incoming id", tt.name, got)
		}
		if !tt.keep && (got == "" || got == tt.header[0] || !validRequestID(got)) {
			t.Errorf("%s: got %q, want a fresh valid id", tt.name, got)
		}
	}
}

func TestGeneratedRequestIDsDiffer(t *testing.T) {
	o := newObserved(t, slog.LevelInfo)
	a := o.do(t, http.MethodGet, "/healthz", "", nil).Header().Get("X-Request-Id")
	b := o.do(t, http.MethodGet, "/healthz", "", nil).Header().Get("X-Request-Id")
	if a == b || !validRequestID(a) {
		t.Errorf("ids %q %q", a, b)
	}
}

func TestErrorLogsOfHandlersCarryTheRequestID(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(logging.New(&buf, slog.LevelDebug))
	t.Cleanup(func() { slog.SetDefault(old) })

	failing := func(context.Context, string, string, time.Time, time.Time, event.Granularity) ([]event.Bucket, error) {
		return nil, context.DeadlineExceeded
	}
	h := Observe(slog.New(slog.DiscardHandler), nil)(UsageHandler(failing, time.Second))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/usage?"+usageQuery(), nil)
	req.Header.Set("X-Request-Id", "req-from-client-1")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if !strings.Contains(buf.String(), `"msg":"usage read failed"`) || !strings.Contains(buf.String(), `"request_id":"req-from-client-1"`) {
		t.Errorf("log = %s", buf.String())
	}
}
