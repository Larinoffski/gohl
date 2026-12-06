package httpapi

import (
	"net/http"
	"sync/atomic"
)

// RefuseWhenShuttingDown wraps a /v1/* handler: once shuttingDown is set, a new
// request is answered 503 shutting_down with Retry-After and `Connection: close`,
// without running the handler (ADR 0044). A request whose handler already runs is
// not affected and gets its real result.
func RefuseWhenShuttingDown(shuttingDown *atomic.Bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if shuttingDown.Load() {
				w.Header().Set("Connection", "close")
				WriteError(w, CodeShuttingDown)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
