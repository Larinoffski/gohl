package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"metering/internal/event"
	"metering/internal/ingest"
)

func ingestConfig() ingest.Config {
	return ingest.Config{
		QueueSize:      4,
		BatchMaxEvents: 1000,
		FlushInterval:  5 * time.Millisecond,
		CommitWait:     2 * time.Second,
		WriteTimeout:   5 * time.Second,
	}
}

// handlerLimits accept occurred_at around the real clock, which the handler reads.
var handlerLimits = IngestLimits{MaxBodyBytes: 1048576, Future: 5 * time.Minute, Past: 31 * 24 * time.Hour}

func postEvents(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/events", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func nowJSON() string { return `"` + time.Now().UTC().Format(time.RFC3339Nano) + `"` }

func assertError(t *testing.T, rec *httptest.ResponseRecorder, status int, code ErrorCode, retryAfter bool) {
	t.Helper()
	if rec.Code != status || !strings.Contains(rec.Body.String(), `"code":"`+string(code)+`"`) {
		t.Fatalf("got %d %s, want %d %s", rec.Code, rec.Body.String(), status, code)
	}
	if got := rec.Header().Get("Retry-After"); (got == "1") != retryAfter {
		t.Errorf("Retry-After = %q, want present: %v", got, retryAfter)
	}
}

func TestIngestHandlerAccepted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var written atomic.Int64
		in := ingest.New(func(_ context.Context, events []event.Event) (int, error) {
			written.Add(int64(len(events)))
			return len(events), nil
		}, ingestConfig())
		defer func() { _ = in.Shutdown(context.Background()) }()

		// The same event twice: both are accepted, duplicates included.
		e := evJSON("occurred_at", nowJSON())
		rec := postEvents(t, IngestHandler(in, handlerLimits), body(e, e))
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"accepted":2}` {
			t.Fatalf("got %d %s, want 200 {\"accepted\":2}", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q", ct)
		}
		if written.Load() != 2 {
			t.Errorf("written %d events, want 2", written.Load())
		}
	})
}

func TestIngestHandlerInvalidRequestIsNotSubmitted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int64
		in := ingest.New(func(context.Context, []event.Event) (int, error) { calls.Add(1); return 0, nil }, ingestConfig())
		defer func() { _ = in.Shutdown(context.Background()) }()

		rec := postEvents(t, IngestHandler(in, handlerLimits), body(evJSON("occurred_at", nowJSON()), evJSON("quantity", "-1")))
		assertError(t, rec, http.StatusBadRequest, CodeValidationFailed, false)
		time.Sleep(time.Second)
		if calls.Load() != 0 {
			t.Errorf("store called %d times for an invalid request", calls.Load())
		}
	})
}

func TestIngestHandlerStoreFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := ingest.New(func(context.Context, []event.Event) (int, error) {
			return 0, errors.New(`pq: password authentication failed for user "metering"`)
		}, ingestConfig())
		defer func() { _ = in.Shutdown(context.Background()) }()

		rec := postEvents(t, IngestHandler(in, handlerLimits), body(evJSON("occurred_at", nowJSON())))
		assertError(t, rec, http.StatusServiceUnavailable, CodeStoreUnavailable, true)
		if strings.Contains(rec.Body.String(), "password") {
			t.Errorf("the driver error leaked to the client: %s", rec.Body.String())
		}
	})
}

func TestIngestHandlerCommitTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := ingest.New(func(ctx context.Context, _ []event.Event) (int, error) {
			<-ctx.Done() // the store hangs until the write timeout
			return 0, ctx.Err()
		}, ingestConfig())
		defer func() { _ = in.Shutdown(context.Background()) }()

		rec := postEvents(t, IngestHandler(in, handlerLimits), body(evJSON("occurred_at", nowJSON())))
		assertError(t, rec, http.StatusServiceUnavailable, CodeCommitTimeout, true)
	})
}

func TestIngestHandlerOverloaded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		cfg := ingestConfig()
		cfg.QueueSize = 1
		cfg.BatchMaxEvents = 1
		in := ingest.New(func(context.Context, []event.Event) (int, error) { <-release; return 0, nil }, cfg)
		defer func() { _ = in.Shutdown(context.Background()) }()
		h := IngestHandler(in, handlerLimits)
		e := body(evJSON("occurred_at", nowJSON()))

		// One request occupies the writer, one the only queue slot.
		done := make(chan int, 2)
		for range 2 {
			go func() { done <- postEvents(t, h, e).Code }()
			synctest.Wait()
		}
		assertError(t, postEvents(t, h, e), http.StatusServiceUnavailable, CodeOverloaded, true)
		close(release)
		for range 2 {
			if code := <-done; code != http.StatusOK {
				t.Errorf("queued request: %d, want 200", code)
			}
		}
	})
}

func TestIngestHandlerShuttingDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := ingest.New(func(context.Context, []event.Event) (int, error) { return 0, nil }, ingestConfig())
		if err := in.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		rec := postEvents(t, IngestHandler(in, handlerLimits), body(evJSON("occurred_at", nowJSON())))
		assertError(t, rec, http.StatusServiceUnavailable, CodeShuttingDown, true)
	})
}

func TestSubmitErrorCode(t *testing.T) {
	tests := []struct {
		err  error
		want ErrorCode
	}{
		{ingest.ErrOverloaded, CodeOverloaded},
		{ingest.ErrCommitTimeout, CodeCommitTimeout},
		{errors.Join(ingest.ErrStore, errors.New("driver")), CodeStoreUnavailable},
		{ingest.ErrShuttingDown, CodeShuttingDown},
		// The request context ended before the result: the outcome is unknown, as after a timeout.
		{context.Canceled, CodeCommitTimeout},
		{context.DeadlineExceeded, CodeCommitTimeout},
		{errors.New("something else"), CodeInternalError},
	}
	for _, tt := range tests {
		if got := submitErrorCode(tt.err); got != tt.want {
			t.Errorf("submitErrorCode(%v) = %s, want %s", tt.err, got, tt.want)
		}
	}
}

func TestIngestHandlerAbortsOnUnreadableBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := ingest.New(func(context.Context, []event.Event) (int, error) { return 0, nil }, ingestConfig())
		defer func() { _ = in.Shutdown(context.Background()) }()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/events", iotest.ErrReader(errors.New("connection reset")))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		defer func() {
			// net/http drops the connection without a response, never an implicit 200.
			if p := recover(); p != http.ErrAbortHandler { //nolint:errorlint // the panic value itself
				t.Errorf("panic %v, want http.ErrAbortHandler", p)
			}
			if rec.Body.Len() != 0 || len(rec.Header()) != 0 {
				t.Errorf("wrote %d %q", rec.Code, rec.Body.String())
			}
		}()
		IngestHandler(in, handlerLimits).ServeHTTP(rec, req)
	})
}
