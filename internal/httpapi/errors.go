// Package httpapi holds the HTTP layer of api/openapi.yaml: the error envelope,
// bearer authentication, request validation and the POST /v1/events and GET /v1/usage handlers.
package httpapi

import (
	"encoding/json"
	"net/http"
)

// ErrorCode is a stable machine-readable error code (api/openapi.yaml, ErrorCode).
type ErrorCode string

// Error codes.
const (
	CodeInvalidJSON          ErrorCode = "invalid_json"
	CodeValidationFailed     ErrorCode = "validation_failed"
	CodeRangeTooLarge        ErrorCode = "range_too_large"
	CodeUnauthorized         ErrorCode = "unauthorized"
	CodeNotFound             ErrorCode = "not_found"
	CodeMethodNotAllowed     ErrorCode = "method_not_allowed"
	CodePayloadTooLarge      ErrorCode = "payload_too_large"
	CodeUnsupportedMediaType ErrorCode = "unsupported_media_type"
	CodeInternalError        ErrorCode = "internal_error"
	CodeOverloaded           ErrorCode = "overloaded"
	CodeCommitTimeout        ErrorCode = "commit_timeout"
	CodeStoreUnavailable     ErrorCode = "store_unavailable"
	CodeShuttingDown         ErrorCode = "shutting_down"
)

// AllErrorCodes lists every ErrorCode: the bounded set of values of the error code metric label.
var AllErrorCodes = []ErrorCode{
	CodeInvalidJSON, CodeValidationFailed, CodeRangeTooLarge, CodeUnauthorized, CodeNotFound,
	CodeMethodNotAllowed, CodePayloadTooLarge, CodeUnsupportedMediaType, CodeInternalError,
	CodeOverloaded, CodeCommitTimeout, CodeStoreUnavailable, CodeShuttingDown,
}

// DetailCode is a stable code of one validation error (api/openapi.yaml, DetailCode).
type DetailCode string

// Detail codes.
const (
	DetailRequired       DetailCode = "required"
	DetailUnknownField   DetailCode = "unknown_field"
	DetailInvalidType    DetailCode = "invalid_type"
	DetailInvalidFormat  DetailCode = "invalid_format"
	DetailInvalidLength  DetailCode = "invalid_length"
	DetailOutOfRange     DetailCode = "out_of_range"
	DetailTooFarInFuture DetailCode = "too_far_in_future"
	DetailTooOld         DetailCode = "too_old"
	DetailNotAligned     DetailCode = "not_aligned"
	DetailInvalidRange   DetailCode = "invalid_range"
)

// Detail is one entry of `details` of a validation_failed error.
type Detail struct {
	// Index is the position of the event in `events`; nil for request-level errors.
	Index   *int       `json:"index,omitempty"`
	Field   string     `json:"field"`
	Code    DetailCode `json:"code"`
	Message string     `json:"message"`
}

// Failure is a complete error response.
type Failure struct {
	Status  int
	Code    ErrorCode
	Message string
	Details []Detail
}

type fixedError struct {
	status     int
	message    string
	retryAfter bool
}

// fixed lists the codes whose status and text never vary.
var fixed = map[ErrorCode]fixedError{
	CodeInvalidJSON:          {http.StatusBadRequest, "body is not valid JSON", false},
	CodeUnauthorized:         {http.StatusUnauthorized, "missing or invalid bearer token", false},
	CodeNotFound:             {http.StatusNotFound, "resource not found", false},
	CodeMethodNotAllowed:     {http.StatusMethodNotAllowed, "method not allowed", false},
	CodeUnsupportedMediaType: {http.StatusUnsupportedMediaType, "Content-Type must be application/json", false},
	CodeInternalError:        {http.StatusInternalServerError, "internal error", false},
	CodeOverloaded:           {http.StatusServiceUnavailable, "ingest queue is full, retry later", true},
	CodeCommitTimeout:        {http.StatusServiceUnavailable, "commit wait timed out, retry later", true},
	CodeStoreUnavailable:     {http.StatusServiceUnavailable, "database is unavailable, retry later", true},
	CodeShuttingDown:         {http.StatusServiceUnavailable, "the instance is shutting down", true},
}

// WriteError writes the envelope for a code with a fixed text. The 503 codes carry
// `Retry-After: 1`; unauthorized carries `WWW-Authenticate: Bearer`.
// An unknown code is written as internal_error.
func WriteError(w http.ResponseWriter, code ErrorCode) { writeFixed(w, code, true) }

// WriteProbeError is WriteError for the probes: the same envelope, never `Retry-After`
// (the orchestrator polls on its own schedule, api/openapi.yaml).
func WriteProbeError(w http.ResponseWriter, code ErrorCode) { writeFixed(w, code, false) }

func writeFixed(w http.ResponseWriter, code ErrorCode, retryAfter bool) {
	spec, ok := fixed[code]
	if !ok {
		code, spec = CodeInternalError, fixed[CodeInternalError]
	}
	if code == CodeUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	if spec.retryAfter && retryAfter {
		w.Header().Set("Retry-After", "1")
	}
	writeEnvelope(w, spec.status, code, spec.message, nil)
}

// Write sends the failure as an error envelope.
func (f *Failure) Write(w http.ResponseWriter) {
	writeEnvelope(w, f.Status, f.Code, f.Message, f.Details)
}

func writeEnvelope(w http.ResponseWriter, status int, code ErrorCode, message string, details []Detail) {
	type body struct {
		Error struct {
			Code    ErrorCode `json:"code"`
			Message string    `json:"message"`
			Details []Detail  `json:"details,omitempty"`
		} `json:"error"`
	}
	reportError(w, code)
	var b body
	b.Error.Code, b.Error.Message, b.Error.Details = code, message, details
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// The client may be gone; there is nobody to report a write error to.
	_ = json.NewEncoder(w).Encode(b)
}
func failure(code ErrorCode) *Failure {
	spec := fixed[code]
	return &Failure{Status: spec.status, Code: code, Message: spec.message}
}
