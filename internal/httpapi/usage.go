package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"time"

	"metering/internal/event"
)

// maxBuckets is the most buckets one GET /v1/usage range may span (api/openapi.yaml).
const maxBuckets = 1000

// UsageQuery is a validated GET /v1/usage request. From and To are UTC and lie on a
// bucket boundary of Granularity.
type UsageQuery struct {
	TenantID    string
	Meter       string
	From, To    time.Time
	Granularity event.Granularity
}

// usageParams are the query parameters of GET /v1/usage in the order their errors are reported.
var usageParams = []string{"tenant_id", "meter", "from", "to", "granularity"}

// ParseUsage validates the raw query string of GET /v1/usage. It returns the query or
// the response to write: validation_failed with one detail per problem (unknown
// parameters first, then the parameters in contract order, then alignment, then the
// range), or, only when everything else is valid, range_too_large.
// Authentication and routing happen before it.
func ParseUsage(rawQuery string) (UsageQuery, *Failure) {
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return UsageQuery{}, usageInvalid([]Detail{{Field: "query", Code: DetailInvalidFormat, Message: "must be a well-formed query string"}})
	}

	var (
		details []Detail
		q       UsageQuery
		raw     = map[string]string{}
	)
	// Only the first unknown parameter by name is reported: the names are client input.
	var unknown []string
	for name := range values {
		if !isUsageParam(name) {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		details = append(details, Detail{Field: fieldName(unknown[0]), Code: DetailUnknownField, Message: "unknown parameter"})
	}

	ok := map[string]bool{}
	for _, name := range usageParams {
		s, bad := singleValue(values, name)
		if bad == nil {
			bad = checkUsageParam(name, s)
		}
		if bad != nil {
			details = append(details, *bad)
			continue
		}
		raw[name], ok[name] = s, true
	}
	q.TenantID, q.Meter = raw["tenant_id"], raw["meter"]
	if ok["from"] {
		q.From = parseInstant(raw["from"])
	}
	if ok["to"] {
		q.To = parseInstant(raw["to"])
	}
	if ok["granularity"] {
		q.Granularity = event.Granularity(raw["granularity"])
		for _, p := range []struct {
			name string
			at   time.Time
		}{{"from", q.From}, {"to", q.To}} {
			if ok[p.name] && !aligned(p.at, q.Granularity) {
				details = append(details, Detail{Field: p.name, Code: DetailNotAligned, Message: alignedMessage(q.Granularity)})
			}
		}
	}
	if ok["from"] && ok["to"] && !q.To.After(q.From) {
		details = append(details, Detail{Field: "to", Code: DetailInvalidRange, Message: "must be after from"})
	}
	if len(details) > 0 {
		return UsageQuery{}, usageInvalid(details)
	}

	if bucketCount(q.From, q.To, q.Granularity) > maxBuckets {
		return UsageQuery{}, &Failure{Status: http.StatusBadRequest, Code: CodeRangeTooLarge, Message: "the range spans more than 1000 buckets"}
	}
	return q, nil
}

func usageInvalid(details []Detail) *Failure {
	return &Failure{Status: http.StatusBadRequest, Code: CodeValidationFailed, Message: "the request is invalid", Details: details}
}

func isUsageParam(name string) bool {
	for _, p := range usageParams {
		if name == p {
			return true
		}
	}
	return false
}

// singleValue returns the one value of a parameter: a missing or empty value is
// `required`, a repeated parameter is `invalid_format`.
func singleValue(values url.Values, name string) (string, *Detail) {
	vs := values[name]
	switch {
	case len(vs) > 1:
		return "", &Detail{Field: name, Code: DetailInvalidFormat, Message: "must be given once"}
	case len(vs) == 0 || vs[0] == "":
		return "", required(name)
	}
	return vs[0], nil
}

// checkUsageParam checks the format of one non-empty parameter.
func checkUsageParam(name, s string) *Detail {
	switch name {
	case "tenant_id":
		return checkToken(name, s)
	case "meter":
		return checkMeter(s)
	case "from", "to":
		// The year is checked after conversion to UTC: the response echoes UTC, which has four digits.
		if t, err := time.Parse(time.RFC3339, s); err != nil || t.UTC().Year() < 1 || t.UTC().Year() > 9999 {
			return &Detail{Field: name, Code: DetailInvalidFormat, Message: "must be an RFC 3339 date-time with an offset, in the years 0001 to 9999 UTC"}
		}
	case "granularity":
		switch event.Granularity(s) {
		case event.Hour, event.Day, event.Month:
		default:
			return &Detail{Field: name, Code: DetailInvalidFormat, Message: "must be one of hour, day, month"}
		}
	}
	return nil
}

// parseInstant converts an RFC 3339 value already checked by checkUsageParam to UTC,
// truncated to the microsecond precision of the contract.
func parseInstant(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t.UTC().Truncate(time.Microsecond)
}

// aligned reports whether t (UTC) lies on a bucket boundary of g.
func aligned(t time.Time, g event.Granularity) bool {
	whole := t.Minute() == 0 && t.Second() == 0 && t.Nanosecond() == 0
	switch g {
	case event.Day:
		return whole && t.Hour() == 0
	case event.Month:
		return whole && t.Hour() == 0 && t.Day() == 1
	default:
		return whole
	}
}

func alignedMessage(g event.Granularity) string {
	switch g {
	case event.Day:
		return "must be a whole UTC day for granularity day"
	case event.Month:
		return "must be 00:00 UTC on the first day of a month for granularity month"
	default:
		return "must be a whole UTC hour for granularity hour"
	}
}

// bucketCount is the number of buckets of g in [from, to), counted from the range.
// from and to are aligned UTC instants with from before to.
func bucketCount(from, to time.Time, g event.Granularity) int64 {
	switch g {
	case event.Day:
		return int64(to.Sub(from) / (24 * time.Hour))
	case event.Month:
		return int64(to.Year()-from.Year())*12 + int64(to.Month()-from.Month())
	default:
		return int64(to.Sub(from) / time.Hour)
	}
}

// UsageReader reads the non-empty buckets of [from, to) (store.Store.Usage).
type UsageReader func(ctx context.Context, tenant, meter string, from, to time.Time, g event.Granularity) ([]event.Bucket, error)

// UsageHandler serves GET /v1/usage: it validates the query (ParseUsage), reads the
// buckets with a database deadline of timeout and answers as api/openapi.yaml, UsageResponse.
// A read failure is the fixed 503 store_unavailable; the error goes to the server log only.
// Authentication and routing wrap it.
func UsageHandler(read UsageReader, timeout time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, fail := ParseUsage(r.URL.RawQuery)
		if fail != nil {
			fail.Write(w)
			return
		}
		noteTenants(r.Context(), q.TenantID, 1)
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		buckets, err := read(ctx, q.TenantID, q.Meter, q.From, q.To, q.Granularity)
		if err != nil {
			// A client that went away is not a store problem.
			level := slog.LevelError
			if r.Context().Err() != nil {
				level = slog.LevelDebug
			}
			slog.Log(r.Context(), level, "usage read failed", "err", err)
			WriteError(w, CodeStoreUnavailable)
			return
		}
		writeUsage(w, q, buckets)
	})
}

type usageBucketJSON struct {
	Start string `json:"start"`
	// Quantity is the digits of a numeric sum: json.Number writes it as it is, never through a float.
	Quantity json.Number `json:"quantity"`
	Events   int64       `json:"events"`
}

func writeUsage(w http.ResponseWriter, q UsageQuery, buckets []event.Bucket) {
	body := struct {
		TenantID    string            `json:"tenant_id"`
		Meter       string            `json:"meter"`
		Granularity event.Granularity `json:"granularity"`
		From        string            `json:"from"`
		To          string            `json:"to"`
		Buckets     []usageBucketJSON `json:"buckets"`
	}{q.TenantID, q.Meter, q.Granularity, q.From.Format(time.RFC3339Nano), q.To.Format(time.RFC3339Nano), make([]usageBucketJSON, len(buckets))}
	for i, b := range buckets {
		body.Buckets[i] = usageBucketJSON{b.Start.UTC().Format(time.RFC3339Nano), json.Number(b.Quantity), b.Events}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	// The client may be gone; there is nothing to report to.
	_ = json.NewEncoder(w).Encode(body)
}
