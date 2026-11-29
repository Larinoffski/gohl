package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

type envelope struct {
	Error struct {
		Code    string   `json:"code"`
		Message string   `json:"message"`
		Details []Detail `json:"details"`
	} `json:"error"`
}

func decodeEnvelope(t *testing.T, rec *httptest.ResponseRecorder) envelope {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var env envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return env
}

func TestWriteErrorFixedTexts(t *testing.T) {
	tests := []struct {
		code       ErrorCode
		status     int
		message    string
		retryAfter bool
	}{
		{CodeInvalidJSON, 400, "body is not valid JSON", false},
		{CodeUnauthorized, 401, "missing or invalid bearer token", false},
		{CodeNotFound, 404, "resource not found", false},
		{CodeMethodNotAllowed, 405, "method not allowed", false},
		{CodeUnsupportedMediaType, 415, "Content-Type must be application/json", false},
		{CodeInternalError, 500, "internal error", false},
		{CodeOverloaded, 503, "ingest queue is full, retry later", true},
		{CodeCommitTimeout, 503, "commit wait timed out, retry later", true},
		{CodeStoreUnavailable, 503, "database is unavailable, retry later", true},
		{CodeShuttingDown, 503, "the instance is shutting down", true},
	}
	for _, tt := range tests {
		t.Run(string(tt.code), func(t *testing.T) {
			rec := httptest.NewRecorder()
			WriteError(rec, tt.code)
			if rec.Code != tt.status {
				t.Errorf("status = %d, want %d", rec.Code, tt.status)
			}
			env := decodeEnvelope(t, rec)
			if env.Error.Code != string(tt.code) || env.Error.Message != tt.message || env.Error.Details != nil {
				t.Errorf("envelope = %+v", env)
			}
			if got := rec.Header().Get("Retry-After"); (got == "1") != tt.retryAfter || (got != "" && got != "1") {
				t.Errorf("Retry-After = %q, want present=%v", got, tt.retryAfter)
			}
			if got := rec.Header().Get("WWW-Authenticate"); (got == "Bearer") != (tt.code == CodeUnauthorized) {
				t.Errorf("WWW-Authenticate = %q", got)
			}
		})
	}
}

func TestWriteErrorUnknownCodeIsInternalError(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteError(rec, ErrorCode("nonsense"))
	if rec.Code != http.StatusInternalServerError || decodeEnvelope(t, rec).Error.Code != "internal_error" {
		t.Errorf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestFailureWriteDetailsOmitIndexWhenAbsent(t *testing.T) {
	zero := 0
	f := &Failure{Status: 400, Code: CodeValidationFailed, Message: "the request is invalid", Details: []Detail{
		{Field: "events", Code: DetailRequired, Message: "is required"},
		{Index: &zero, Field: "quantity", Code: DetailOutOfRange, Message: "x"},
	}}
	rec := httptest.NewRecorder()
	f.Write(rec)
	want := `{"error":{"code":"validation_failed","message":"the request is invalid","details":[` +
		`{"field":"events","code":"required","message":"is required"},` +
		`{"index":0,"field":"quantity","code":"out_of_range","message":"x"}]}}` + "\n"
	if rec.Body.String() != want {
		t.Errorf("body = %s, want %s", rec.Body.String(), want)
	}
}

// A code missing from AllErrorCodes would have no rejection series and could be mislabelled.
func TestAllErrorCodesCoversTheFixedCodes(t *testing.T) {
	seen := map[ErrorCode]bool{}
	for _, c := range AllErrorCodes {
		if seen[c] {
			t.Errorf("%s is listed twice", c)
		}
		seen[c] = true
	}
	for c := range fixed {
		if !seen[c] {
			t.Errorf("%s is not in AllErrorCodes", c)
		}
	}
	for _, c := range []ErrorCode{CodeValidationFailed, CodeRangeTooLarge, CodePayloadTooLarge} {
		if !seen[c] {
			t.Errorf("%s is not in AllErrorCodes", c)
		}
	}
}
