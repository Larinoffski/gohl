package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"metering/internal/event"
	"metering/internal/ingest"
)

// IngestHandler serves POST /v1/events: it validates the request (ParseIngest),
// submits its events to the group commit and answers 200 {"accepted": n} only
// after they are committed (ADR 0029), or the 503 of the ingest error (ADR 0034).
// Authentication and routing wrap it.
func IngestHandler(in *ingest.Ingester, lim IngestLimits) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		events, fail := ParseIngest(w, r, lim, time.Now())
		if fail == BodyUnreadable {
			// Drop the connection without a response: returning would send an implicit 200.
			panic(http.ErrAbortHandler)
		}
		if fail != nil {
			fail.Write(w)
			return
		}
		noteTenants(r.Context(), events[0].TenantID, tenantCount(events))
		if err := in.Submit(r.Context(), events); err != nil {
			code := submitErrorCode(err)
			if code == CodeInternalError {
				slog.ErrorContext(r.Context(), "ingest failed", "err", err)
			}
			WriteError(w, code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		// The client may be gone; the events are committed either way.
		_ = json.NewEncoder(w).Encode(struct {
			Accepted int `json:"accepted"`
		}{len(events)})
	})
}

// submitErrorCode maps an error of ingest.Submit to the response code. Store
// errors are logged by the ingester once per batch; their text never reaches the client.
func submitErrorCode(err error) ErrorCode {
	switch {
	case errors.Is(err, ingest.ErrOverloaded):
		return CodeOverloaded
	case errors.Is(err, ingest.ErrCommitTimeout):
		return CodeCommitTimeout
	case errors.Is(err, ingest.ErrStore):
		return CodeStoreUnavailable
	case errors.Is(err, ingest.ErrShuttingDown):
		return CodeShuttingDown
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		// The request context ended before the batch result: the client is usually
		// gone, and the outcome is unknown, as after commit_timeout.
		return CodeCommitTimeout
	default:
		return CodeInternalError
	}
}

// tenantCount is the number of distinct tenants in events, which must not be empty.
func tenantCount(events []event.Event) int {
	first := events[0].TenantID
	for i := 1; i < len(events); i++ {
		if events[i].TenantID != first {
			seen := map[string]struct{}{}
			for _, e := range events {
				seen[e.TenantID] = struct{}{}
			}
			return len(seen)
		}
	}
	return 1
}
