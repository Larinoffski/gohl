package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthz(t *testing.T) {
	tests := []struct {
		method string
		want   int
	}{
		{http.MethodGet, http.StatusOK},
		{http.MethodPost, http.StatusMethodNotAllowed},
	}
	for _, tt := range tests {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), tt.method, "/healthz", nil)
		newMux().ServeHTTP(rec, req)
		if rec.Code != tt.want {
			t.Errorf("%s /healthz: status %d, want %d", tt.method, rec.Code, tt.want)
		}
	}
}

func TestHealthcheckURL(t *testing.T) {
	tests := []struct {
		listen, want string
	}{
		{":8080", "http://127.0.0.1:8080/healthz"},
		{"0.0.0.0:8080", "http://127.0.0.1:8080/healthz"},
		{"127.0.0.1:9000", "http://127.0.0.1:9000/healthz"},
	}
	for _, tt := range tests {
		got, err := healthcheckURL(tt.listen)
		if err != nil || got != tt.want {
			t.Errorf("healthcheckURL(%q) = %q, %v; want %q", tt.listen, got, err, tt.want)
		}
	}
	if _, err := healthcheckURL("no-port"); err == nil {
		t.Error("healthcheckURL without a port: want an error")
	}
}

func TestCheckHealth(t *testing.T) {
	ok := httptest.NewServer(newMux())
	defer ok.Close()
	if err := checkHealth(context.Background(), ok.URL+"/healthz"); err != nil {
		t.Errorf("healthy server: %v", err)
	}

	bad := httptest.NewServer(http.NotFoundHandler())
	defer bad.Close()
	if err := checkHealth(context.Background(), bad.URL+"/healthz"); err == nil {
		t.Error("unhealthy server: want an error")
	}
}

func TestCheckHealthDoesNotFollowRedirects(t *testing.T) {
	target := httptest.NewServer(newMux())
	defer target.Close()
	redirect := httptest.NewServer(http.RedirectHandler(target.URL+"/healthz", http.StatusFound))
	defer redirect.Close()

	if err := checkHealth(context.Background(), redirect.URL+"/healthz"); err == nil {
		t.Error("redirect to a healthy server: want an error, a redirect is not healthy")
	}
}
