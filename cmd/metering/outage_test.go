package main

// Database outage tests: the service runs as a child process (shutdown_test.go) whose
// DATABASE_URL goes through an in-test TCP proxy (proxy_test.go), so that the test can
// refuse or hang the database without Docker control (ADR 0047).

import (
	"bufio"
	"context"
	"crypto/rand"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"metering/internal/event"
	"metering/internal/store"
	"metering/internal/testdb"
)

// outageChild starts the service through a new proxy with short ingest timeouts.
func outageChild(t *testing.T, overrides map[string]string) (*child, *pgProxy) {
	t.Helper()
	dbURL, p := proxiedURL(t, testdb.URL(t))
	cfg := map[string]string{
		"DATABASE_URL":           dbURL,
		"APP_INGEST_QUEUE_SIZE":  "64",
		"APP_INGEST_COMMIT_WAIT": "1s",
		"APP_STORE_TIMEOUT":      "1s",
		"APP_SHUTDOWN_TIMEOUT":   "3s",
		"APP_LOG_LEVEL":          "error",
	}
	for k, v := range overrides {
		cfg[k] = v
	}
	return startChild(t, childConfig(t, cfg)), p
}

// scrapeMetrics returns the series of the child's /metrics: "name{labels}" -> value.
func scrapeMetrics(t *testing.T, c *child) map[string]float64 {
	t.Helper()
	resp, err := httpGet(probeClient, c.internal+"/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	series := map[string]float64{}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.LastIndexByte(line, ' ')
		if i < 0 {
			continue
		}
		if v, err := strconv.ParseFloat(line[i+1:], 64); err == nil {
			series[line[:i]] = v
		}
	}
	return series
}

func readyzOf(t *testing.T, c *child) (int, string) {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := httpGet(client, c.url+"/readyz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

const mib = 1 << 20

func TestDatabaseOutage(t *testing.T) {
	for _, mode := range []string{"refused", "hung"} {
		t.Run(mode, func(t *testing.T) { testOutage(t, mode) })
	}
}

func testOutage(t *testing.T, mode string) {
	const (
		capacity = 64
		duration = 3 * time.Second
	)
	c, p := outageChild(t, nil)
	pool := testdb.Pool(t)
	tenants := []string{testdb.Tenant(t), testdb.Tenant(t), testdb.Tenant(t), testdb.Tenant(t)}
	client := &http.Client{Timeout: 10 * time.Second}
	warmUp := postEvents(t.Context(), client, c.url, randomEvents(tenants[0]))
	if warmUp.status != http.StatusOK {
		t.Fatalf("before the outage: %d %s %v", warmUp.status, warmUp.body, warmUp.err)
	}
	before := scrapeMetrics(t, c)

	switch mode {
	case "refused":
		p.Refuse()
	case "hung":
		p.Pause()
	}
	stop := make(chan struct{})
	// Refused writes fail at once; hung ones hold a request for the commit wait, so it
	// takes more concurrent clients than the queue capacity to overflow it.
	workers := map[string]int{"refused": 16, "hung": 2 * capacity}[mode]
	collect := load(t.Context(), c.url, tenants, workers, 200*time.Millisecond, stop)
	// Sustained load: the queue metric and the heap of the service, sampled.
	var (
		maxDepth                float64
		firstHalfMax, secondMax float64
	)
	start := time.Now()
	for time.Since(start) < duration {
		m := scrapeMetrics(t, c)
		maxDepth = max(maxDepth, m["metering_ingest_queue_depth"])
		if heap := m["go_memstats_heap_alloc_bytes"]; time.Since(start) < duration/2 {
			firstHalfMax = max(firstHalfMax, heap)
		} else {
			secondMax = max(secondMax, heap)
		}
		time.Sleep(50 * time.Millisecond)
	}
	status, body := readyzOf(t, c)
	close(stop)
	outages := collect()
	during := scrapeMetrics(t, c)

	if status != http.StatusServiceUnavailable || !strings.Contains(body, `"store_unavailable"`) {
		t.Errorf("/readyz during the outage: %d %s", status, body)
	}
	if maxDepth > capacity || during["metering_ingest_queue_capacity"] != capacity {
		t.Errorf("queue depth reached %v, capacity %v", maxDepth, during["metering_ingest_queue_capacity"])
	}
	if secondMax > firstHalfMax+16*mib || secondMax > 128*mib {
		t.Errorf("heap grows under the outage: %.1f MiB in the first half, %.1f MiB in the second",
			firstHalfMax/mib, secondMax/mib)
	}
	counts := map[string]int{}
	for _, o := range outages {
		o.validate(t, time.Time{})
		if o.status == http.StatusOK {
			t.Errorf("200 while the database is %s", mode)
		}
		counts[o.code]++
	}
	failed := during[`metering_ingest_batches_total{result="failed"}`] - before[`metering_ingest_batches_total{result="failed"}`]
	t.Logf("%s: %d requests %v, failed batches %v, max queue depth %v, heap max %.1f/%.1f MiB",
		mode, len(outages), counts, failed, maxDepth, firstHalfMax/mib, secondMax/mib)
	switch mode {
	case "refused":
		if counts["store_unavailable"] == 0 {
			t.Errorf("no store_unavailable: %v", counts)
		}
	case "hung":
		// A write blocked past APP_STORE_TIMEOUT (1s) fails its batch and the writer
		// takes the next one: about one failed batch per second, never a stuck writer.
		if failed < 2 || counts["overloaded"] == 0 || counts["commit_timeout"]+counts["store_unavailable"] == 0 {
			t.Errorf("failed batches %v, answers %v", failed, counts)
		}
	}

	switch mode {
	case "refused":
		p.Accept(t)
	case "hung":
		p.Sever() // the partition heals: the old connections are gone
		p.Resume()
	}
	// Recovery without a restart.
	deadline := time.Now().Add(10 * time.Second)
	var recovered outcome
	for {
		recovered = postEvents(t.Context(), client, c.url, randomEvents(tenants[1]))
		if recovered.status == http.StatusOK || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if recovered.status != http.StatusOK {
		t.Fatalf("no recovery after the outage: %d %s %v", recovered.status, recovered.body, recovered.err)
	}
	if status, body := readyzOf(t, c); status != http.StatusOK {
		t.Errorf("/readyz after the outage: %d %s", status, body)
	}

	// The service never retries a failed batch on its own: events of requests answered
	// store_unavailable (the batch failed) or overloaded (never queued) are absent until
	// the client retries.
	time.Sleep(200 * time.Millisecond)
	s := readStored(t, pool, tenants)
	for _, o := range outages {
		if o.code != "store_unavailable" && o.code != "overloaded" {
			continue
		}
		for _, e := range o.events {
			if _, ok := s.events[e.EventID]; ok {
				t.Fatalf("event %s of a %s request was written without a retry", e.EventID, o.code)
			}
		}
	}

	// The client retries every rejected request with the same body until it gets 200.
	all := append([]outcome{warmUp, recovered}, outages...)
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, 32)
	)
	for _, o := range outages {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			for range 20 {
				r := postEvents(t.Context(), client, c.url, o.events)
				mu.Lock()
				all = append(all, r)
				mu.Unlock()
				if r.status == http.StatusOK {
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
			t.Errorf("a retry never got 200")
		})
	}
	wg.Wait()
	s = readStored(t, pool, tenants)
	acked := checkAccounting(t, s, tenants, all)
	sent := map[string]bool{}
	for _, o := range all {
		for _, e := range o.events {
			sent[e.EventID] = true
		}
	}
	if acked != len(sent) || len(s.events) != len(sent) {
		t.Errorf("exactly once: %d events sent, %d acknowledged, %d stored", len(sent), acked, len(s.events))
	}
}

// A write that hangs past APP_STORE_TIMEOUT returns on that deadline, and the pool
// serves the next write once the network is back.
func TestHungWriteFailsOnTheStoreTimeout(t *testing.T) {
	dbURL, p := proxiedURL(t, testdb.URL(t))
	st, err := store.Open(t.Context(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	tenant := testdb.Tenant(t)
	write := func() (time.Duration, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		start := time.Now()
		var id [16]byte
		_, _ = rand.Read(id[:])
		_, err := st.WriteBatch(ctx, []event.Event{{TenantID: tenant, ID: id, Meter: "m", Quantity: 1, OccurredAt: at}})
		return time.Since(start), err
	}
	if _, err := write(); err != nil {
		t.Fatal(err)
	}
	p.Pause()
	took, err := write()
	if err == nil || took > time.Second {
		t.Fatalf("hung write: %v after %v, want an error at the 500ms deadline", err, took)
	}
	p.Sever()
	p.Resume()
	if _, err := write(); err != nil {
		t.Fatalf("write after the network is back: %v", err)
	}
}

// An ingest request whose commit is still pending when the listener closes gets its
// real result, 200, because the ingester keeps writing until srv.Shutdown has returned.
func TestInFlightRequestGetsItsCommitDuringShutdown(t *testing.T) {
	c, p := outageChild(t, map[string]string{
		"APP_INGEST_COMMIT_WAIT": "5s",
		"APP_STORE_TIMEOUT":      "5s",
		"APP_SHUTDOWN_TIMEOUT":   "10s",
	})
	pool := testdb.Pool(t)
	tenant := testdb.Tenant(t)
	p.Pause()
	result := make(chan outcome, 1)
	events := randomEvents(tenant)
	go func() { result <- postEvents(t.Context(), &http.Client{Timeout: 10 * time.Second}, c.url, events) }()
	time.Sleep(300 * time.Millisecond) // queued, its batch write is held by the proxy
	c.signal(t, syscall.SIGTERM)
	// The listener closes (drain delay 0) while the request is still in flight.
	closeBy := time.Now().Add(3 * time.Second)
	for {
		if time.Now().After(closeBy) {
			t.Fatal("/healthz still answered 3s after SIGTERM: the listener did not close")
		}
		resp, err := httpGet(probeClient, c.url+"/healthz")
		if err != nil {
			break
		}
		_ = resp.Body.Close()
		time.Sleep(10 * time.Millisecond)
	}
	p.Resume()
	var o outcome
	select {
	case o = <-result:
	case <-time.After(15 * time.Second):
		t.Fatal("the in-flight request got no answer within 15s of the network coming back")
	}
	if o.err != nil || o.status != http.StatusOK {
		t.Fatalf("in-flight request: %d %s %v", o.status, o.body, o.err)
	}
	if code := c.wait(t, 10*time.Second); code != 0 {
		t.Errorf("exit code %d", code)
	}
	checkAccounting(t, readStored(t, pool, []string{tenant}), []string{tenant}, []outcome{o})
}

// When the deadline is hit (the database hangs and batches are still queued), the
// process exits non-zero within the deadline and says so; nothing acknowledged is lost,
// because nobody waits for the queued batches any more.
func TestShutdownDeadlineExitsNonZero(t *testing.T) {
	// The timeout (3s) is above the config minimum (commit wait 1s + store timeout 1s), and
	// the queued hung batches (6 x 1s) need twice as long: the deadline is hit whatever the
	// timing of the signal.
	const timeout = 3 * time.Second
	c, p := outageChild(t, map[string]string{"APP_SHUTDOWN_TIMEOUT": timeout.String(), "APP_LOG_LEVEL": "info"})
	tenant := testdb.Tenant(t)
	p.Pause()
	// Six requests of 1000 events: one batch each, each batch hangs for the store timeout.
	var wg sync.WaitGroup
	outcomes := make([]outcome, 6)
	for i := range outcomes {
		events := make([]ev, 1000)
		for j := range events {
			events[j] = newEv(tenant, "m", 1)
		}
		wg.Go(func() { outcomes[i] = postEvents(t.Context(), &http.Client{Timeout: 10 * time.Second}, c.url, events) })
	}
	time.Sleep(200 * time.Millisecond)
	signalled := time.Now()
	c.signal(t, syscall.SIGTERM)
	code := c.wait(t, timeout+3*time.Second)
	wg.Wait()
	if code == 0 {
		t.Error("exit code 0 although the deadline was hit")
	}
	if took := c.exitedAt.Sub(signalled); took > timeout+500*time.Millisecond {
		t.Errorf("exit %v after the signal, the deadline is %v", took, timeout)
	}
	if line := c.logLine(t, "shutdown finished"); line["clean"] != false {
		t.Errorf("summary line %v", line)
	}
	for _, o := range outcomes {
		o.validate(t, time.Time{})
		if o.status == http.StatusOK {
			t.Error("200 while the database hangs")
		}
	}
}
