package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
	"time"
	"unicode/utf8"

	"metering/internal/event"
)

var (
	max128     = strings.Repeat("a", 128)
	testNow    = time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	testLimits = IngestLimits{MaxBodyBytes: 1048576, Future: 5 * time.Minute, Past: 31 * 24 * time.Hour}
)

const (
	validID = "01936f2e-6b7a-7c3d-9a41-2f5e8b0c4d17"
	maxQty  = "9007199254740991"
)

// evJSON builds an event object from a valid base. An argument "name", "raw" replaces or
// adds a field; "-name" alone removes it.
func evJSON(kv ...string) string {
	fields := []struct{ name, raw string }{
		{"event_id", `"` + validID + `"`},
		{"tenant_id", `"acme"`},
		{"meter", `"search_request"`},
		{"quantity", `1`},
		{"occurred_at", `"2026-11-28T09:15:04.120Z"`},
	}
	for len(kv) > 0 {
		name := kv[0]
		kv = kv[1:]
		if remove, ok := strings.CutPrefix(name, "-"); ok {
			for j := range fields {
				if fields[j].name == remove {
					fields = append(fields[:j], fields[j+1:]...)
					break
				}
			}
			continue
		}
		if len(kv) == 0 {
			panic("evJSON: a field name without a value: " + name)
		}
		value := kv[0]
		kv = kv[1:]
		replaced := false
		for j := range fields {
			if fields[j].name == name {
				fields[j].raw, replaced = value, true
			}
		}
		if !replaced {
			fields = append(fields, struct{ name, raw string }{name, value})
		}
	}
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = `"` + f.name + `":` + f.raw
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func body(events ...string) string { return `{"events":[` + strings.Join(events, ",") + `]}` }

func summarize(details []Detail) []string {
	out := make([]string, len(details))
	for i, d := range details {
		idx := "-"
		if d.Index != nil {
			idx = fmt.Sprint(*d.Index)
		}
		out[i] = fmt.Sprintf("%s:%s:%s", idx, d.Field, d.Code)
	}
	return out
}

func TestDecodeEventsAccepts(t *testing.T) {
	kolkata := `"2026-11-28T14:45:04.1234567+05:30"`
	got, fail := DecodeEvents([]byte(body(
		evJSON(),
		evJSON("subject_id", `"key_9f3a"`, "event_id", `"01936F2E-6B7B-7F01-8C22-91D0A7E3B5C8"`, "tenant_id", `"`+max128+`"`, "occurred_at", kolkata),
		evJSON("subject_id", `null`, "quantity", maxQty),
		evJSON("quantity", `0`, "occurred_at", `"2026-11-28T10:05:00Z"`),
		evJSON("quantity", `-0`, "occurred_at", `"2026-10-28T10:00:00Z"`),
		evJSON("occurred_at", `"2026-11-28T13:05:00+03:00"`),
	)), testLimits, testNow)
	if fail != nil {
		t.Fatalf("failure: %+v", fail)
	}
	if len(got) != 6 {
		t.Fatalf("got %d events", len(got))
	}
	want0 := event.Event{
		TenantID: "acme", Meter: "search_request", Quantity: 1,
		OccurredAt: time.Date(2026, 11, 28, 9, 15, 4, 120000000, time.UTC),
		ID:         [16]byte{0x01, 0x93, 0x6f, 0x2e, 0x6b, 0x7a, 0x7c, 0x3d, 0x9a, 0x41, 0x2f, 0x5e, 0x8b, 0x0c, 0x4d, 0x17},
	}
	if !reflect.DeepEqual(got[0], want0) {
		t.Errorf("event 0 = %+v, want %+v", got[0], want0)
	}
	e1 := got[1]
	if e1.SubjectID != "key_9f3a" || e1.TenantID != max128 || e1.ID[0] != 0x01 || e1.ID[15] != 0xc8 {
		t.Errorf("event 1 = %+v", e1)
	}
	// +05:30 converted to UTC, truncated to microseconds, location is UTC.
	if want := time.Date(2026, 11, 28, 9, 15, 4, 123456000, time.UTC); !e1.OccurredAt.Equal(want) || e1.OccurredAt.Location() != time.UTC {
		t.Errorf("event 1 occurred_at = %v, want %v in UTC", e1.OccurredAt, want)
	}
	if got[2].SubjectID != "" || got[2].Quantity != 9007199254740991 {
		t.Errorf("event 2 = %+v", got[2])
	}
	if got[4].Quantity != 0 {
		t.Errorf("-0 = %d", got[4].Quantity)
	}
	if !got[5].OccurredAt.Equal(time.Date(2026, 11, 28, 10, 5, 0, 0, time.UTC)) {
		t.Errorf("event 5 occurred_at = %v", got[5].OccurredAt)
	}
}

func TestDecodeEventsAcceptsThousandEvents(t *testing.T) {
	events := make([]string, 1000)
	for i := range events {
		events[i] = evJSON()
	}
	got, fail := DecodeEvents([]byte(body(events...)), testLimits, testNow)
	if fail != nil || len(got) != 1000 {
		t.Fatalf("got %d events, failure %+v", len(got), fail)
	}
}

func TestDecodeEventsInvalidJSON(t *testing.T) {
	tests := map[string]string{
		"empty body":                    ``,
		"whitespace only":               " \n",
		"truncated":                     `{"events":[`,
		"not JSON":                      `events`,
		"array":                         `[]`,
		"string":                        `"x"`,
		"number":                        `1`,
		"null":                          `null`,
		"true":                          `true`,
		"trailing garbage":              body(evJSON()) + ` x`,
		"second object":                 body(evJSON()) + `{}`,
		"two documents":                 body(evJSON()) + "\n" + body(evJSON()),
		"BOM":                           "\xef\xbb\xbf" + body(evJSON()),
		"invalid UTF-8 in a value":      `{"events":[{"meter":"a` + "\xff" + `"}]}`,
		"invalid UTF-8 outside strings": "\xff" + body(evJSON()),
		"duplicate top-level key":       `{"events":[],"events":[]}`,
		"duplicate key in an event":     `{"events":[{"meter":"a","meter":"b"}]}`,
		"duplicate key, escaped":        `{"events":[{"meter":"a","meter":"b"}]}`,
		"duplicate in an unknown value": `{"x":{"a":1,"a":2},"events":[` + evJSON() + `]}`,
		"duplicate in a nested array":   `{"x":[{"a":1,"a":2}],"events":[` + evJSON() + `]}`,
		"leading zero":                  body(evJSON("quantity", `01`)),
		"NaN":                           body(evJSON("quantity", `NaN`)),
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			got, fail := DecodeEvents([]byte(in), testLimits, testNow)
			if fail == nil || got != nil {
				t.Fatalf("want a failure, got %d events", len(got))
			}
			if fail.Status != 400 || fail.Code != CodeInvalidJSON || fail.Message != "body is not valid JSON" || fail.Details != nil {
				t.Errorf("failure = %+v", fail)
			}
		})
	}
}

func TestDecodeEventsSameKeyInDifferentObjectsIsFine(t *testing.T) {
	in := body(evJSON(), evJSON())
	if _, fail := DecodeEvents([]byte(in), testLimits, testNow); fail != nil {
		t.Fatalf("failure: %+v", fail)
	}
}

func TestDecodeEventsValidation(t *testing.T) {
	over := func(n int) string { return strings.Repeat("a", n) }
	tests := []struct {
		name string
		in   string
		want []string
	}{
		// Request level.
		{"no events field", `{}`, []string{"-:events:required"}},
		{"events null", `{"events":null}`, []string{"-:events:required"}},
		{"events object", `{"events":{}}`, []string{"-:events:invalid_type"}},
		{"events string", `{"events":"x"}`, []string{"-:events:invalid_type"}},
		{"events number", `{"events":1}`, []string{"-:events:invalid_type"}},
		{"events empty", `{"events":[]}`, []string{"-:events:invalid_length"}},
		{"unknown top-level field", `{"events":[` + evJSON() + `],"extra":1}`, []string{"-:extra:unknown_field"}},
		{"unknown top-level fields are sorted", `{"zz":1,"aa":2,"events":[` + evJSON() + `]}`, []string{"-:aa:unknown_field", "-:zz:unknown_field"}},
		{"unknown field and missing events", `{"extra":1}`, []string{"-:extra:unknown_field", "-:events:required"}},
		{"request level first, then events", `{"extra":1,"events":[` + evJSON("quantity", `-1`) + `]}`, []string{"-:extra:unknown_field", "0:quantity:out_of_range"}},
		{"field names are case-sensitive", `{"Events":[]}`, []string{"-:Events:unknown_field", "-:events:required"}},

		// event_id.
		{"event_id missing", body(evJSON("-event_id")), []string{"0:event_id:required"}},
		{"event_id null", body(evJSON("event_id", `null`)), []string{"0:event_id:required"}},
		{"event_id number", body(evJSON("event_id", `5`)), []string{"0:event_id:invalid_type"}},
		{"event_id object", body(evJSON("event_id", `{}`)), []string{"0:event_id:invalid_type"}},
		{"event_id junk", body(evJSON("event_id", `"x"`)), []string{"0:event_id:invalid_format"}},
		{"event_id empty", body(evJSON("event_id", `""`)), []string{"0:event_id:invalid_format"}},
		{"event_id without hyphens", body(evJSON("event_id", `"01936f2e6b7a7c3d9a412f5e8b0c4d17"`)), []string{"0:event_id:invalid_format"}},
		{"event_id with braces", body(evJSON("event_id", `"{`+validID+`}"`)), []string{"0:event_id:invalid_format"}},
		{"event_id urn", body(evJSON("event_id", `"urn:uuid:`+validID+`"`)), []string{"0:event_id:invalid_format"}},
		{"event_id too long", body(evJSON("event_id", `"`+validID+`0"`)), []string{"0:event_id:invalid_format"}},
		{"event_id non-hex", body(evJSON("event_id", `"0193gf2e-6b7a-7c3d-9a41-2f5e8b0c4d17"`)), []string{"0:event_id:invalid_format"}},
		{"event_id with a NUL escape", body(evJSON("event_id", `"\u0000"`)), []string{"0:event_id:invalid_format"}},

		// tenant_id.
		{"tenant_id missing", body(evJSON("-tenant_id")), []string{"0:tenant_id:required"}},
		{"tenant_id null", body(evJSON("tenant_id", `null`)), []string{"0:tenant_id:required"}},
		{"tenant_id number", body(evJSON("tenant_id", `1`)), []string{"0:tenant_id:invalid_type"}},
		{"tenant_id empty", body(evJSON("tenant_id", `""`)), []string{"0:tenant_id:invalid_format"}},
		{"tenant_id space", body(evJSON("tenant_id", `"a b"`)), []string{"0:tenant_id:invalid_format"}},
		{"tenant_id slash", body(evJSON("tenant_id", `"a/b"`)), []string{"0:tenant_id:invalid_format"}},
		{"tenant_id non-ASCII", body(evJSON("tenant_id", `"café"`)), []string{"0:tenant_id:invalid_format"}},
		{"tenant_id 129 chars", body(evJSON("tenant_id", `"`+max128+`a"`)), []string{"0:tenant_id:invalid_length"}},
		{"tenant_id 129 chars and a bad char", body(evJSON("tenant_id", `"`+max128+`/"`)), []string{"0:tenant_id:invalid_format"}},
		{"tenant_id all allowed punctuation", body(evJSON("tenant_id", `"A_b.c:d-9"`)), nil},

		// subject_id.
		{"subject_id number", body(evJSON("subject_id", `1`)), []string{"0:subject_id:invalid_type"}},
		{"subject_id empty", body(evJSON("subject_id", `""`)), []string{"0:subject_id:invalid_format"}},
		{"subject_id bad char", body(evJSON("subject_id", `"a b"`)), []string{"0:subject_id:invalid_format"}},
		{"subject_id 129 chars", body(evJSON("subject_id", `"`+max128+`a"`)), []string{"0:subject_id:invalid_length"}},
		{"subject_id 128 chars", body(evJSON("subject_id", `"`+max128+`"`)), nil},

		// meter.
		{"meter missing", body(evJSON("-meter")), []string{"0:meter:required"}},
		{"meter null", body(evJSON("meter", `null`)), []string{"0:meter:required"}},
		{"meter number", body(evJSON("meter", `1`)), []string{"0:meter:invalid_type"}},
		{"meter uppercase", body(evJSON("meter", `"Search"`)), []string{"0:meter:invalid_format"}},
		{"meter starts with a digit", body(evJSON("meter", `"1a"`)), []string{"0:meter:invalid_format"}},
		{"meter starts with underscore", body(evJSON("meter", `"_a"`)), []string{"0:meter:invalid_format"}},
		{"meter hyphen", body(evJSON("meter", `"a-b"`)), []string{"0:meter:invalid_format"}},
		{"meter empty", body(evJSON("meter", `""`)), []string{"0:meter:invalid_format"}},
		{"meter 65 chars", body(evJSON("meter", `"`+over(65)+`"`)), []string{"0:meter:invalid_length"}},
		{"meter 64 chars", body(evJSON("meter", `"`+over(64)+`"`)), nil},
		{"meter with digits and underscore", body(evJSON("meter", `"a_1"`)), nil},

		// quantity.
		{"quantity missing", body(evJSON("-quantity")), []string{"0:quantity:required"}},
		{"quantity null", body(evJSON("quantity", `null`)), []string{"0:quantity:required"}},
		{"quantity string", body(evJSON("quantity", `"1"`)), []string{"0:quantity:invalid_type"}},
		{"quantity bool", body(evJSON("quantity", `true`)), []string{"0:quantity:invalid_type"}},
		{"quantity array", body(evJSON("quantity", `[1]`)), []string{"0:quantity:invalid_type"}},
		{"quantity object", body(evJSON("quantity", `{}`)), []string{"0:quantity:invalid_type"}},
		{"quantity 1.0", body(evJSON("quantity", `1.0`)), []string{"0:quantity:invalid_type"}},
		{"quantity 1.5", body(evJSON("quantity", `1.5`)), []string{"0:quantity:invalid_type"}},
		{"quantity -1.5", body(evJSON("quantity", `-1.5`)), []string{"0:quantity:invalid_type"}},
		{"quantity 1e3", body(evJSON("quantity", `1e3`)), []string{"0:quantity:invalid_type"}},
		{"quantity 1E3", body(evJSON("quantity", `1E3`)), []string{"0:quantity:invalid_type"}},
		{"quantity 1e-3", body(evJSON("quantity", `1e-3`)), []string{"0:quantity:invalid_type"}},
		{"quantity negative", body(evJSON("quantity", `-1`)), []string{"0:quantity:out_of_range"}},
		{"quantity 2^53", body(evJSON("quantity", `9007199254740992`)), []string{"0:quantity:out_of_range"}},
		{"quantity above int64", body(evJSON("quantity", `99999999999999999999999`)), []string{"0:quantity:out_of_range"}},
		{"quantity below int64", body(evJSON("quantity", `-99999999999999999999999`)), []string{"0:quantity:out_of_range"}},
		{"quantity max", body(evJSON("quantity", maxQty)), nil},

		// occurred_at.
		{"occurred_at missing", body(evJSON("-occurred_at")), []string{"0:occurred_at:required"}},
		{"occurred_at null", body(evJSON("occurred_at", `null`)), []string{"0:occurred_at:required"}},
		{"occurred_at number", body(evJSON("occurred_at", `1`)), []string{"0:occurred_at:invalid_type"}},
		{"occurred_at junk", body(evJSON("occurred_at", `"yesterday"`)), []string{"0:occurred_at:invalid_format"}},
		{"occurred_at date only", body(evJSON("occurred_at", `"2026-11-28"`)), []string{"0:occurred_at:invalid_format"}},
		{"occurred_at without offset", body(evJSON("occurred_at", `"2026-11-28T10:00:00"`)), []string{"0:occurred_at:invalid_format"}},
		{"occurred_at bad month", body(evJSON("occurred_at", `"2026-13-01T00:00:00Z"`)), []string{"0:occurred_at:invalid_format"}},
		{"occurred_at bad day", body(evJSON("occurred_at", `"2026-02-30T00:00:00Z"`)), []string{"0:occurred_at:invalid_format"}},
		{"occurred_at space instead of T", body(evJSON("occurred_at", `"2026-11-28 10:00:00Z"`)), []string{"0:occurred_at:invalid_format"}},
		{"occurred_at at the future bound", body(evJSON("occurred_at", `"2026-11-28T10:05:00Z"`)), nil},
		{"occurred_at 1 microsecond past the future bound", body(evJSON("occurred_at", `"2026-11-28T10:05:00.000001Z"`)), []string{"0:occurred_at:too_far_in_future"}},
		{"occurred_at future bound, offset", body(evJSON("occurred_at", `"2026-11-28T13:05:01+03:00"`)), []string{"0:occurred_at:too_far_in_future"}},
		{"occurred_at in the far future", body(evJSON("occurred_at", `"2099-01-01T00:00:00Z"`)), []string{"0:occurred_at:too_far_in_future"}},
		{"occurred_at at the past bound", body(evJSON("occurred_at", `"2026-10-28T10:00:00Z"`)), nil},
		{"occurred_at 1 second past the past bound", body(evJSON("occurred_at", `"2026-10-28T09:59:59Z"`)), []string{"0:occurred_at:too_old"}},
		{"occurred_at past bound, offset", body(evJSON("occurred_at", `"2026-10-28T11:59:59+02:00"`)), []string{"0:occurred_at:too_old"}},
		{"occurred_at ancient", body(evJSON("occurred_at", `"1999-01-01T00:00:00Z"`)), []string{"0:occurred_at:too_old"}},

		// Unknown fields and the one-error-per-event rule.
		{"unknown field", body(evJSON("colour", `"red"`)), []string{"0:colour:unknown_field"}},
		{"unknown field outranks everything", body(evJSON("colour", `1`, "event_id", `5`, "-meter", "quantity", `-1`)), []string{"0:colour:unknown_field"}},
		{"field names are case-sensitive", body(evJSON("Quantity", `1`)), []string{"0:Quantity:unknown_field"}},
		{"unknown fields are sorted", body(evJSON("zz", `1`, "aa", `1`)), []string{"0:aa:unknown_field"}},
		{"schema order: event_id before tenant_id", body(evJSON("tenant_id", `1`, "event_id", `"x"`)), []string{"0:event_id:invalid_format"}},
		{"schema order: tenant_id before subject_id", body(evJSON("subject_id", `1`, "tenant_id", `""`)), []string{"0:tenant_id:invalid_format"}},
		{"schema order: subject_id before meter", body(evJSON("subject_id", `1`, "meter", `1`)), []string{"0:subject_id:invalid_type"}},
		{"schema order: meter before quantity", body(evJSON("meter", `1`, "quantity", `-1`)), []string{"0:meter:invalid_type"}},
		{"schema order: quantity before occurred_at", body(evJSON("quantity", `-1`, "occurred_at", `"x"`)), []string{"0:quantity:out_of_range"}},
		{"required outranks a later bad field", body(evJSON("-event_id", "quantity", `-1`)), []string{"0:event_id:required"}},

		// Non-object elements.
		{"event is a number", body(`1`), []string{"0:events:invalid_type"}},
		{"event is null", body(`null`), []string{"0:events:invalid_type"}},
		{"event is an array", body(`[]`), []string{"0:events:invalid_type"}},
		{"event is a string", body(`"x"`), []string{"0:events:invalid_type"}},

		// Several events.
		{"errors are ordered by index, valid events are skipped",
			body(evJSON("quantity", `-1`), evJSON(), evJSON(), evJSON("colour", `1`), evJSON("-meter")),
			[]string{"0:quantity:out_of_range", "3:colour:unknown_field", "4:meter:required"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, fail := DecodeEvents([]byte(tt.in), testLimits, testNow)
			if tt.want == nil {
				if fail != nil || len(got) == 0 {
					t.Fatalf("want success, got failure %+v", fail)
				}
				return
			}
			if fail == nil || got != nil {
				t.Fatalf("want failure %v, got %d events", tt.want, len(got))
			}
			if fail.Status != 400 || fail.Code != CodeValidationFailed {
				t.Errorf("failure = %d %s", fail.Status, fail.Code)
			}
			if s := summarize(fail.Details); !reflect.DeepEqual(s, tt.want) {
				t.Errorf("details = %v, want %v", s, tt.want)
			}
		})
	}
}

func TestDecodeEventsTooManyEvents(t *testing.T) {
	events := make([]string, 1001)
	for i := range events {
		events[i] = `1` // not evaluated: the length is checked first
	}
	_, fail := DecodeEvents([]byte(body(events...)), testLimits, testNow)
	if fail == nil || !reflect.DeepEqual(summarize(fail.Details), []string{"-:events:invalid_length"}) {
		t.Fatalf("failure = %+v", fail)
	}
	if fail.Message != "the request is invalid" || fail.Details[0].Message != "must contain 1 to 1000 events" {
		t.Errorf("messages = %q, %q", fail.Message, fail.Details[0].Message)
	}
}

func TestDecodeEventsHugeArrayIsNotMaterialised(t *testing.T) {
	// The largest body of tiny elements: about 524000 of them.
	items := strings.Repeat("1,", int(testLimits.MaxBodyBytes)/2-16) + "1"
	huge := []byte(`{"events":[` + items + `]}`)
	var fail *Failure
	allocs := testing.AllocsPerRun(3, func() { _, fail = DecodeEvents(huge, testLimits, testNow) })
	if fail == nil || !reflect.DeepEqual(summarize(fail.Details), []string{"-:events:invalid_length"}) {
		t.Fatalf("failure = %+v", fail)
	}
	if allocs > 100 {
		t.Errorf("%v allocations for an oversized array, want a constant few", allocs)
	}
}

func TestDecodeEventsArrayLengthCountsTopLevelElements(t *testing.T) {
	// Commas inside strings and nested values do not count as elements.
	nested := `{"x":[1,2,3],"s":"a,b,]"}`
	events := make([]string, 1000)
	for i := range events {
		events[i] = nested
	}
	_, fail := DecodeEvents([]byte(body(events...)), testLimits, testNow)
	if fail == nil || len(fail.Details) != 1000 || fail.Details[0].Code != DetailUnknownField {
		t.Fatalf("1000 nested elements: want one unknown_field per event, got %+v", fail)
	}
}

func TestDecodeEventsUnknownFieldNameIsTruncated(t *testing.T) {
	long := strings.Repeat("é", 100) // 200 bytes, 2 per rune
	for name, b := range map[string]string{
		"top level": `{"events":[` + evJSON() + `],"` + long + `":1}`,
		"in event":  body(evJSON(long, `1`)),
	} {
		_, fail := DecodeEvents([]byte(b), testLimits, testNow)
		if fail == nil || len(fail.Details) != 1 {
			t.Fatalf("%s: failure = %+v", name, fail)
		}
		got := fail.Details[0].Field
		if len(got) != 128 || !utf8.ValidString(got) || !strings.HasPrefix(long, got) {
			t.Errorf("%s: field %q (%d bytes), want the first 128 bytes on a rune boundary", name, got, len(got))
		}
	}
	// On a boundary inside a rune the cut goes back to the rune start.
	odd := "a" + long
	_, fail := DecodeEvents([]byte(body(evJSON(odd, `1`))), testLimits, testNow)
	if got := fail.Details[0].Field; len(got) != 127 || !utf8.ValidString(got) {
		t.Errorf("field %q (%d bytes), want 127 bytes", got, len(got))
	}
}

// The validation_failed example of api/openapi.yaml, byte for byte.
func TestDecodeEventsContractExample(t *testing.T) {
	in := body(
		evJSON("quantity", `-1`),
		evJSON(), evJSON(),
		evJSON("colour", `"red"`),
		evJSON(),
		evJSON("occurred_at", `"2026-09-01T00:00:00Z"`),
	)
	_, fail := DecodeEvents([]byte(in), testLimits, testNow)
	if fail == nil {
		t.Fatal("want a failure")
	}
	rec := httptest.NewRecorder()
	fail.Write(rec)
	want := `{"error":{"code":"validation_failed","message":"3 events are invalid","details":[` +
		`{"index":0,"field":"quantity","code":"out_of_range","message":"must be between 0 and 9007199254740991"},` +
		`{"index":3,"field":"colour","code":"unknown_field","message":"unknown field"},` +
		`{"index":5,"field":"occurred_at","code":"too_old","message":"must not be older than 31 days"}]}}` + "\n"
	if rec.Code != 400 || rec.Body.String() != want {
		t.Errorf("response = %d %s\nwant %s", rec.Code, rec.Body.String(), want)
	}
}

func TestDecodeEventsMessages(t *testing.T) {
	lim := IngestLimits{MaxBodyBytes: 1, Future: 90 * time.Second, Past: 36 * time.Hour}
	tests := []struct {
		name, in, field, message string
	}{
		{"future in seconds", body(evJSON("occurred_at", `"2026-11-28T10:05:00Z"`)), "occurred_at", "must not be more than 90 seconds in the future"},
		{"past in hours", body(evJSON("occurred_at", `"2026-11-01T00:00:00Z"`)), "occurred_at", "must not be older than 36 hours"},
		{"required", body(evJSON("-meter")), "meter", "is required"},
		{"singular count", body(evJSON("-meter")), "", "1 event is invalid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, fail := DecodeEvents([]byte(tt.in), lim, testNow)
			if fail == nil {
				t.Fatal("want a failure")
			}
			if tt.field == "" {
				if fail.Message != tt.message {
					t.Errorf("message = %q, want %q", fail.Message, tt.message)
				}
				return
			}
			if got := fail.Details[0].Message; got != tt.message {
				t.Errorf("message = %q, want %q", got, tt.message)
			}
		})
	}
}

func TestDecodeEventsMessagesNeverEchoInput(t *testing.T) {
	secret := "SECRET-VALUE-123"
	for _, in := range []string{
		body(evJSON("tenant_id", `"`+secret+` x"`)),
		body(evJSON("meter", `"`+secret+`"`)),
		body(evJSON("event_id", `"`+secret+`"`)),
		body(evJSON("occurred_at", `"`+secret+`"`)),
		body(evJSON(secret, `1`)),
		`{"` + secret + `":1}`,
		body(evJSON("quantity", `"`+secret+`"`)),
	} {
		_, fail := DecodeEvents([]byte(in), testLimits, testNow)
		if fail == nil {
			t.Fatalf("want a failure for %s", in)
		}
		// `field` names an unknown field as the contract's example does; texts never echo input.
		if strings.Contains(fail.Message, secret) {
			t.Errorf("message echoes input: %q", fail.Message)
		}
		for _, d := range fail.Details {
			if strings.Contains(d.Message, secret) {
				t.Errorf("detail message echoes input: %q", d.Message)
			}
		}
	}
}

func ingestRequest(t *testing.T, contentType, payload string) (*httptest.ResponseRecorder, *http.Request) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/events", strings.NewReader(payload))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return httptest.NewRecorder(), req
}

func TestParseIngestContentType(t *testing.T) {
	ok := []string{"application/json", "application/json; charset=utf-8", "application/json;charset=UTF-8", "Application/JSON", `application/json; charset="utf-8"`}
	for _, ct := range ok {
		w, r := ingestRequest(t, ct, body(evJSON()))
		if got, fail := ParseIngest(w, r, testLimits, testNow); fail != nil || len(got) != 1 {
			t.Errorf("%q: failure %+v", ct, fail)
		}
	}
	bad := []string{"", "text/plain", "application/jsonx", "application/json; charset=latin1", "application/json; charset=", "application/vnd.api+json", "application/x-www-form-urlencoded", ";;", "application/json, text/plain", "json"}
	for _, ct := range bad {
		w, r := ingestRequest(t, ct, body(evJSON()))
		_, fail := ParseIngest(w, r, testLimits, testNow)
		if fail == nil || fail.Status != 415 || fail.Code != CodeUnsupportedMediaType || fail.Message != "Content-Type must be application/json" {
			t.Errorf("%q: failure = %+v", ct, fail)
		}
	}
}

func TestParseIngestBodyLimit(t *testing.T) {
	lim := IngestLimits{MaxBodyBytes: 100, Future: time.Minute, Past: time.Hour}
	atLimit := `{"events":[]}` + strings.Repeat(" ", 100-len(`{"events":[]}`))
	w, r := ingestRequest(t, "application/json", atLimit)
	if _, fail := ParseIngest(w, r, lim, testNow); fail == nil || fail.Code != CodeValidationFailed {
		t.Errorf("a body of exactly the limit must be read and validated, got %+v", fail)
	}
	w, r = ingestRequest(t, "application/json", atLimit+" ")
	_, fail := ParseIngest(w, r, lim, testNow)
	if fail == nil || fail.Status != 413 || fail.Code != CodePayloadTooLarge || fail.Message != "request body must not exceed 100 bytes" {
		t.Errorf("failure = %+v", fail)
	}
}

func TestParseIngestOrder(t *testing.T) {
	lim := IngestLimits{MaxBodyBytes: 10, Future: time.Minute, Past: time.Hour}
	big := strings.Repeat("x", 50)
	// 415 before 413, 413 before 400 (invalid JSON).
	w, r := ingestRequest(t, "text/plain", big)
	if _, fail := ParseIngest(w, r, lim, testNow); fail == nil || fail.Status != 415 {
		t.Errorf("wrong type and oversize: %+v", fail)
	}
	w, r = ingestRequest(t, "application/json", big)
	if _, fail := ParseIngest(w, r, lim, testNow); fail == nil || fail.Status != 413 {
		t.Errorf("oversize and invalid JSON: %+v", fail)
	}
	w, r = ingestRequest(t, "application/json", "xxxx")
	if _, fail := ParseIngest(w, r, lim, testNow); fail == nil || fail.Status != 400 || fail.Code != CodeInvalidJSON {
		t.Errorf("invalid JSON: %+v", fail)
	}
}

func TestContractExamples(t *testing.T) {
	single := `{"events":[{"event_id":"01936f2e-6b7a-7c3d-9a41-2f5e8b0c4d17","tenant_id":"acme","subject_id":"key_9f3a","meter":"search_request","quantity":1,"occurred_at":"2026-11-28T09:15:04.120Z"}]}`
	batch := `{"events":[
	  {"event_id":"01936f2e-6b7a-7c3d-9a41-2f5e8b0c4d17","tenant_id":"acme","meter":"llm_tokens","quantity":1830,"occurred_at":"2026-11-28T09:15:04Z"},
	  {"event_id":"01936f2e-6b7b-7f01-8c22-91d0a7e3b5c8","tenant_id":"globex","subject_id":"user_42","meter":"search_request","quantity":1,"occurred_at":"2026-11-28T12:15:05+03:00"}]}`
	for name, in := range map[string]string{"single": single, "batch": batch} {
		got, fail := DecodeEvents([]byte(in), testLimits, testNow)
		if fail != nil || len(got) == 0 {
			t.Errorf("%s: failure %+v", name, fail)
		}
	}

	// Fixed envelopes of the error examples.
	for _, tt := range []struct {
		fail *Failure
		want string
	}{
		{func() *Failure { _, f := DecodeEvents([]byte(`{"events":[]}`), testLimits, testNow); return f }(),
			`{"error":{"code":"validation_failed","message":"the request is invalid","details":[{"field":"events","code":"invalid_length","message":"must contain 1 to 1000 events"}]}}`},
		{func() *Failure { _, f := DecodeEvents(nil, testLimits, testNow); return f }(),
			`{"error":{"code":"invalid_json","message":"body is not valid JSON"}}`},
	} {
		rec := httptest.NewRecorder()
		tt.fail.Write(rec)
		if strings.TrimSpace(rec.Body.String()) != tt.want {
			t.Errorf("body = %s\nwant %s", rec.Body.String(), tt.want)
		}
	}
}

func TestHasDuplicateKeys(t *testing.T) {
	tests := map[string]bool{
		`{"a":1,"b":2}`:                   false,
		`{"a":1,"a":2}`:                   true,
		`{"meter":"a","meter":"b"}`:       true,
		`{"a\"b":1,"a\"b":2}`:             true,
		`{"a\\":1,"a":2}`:                 false,
		`{"a":"b","b":1}`:                 false,
		`{"a":{"b":1},"b":{"b":1}}`:       false,
		`{"a":[{"x":1},{"x":1}],"x":[1]}`: false,
		`{"a":[{"x":1,"x":2}]}`:           true,
		`{"a":{"b":{}},"a":1}`:            true,
		`{"s":"{\"a\":1,\"a\":2}"}`:       false,
	}
	for doc, want := range tests {
		if got := hasDuplicateKeys([]byte(doc)); got != want {
			t.Errorf("hasDuplicateKeys(%s) = %v, want %v", doc, got, want)
		}
	}
}

func TestParseIngestUnreadableBody(t *testing.T) {
	// The client went away mid-body: not invalid_json, there is nobody to answer.
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/events", iotest.ErrReader(errors.New("connection reset")))
	r.Header.Set("Content-Type", "application/json")
	if _, fail := ParseIngest(httptest.NewRecorder(), r, testLimits, testNow); fail != BodyUnreadable {
		t.Fatalf("failure = %+v, want BodyUnreadable", fail)
	}
}
