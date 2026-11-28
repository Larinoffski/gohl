package main

// End-to-end tests of GET /v1/usage: events go in through POST /v1/events and come
// back through GET /v1/usage, over the routed handler and the compose PostgreSQL (ADR 0025).

import (
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"metering/internal/testdb"
)

func get(t *testing.T, srv *httptest.Server, token string, params url.Values) (response, http.Header) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/v1/usage?"+params.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{resp.StatusCode, strings.TrimSpace(string(b)), resp.Header.Get("Retry-After")}, resp.Header
}

func query(tenant, meter, granularity string, from, to time.Time) url.Values {
	return url.Values{
		"tenant_id":   {tenant},
		"meter":       {meter},
		"granularity": {granularity},
		"from":        {from.UTC().Format(time.RFC3339)},
		"to":          {to.UTC().Format(time.RFC3339)},
	}
}

type usageBody struct {
	TenantID    string `json:"tenant_id"`
	Meter       string `json:"meter"`
	Granularity string `json:"granularity"`
	From        string `json:"from"`
	To          string `json:"to"`
	Buckets     []struct {
		Start    string      `json:"start"`
		Quantity json.Number `json:"quantity"`
		Events   int64       `json:"events"`
	} `json:"buckets"`
}

func decodeUsage(t *testing.T, r response) usageBody {
	t.Helper()
	if r.status != http.StatusOK {
		t.Fatalf("got %d %s, want 200", r.status, r.body)
	}
	dec := json.NewDecoder(strings.NewReader(r.body))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	var b usageBody
	if err := dec.Decode(&b); err != nil {
		t.Fatalf("decode %s: %v", r.body, err)
	}
	return b
}

// bucketKey is the UTC start of the bucket of g that holds t.
func bucketKey(t time.Time, g string) time.Time {
	t = t.UTC()
	switch g {
	case "day":
		return t.Truncate(24 * time.Hour)
	case "month":
		return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
	default:
		return t.Truncate(time.Hour)
	}
}

func TestUsageReadsWhatIngestStored(t *testing.T) {
	pool := testdb.Pool(t)
	srv := newServer(t, pool)
	tenant, other := testdb.Tenant(t), testdb.Tenant(t)

	now := time.Now().UTC()
	hourStart := now.Truncate(time.Hour)
	dayStart := now.Truncate(24 * time.Hour)
	// Events exactly on and just before hour and day boundaries; all inside the occurred_at window.
	type input struct {
		at  time.Time
		qty int64
	}
	inputs := []input{
		{dayStart.Add(-time.Minute), 1}, {dayStart, 2}, {dayStart, 4}, {hourStart, 8}, {hourStart.Add(-time.Hour), 16},
	}
	var events []ev
	for _, in := range inputs {
		e := newEv(tenant, "m", in.qty)
		e.OccurredAt = in.at
		events = append(events, e)
	}
	// Another meter and another tenant, in the same buckets: they must never show up.
	noise := newEv(tenant, "other_meter", 1000)
	noise.OccurredAt = hourStart
	foreign := newEv(other, "m", 100000)
	foreign.OccurredAt = hourStart
	wantAccepted(t, post(t, srv, testToken, eventsBody(t, append(events, noise, foreign)...)), len(events)+2)

	prevMonth := time.Date(now.Year(), now.Month()-1, 1, 0, 0, 0, 0, time.UTC)
	nextMonth := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	ranges := map[string][2]time.Time{
		"hour":  {hourStart.Add(-48 * time.Hour), hourStart.Add(time.Hour)},
		"day":   {dayStart.Add(-48 * time.Hour), dayStart.Add(24 * time.Hour)},
		"month": {prevMonth, nextMonth},
	}
	for g, rng := range ranges {
		t.Run(g, func(t *testing.T) {
			type sum struct {
				qty, events int64
			}
			model := map[time.Time]sum{}
			for _, in := range inputs {
				k := bucketKey(in.at, g)
				model[k] = sum{model[k].qty + in.qty, model[k].events + 1}
			}

			first, hdr := get(t, srv, testToken, query(tenant, "m", g, rng[0], rng[1]))
			if ct := hdr.Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q", ct)
			}
			body := decodeUsage(t, first)
			if body.TenantID != tenant || body.Meter != "m" || body.Granularity != g ||
				body.From != rng[0].Format(time.RFC3339) || body.To != rng[1].Format(time.RFC3339) {
				t.Errorf("echo = %+v", body)
			}
			if len(body.Buckets) != len(model) {
				t.Fatalf("got %d buckets %+v, want %d %v", len(body.Buckets), body.Buckets, len(model), model)
			}
			var prev time.Time
			for _, b := range body.Buckets {
				start, err := time.Parse(time.RFC3339, b.Start)
				if err != nil || !strings.HasSuffix(b.Start, "Z") {
					t.Fatalf("start %q is not RFC 3339 UTC with Z", b.Start)
				}
				if !start.After(prev) {
					t.Errorf("buckets not ascending at %s", b.Start)
				}
				prev = start
				want, ok := model[start]
				if !ok || b.Quantity.String() != big.NewInt(want.qty).String() || b.Events != want.events {
					t.Errorf("bucket %s = %s/%d, want %v", b.Start, b.Quantity, b.Events, want)
				}
			}

			// A repeat of the ingest changes nothing in what usage returns.
			wantAccepted(t, post(t, srv, testToken, eventsBody(t, events...)), len(events))
			again, _ := get(t, srv, testToken, query(tenant, "m", g, rng[0], rng[1]))
			if again.body != first.body {
				t.Errorf("after a repeat of the ingest:\n got %s\nwant %s", again.body, first.body)
			}
		})
	}
}

func TestUsageEmptyRange(t *testing.T) {
	srv := newServer(t, testdb.Pool(t))
	r, _ := get(t, srv, testToken, query(testdb.Tenant(t), "m", "month",
		time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2020, 3, 1, 0, 0, 0, 0, time.UTC)))
	want := `"from":"2020-01-01T00:00:00Z","to":"2020-03-01T00:00:00Z","buckets":[]}`
	if r.status != http.StatusOK || !strings.HasSuffix(r.body, want) {
		t.Fatalf("got %d %s, want 200 ... %s", r.status, r.body, want)
	}
}

func TestUsageSumAboveInt64(t *testing.T) {
	srv := newServer(t, testdb.Pool(t))
	tenant := testdb.Tenant(t)
	// 2049 events of 2^53-1 sum above 2^64: neither int64 nor float64 holds it.
	const n = 2049
	for sent := 0; sent < n; sent += 1000 {
		var batch []ev
		for range min(1000, n-sent) {
			batch = append(batch, newEv(tenant, "m", 9007199254740991))
		}
		wantAccepted(t, post(t, srv, testToken, eventsBody(t, batch...)), len(batch))
	}
	want := new(big.Int).Mul(big.NewInt(9007199254740991), big.NewInt(n))

	hourStart := at.Truncate(time.Hour)
	r, _ := get(t, srv, testToken, query(tenant, "m", "hour", hourStart, hourStart.Add(time.Hour)))
	if !strings.Contains(r.body, `"quantity":`+want.String()+`,"events":2049}`) {
		t.Fatalf("got %s, want quantity %s", r.body, want)
	}
}

func TestUsageUnauthorized(t *testing.T) {
	srv := newServer(t, testdb.Pool(t))
	now := time.Now().UTC().Truncate(time.Hour)
	params := query(testdb.Tenant(t), "m", "hour", now.Add(-time.Hour), now)
	for name, token := range map[string]string{"no token": "", "wrong token": testToken + "x"} {
		r, hdr := get(t, srv, token, params)
		if r.status != http.StatusUnauthorized || !strings.Contains(r.body, `"unauthorized"`) || hdr.Get("WWW-Authenticate") != "Bearer" {
			t.Errorf("%s: got %d %s, want 401 unauthorized", name, r.status, r.body)
		}
	}
}

func TestUsageInvalidRequests(t *testing.T) {
	srv := newServer(t, testdb.Pool(t))
	tenant := testdb.Tenant(t)
	from := time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	r, _ := get(t, srv, testToken, query(tenant, "m", "day", from, to))
	want := `{"error":{"code":"validation_failed","message":"the request is invalid","details":[{"field":"from","code":"not_aligned","message":"must be a whole UTC day for granularity day"}]}}`
	if r.status != http.StatusBadRequest || r.body != want {
		t.Errorf("got %d %s, want 400 %s", r.status, r.body, want)
	}

	r, _ = get(t, srv, testToken, query(tenant, "m", "hour", to.Add(-2*365*24*time.Hour), to))
	want = `{"error":{"code":"range_too_large","message":"the range spans more than 1000 buckets"}}`
	if r.status != http.StatusBadRequest || r.body != want {
		t.Errorf("got %d %s, want 400 %s", r.status, r.body, want)
	}

	// A literal plus in an offset decodes to a space; %2B is the plus.
	raw := "tenant_id=" + tenant + "&meter=m&granularity=hour&to=2026-11-01T04:00:00Z&from="
	for rawFrom, status := range map[string]int{"2026-11-01T03:00:00+03:00": http.StatusBadRequest, "2026-11-01T03:00:00%2B03:00": http.StatusOK} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/v1/usage?"+raw+rawFrom, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != status {
			t.Errorf("from=%s: status %d, want %d", rawFrom, resp.StatusCode, status)
		}
	}
}

func TestUsageStoreUnavailable(t *testing.T) {
	closed, err := pgxpool.New(t.Context(), testdb.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	srv := newServer(t, closed)
	now := time.Now().UTC().Truncate(time.Hour)

	r, _ := get(t, srv, testToken, query(testdb.Tenant(t), "m", "hour", now.Add(-time.Hour), now))
	if r.status != http.StatusServiceUnavailable || r.retryAfter != "1" ||
		r.body != `{"error":{"code":"store_unavailable","message":"database is unavailable, retry later"}}` {
		t.Fatalf("got %d %s (Retry-After %q), want 503 store_unavailable", r.status, r.body, r.retryAfter)
	}
}
