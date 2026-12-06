package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func readyz(t *testing.T, ping func(context.Context) error, down *atomic.Bool) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil)
	ReadyzHandler(ping, down, time.Second).ServeHTTP(rec, req)
	return rec
}

func TestReadyzReady(t *testing.T) {
	rec := readyz(t, func(context.Context) error { return nil }, new(atomic.Bool))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("got %d %q, want 200 with an empty body", rec.Code, rec.Body.String())
	}
}

func TestReadyzStoreUnavailable(t *testing.T) {
	rec := readyz(t, func(context.Context) error { return errors.New("connection refused") }, new(atomic.Bool))
	assertError(t, rec, http.StatusServiceUnavailable, CodeStoreUnavailable, false)
	if rec.Header().Get("Retry-After") != "" {
		t.Errorf("a probe answer must not carry Retry-After")
	}
}

func TestReadyzShuttingDownSkipsThePing(t *testing.T) {
	var down atomic.Bool
	down.Store(true)
	pinged := false
	rec := readyz(t, func(context.Context) error { pinged = true; return nil }, &down)
	assertError(t, rec, http.StatusServiceUnavailable, CodeShuttingDown, false)
	if pinged {
		t.Error("the database must not be pinged during shutdown")
	}
}

func TestReadyzPingHasATimeout(t *testing.T) {
	var deadline time.Time
	rec := readyz(t, func(ctx context.Context) error {
		deadline, _ = ctx.Deadline()
		return nil
	}, new(atomic.Bool))
	if rec.Code != http.StatusOK || deadline.IsZero() || time.Until(deadline) > time.Second {
		t.Errorf("status %d, deadline %v", rec.Code, deadline)
	}
}

func TestWriteProbeErrorKeepsTheEnvelopeWithoutRetryAfter(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteProbeError(rec, CodeShuttingDown)
	assertError(t, rec, http.StatusServiceUnavailable, CodeShuttingDown, false)
	if decodeEnvelope(t, rec).Error.Message != fixed[CodeShuttingDown].message {
		t.Errorf("message differs from WriteError")
	}
	// WriteError still adds it for the API.
	rec = httptest.NewRecorder()
	WriteError(rec, CodeShuttingDown)
	assertError(t, rec, http.StatusServiceUnavailable, CodeShuttingDown, true)
}
