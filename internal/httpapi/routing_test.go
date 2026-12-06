package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func routedHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.Handle("POST /v1/events", Authenticate([]string{tokenA})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})))
	return EnvelopeRouting(mux)
}

func TestEnvelopeRouting(t *testing.T) {
	tests := []struct {
		name, method, path, auth string
		status                   int
		code                     string
		allow                    string
	}{
		{"matched route", "GET", "/healthz", "", 200, "", ""},
		{"unknown path", "GET", "/nope", "", 404, "not_found", ""},
		{"unknown /v1 path without a token is 404, not 401", "GET", "/v1/nope", "", 404, "not_found", ""},
		{"wrong method", "POST", "/healthz", "", 405, "method_not_allowed", "GET, HEAD"},
		{"wrong method on /v1/events without a token is 405, not 401", "GET", "/v1/events", "", 405, "method_not_allowed", "POST"},
		{"known route without a token is 401", "POST", "/v1/events", "", 401, "unauthorized", ""},
		{"known route with a token", "POST", "/v1/events", "Bearer " + tokenA, 204, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, nil)
			if tt.auth != "" {
				req.Header.Set("Authorization", tt.auth)
			}
			rec := httptest.NewRecorder()
			routedHandler().ServeHTTP(rec, req)
			if rec.Code != tt.status {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tt.status, rec.Body.String())
			}
			if tt.code != "" {
				if got := decodeEnvelope(t, rec).Error.Code; got != tt.code {
					t.Errorf("code = %q, want %q", got, tt.code)
				}
			}
			if got := rec.Header().Get("Allow"); got != tt.allow {
				t.Errorf("Allow = %q, want %q", got, tt.allow)
			}
		})
	}
}
