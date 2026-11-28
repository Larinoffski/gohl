package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"metering/internal/event"
)

// usageQuery builds a raw query string from a valid base. An argument pair "name", "value"
// replaces or adds a parameter (a repeated name adds another occurrence after the first
// replacement); "-name" alone removes it. Values are percent-encoded.
func usageQuery(kv ...string) string {
	params := [][2]string{
		{"tenant_id", "acme"},
		{"meter", "search_request"},
		{"from", "2026-11-01T00:00:00Z"},
		{"to", "2026-12-01T00:00:00Z"},
		{"granularity", "day"},
	}
	for len(kv) > 0 {
		name := kv[0]
		if strings.HasPrefix(name, "-") {
			name = name[1:]
			kv = kv[1:]
			for i, p := range params {
				if p[0] == name {
					params = append(params[:i], params[i+1:]...)
					break
				}
			}
			continue
		}
		value := kv[1]
		kv = kv[2:]
		replaced := false
		for i, p := range params {
			if p[0] == name && !replaced {
				params[i][1] = value
				replaced = true
			}
		}
		if !replaced {
			params = append(params, [2]string{name, value})
		}
	}
	var parts []string
	for _, p := range params {
		parts = append(parts, url.QueryEscape(p[0])+"="+url.QueryEscape(p[1]))
	}
	return strings.Join(parts, "&")
}

func failureDetails(f *Failure) []string {
	var out []string
	for _, d := range f.Details {
		out = append(out, d.Field+":"+string(d.Code))
	}
	return out
}

func TestParseUsageValid(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  UsageQuery
	}{
		{"day", usageQuery(), UsageQuery{"acme", "search_request", utcTime(2026, 11, 1), utcTime(2026, 12, 1), event.Day}},
		{"hour", usageQuery("granularity", "hour", "from", "2026-11-01T00:00:00Z", "to", "2026-11-01T05:00:00Z"),
			UsageQuery{"acme", "search_request", utcTime(2026, 11, 1), time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC), event.Hour}},
		{"month", usageQuery("granularity", "month", "from", "2026-01-01T00:00:00Z", "to", "2026-04-01T00:00:00Z"),
			UsageQuery{"acme", "search_request", utcTime(2026, 1, 1), utcTime(2026, 4, 1), event.Month}},
		{"offsets are converted to UTC", usageQuery("from", "2026-11-01T03:00:00+03:00", "to", "2026-11-30T21:00:00-03:00"),
			UsageQuery{"acme", "search_request", utcTime(2026, 11, 1), utcTime(2026, 12, 1), event.Day}},
		{"half-hour offset", usageQuery("granularity", "hour", "from", "2026-11-01T05:30:00+05:30", "to", "2026-11-01T06:30:00+05:30"),
			UsageQuery{"acme", "search_request", utcTime(2026, 11, 1), time.Date(2026, 11, 1, 1, 0, 0, 0, time.UTC), event.Hour}},
		{"literal plus must be %2B", "tenant_id=acme&meter=m&granularity=hour&from=2026-11-01T03:00:00%2B03:00&to=2026-11-01T04:00:00Z",
			UsageQuery{"acme", "m", utcTime(2026, 11, 1), time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC), event.Hour}},
		{"exactly 1000 hours", usageQuery("granularity", "hour", "from", "2026-11-01T00:00:00Z", "to", "2026-12-12T16:00:00Z"),
			UsageQuery{"acme", "search_request", utcTime(2026, 11, 1), time.Date(2026, 12, 12, 16, 0, 0, 0, time.UTC), event.Hour}},
		{"exactly 1000 days", usageQuery("from", "2026-01-01T00:00:00Z", "to", "2028-09-27T00:00:00Z"),
			UsageQuery{"acme", "search_request", utcTime(2026, 1, 1), utcTime(2028, 9, 27), event.Day}},
		{"exactly 1000 months", usageQuery("granularity", "month", "from", "2026-01-01T00:00:00Z", "to", "2109-05-01T00:00:00Z"),
			UsageQuery{"acme", "search_request", utcTime(2026, 1, 1), utcTime(2109, 5, 1), event.Month}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, fail := ParseUsage(tt.query)
			if fail != nil {
				t.Fatalf("failure %+v", fail)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func utcTime(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func TestParseUsageValidationFailed(t *testing.T) {
	tests := []struct {
		name    string
		query   string
		details []string
	}{
		{"tenant_id missing", usageQuery("-tenant_id"), []string{"tenant_id:required"}},
		{"meter missing", usageQuery("-meter"), []string{"meter:required"}},
		{"from missing", usageQuery("-from"), []string{"from:required"}},
		{"to missing", usageQuery("-to"), []string{"to:required"}},
		{"granularity missing", usageQuery("-granularity"), []string{"granularity:required"}},
		{"everything missing", "", []string{"tenant_id:required", "meter:required", "from:required", "to:required", "granularity:required"}},
		{"tenant_id empty", usageQuery("tenant_id", ""), []string{"tenant_id:required"}},
		{"meter empty", usageQuery("meter", ""), []string{"meter:required"}},
		{"from empty", usageQuery("from", ""), []string{"from:required"}},
		{"to empty", usageQuery("to", ""), []string{"to:required"}},
		{"granularity empty", usageQuery("granularity", ""), []string{"granularity:required"}},
		{"name without value", "tenant_id&meter=m&from=2026-11-01T00:00:00Z&to=2026-12-01T00:00:00Z&granularity=day", []string{"tenant_id:required"}},
		{"tenant_id repeated", usageQuery("tenant_id", "a") + "&tenant_id=b", []string{"tenant_id:invalid_format"}},
		{"meter repeated", usageQuery() + "&meter=m", []string{"meter:invalid_format"}},
		{"from repeated", usageQuery() + "&from=2026-11-01T00:00:00Z", []string{"from:invalid_format"}},
		{"granularity repeated", usageQuery() + "&granularity=day", []string{"granularity:invalid_format"}},
		{"repeated empty and value", usageQuery("meter", "") + "&meter=m", []string{"meter:invalid_format"}},
		{"unknown parameter", usageQuery("colour", "crimson"), []string{"colour:unknown_field"}},
		{"only the first unknown parameter by name is reported", usageQuery("zeta", "1", "alpha", "2", "-meter"), []string{"alpha:unknown_field", "meter:required"}},
		{"unknown parameter name is truncated", usageQuery(strings.Repeat("x", 200), "1"), []string{strings.Repeat("x", 128) + ":unknown_field"}},
		{"unknown parameter with empty value", usageQuery("colour", ""), []string{"colour:unknown_field"}},
		{"parameter names are case-sensitive", usageQuery("Tenant_Id", "acme"), []string{"Tenant_Id:unknown_field"}},
		{"tenant_id bad character", usageQuery("tenant_id", "ac me"), []string{"tenant_id:invalid_format"}},
		{"tenant_id too long", usageQuery("tenant_id", strings.Repeat("a", 129)), []string{"tenant_id:invalid_length"}},
		{"meter uppercase", usageQuery("meter", "Search"), []string{"meter:invalid_format"}},
		{"meter starts with digit", usageQuery("meter", "1m"), []string{"meter:invalid_format"}},
		{"meter too long", usageQuery("meter", "m"+strings.Repeat("a", 64)), []string{"meter:invalid_length"}},
		{"from not RFC 3339", usageQuery("from", "2026-11-01"), []string{"from:invalid_format"}},
		{"to not RFC 3339", usageQuery("to", "yesterday"), []string{"to:invalid_format"}},
		{"from lowercase t and z", usageQuery("from", "2026-11-01t00:00:00z"), []string{"from:invalid_format"}},
		{"from without offset", usageQuery("from", "2026-11-01T00:00:00"), []string{"from:invalid_format"}},
		{"bare plus decodes to a space", "tenant_id=acme&meter=m&granularity=hour&from=2026-11-01T03:00:00+03:00&to=2026-11-01T04:00:00Z", []string{"from:invalid_format"}},
		{"granularity not in enum", usageQuery("granularity", "week"), []string{"granularity:invalid_format"}},
		{"granularity uppercase", usageQuery("granularity", "Day"), []string{"granularity:invalid_format"}},
		{"hour from not aligned", usageQuery("granularity", "hour", "from", "2026-11-01T00:30:00Z", "to", "2026-11-01T05:00:00Z"), []string{"from:not_aligned"}},
		{"hour to not aligned", usageQuery("granularity", "hour", "from", "2026-11-01T00:00:00Z", "to", "2026-11-01T05:00:01Z"), []string{"to:not_aligned"}},
		{"hour not aligned by a microsecond", usageQuery("granularity", "hour", "from", "2026-11-01T00:00:00.000001Z", "to", "2026-11-01T05:00:00Z"), []string{"from:not_aligned"}},
		{"day from at hour 3", usageQuery("from", "2026-11-01T03:00:00Z"), []string{"from:not_aligned"}},
		{"day offset moves it off the boundary", usageQuery("from", "2026-11-01T00:00:00+03:00"), []string{"from:not_aligned"}},
		{"day to not aligned", usageQuery("to", "2026-12-01T12:00:00Z"), []string{"to:not_aligned"}},
		{"month from not first day", usageQuery("granularity", "month", "from", "2026-11-02T00:00:00Z", "to", "2027-01-01T00:00:00Z"), []string{"from:not_aligned"}},
		{"month to not first day", usageQuery("granularity", "month", "from", "2026-11-01T00:00:00Z", "to", "2027-01-15T00:00:00Z"), []string{"to:not_aligned"}},
		{"month from at hour 1", usageQuery("granularity", "month", "from", "2026-11-01T01:00:00Z", "to", "2027-01-01T00:00:00Z"), []string{"from:not_aligned"}},
		{"both not aligned", usageQuery("from", "2026-11-01T01:00:00Z", "to", "2026-12-01T01:00:00Z"), []string{"from:not_aligned", "to:not_aligned"}},
		{"to equals from", usageQuery("to", "2026-11-01T00:00:00Z"), []string{"to:invalid_range"}},
		{"to before from", usageQuery("from", "2026-12-01T00:00:00Z", "to", "2026-11-01T00:00:00Z"), []string{"to:invalid_range"}},
		{"to before from and not aligned", usageQuery("from", "2026-12-01T00:00:00Z", "to", "2026-11-01T01:00:00Z"), []string{"to:not_aligned", "to:invalid_range"}},
		{"invalid range does not need a valid granularity", usageQuery("granularity", "week", "to", "2026-10-01T00:00:00Z"), []string{"granularity:invalid_format", "to:invalid_range"}},
		{"year below 0001 in UTC", usageQuery("granularity", "hour", "from", "0001-01-01T00:00:00+01:00", "to", "0001-01-02T00:00:00Z"), []string{"from:invalid_format"}},
		{"year above 9999 in UTC", usageQuery("granularity", "hour", "from", "9999-12-31T00:00:00Z", "to", "9999-12-31T23:00:00-01:00"), []string{"to:invalid_format"}},
		{"alignment is skipped for an invalid granularity", usageQuery("granularity", "week", "from", "2026-11-01T01:00:00Z"), []string{"granularity:invalid_format"}},
		{"validation_failed outranks range_too_large", usageQuery("tenant_id", "a b", "from", "2020-01-01T00:00:00Z", "granularity", "hour"), []string{"tenant_id:invalid_format"}},
		{"unknown parameter outranks range_too_large", usageQuery("colour", "red", "granularity", "hour"), []string{"colour:unknown_field"}},
		{"misaligned outranks range_too_large", usageQuery("from", "2020-01-01T01:00:00Z"), []string{"from:not_aligned"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, fail := ParseUsage(tt.query)
			if fail == nil {
				t.Fatal("no failure")
			}
			if fail.Status != http.StatusBadRequest || fail.Code != CodeValidationFailed || fail.Message != "the request is invalid" {
				t.Errorf("got %d %s %q, want 400 validation_failed", fail.Status, fail.Code, fail.Message)
			}
			if got := failureDetails(fail); !reflect.DeepEqual(got, tt.details) {
				t.Errorf("details = %v, want %v", got, tt.details)
			}
			for _, d := range fail.Details {
				if d.Index != nil {
					t.Errorf("detail %s has an index", d.Field)
				}
				if strings.ContainsAny(d.Message, "<>") || strings.Contains(d.Message, "crimson") {
					t.Errorf("message %q echoes input", d.Message)
				}
			}
		})
	}
}

func TestParseUsageMalformedQueryString(t *testing.T) {
	for _, raw := range []string{"tenant_id=%zz", "tenant_id=acme;meter=m", usageQuery() + "&x=%"} {
		_, fail := ParseUsage(raw)
		if fail == nil || fail.Code != CodeValidationFailed || !reflect.DeepEqual(failureDetails(fail), []string{"query:invalid_format"}) {
			t.Errorf("%q: got %+v, want one query:invalid_format detail", raw, fail)
		}
	}
}

func TestParseUsageRangeTooLarge(t *testing.T) {
	tests := []struct {
		name        string
		g           string
		from, to    string
		tooLarge    bool
		description string
	}{
		{"hour limit", "hour", "2026-11-01T00:00:00Z", "2026-12-12T16:00:00Z", false, "1000 hours"},
		{"hour limit+1", "hour", "2026-11-01T00:00:00Z", "2026-12-12T17:00:00Z", true, "1001 hours"},
		{"day limit", "day", "2026-01-01T00:00:00Z", "2028-09-27T00:00:00Z", false, "1000 days"},
		{"day limit+1", "day", "2026-01-01T00:00:00Z", "2028-09-28T00:00:00Z", true, "1001 days"},
		{"month limit", "month", "2026-01-01T00:00:00Z", "2109-05-01T00:00:00Z", false, "1000 months"},
		{"month limit+1", "month", "2026-01-01T00:00:00Z", "2109-06-01T00:00:00Z", true, "1001 months"},
		{"month across year end", "month", "2026-11-01T00:00:00Z", "2027-02-01T00:00:00Z", false, "3 months"},
		{"day count ignores the offset of the input", "day", "2026-03-01T03:00:00+03:00", "2026-04-01T03:00:00+03:00", false, "31 UTC days"},
		{"month across leap February", "month", "2028-01-01T00:00:00Z", "2028-04-01T00:00:00Z", false, "3 months"},
		{"day 2028-02-28 to 2028-03-01 is two days", "day", "2028-02-28T00:00:00Z", "2028-03-01T00:00:00Z", false, "2 days"},
		{"whole supported range", "hour", "0001-01-01T00:00:00Z", "9999-12-31T00:00:00Z", true, "overflowing duration"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, fail := ParseUsage(usageQuery("granularity", tt.g, "from", tt.from, "to", tt.to))
			if !tt.tooLarge {
				if fail != nil {
					t.Fatalf("%s: failure %+v", tt.description, fail)
				}
				return
			}
			if fail == nil || fail.Status != http.StatusBadRequest || fail.Code != CodeRangeTooLarge ||
				fail.Message != "the range spans more than 1000 buckets" || len(fail.Details) != 0 {
				t.Fatalf("%s: got %+v, want 400 range_too_large", tt.description, fail)
			}
		})
	}
}

type readCall struct {
	tenant, meter string
	from, to      time.Time
	g             event.Granularity
}

func usageRequest(t *testing.T, h http.Handler, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/usage?"+query, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestUsageHandlerResponse(t *testing.T) {
	var call readCall
	var deadline time.Time
	read := func(ctx context.Context, tenant, meter string, from, to time.Time, g event.Granularity) ([]event.Bucket, error) {
		call = readCall{tenant, meter, from, to, g}
		deadline, _ = ctx.Deadline()
		return []event.Bucket{
			{Start: utcTime(2026, 11, 1), Quantity: "1520", Events: 1520},
			{Start: utcTime(2026, 11, 3), Quantity: "340282366920938463463374607431768211455", Events: 98},
		}, nil
	}
	h := UsageHandler(read, 3*time.Second)
	rec := usageRequest(t, h, usageQuery("from", "2026-11-01T03:00:00+03:00", "to", "2026-11-04T00:00:00Z"))

	const want = `{"tenant_id":"acme","meter":"search_request","granularity":"day","from":"2026-11-01T00:00:00Z","to":"2026-11-04T00:00:00Z",` +
		`"buckets":[{"start":"2026-11-01T00:00:00Z","quantity":1520,"events":1520},` +
		`{"start":"2026-11-03T00:00:00Z","quantity":340282366920938463463374607431768211455,"events":98}]}` + "\n"
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("got %d %s, want 200 %s", rec.Code, rec.Body.String(), want)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if call.tenant != "acme" || call.meter != "search_request" || call.g != event.Day ||
		!call.from.Equal(utcTime(2026, 11, 1)) || !call.to.Equal(utcTime(2026, 11, 4)) {
		t.Errorf("read called with %+v", call)
	}
	if left := time.Until(deadline); left <= 0 || left > 3*time.Second {
		t.Errorf("context deadline in %v, want within 3s", left)
	}
}

func TestUsageHandlerEmptyBuckets(t *testing.T) {
	for name, buckets := range map[string][]event.Bucket{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			h := UsageHandler(func(context.Context, string, string, time.Time, time.Time, event.Granularity) ([]event.Bucket, error) {
				return buckets, nil
			}, time.Second)
			rec := usageRequest(t, h, usageQuery())
			const want = `{"tenant_id":"acme","meter":"search_request","granularity":"day","from":"2026-11-01T00:00:00Z","to":"2026-12-01T00:00:00Z","buckets":[]}` + "\n"
			if rec.Code != http.StatusOK || rec.Body.String() != want {
				t.Fatalf("got %d %s, want 200 %s", rec.Code, rec.Body.String(), want)
			}
		})
	}
}

func TestUsageHandlerRejectsWithoutReading(t *testing.T) {
	h := UsageHandler(func(context.Context, string, string, time.Time, time.Time, event.Granularity) ([]event.Bucket, error) {
		t.Error("read must not be called")
		return nil, nil
	}, time.Second)

	rec := usageRequest(t, h, usageQuery("-meter"))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(),
		`{"error":{"code":"validation_failed","message":"the request is invalid","details":[{"field":"meter","code":"required","message":"is required"}]}}`) {
		t.Errorf("got %d %s", rec.Code, rec.Body.String())
	}
	rec = usageRequest(t, h, usageQuery("granularity", "hour", "from", "2026-01-01T00:00:00Z"))
	if want := `{"error":{"code":"range_too_large","message":"the range spans more than 1000 buckets"}}` + "\n"; rec.Code != http.StatusBadRequest || rec.Body.String() != want {
		t.Errorf("got %d %s, want 400 %s", rec.Code, rec.Body.String(), want)
	}
}

func TestUsageHandlerStoreFailure(t *testing.T) {
	h := UsageHandler(func(context.Context, string, string, time.Time, time.Time, event.Granularity) ([]event.Bucket, error) {
		return nil, errors.New("dial tcp 10.0.0.1:5432: password=secret")
	}, time.Second)
	rec := usageRequest(t, h, usageQuery())
	if want := `{"error":{"code":"store_unavailable","message":"database is unavailable, retry later"}}` + "\n"; rec.Code != http.StatusServiceUnavailable || rec.Body.String() != want {
		t.Errorf("got %d %s, want 503 %s", rec.Code, rec.Body.String(), want)
	}
	if got := rec.Header().Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want 1", got)
	}
}

func TestBucketCountAcrossLeapYear(t *testing.T) {
	tests := []struct {
		g        event.Granularity
		from, to time.Time
		want     int64
	}{
		{event.Day, time.Date(2028, 2, 28, 0, 0, 0, 0, time.UTC), time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC), 2},
		{event.Day, time.Date(2027, 2, 28, 0, 0, 0, 0, time.UTC), time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), 1},
		{event.Day, time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2029, 1, 1, 0, 0, 0, 0, time.UTC), 366},
		{event.Month, time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2028, 4, 1, 0, 0, 0, 0, time.UTC), 3},
		{event.Month, time.Date(2028, 2, 1, 0, 0, 0, 0, time.UTC), time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC), 1},
		{event.Hour, time.Date(2028, 2, 28, 0, 0, 0, 0, time.UTC), time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC), 48},
	}
	for _, tt := range tests {
		if got := bucketCount(tt.from, tt.to, tt.g); got != tt.want {
			t.Errorf("%s %v..%v: %d buckets, want %d", tt.g, tt.from, tt.to, got, tt.want)
		}
	}
}

func TestUsageHandlerEchoesNonUTCBoundsInUTC(t *testing.T) {
	h := UsageHandler(func(context.Context, string, string, time.Time, time.Time, event.Granularity) ([]event.Bucket, error) {
		return nil, nil
	}, time.Second)
	rec := usageRequest(t, h, usageQuery("from", "2026-11-01T03:00:00+03:00", "to", "2026-11-30T21:00:00-03:00"))
	if want := `"from":"2026-11-01T00:00:00Z","to":"2026-12-01T00:00:00Z","buckets":[]}` + "\n"; rec.Code != http.StatusOK || !strings.HasSuffix(rec.Body.String(), want) {
		t.Fatalf("got %d %s, want 200 ... %s", rec.Code, rec.Body.String(), want)
	}
}

type captureHandler struct {
	slog.Handler
	levels *[]slog.Level
}

func (c captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (c captureHandler) Handle(_ context.Context, r slog.Record) error {
	*c.levels = append(*c.levels, r.Level)
	return nil
}

func TestUsageHandlerLogLevelOfReadFailure(t *testing.T) {
	var levels []slog.Level
	old := slog.Default()
	slog.SetDefault(slog.New(captureHandler{slog.NewTextHandler(io.Discard, nil), &levels}))
	t.Cleanup(func() { slog.SetDefault(old) })

	h := UsageHandler(func(context.Context, string, string, time.Time, time.Time, event.Granularity) ([]event.Bucket, error) {
		return nil, errors.New("boom")
	}, time.Second)

	usageRequest(t, h, usageQuery())
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	req := httptest.NewRequestWithContext(cancelled, http.MethodGet, "/v1/usage?"+usageQuery(), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("cancelled client: status %d, want 503", rec.Code)
	}
	if want := []slog.Level{slog.LevelError, slog.LevelDebug}; !reflect.DeepEqual(levels, want) {
		t.Errorf("levels = %v, want %v", levels, want)
	}
}
