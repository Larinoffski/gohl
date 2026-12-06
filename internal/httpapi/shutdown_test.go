package httpapi

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestRefuseWhenShuttingDown(t *testing.T) {
	var down atomic.Bool
	reached := 0
	h := RefuseWhenShuttingDown(&down)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached++
		w.WriteHeader(http.StatusOK)
	}))
	serve := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/events", nil))
		return rec
	}

	if rec := serve(); rec.Code != http.StatusOK || rec.Header().Get("Connection") != "" || reached != 1 {
		t.Fatalf("before shutdown: %d, Connection %q, reached %d", rec.Code, rec.Header().Get("Connection"), reached)
	}
	down.Store(true)
	rec := serve()
	assertError(t, rec, http.StatusServiceUnavailable, CodeShuttingDown, true)
	// The client reconnects, through its load balancer, to an instance that is not stopping.
	if rec.Header().Get("Connection") != "close" {
		t.Errorf("Connection = %q, want close", rec.Header().Get("Connection"))
	}
	if reached != 1 {
		t.Error("the handler ran during shutdown")
	}
}
