package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"metering/internal/event"
	"metering/internal/ingest"
	"metering/internal/metrics"
)

func TestHealthz(t *testing.T) {
	tests := []struct {
		method string
		want   int
	}{
		{http.MethodGet, http.StatusOK},
		{http.MethodPost, http.StatusMethodNotAllowed},
	}
	for _, tt := range tests {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), tt.method, "/healthz", nil)
		newMux().ServeHTTP(rec, req)
		if rec.Code != tt.want {
			t.Errorf("%s /healthz: status %d, want %d", tt.method, rec.Code, tt.want)
		}
	}
}

// offlineHandler is the full handler with an ingester that never reaches a database.
func offlineHandler(t *testing.T) http.Handler {
	t.Helper()
	cfg := testConfig()
	in := ingest.New(func(context.Context, []event.Event) (int, error) { return 0, nil }, cfg.Ingest)
	t.Cleanup(func() { _ = in.Shutdown(context.Background()) })
	read := func(context.Context, string, string, time.Time, time.Time, event.Granularity) ([]event.Bucket, error) {
		return nil, errors.New("no database")
	}
	obs := observability{
		Logger:       slog.New(slog.DiscardHandler),
		Metrics:      metrics.New(),
		Ping:         func(context.Context) error { return nil },
		ShuttingDown: new(atomic.Bool),
	}
	return newHandler(cfg, in, read, obs)
}

func TestRoutingAndAuthenticationOrder(t *testing.T) {
	tests := []struct {
		method, path string
		want         int
		code         string
	}{
		{http.MethodGet, "/nope", http.StatusNotFound, `"code":"not_found"`},
		{http.MethodPost, "/healthz", http.StatusMethodNotAllowed, `"code":"method_not_allowed"`},
		// Routing comes before authentication: an unsupported method is 405 without a token.
		{http.MethodGet, "/v1/events", http.StatusMethodNotAllowed, `"code":"method_not_allowed"`},
		{http.MethodPost, "/v1/events", http.StatusUnauthorized, `"code":"unauthorized"`},
		{http.MethodPost, "/v1/usage", http.StatusMethodNotAllowed, `"code":"method_not_allowed"`},
		// Authentication comes before validation: no token, no parameters, still 401.
		{http.MethodGet, "/v1/usage", http.StatusUnauthorized, `"code":"unauthorized"`},
	}
	h := offlineHandler(t)
	for _, tt := range tests {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, nil)
		h.ServeHTTP(rec, req)
		if rec.Code != tt.want || !strings.Contains(rec.Body.String(), tt.code) {
			t.Errorf("%s %s: %d %s", tt.method, tt.path, rec.Code, rec.Body.String())
		}
	}
}

func TestHealthcheckURL(t *testing.T) {
	tests := []struct {
		listen, want string
	}{
		{":8080", "http://127.0.0.1:8080/healthz"},
		{"0.0.0.0:8080", "http://127.0.0.1:8080/healthz"},
		{"127.0.0.1:9000", "http://127.0.0.1:9000/healthz"},
	}
	for _, tt := range tests {
		got, err := healthcheckURL(tt.listen)
		if err != nil || got != tt.want {
			t.Errorf("healthcheckURL(%q) = %q, %v; want %q", tt.listen, got, err, tt.want)
		}
	}
	if _, err := healthcheckURL("no-port"); err == nil {
		t.Error("healthcheckURL without a port: want an error")
	}
}

func TestCheckHealth(t *testing.T) {
	ok := httptest.NewServer(newMux())
	defer ok.Close()
	if err := checkHealth(context.Background(), ok.URL+"/healthz"); err != nil {
		t.Errorf("healthy server: %v", err)
	}

	bad := httptest.NewServer(http.NotFoundHandler())
	defer bad.Close()
	if err := checkHealth(context.Background(), bad.URL+"/healthz"); err == nil {
		t.Error("unhealthy server: want an error")
	}
}

func TestCheckHealthDoesNotFollowRedirects(t *testing.T) {
	target := httptest.NewServer(newMux())
	defer target.Close()
	redirect := httptest.NewServer(http.RedirectHandler(target.URL+"/healthz", http.StatusFound))
	defer redirect.Close()

	if err := checkHealth(context.Background(), redirect.URL+"/healthz"); err == nil {
		t.Error("redirect to a healthy server: want an error, a redirect is not healthy")
	}
}
