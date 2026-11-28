package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const (
	tokenA = "token-a-0123456789abcdef0123456789abcdef"
	tokenB = "token-b-0123456789abcdef0123456789abcdef"
)

func authRequest(t *testing.T, headers ...string) *http.Request {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/events", nil)
	for _, h := range headers {
		req.Header.Add("Authorization", h)
	}
	return req
}

func TestAuthenticate(t *testing.T) {
	tests := []struct {
		name    string
		headers []string
		ok      bool
	}{
		{"valid token A", []string{"Bearer " + tokenA}, true},
		{"valid token B", []string{"Bearer " + tokenB}, true},
		{"scheme lowercase", []string{"bearer " + tokenA}, true},
		{"scheme uppercase", []string{"BEARER " + tokenA}, true},
		{"no header", nil, false},
		{"empty header", []string{""}, false},
		{"unknown token", []string{"Bearer " + tokenA + "x"}, false},
		{"prefix of a token", []string{"Bearer " + tokenA[:10]}, false},
		{"empty token", []string{"Bearer "}, false},
		{"scheme only", []string{"Bearer"}, false},
		{"other scheme", []string{"Basic " + tokenA}, false},
		{"no scheme", []string{tokenA}, false},
		{"extra part", []string{"Bearer " + tokenA + " extra"}, false},
		{"two headers, both valid", []string{"Bearer " + tokenA, "Bearer " + tokenB}, false},
		{"two headers, one valid", []string{"Bearer " + tokenA, "Bearer nope"}, false},
	}
	called := false
	h := Authenticate([]string{tokenA, tokenB})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called = false
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, authRequest(t, tt.headers...))
			if tt.ok {
				if !called || rec.Code != http.StatusNoContent {
					t.Errorf("status %d, called %v; want the handler to run", rec.Code, called)
				}
				return
			}
			if called || rec.Code != http.StatusUnauthorized {
				t.Fatalf("status %d, called %v; want 401 without the handler", rec.Code, called)
			}
			if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
				t.Errorf("WWW-Authenticate = %q", got)
			}
			env := decodeEnvelope(t, rec)
			if env.Error.Code != "unauthorized" || env.Error.Message != "missing or invalid bearer token" {
				t.Errorf("envelope = %+v", env)
			}
		})
	}
}
