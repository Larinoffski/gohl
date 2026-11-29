package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"metering/internal/logging"
)

// RequestIDHeader carries the request id, in the request (accepted when valid) and in the response.
const RequestIDHeader = "X-Request-Id"

// UnmatchedRoute is the route label of a request that matched no route: 404, 405.
// The raw path is never used, so the set of routes stays bounded.
const UnmatchedRoute = "unmatched"

// RequestInfo describes one finished request, for the log line and for metrics.
type RequestInfo struct {
	RequestID string
	Method    string
	// Route is the mux pattern without its method ("/v1/events"), or UnmatchedRoute.
	Route  string
	Status int
	// Aborted: the handler aborted the connection (http.ErrAbortHandler); Status is 0.
	Aborted  bool
	Duration time.Duration
	// Bytes is the size of the response body.
	Bytes int64
	// ErrorCode is the code of the error envelope written, or "".
	ErrorCode string
	// TenantID is set when the handler knows one tenant of the request; Tenants is
	// set instead when a request carries events of several tenants.
	TenantID string
	Tenants  int
	// Probe marks /healthz and /readyz.
	Probe bool
}

// record is the mutable part of a RequestInfo that handlers fill in through the context.
type record struct {
	route    string
	tenantID string
	tenants  int
}

type recordKey struct{}

func recordOf(ctx context.Context) *record {
	rec, _ := ctx.Value(recordKey{}).(*record)
	return rec
}

// setRoute is called by EnvelopeRouting with the mux pattern of the request.
func setRoute(ctx context.Context, pattern string) {
	if rec := recordOf(ctx); rec != nil {
		_, route, ok := strings.Cut(pattern, " ")
		if !ok {
			route = pattern
		}
		rec.route = route
	}
}

// noteTenants records the tenants of the request: the id when there is exactly one, else their count.
func noteTenants(ctx context.Context, first string, count int) {
	if rec := recordOf(ctx); rec != nil {
		if count == 1 {
			rec.tenantID = first
		} else {
			rec.tenants = count
		}
	}
}

// recorder captures status, size and the error code of a response. Unwrap keeps
// http.ResponseController working.
type recorder struct {
	http.ResponseWriter
	status    int
	bytes     int64
	errorCode string
}

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// setErrorCode is how the error envelope writers report the code to the recorder.
func (r *recorder) setErrorCode(code ErrorCode) { r.errorCode = string(code) }

// reportError tells a recording writer which error code is being written.
func reportError(w http.ResponseWriter, code ErrorCode) {
	if r, ok := w.(interface{ setErrorCode(ErrorCode) }); ok {
		r.setErrorCode(code)
	}
}

// Observe is the outermost middleware: it assigns the request id (an incoming
// X-Request-Id is kept only when it is safe, see validRequestID), echoes it in the
// response, puts it into the context so that logs through the *Context methods carry
// it, and after the response writes one log line and calls onRequest (optional).
//
// The line holds the allowlisted fields of RequestInfo only: never the Authorization
// header, a body or a query string. Probes are logged at debug, 5xx at warn.
func Observe(logger *slog.Logger, onRequest func(RequestInfo)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			id := incomingRequestID(r)
			if id == "" {
				id = newRequestID()
			}
			w.Header().Set(RequestIDHeader, id)
			rec := &record{route: UnmatchedRoute}
			ctx := logging.WithRequestID(context.WithValue(r.Context(), recordKey{}, rec), id)
			rw := &recorder{ResponseWriter: w}
			finished := false
			defer func() {
				status := rw.status
				if !finished {
					status = 0 // a panic: the abort of a connection, or a bug the server logs itself
				} else if status == 0 {
					status = http.StatusOK // the handler wrote nothing
				}
				info := RequestInfo{
					RequestID: id, Method: r.Method, Route: rec.route, Status: status, Aborted: !finished,
					Duration: time.Since(start), Bytes: rw.bytes, ErrorCode: rw.errorCode,
					TenantID: rec.tenantID, Tenants: rec.tenants,
					Probe: rec.route == "/healthz" || rec.route == "/readyz",
				}
				logRequest(ctx, logger, info)
				if onRequest != nil {
					onRequest(info)
				}
			}()
			next.ServeHTTP(rw, r.WithContext(ctx))
			finished = true
		})
	}
}

func logRequest(ctx context.Context, logger *slog.Logger, i RequestInfo) {
	level := slog.LevelInfo
	switch {
	case i.Probe:
		level = slog.LevelDebug
	case i.Status >= http.StatusInternalServerError || i.Aborted:
		level = slog.LevelWarn
	}
	if !logger.Enabled(ctx, level) {
		return
	}
	attrs := []slog.Attr{
		slog.String("method", i.Method),
		slog.String("route", i.Route),
		slog.Int("status", i.Status),
		slog.Float64("duration_ms", float64(i.Duration.Microseconds())/1000),
		slog.Int64("bytes", i.Bytes),
	}
	if i.ErrorCode != "" {
		attrs = append(attrs, slog.String("error_code", i.ErrorCode))
	}
	if i.TenantID != "" {
		attrs = append(attrs, slog.String("tenant_id", i.TenantID))
	}
	if i.Tenants > 0 {
		attrs = append(attrs, slog.Int("tenants", i.Tenants))
	}
	if i.Aborted {
		attrs = append(attrs, slog.Bool("aborted", true))
	}
	logger.LogAttrs(ctx, level, "request", attrs...)
}

func incomingRequestID(r *http.Request) string {
	values := r.Header.Values(RequestIDHeader)
	if len(values) != 1 || !validRequestID(values[0]) {
		return ""
	}
	return values[0]
}

// validRequestID accepts 8 to 64 characters, each one of A-Z, a-z, 0-9, '.', '_' or '-'.
// That is enough for a UUID or a trace id, and nothing that could break a log line or a header.
func validRequestID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
