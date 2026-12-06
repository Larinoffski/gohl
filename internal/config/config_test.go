package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"metering/internal/ingest"
)

const validToken = "mock-token-0123456789abcdef0123456789abcdef"

func env(overrides map[string]string) func(string) string {
	m := map[string]string{ //nolint:gosec // fake credentials of a test fixture
		"APP_LISTEN_ADDR":             ":8080",
		"APP_INTERNAL_LISTEN_ADDR":    ":9090",
		"APP_LOG_LEVEL":               "info",
		"DATABASE_URL":                "postgres://u:p@db:5432/metering?sslmode=disable",
		"METERING_API_TOKENS":         validToken,
		"APP_MAX_BODY_BYTES":          "1048576",
		"APP_OCCURRED_AT_FUTURE":      "5m",
		"APP_OCCURRED_AT_PAST_DAYS":   "31",
		"APP_INGEST_QUEUE_SIZE":       "256",
		"APP_INGEST_BATCH_MAX_EVENTS": "1000",
		"APP_INGEST_FLUSH_INTERVAL":   "5ms",
		"APP_INGEST_COMMIT_WAIT":      "2s",
		"APP_STORE_TIMEOUT":           "5s",
		"APP_SHUTDOWN_TIMEOUT":        "10s",
		"APP_SHUTDOWN_DRAIN_DELAY":    "0s",
	}
	for k, v := range overrides {
		if v == "-" {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	return func(k string) string { return m[k] }
}

func TestLoadValid(t *testing.T) {
	cfg, err := Load(env(map[string]string{"METERING_API_TOKENS": validToken + " , " + validToken + "-2"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ListenAddr != ":8080" || cfg.MaxBodyBytes != 1048576 {
		t.Errorf("unexpected config: %+v", cfg)
	}
	if cfg.OccurredAtFuture != 5*time.Minute || cfg.OccurredAtPast != 31*24*time.Hour {
		t.Errorf("window: future %v past %v", cfg.OccurredAtFuture, cfg.OccurredAtPast)
	}
	want := ingest.Config{
		QueueSize:      256,
		BatchMaxEvents: 1000,
		FlushInterval:  5 * time.Millisecond,
		CommitWait:     2 * time.Second,
		WriteTimeout:   5 * time.Second,
	}
	if cfg.Ingest != want {
		t.Errorf("ingest: %+v, want %+v", cfg.Ingest, want)
	}
	if len(cfg.APITokens) != 2 || cfg.APITokens[1] != validToken+"-2" {
		t.Errorf("tokens: %v", cfg.APITokens)
	}
	if cfg.ShutdownTimeout != 10*time.Second || cfg.DrainDelay != 0 {
		t.Errorf("shutdown: timeout %v, drain delay %v", cfg.ShutdownTimeout, cfg.DrainDelay)
	}
}

// The shutdown timeout must cover the drain delay, the commit wait of the last
// in-flight request and the store timeout of the batch being written.
func TestLoadShutdownTimeoutCoversTheDrain(t *testing.T) {
	cfg, err := Load(env(map[string]string{"APP_SHUTDOWN_DRAIN_DELAY": "3s", "APP_SHUTDOWN_TIMEOUT": "10s"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DrainDelay != 3*time.Second || cfg.ShutdownTimeout != 10*time.Second {
		t.Errorf("shutdown: timeout %v, drain delay %v", cfg.ShutdownTimeout, cfg.DrainDelay)
	}
	want := "APP_SHUTDOWN_TIMEOUT must be at least APP_SHUTDOWN_DRAIN_DELAY + APP_INGEST_COMMIT_WAIT + APP_STORE_TIMEOUT"
	if _, err := Load(env(map[string]string{"APP_SHUTDOWN_DRAIN_DELAY": "3001ms", "APP_SHUTDOWN_TIMEOUT": "10s"})); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want %q", err, want)
	}
}

func TestLoadLogLevels(t *testing.T) {
	for in, want := range map[string]slog.Level{
		"debug": slog.LevelDebug, "info": slog.LevelInfo, "warn": slog.LevelWarn, "error": slog.LevelError,
	} {
		cfg, err := Load(env(map[string]string{"APP_LOG_LEVEL": in}))
		if err != nil || cfg.LogLevel != want || cfg.InternalListenAddr != ":9090" {
			t.Errorf("%s: level %v, internal %q, err %v", in, cfg.LogLevel, cfg.InternalListenAddr, err)
		}
	}
}

func TestLoadErrors(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"missing listen addr", map[string]string{"APP_LISTEN_ADDR": "-"}, "APP_LISTEN_ADDR"},
		{"missing internal listen addr", map[string]string{"APP_INTERNAL_LISTEN_ADDR": "-"}, "APP_INTERNAL_LISTEN_ADDR"},
		{"internal listen addr without a port", map[string]string{"APP_INTERNAL_LISTEN_ADDR": "localhost"}, "APP_INTERNAL_LISTEN_ADDR"},
		{"internal listen addr equals the public one", map[string]string{"APP_INTERNAL_LISTEN_ADDR": ":8080"}, "APP_INTERNAL_LISTEN_ADDR must differ from APP_LISTEN_ADDR"},
		{"missing log level", map[string]string{"APP_LOG_LEVEL": "-"}, "APP_LOG_LEVEL"},
		{"unknown log level", map[string]string{"APP_LOG_LEVEL": "trace"}, "APP_LOG_LEVEL"},
		{"missing database url", map[string]string{"DATABASE_URL": "-"}, "DATABASE_URL"},
		{"bad database url scheme", map[string]string{"DATABASE_URL": "mysql://x/y"}, "DATABASE_URL"},
		{"missing tokens", map[string]string{"METERING_API_TOKENS": "-"}, "METERING_API_TOKENS"},
		{"only separators", map[string]string{"METERING_API_TOKENS": " , ,"}, "METERING_API_TOKENS"},
		{"short token", map[string]string{"METERING_API_TOKENS": "short"}, "at least 32"},
		{"body bytes not a number", map[string]string{"APP_MAX_BODY_BYTES": "1MiB"}, "APP_MAX_BODY_BYTES"},
		{"body bytes zero", map[string]string{"APP_MAX_BODY_BYTES": "0"}, "APP_MAX_BODY_BYTES"},
		{"future not a duration", map[string]string{"APP_OCCURRED_AT_FUTURE": "soon"}, "APP_OCCURRED_AT_FUTURE"},
		{"future negative", map[string]string{"APP_OCCURRED_AT_FUTURE": "-1m"}, "APP_OCCURRED_AT_FUTURE"},
		{"past days zero", map[string]string{"APP_OCCURRED_AT_PAST_DAYS": "0"}, "APP_OCCURRED_AT_PAST_DAYS"},
		{"past days missing", map[string]string{"APP_OCCURRED_AT_PAST_DAYS": "-"}, "APP_OCCURRED_AT_PAST_DAYS"},
		{"queue size missing", map[string]string{"APP_INGEST_QUEUE_SIZE": "-"}, "APP_INGEST_QUEUE_SIZE"},
		{"queue size zero", map[string]string{"APP_INGEST_QUEUE_SIZE": "0"}, "APP_INGEST_QUEUE_SIZE"},
		{"batch max missing", map[string]string{"APP_INGEST_BATCH_MAX_EVENTS": "-"}, "APP_INGEST_BATCH_MAX_EVENTS"},
		{"batch max below a request", map[string]string{"APP_INGEST_BATCH_MAX_EVENTS": "999"}, "at least 1000"},
		{"flush interval missing", map[string]string{"APP_INGEST_FLUSH_INTERVAL": "-"}, "APP_INGEST_FLUSH_INTERVAL"},
		{"flush interval zero", map[string]string{"APP_INGEST_FLUSH_INTERVAL": "0s"}, "APP_INGEST_FLUSH_INTERVAL"},
		{"commit wait not a duration", map[string]string{"APP_INGEST_COMMIT_WAIT": "2"}, "APP_INGEST_COMMIT_WAIT"},
		{"commit wait negative", map[string]string{"APP_INGEST_COMMIT_WAIT": "-1s"}, "APP_INGEST_COMMIT_WAIT"},
		{"write timeout missing", map[string]string{"APP_STORE_TIMEOUT": "-"}, "APP_STORE_TIMEOUT"},
		{"write timeout zero", map[string]string{"APP_STORE_TIMEOUT": "0"}, "APP_STORE_TIMEOUT"},
		{"past days above the cap", map[string]string{"APP_OCCURRED_AT_PAST_DAYS": "3651"}, "APP_OCCURRED_AT_PAST_DAYS"},
		{"past days overflowing a duration", map[string]string{"APP_OCCURRED_AT_PAST_DAYS": "2147483647"}, "APP_OCCURRED_AT_PAST_DAYS"},
		{"queue size above the cap", map[string]string{"APP_INGEST_QUEUE_SIZE": "100001"}, "APP_INGEST_QUEUE_SIZE"},
		{"body bytes above the cap", map[string]string{"APP_MAX_BODY_BYTES": "67108865"}, "APP_MAX_BODY_BYTES"},
		{"batch max above the cap", map[string]string{"APP_INGEST_BATCH_MAX_EVENTS": "100001"}, "APP_INGEST_BATCH_MAX_EVENTS"},
		{"flush interval equal to the commit wait", map[string]string{"APP_INGEST_FLUSH_INTERVAL": "2s", "APP_INGEST_COMMIT_WAIT": "2s"}, "APP_INGEST_FLUSH_INTERVAL must be shorter than APP_INGEST_COMMIT_WAIT"},
		{"shutdown timeout missing", map[string]string{"APP_SHUTDOWN_TIMEOUT": "-"}, "APP_SHUTDOWN_TIMEOUT"},
		{"shutdown timeout zero", map[string]string{"APP_SHUTDOWN_TIMEOUT": "0s"}, "APP_SHUTDOWN_TIMEOUT"},
		{"shutdown timeout below commit wait and store timeout", map[string]string{"APP_SHUTDOWN_TIMEOUT": "6s"}, "APP_SHUTDOWN_TIMEOUT must be at least"},
		{"drain delay missing", map[string]string{"APP_SHUTDOWN_DRAIN_DELAY": "-"}, "APP_SHUTDOWN_DRAIN_DELAY"},
		{"drain delay negative", map[string]string{"APP_SHUTDOWN_DRAIN_DELAY": "-1s"}, "APP_SHUTDOWN_DRAIN_DELAY"},
		{"drain delay not a duration", map[string]string{"APP_SHUTDOWN_DRAIN_DELAY": "soon"}, "APP_SHUTDOWN_DRAIN_DELAY"},
		{"flush interval above the commit wait", map[string]string{"APP_INGEST_FLUSH_INTERVAL": "3s"}, "APP_INGEST_FLUSH_INTERVAL must be shorter than APP_INGEST_COMMIT_WAIT"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(env(tt.env))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tt.want)
			}
		})
	}
}

func TestLoadAcceptsTheUpperBounds(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"APP_OCCURRED_AT_PAST_DAYS":   "3650",
		"APP_INGEST_QUEUE_SIZE":       "100000",
		"APP_MAX_BODY_BYTES":          "67108864",
		"APP_INGEST_BATCH_MAX_EVENTS": "100000",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OccurredAtPast != 3650*24*time.Hour || cfg.Ingest.QueueSize != 100000 ||
		cfg.MaxBodyBytes != 64<<20 || cfg.Ingest.BatchMaxEvents != 100000 {
		t.Errorf("unexpected config: %+v", cfg)
	}
}

// A commit wait shorter than the store write timeout is allowed on purpose: the
// client gets 503 early while the write may still land (at-least-once).
func TestLoadAllowsCommitWaitShorterThanWriteTimeout(t *testing.T) {
	if _, err := Load(env(map[string]string{"APP_INGEST_COMMIT_WAIT": "1s", "APP_STORE_TIMEOUT": "30s", "APP_SHUTDOWN_TIMEOUT": "31s"})); err != nil {
		t.Fatal(err)
	}
}

func TestLoadReportsEveryProblem(t *testing.T) {
	_, err := Load(env(map[string]string{"DATABASE_URL": "-", "APP_MAX_BODY_BYTES": "x"}))
	if err == nil || !strings.Contains(err.Error(), "DATABASE_URL") || !strings.Contains(err.Error(), "APP_MAX_BODY_BYTES") {
		t.Fatalf("err = %v, want both problems", err)
	}
}

func TestLoadErrorNeverContainsTokens(t *testing.T) {
	_, err := Load(env(map[string]string{"METERING_API_TOKENS": "secret-short"}))
	if err == nil || strings.Contains(err.Error(), "secret-short") {
		t.Fatalf("err = %v, must not echo the token", err)
	}
}
