package main

// Shutdown tests against the real main(): the test binary re-executes itself as the
// service (TestMain), gets real signals and serves on real ports, against the compose
// PostgreSQL (ADR 0025, ADR 0041).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"metering/internal/testdb"
)

// childEnv makes the test binary run main() instead of the tests.
const childEnv = "METERING_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(childEnv) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// child is the service running as a child process.
type child struct {
	cmd      *exec.Cmd
	url      string // the public server, http://127.0.0.1:port
	internal string // the internal server
	out      *syncBuffer
	exited   chan struct{}
	exitedAt time.Time
	waitErr  error
}

// childConfig is the environment of a child, on top of the test environment.
func childConfig(t *testing.T, overrides map[string]string) map[string]string {
	t.Helper()
	cfg := map[string]string{
		"APP_LISTEN_ADDR":             "127.0.0.1:" + freePort(t),
		"APP_INTERNAL_LISTEN_ADDR":    "127.0.0.1:" + freePort(t),
		"APP_LOG_LEVEL":               "info",
		"DATABASE_URL":                testdb.URL(t),
		"METERING_API_TOKENS":         testToken,
		"APP_MAX_BODY_BYTES":          "1048576",
		"APP_OCCURRED_AT_FUTURE":      "5m",
		"APP_OCCURRED_AT_PAST_DAYS":   "31",
		"APP_INGEST_QUEUE_SIZE":       "256",
		"APP_INGEST_BATCH_MAX_EVENTS": "1000",
		"APP_INGEST_FLUSH_INTERVAL":   "5ms",
		"APP_INGEST_COMMIT_WAIT":      "2s",
		"APP_STORE_TIMEOUT":           "5s",
		"APP_SHUTDOWN_DRAIN_DELAY":    "0s",
		"APP_SHUTDOWN_TIMEOUT":        "10s",
	}
	maps.Copy(cfg, overrides)
	return cfg
}

// httpGet is a GET without a deadline of its own: client.Timeout bounds it.
func httpGet(client *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	return client.Do(req)
}

func listen(addr string) (net.Listener, error) {
	return (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr)
}

func freePort(t *testing.T) string {
	t.Helper()
	ln, err := listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return port
}

// errBind is a child that could not bind its port: another process took it between
// freePort closing its listener and the child binding.
var errBind = errors.New("the child could not bind its port")

// startChild runs the service with cfg and waits until /readyz answers 200. When the
// child fails to bind a port, it retries with new ports, a bounded number of times.
func startChild(t *testing.T, cfg map[string]string) *child {
	t.Helper()
	const attempts = 5
	for range attempts {
		c, err := tryStartChild(t, cfg)
		if err == nil {
			return c
		}
		if !errors.Is(err, errBind) {
			t.Fatal(err)
		}
		cfg = maps.Clone(cfg)
		cfg["APP_LISTEN_ADDR"] = "127.0.0.1:" + freePort(t)
		cfg["APP_INTERNAL_LISTEN_ADDR"] = "127.0.0.1:" + freePort(t)
	}
	t.Fatalf("the child could not bind its ports in %d attempts", attempts)
	return nil
}

func tryStartChild(t *testing.T, cfg map[string]string) (*child, error) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	c := &child{
		cmd:      exec.CommandContext(context.Background(), exe), //nolint:gosec // the test binary itself
		url:      "http://" + cfg["APP_LISTEN_ADDR"],
		internal: "http://" + cfg["APP_INTERNAL_LISTEN_ADDR"],
		out:      &syncBuffer{},
		exited:   make(chan struct{}),
	}
	// The race runtime sleeps 1s at exit by default; the tests time the exit.
	// The inherited GORACE is kept and the option is appended to it.
	race := strings.TrimSpace(os.Getenv("GORACE") + " atexit_sleep_ms=0")
	env := []string{childEnv + "=1", "GORACE=" + race}
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); cfg[k] == "" && k != childEnv && k != "GORACE" {
			env = append(env, kv)
		}
	}
	for k, v := range cfg {
		env = append(env, k+"="+v)
	}
	c.cmd.Env = env
	c.cmd.Stdout, c.cmd.Stderr = c.out, c.out
	if err := c.cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		c.waitErr = c.cmd.Wait()
		c.exitedAt = time.Now()
		close(c.exited)
	}()
	t.Cleanup(func() {
		select {
		case <-c.exited:
		default:
			_ = c.cmd.Process.Kill()
			<-c.exited
		}
		if t.Failed() {
			t.Logf("child output:\n%s", c.out.String())
		}
	})
	deadline := time.Now().Add(15 * time.Second)
	for {
		if resp, err := httpGet(probeClient, c.url+"/readyz"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return c, nil
			}
		}
		select {
		case <-c.exited:
			if strings.Contains(c.out.String(), "address already in use") {
				return nil, errBind
			}
			return nil, fmt.Errorf("the child exited at start: %w\n%s", c.waitErr, c.out.String())
		case <-time.After(20 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the child is not ready:\n%s", c.out.String())
		}
	}
}

func (c *child) signal(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if err := c.cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
}

// wait waits for the exit and returns the exit code.
func (c *child) wait(t *testing.T, limit time.Duration) int {
	t.Helper()
	select {
	case <-c.exited:
	case <-time.After(limit):
		t.Fatalf("the child did not exit within %v", limit)
	}
	var exitErr *exec.ExitError
	if errors.As(c.waitErr, &exitErr) {
		return exitErr.ExitCode()
	}
	if c.waitErr != nil {
		t.Fatal(c.waitErr)
	}
	return 0
}

// logLine returns the first JSON log line with the message msg.
func (c *child) logLine(t *testing.T, msg string) map[string]any {
	t.Helper()
	for line := range strings.Lines(c.out.String()) {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["msg"] == msg {
			return m
		}
	}
	t.Fatalf("no log line %q", msg)
	return nil
}

// outcome is what one ingest request of a load test got.
type outcome struct {
	start      time.Time
	events     []ev
	status     int
	code       string // the error code of a 503
	retryAfter string
	body       string
	err        error // a transport error
}

// retryableCodes are the 503 codes of the contract (api/openapi.yaml, ErrorCode).
var retryableCodes = map[string]bool{"overloaded": true, "commit_timeout": true, "store_unavailable": true, "shutting_down": true}

// postEvents sends one ingest request and classifies the answer.
func postEvents(ctx context.Context, client *http.Client, url string, events []ev) outcome {
	o := outcome{start: time.Now(), events: events}
	b, _ := json.Marshal(map[string][]ev{"events": events})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/v1/events", strings.NewReader(string(b)))
	if err != nil {
		o.err = err
		return o
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := client.Do(req)
	if err != nil {
		o.err = err
		return o
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		o.err = err
		return o
	}
	o.status, o.body, o.retryAfter = resp.StatusCode, strings.TrimSpace(string(body)), resp.Header.Get("Retry-After")
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &env) == nil {
		o.code = env.Error.Code
	}
	return o
}

// validate fails the test for an answer the contract does not allow: anything but
// 200 {"accepted": n} or 503 with a retryable code and Retry-After. A transport error
// is allowed only when errorsFrom is not zero and the request started after it.
func (o outcome) validate(t *testing.T, errorsFrom time.Time) {
	t.Helper()
	switch {
	case o.err != nil:
		if errorsFrom.IsZero() || o.start.Before(errorsFrom) {
			t.Errorf("transport error of a request started at %v: %v", o.start.Format(time.RFC3339Nano), o.err)
		}
	case o.status == http.StatusOK:
		if want := fmt.Sprintf(`{"accepted":%d}`, len(o.events)); o.body != want {
			t.Errorf("200 %s, want %s", o.body, want)
		}
	case o.status == http.StatusServiceUnavailable:
		if !retryableCodes[o.code] || o.retryAfter != "1" {
			t.Errorf("503 %s with Retry-After %q", o.body, o.retryAfter)
		}
	default:
		t.Errorf("unexpected answer %d %s", o.status, o.body)
	}
}

// randomEvents returns 1 to 5 new events of tenant at `at`.
func randomEvents(tenant string) []ev {
	events := make([]ev, 1+rand.IntN(5)) //nolint:gosec // test data, not a secret
	for i := range events {
		events[i] = newEv(tenant, "m", int64(1+rand.IntN(100))) //nolint:gosec // test data
	}
	return events
}

// stored is what the database holds for a set of tenants.
type stored struct {
	events map[string]int64 // event_id -> quantity
	// usage is tenant -> "quantity/events" of the hour of `at`, and from the events table.
	usage, fromEvents map[string]string
}

func readStored(t *testing.T, pool *pgxpool.Pool, tenants []string) stored {
	t.Helper()
	s := stored{events: map[string]int64{}, usage: map[string]string{}, fromEvents: map[string]string{}}
	rows, err := pool.Query(t.Context(), `SELECT event_id::text, quantity FROM events WHERE tenant_id = ANY($1)`, tenants)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var (
			id string
			q  int64
		)
		if err := rows.Scan(&id, &q); err != nil {
			t.Fatal(err)
		}
		if _, dup := s.events[id]; dup {
			t.Errorf("event %s stored twice", id)
		}
		s.events[id] = q
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, tenant := range tenants {
		var u, e string
		if err := pool.QueryRow(t.Context(), `
			SELECT coalesce(sum(quantity), 0)::text || '/' || coalesce(sum(events), 0)::text
			FROM usage_hourly WHERE tenant_id = $1`, tenant).Scan(&u); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(t.Context(), `
			SELECT coalesce(sum(quantity), 0)::text || '/' || count(*)::text
			FROM events WHERE tenant_id = $1`, tenant).Scan(&e); err != nil {
			t.Fatal(err)
		}
		s.usage[tenant], s.fromEvents[tenant] = u, e
	}
	return s
}

// checkAccounting asserts the guarantee over all outcomes: every acknowledged event is
// stored with its quantity, nothing that was never sent is stored, events of requests
// that were never queued (overloaded, shutting_down) and never acknowledged later are
// not stored, and the hourly aggregates of every tenant equal the sum of its stored events.
func checkAccounting(t *testing.T, s stored, tenants []string, outcomes []outcome) (acked int) {
	t.Helper()
	sent, ackedIDs := map[string]bool{}, map[string]bool{}
	for _, o := range outcomes {
		for _, e := range o.events {
			sent[e.EventID] = true
			if o.err == nil && o.status == http.StatusOK {
				ackedIDs[e.EventID] = true
				q, isStored := s.events[e.EventID]
				if !isStored {
					t.Errorf("acknowledged event %s is not stored", e.EventID)
				} else if q != e.Quantity {
					t.Errorf("event %s: quantity %d, sent %d", e.EventID, q, e.Quantity)
				}
			}
		}
	}
	for _, o := range outcomes {
		if o.code != "overloaded" && o.code != "shutting_down" {
			continue
		}
		for _, e := range o.events {
			if _, isStored := s.events[e.EventID]; isStored && !ackedIDs[e.EventID] {
				t.Errorf("event %s of a %s request is stored", e.EventID, o.code)
			}
		}
	}
	for id := range s.events {
		if !sent[id] {
			t.Errorf("stored event %s was never sent", id)
		}
	}
	for _, tenant := range tenants {
		if s.usage[tenant] != s.fromEvents[tenant] {
			t.Errorf("tenant %s: usage_hourly %s, events %s", tenant, s.usage[tenant], s.fromEvents[tenant])
		}
	}
	return len(ackedIDs)
}

// load runs workers that post random events of tenants until stop is closed; after a
// failed request a worker waits backoff, as a client does.
func load(ctx context.Context, url string, tenants []string, workers int, backoff time.Duration, stop <-chan struct{}) func() []outcome {
	client := &http.Client{
		Timeout:   20 * time.Second,
		Transport: &http.Transport{MaxIdleConnsPerHost: workers},
	}
	var (
		mu       sync.Mutex
		outcomes []outcome
		wg       sync.WaitGroup
	)
	for w := range workers {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				o := postEvents(ctx, client, url, randomEvents(tenants[w%len(tenants)]))
				mu.Lock()
				outcomes = append(outcomes, o)
				mu.Unlock()
				if o.err != nil || o.status != http.StatusOK {
					time.Sleep(backoff)
				}
			}
		})
	}
	return func() []outcome {
		wg.Wait()
		client.CloseIdleConnections()
		return outcomes
	}
}

// readinessWatch polls /readyz on fresh connections and records when it first answered
// 503 shutting_down and when the connection was first refused.
type readinessWatch struct {
	first503, firstRefused atomic.Pointer[time.Time]
}

func watchReadiness(url string, stop <-chan struct{}) (*readinessWatch, func()) {
	w := &readinessWatch{}
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			now := time.Now()
			resp, err := httpGet(client, url+"/readyz")
			if err != nil {
				if errors.Is(err, syscall.ECONNREFUSED) && w.firstRefused.Load() == nil {
					w.firstRefused.Store(&now)
				}
				continue
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusServiceUnavailable && strings.Contains(string(body), `"shutting_down"`) && w.first503.Load() == nil {
				w.first503.Store(&now)
			}
		}
	}()
	return w, func() { <-done }
}

func TestSIGTERMUnderLoadLosesNoAcknowledgedEvent(t *testing.T) {
	const (
		drain   = 500 * time.Millisecond
		timeout = 10 * time.Second
	)
	c := startChild(t, childConfig(t, map[string]string{
		"APP_SHUTDOWN_DRAIN_DELAY": drain.String(),
		"APP_SHUTDOWN_TIMEOUT":     timeout.String(),
	}))
	pool := testdb.Pool(t)
	tenants := []string{testdb.Tenant(t), testdb.Tenant(t), testdb.Tenant(t), testdb.Tenant(t)}

	stopWatch := make(chan struct{})
	ready, watchDone := watchReadiness(c.url, stopWatch)
	collect := load(t.Context(), c.url, tenants, 16, 20*time.Millisecond, c.exited)

	time.Sleep(300 * time.Millisecond) // load before the signal
	signalled := time.Now()
	c.signal(t, syscall.SIGTERM)
	code := c.wait(t, timeout+5*time.Second)
	took := c.exitedAt.Sub(signalled)
	time.Sleep(50 * time.Millisecond) // the watcher sees the closed port
	close(stopWatch)
	watchDone()
	outcomes := collect()

	if code != 0 {
		t.Errorf("exit code %d, want 0", code)
	}
	if took >= timeout {
		t.Errorf("shutdown took %v, the timeout is %v", took, timeout)
	}
	if line := c.logLine(t, "shutdown finished"); line["clean"] != true || line["cause"] != "terminated" {
		t.Errorf("summary line %v", line)
	}
	first503, refused := ready.first503.Load(), ready.firstRefused.Load()
	if first503 == nil || refused == nil || !first503.Before(*refused) {
		t.Errorf("/readyz: first 503 at %v, first refused at %v; want the 503 first", first503, refused)
	}
	// Transport errors are allowed once the listener may be closed: after the drain delay.
	errorsFrom := signalled.Add(drain - 50*time.Millisecond)
	counts := map[string]int{}
	for _, o := range outcomes {
		o.validate(t, errorsFrom)
		switch {
		case o.err != nil:
			counts["transport error"]++
		case o.code != "":
			counts[o.code]++
		default:
			counts[fmt.Sprint(o.status)]++
		}
	}
	acked := checkAccounting(t, readStored(t, pool, tenants), tenants, outcomes)
	t.Logf("shutdown %v; requests %d: %v; acknowledged events %d", took.Round(time.Millisecond), len(outcomes), counts, acked)
	if counts["200"] == 0 || counts["shutting_down"] == 0 {
		t.Errorf("the load did not cover both sides of the signal: %v", counts)
	}
}

func TestSecondSignalExitsAtOnce(t *testing.T) {
	c := startChild(t, childConfig(t, map[string]string{
		"APP_SHUTDOWN_DRAIN_DELAY": "5s",
		"APP_SHUTDOWN_TIMEOUT":     "15s",
	}))
	c.signal(t, syscall.SIGTERM)
	// The drain delay has started once /readyz answers 503.
	pollUntil := time.Now().Add(3 * time.Second)
	for {
		if time.Now().After(pollUntil) {
			t.Fatal("/readyz did not answer 503 within 3s of SIGTERM: the drain delay never started")
		}
		resp, err := httpGet(probeClient, c.url+"/readyz")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusServiceUnavailable {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	second := time.Now()
	c.signal(t, syscall.SIGINT)
	if code := c.wait(t, 2*time.Second); code == 0 {
		t.Error("exit code 0 after a forced exit")
	}
	if took := c.exitedAt.Sub(second); took > time.Second {
		t.Errorf("the second signal took %v to exit", took)
	}
	c.logLine(t, "second signal, exiting at once")
}

func TestShuttingDownRefusesNewRequests(t *testing.T) {
	a, _, down := testApp(t, testdb.Pool(t))
	srv := httptest.NewServer(a.public)
	t.Cleanup(srv.Close)
	down.Store(true)

	ingest := postEvents(t.Context(), srv.Client(), srv.URL, []ev{newEv(testdb.Tenant(t), "m", 1)})
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet,
		srv.URL+"/v1/usage?tenant_id=x&meter=m&from=2026-11-01T00:00:00Z&to=2026-11-02T00:00:00Z&granularity=day", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if ingest.status != http.StatusServiceUnavailable || ingest.code != "shutting_down" || ingest.retryAfter != "1" {
		t.Errorf("POST /v1/events: %d %s Retry-After %q", ingest.status, ingest.body, ingest.retryAfter)
	}
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "1" || !resp.Close {
		t.Errorf("GET /v1/usage: %d Retry-After %q, closed %v", resp.StatusCode, resp.Header.Get("Retry-After"), resp.Close)
	}
	if body := scrape(t, a); !strings.Contains(body, "metering_shutting_down 1") {
		t.Error("metering_shutting_down is not 1")
	}
}
