package httpapi

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"
)

// ReadyzHandler serves GET /readyz (api/openapi.yaml): 200 with an empty body when
// shutdown has not started and ping, run with the given timeout, succeeds; otherwise
// 503 shutting_down or store_unavailable without Retry-After. During shutdown the
// database is not pinged. Whoever starts the shutdown sets shuttingDown to true.
func ReadyzHandler(ping func(context.Context) error, shuttingDown *atomic.Bool, timeout time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if shuttingDown.Load() {
			WriteProbeError(w, CodeShuttingDown)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		if err := ping(ctx); err != nil {
			WriteProbeError(w, CodeStoreUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}
