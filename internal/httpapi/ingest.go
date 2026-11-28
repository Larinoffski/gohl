package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"metering/internal/event"
)

const maxQuantity = 1<<53 - 1

// IngestLimits are the request limits of POST /v1/events.
type IngestLimits struct {
	// MaxBodyBytes is the largest accepted body.
	MaxBodyBytes int64
	// Future and Past bound occurred_at relative to the server clock.
	Future, Past time.Duration
}

// ParseIngest reads and validates a POST /v1/events request in the order of the
// contract: Content-Type (415), body size (413), JSON (400 invalid_json), fields
// (400 validation_failed). It returns the validated events or the response to write,
// or BodyUnreadable.
// Authentication and routing happen before it.
func ParseIngest(w http.ResponseWriter, r *http.Request, lim IngestLimits, now time.Time) ([]event.Event, *Failure) {
	if !isJSONContentType(r.Header.Values("Content-Type")) {
		return nil, failure(CodeUnsupportedMediaType)
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, lim.MaxBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, &Failure{
				Status:  http.StatusRequestEntityTooLarge,
				Code:    CodePayloadTooLarge,
				Message: fmt.Sprintf("request body must not exceed %d bytes", lim.MaxBodyBytes),
			}
		}
		return nil, BodyUnreadable
	}
	return DecodeEvents(body, lim, now)
}

// BodyUnreadable is returned by ParseIngest when the body could not be read for
// a reason other than its size: the client is usually gone. It has no response;
// the handler aborts the connection instead of answering with a misleading code.
var BodyUnreadable = &Failure{}

// isJSONContentType compares the media type with application/json ignoring
// parameters; a charset parameter, if present, must be UTF-8.
func isJSONContentType(values []string) bool {
	if len(values) != 1 {
		return false
	}
	mediaType, params, err := mime.ParseMediaType(values[0])
	if err != nil || mediaType != "application/json" {
		return false
	}
	charset, ok := params["charset"]
	return !ok || strings.EqualFold(charset, "utf-8")
}

// DecodeEvents decodes and validates the body of POST /v1/events against now.
// It returns the events, or the failure to write: invalid_json, or validation_failed
// with request-level details first and then one detail per invalid event.
func DecodeEvents(body []byte, lim IngestLimits, now time.Time) ([]event.Event, *Failure) {
	if !isSingleJSONObject(body) {
		return nil, failure(CodeInvalidJSON)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return nil, failure(CodeInvalidJSON)
	}

	var requestLevel []Detail
	unknown := make([]string, 0, len(top))
	for name := range top {
		if name != "events" {
			unknown = append(unknown, name)
		}
	}
	sort.Strings(unknown)
	for _, name := range unknown {
		requestLevel = append(requestLevel, Detail{Field: fieldName(name), Code: DetailUnknownField, Message: "unknown field"})
	}

	var items []json.RawMessage
	switch raw, present := top["events"]; kindOf(raw, present) {
	case kindMissing:
		requestLevel = append(requestLevel, Detail{Field: "events", Code: DetailRequired, Message: "is required"})
	case kindArray:
		// Counted before decoding, so an oversized array is never materialised.
		if n := arrayLen(raw, event.MaxPerRequest); n < 1 || n > event.MaxPerRequest {
			requestLevel = append(requestLevel, Detail{Field: "events", Code: DetailInvalidLength, Message: "must contain 1 to 1000 events"})
		} else {
			_ = json.Unmarshal(raw, &items) // valid by isSingleJSONObject
		}
	default:
		requestLevel = append(requestLevel, Detail{Field: "events", Code: DetailInvalidType, Message: "must be an array"})
	}

	events := make([]event.Event, 0, len(items))
	var eventLevel []Detail
	for i, raw := range items {
		e, bad := validateEvent(raw, lim, now)
		if bad != nil {
			idx := i
			bad.Index = &idx
			eventLevel = append(eventLevel, *bad)
			continue
		}
		events = append(events, e)
	}

	if len(requestLevel) == 0 && len(eventLevel) == 0 {
		return events, nil
	}
	message := "the request is invalid"
	switch {
	case len(requestLevel) > 0:
	case len(eventLevel) == 1:
		message = "1 event is invalid"
	default:
		message = fmt.Sprintf("%d events are invalid", len(eventLevel))
	}
	return nil, &Failure{
		Status:  http.StatusBadRequest,
		Code:    CodeValidationFailed,
		Message: message,
		Details: append(requestLevel, eventLevel...),
	}
}

// isSingleJSONObject reports whether body is exactly one well-formed JSON object
// in UTF-8 without duplicate keys in any object.
func isSingleJSONObject(body []byte) bool {
	if !utf8.Valid(body) || !json.Valid(body) {
		return false
	}
	if trimmed := bytes.TrimLeft(body, " \t\r\n"); len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	return !hasDuplicateKeys(body)
}

// hasDuplicateKeys scans a valid JSON document and reports a repeated key in any
// object. It works on the bytes, so values that are not object keys cost no allocation.
func hasDuplicateKeys(body []byte) bool {
	type frame struct {
		object    bool
		expectKey bool
		keys      map[string]struct{}
	}
	var stack []frame
	for i := 0; i < len(body); i++ {
		switch body[i] {
		case '{':
			stack = append(stack, frame{object: true, expectKey: true})
		case '[':
			stack = append(stack, frame{})
		case '}', ']':
			stack = stack[:len(stack)-1]
		case ',':
			if top := &stack[len(stack)-1]; top.object {
				top.expectKey = true
			}
		case '"':
			end := stringEnd(body, i)
			if n := len(stack); n > 0 && stack[n-1].object && stack[n-1].expectKey {
				top := &stack[n-1]
				key := decodeKey(body[i : end+1])
				if _, dup := top.keys[key]; dup {
					return true
				}
				if top.keys == nil {
					top.keys = map[string]struct{}{}
				}
				top.keys[key] = struct{}{}
				top.expectKey = false
			}
			i = end
		}
	}
	return false
}

// stringEnd returns the index of the quote closing the JSON string that starts at i.
func stringEnd(b []byte, i int) int {
	for i++; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return len(b) - 1 // unreachable for valid JSON
}

// decodeKey returns the value of a quoted JSON string, resolving escapes.
func decodeKey(quoted []byte) string {
	if bytes.IndexByte(quoted, '\\') < 0 {
		return string(quoted[1 : len(quoted)-1])
	}
	var s string
	_ = json.Unmarshal(quoted, &s) // valid: the document was checked
	return s
}

// arrayLen counts the elements of a valid JSON array without decoding them,
// stopping as soon as the count exceeds limit.
func arrayLen(raw []byte, limit int) int {
	if len(bytes.TrimSpace(raw[1:len(raw)-1])) == 0 {
		return 0
	}
	n, depth := 1, 0
	for i := 0; i < len(raw) && n <= limit; i++ {
		switch raw[i] {
		case '"':
			i = stringEnd(raw, i)
		case '[', '{':
			depth++
		case ']', '}':
			depth--
		case ',':
			if depth == 1 {
				n++
			}
		}
	}
	return n
}

// maxFieldName bounds an unknown field name echoed in a detail.
const maxFieldName = 128

// fieldName truncates an unknown field name to maxFieldName bytes on a rune boundary.
func fieldName(name string) string {
	if len(name) <= maxFieldName {
		return name
	}
	cut := maxFieldName
	for cut > 0 && !utf8.RuneStart(name[cut]) {
		cut--
	}
	return name[:cut]
}

type kind int

const (
	kindMissing kind = iota // absent or null
	kindString
	kindNumber
	kindArray
	kindObject
	kindBool
)

func kindOf(raw json.RawMessage, present bool) kind {
	if !present || len(raw) == 0 {
		return kindMissing
	}
	switch raw[0] {
	case '"':
		return kindString
	case '[':
		return kindArray
	case '{':
		return kindObject
	case 't', 'f':
		return kindBool
	case 'n':
		return kindMissing
	default:
		return kindNumber
	}
}

// validateEvent checks one element of `events`. It returns the event, or the first
// failure in the contract's order (without the index).
func validateEvent(raw json.RawMessage, lim IngestLimits, now time.Time) (event.Event, *Detail) {
	var e event.Event
	if kindOf(raw, true) != kindObject {
		return e, &Detail{Field: "events", Code: DetailInvalidType, Message: "must be an object"}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return e, &Detail{Field: "events", Code: DetailInvalidType, Message: "must be an object"}
	}

	var unknown []string
	for name := range fields {
		switch name {
		case "event_id", "tenant_id", "subject_id", "meter", "quantity", "occurred_at":
		default:
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return e, &Detail{Field: fieldName(unknown[0]), Code: DetailUnknownField, Message: "unknown field"}
	}

	var bad *Detail
	if e.ID, bad = idField(fields); bad != nil {
		return e, bad
	}
	if e.TenantID, bad = tokenField(fields, "tenant_id", true); bad != nil {
		return e, bad
	}
	if e.SubjectID, bad = tokenField(fields, "subject_id", false); bad != nil {
		return e, bad
	}
	if e.Meter, bad = meterField(fields); bad != nil {
		return e, bad
	}
	if e.Quantity, bad = quantityField(fields); bad != nil {
		return e, bad
	}
	if e.OccurredAt, bad = occurredAtField(fields, lim, now); bad != nil {
		return e, bad
	}
	return e, nil
}

func required(field string) *Detail {
	return &Detail{Field: field, Code: DetailRequired, Message: "is required"}
}

func wrongType(field, want string) *Detail {
	return &Detail{Field: field, Code: DetailInvalidType, Message: "must be " + want}
}

// stringValue returns the string of a field. ok is false when the field is absent or
// null; bad is set when it has another type.
func stringValue(fields map[string]json.RawMessage, field string) (s string, ok bool, bad *Detail) {
	raw, present := fields[field]
	switch kindOf(raw, present) {
	case kindMissing:
		return "", false, nil
	case kindString:
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", false, wrongType(field, "a string")
		}
		return s, true, nil
	default:
		return "", false, wrongType(field, "a string")
	}
}

func idField(fields map[string]json.RawMessage) ([16]byte, *Detail) {
	var id [16]byte
	s, ok, bad := stringValue(fields, "event_id")
	if bad != nil {
		return id, bad
	}
	if !ok {
		return id, required("event_id")
	}
	id, valid := parseUUID(s)
	if !valid {
		return id, &Detail{Field: "event_id", Code: DetailInvalidFormat, Message: "must be a UUID in the form 8-4-4-4-12 hexadecimal digits"}
	}
	return id, nil
}

// parseUUID parses the hyphenated 36-character form, case-insensitive.
func parseUUID(s string) ([16]byte, bool) {
	var id [16]byte
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return id, false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		d, ok := hexDigit(s[i])
		if !ok {
			return id, false
		}
		if n%2 == 0 {
			id[n/2] = d << 4
		} else {
			id[n/2] |= d
		}
		n++
	}
	return id, true
}

func hexDigit(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// tokenField validates tenant_id and subject_id: [A-Za-z0-9_.:-]{1,128}.
// The pattern is checked before the length, as in the contract's order.
func tokenField(fields map[string]json.RawMessage, field string, isRequired bool) (string, *Detail) {
	s, ok, bad := stringValue(fields, field)
	if bad != nil {
		return "", bad
	}
	if !ok {
		if isRequired {
			return "", required(field)
		}
		return "", nil
	}
	if bad := checkToken(field, s); bad != nil {
		return "", bad
	}
	return s, nil
}

// checkToken validates a tenant_id or subject_id value: 1 to 128 of letters, digits and _ . : -.
func checkToken(field, s string) *Detail {
	if !matchAll(s, func(_ int, c byte) bool { return isTokenChar(c) }) {
		return &Detail{Field: field, Code: DetailInvalidFormat, Message: "must contain only letters, digits and _ . : -"}
	}
	if len(s) > 128 {
		return &Detail{Field: field, Code: DetailInvalidLength, Message: "must be 1 to 128 characters"}
	}
	return nil
}

func meterField(fields map[string]json.RawMessage) (string, *Detail) {
	s, ok, bad := stringValue(fields, "meter")
	if bad != nil {
		return "", bad
	}
	if !ok {
		return "", required("meter")
	}
	if bad := checkMeter(s); bad != nil {
		return "", bad
	}
	return s, nil
}

// checkMeter validates a meter name: lowercase, a letter first, then letters, digits and _, 1 to 64.
func checkMeter(s string) *Detail {
	valid := matchAll(s, func(i int, c byte) bool {
		if i == 0 {
			return c >= 'a' && c <= 'z'
		}
		return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_'
	})
	if !valid {
		return &Detail{Field: "meter", Code: DetailInvalidFormat, Message: "must be lowercase, start with a letter and contain only letters, digits and _"}
	}
	if len(s) > 64 {
		return &Detail{Field: "meter", Code: DetailInvalidLength, Message: "must be 1 to 64 characters"}
	}
	return nil
}

// matchAll reports whether s is non-empty and every byte satisfies ok (all ASCII).
func matchAll(s string, ok func(i int, c byte) bool) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !ok(i, s[i]) {
			return false
		}
	}
	return true
}

func isTokenChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		c == '_' || c == '.' || c == ':' || c == '-'
}

func quantityField(fields map[string]json.RawMessage) (int64, *Detail) {
	raw, present := fields["quantity"]
	switch kindOf(raw, present) {
	case kindMissing:
		return 0, required("quantity")
	case kindNumber:
	default:
		return 0, wrongType("quantity", "an integer")
	}
	// Only an integer literal counts: no fraction, no exponent (1.0 and 1e3 are invalid_type).
	if bytes.ContainsAny(raw, ".eE") {
		return 0, wrongType("quantity", "an integer")
	}
	outOfRange := &Detail{Field: "quantity", Code: DetailOutOfRange, Message: "must be between 0 and 9007199254740991"}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil || n < 0 || n > maxQuantity {
		return 0, outOfRange
	}
	return n, nil
}

func occurredAtField(fields map[string]json.RawMessage, lim IngestLimits, now time.Time) (time.Time, *Detail) {
	s, ok, bad := stringValue(fields, "occurred_at")
	if bad != nil {
		return time.Time{}, bad
	}
	if !ok {
		return time.Time{}, required("occurred_at")
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, &Detail{Field: "occurred_at", Code: DetailInvalidFormat, Message: "must be an RFC 3339 date-time with an offset"}
	}
	t = t.UTC().Truncate(time.Microsecond)
	if t.After(now.Add(lim.Future)) {
		return time.Time{}, &Detail{Field: "occurred_at", Code: DetailTooFarInFuture,
			Message: "must not be more than " + humanDuration(lim.Future) + " in the future"}
	}
	if t.Before(now.Add(-lim.Past)) {
		return time.Time{}, &Detail{Field: "occurred_at", Code: DetailTooOld,
			Message: "must not be older than " + humanDuration(lim.Past)}
	}
	return t, nil
}

// humanDuration renders a configured window the way the contract does: "31 days", "5 minutes".
func humanDuration(d time.Duration) string {
	unit := func(n int64, name string) string {
		if n == 1 {
			return "1 " + name
		}
		return strconv.FormatInt(n, 10) + " " + name + "s"
	}
	switch {
	case d%(24*time.Hour) == 0:
		return unit(int64(d/(24*time.Hour)), "day")
	case d%time.Hour == 0:
		return unit(int64(d/time.Hour), "hour")
	case d%time.Minute == 0:
		return unit(int64(d/time.Minute), "minute")
	default:
		return unit(int64(d/time.Second), "second")
	}
}
