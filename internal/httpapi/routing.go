package httpapi

import "net/http"

// EnvelopeRouting wraps a ServeMux so that its 404 and 405 answers use the
// error envelope (api/openapi.yaml, "Errors"); the `Allow` header of a 405 is kept.
// Routing runs before everything else, so authentication never sees an unknown path.
func EnvelopeRouting(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h, pattern := mux.Handler(r)
		if pattern != "" {
			setRoute(r.Context(), pattern)
			h.ServeHTTP(w, r)
			return
		}
		// No route matched: h is the mux's own 404, 405 or redirect handler.
		probe := &statusProbe{header: http.Header{}}
		h.ServeHTTP(probe, r)
		switch probe.status {
		case http.StatusNotFound:
			WriteError(w, CodeNotFound)
		case http.StatusMethodNotAllowed:
			if allow := probe.header.Get("Allow"); allow != "" {
				w.Header().Set("Allow", allow)
			}
			WriteError(w, CodeMethodNotAllowed)
		default:
			h.ServeHTTP(w, r)
		}
	})
}

// statusProbe records the status and headers a handler would send and drops the body.
type statusProbe struct {
	header http.Header
	status int
}

func (p *statusProbe) Header() http.Header { return p.header }

func (p *statusProbe) Write(b []byte) (int, error) { return len(b), nil }

func (p *statusProbe) WriteHeader(status int) {
	if p.status == 0 {
		p.status = status
	}
}
