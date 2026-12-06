// Package config reads the service settings from environment variables (ADR 0016).
// Every variable is required; a missing or invalid one fails startup (ADR 0015).
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"metering/internal/event"
	"metering/internal/ingest"
)

// Environment variable names.
const (
	EnvListenAddr      = "APP_LISTEN_ADDR"
	EnvInternalAddr    = "APP_INTERNAL_LISTEN_ADDR"
	EnvLogLevel        = "APP_LOG_LEVEL"
	EnvDatabaseURL     = "DATABASE_URL"
	EnvAPITokens       = "METERING_API_TOKENS" //nolint:gosec // a variable name, not a credential
	EnvMaxBodyBytes    = "APP_MAX_BODY_BYTES"
	EnvOccurredFuture  = "APP_OCCURRED_AT_FUTURE"
	EnvOccurredPastDay = "APP_OCCURRED_AT_PAST_DAYS"
	EnvQueueSize       = "APP_INGEST_QUEUE_SIZE"
	EnvBatchMaxEvents  = "APP_INGEST_BATCH_MAX_EVENTS"
	EnvFlushInterval   = "APP_INGEST_FLUSH_INTERVAL"
	EnvCommitWait      = "APP_INGEST_COMMIT_WAIT"
	EnvStoreTimeout    = "APP_STORE_TIMEOUT"
	EnvShutdownTimeout = "APP_SHUTDOWN_TIMEOUT"
	EnvDrainDelay      = "APP_SHUTDOWN_DRAIN_DELAY"
)

// MinTokenLength is the minimum length of an application token.
const MinTokenLength = 32

// Config holds the validated settings.
type Config struct {
	ListenAddr string
	// InternalListenAddr is the address of the internal server with /metrics and
	// pprof. It is never published (ADR 0038).
	InternalListenAddr string
	// LogLevel is the minimum level of the slog JSON log.
	LogLevel    slog.Level
	DatabaseURL string
	// APITokens are the accepted application bearer tokens (ADR 0032). Never log them.
	APITokens []string
	// MaxBodyBytes limits the request body of POST /v1/events.
	MaxBodyBytes int64
	// OccurredAtFuture and OccurredAtPast bound occurred_at relative to the server clock.
	OccurredAtFuture time.Duration
	OccurredAtPast   time.Duration
	// Ingest holds the queue, batch and timeout settings of the group commit.
	Ingest ingest.Config
	// ShutdownTimeout bounds the whole shutdown, from the signal to the exit (ADR 0041).
	ShutdownTimeout time.Duration
	// DrainDelay is how long the service keeps its listener open after the signal,
	// with /readyz answering 503, so that an orchestrator stops routing to it. May be 0.
	DrainDelay time.Duration
}

// Load reads and validates the settings through getenv (os.Getenv in production).
// It reports every problem at once; messages name variables, never values.
func Load(getenv func(string) string) (Config, error) {
	var (
		cfg  Config
		errs []error
	)
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	cfg.ListenAddr = getenv(EnvListenAddr)
	if cfg.ListenAddr == "" {
		fail("%s is required", EnvListenAddr)
	}

	cfg.InternalListenAddr = getenv(EnvInternalAddr)
	if _, _, err := net.SplitHostPort(cfg.InternalListenAddr); err != nil {
		fail("%s must be a host:port address such as :9090", EnvInternalAddr)
	} else if cfg.InternalListenAddr == cfg.ListenAddr {
		fail("%s must differ from %s", EnvInternalAddr, EnvListenAddr)
	}

	if level, ok := logLevels[getenv(EnvLogLevel)]; ok {
		cfg.LogLevel = level
	} else {
		fail("%s must be one of debug, info, warn, error", EnvLogLevel)
	}

	cfg.DatabaseURL = getenv(EnvDatabaseURL)
	if u, err := url.Parse(cfg.DatabaseURL); cfg.DatabaseURL == "" {
		fail("%s is required", EnvDatabaseURL)
	} else if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		fail("%s must be a postgres:// URL", EnvDatabaseURL)
	}

	tokens, err := parseTokens(getenv(EnvAPITokens))
	if err != nil {
		fail("%s: %w", EnvAPITokens, err)
	}
	cfg.APITokens = tokens

	if n, err := intUpTo(getenv(EnvMaxBodyBytes), maxBodyBytes); err != nil {
		fail("%s: %w", EnvMaxBodyBytes, err)
	} else {
		cfg.MaxBodyBytes = n
	}

	if d, err := time.ParseDuration(getenv(EnvOccurredFuture)); err != nil || d <= 0 {
		fail("%s must be a positive duration such as 5m", EnvOccurredFuture)
	} else {
		cfg.OccurredAtFuture = d
	}

	if days, err := intUpTo(getenv(EnvOccurredPastDay), maxPastDays); err != nil {
		fail("%s: %w", EnvOccurredPastDay, err)
	} else {
		cfg.OccurredAtPast = time.Duration(days) * 24 * time.Hour
	}

	if n, err := intUpTo(getenv(EnvQueueSize), maxQueueSize); err != nil {
		fail("%s: %w", EnvQueueSize, err)
	} else {
		cfg.Ingest.QueueSize = int(n)
	}

	// A request is never split across batches, so a batch must hold the largest request.
	if n, err := intUpTo(getenv(EnvBatchMaxEvents), maxBatchEvents); err != nil {
		fail("%s: %w", EnvBatchMaxEvents, err)
	} else if n < event.MaxPerRequest {
		fail("%s must be at least %d, the largest request", EnvBatchMaxEvents, event.MaxPerRequest)
	} else {
		cfg.Ingest.BatchMaxEvents = int(n)
	}

	for _, d := range []struct {
		name string
		dst  *time.Duration
	}{
		{EnvFlushInterval, &cfg.Ingest.FlushInterval},
		{EnvCommitWait, &cfg.Ingest.CommitWait},
		{EnvStoreTimeout, &cfg.Ingest.WriteTimeout},
	} {
		if v, err := time.ParseDuration(getenv(d.name)); err != nil || v <= 0 {
			fail("%s must be a positive duration such as 5ms or 2s", d.name)
		} else {
			*d.dst = v
		}
	}

	// A batch must be able to close by its timer before its requests give up waiting.
	// A commit wait shorter than the write timeout is allowed on purpose: the client
	// gets 503 commit_timeout early while the write may still land (at-least-once).
	if in := cfg.Ingest; in.FlushInterval > 0 && in.CommitWait > 0 && in.FlushInterval >= in.CommitWait {
		fail("%s must be shorter than %s", EnvFlushInterval, EnvCommitWait)
	}

	if d, err := time.ParseDuration(getenv(EnvShutdownTimeout)); err != nil || d <= 0 {
		fail("%s must be a positive duration such as 10s", EnvShutdownTimeout)
	} else {
		cfg.ShutdownTimeout = d
	}
	if d, err := time.ParseDuration(getenv(EnvDrainDelay)); err != nil || d < 0 {
		fail("%s must be a duration of 0s or more, such as 0s or 5s", EnvDrainDelay)
	} else {
		cfg.DrainDelay = d
	}
	// After the drain delay, the last in-flight request waits at most the commit wait
	// for its batch, and the batch being written then succeeds or fails within the
	// store timeout. A shorter deadline would cut off requests that can still get 200.
	if in := cfg.Ingest; cfg.ShutdownTimeout > 0 && in.CommitWait > 0 && in.WriteTimeout > 0 &&
		cfg.ShutdownTimeout < cfg.DrainDelay+in.CommitWait+in.WriteTimeout {
		fail("%s must be at least %s + %s + %s", EnvShutdownTimeout, EnvDrainDelay, EnvCommitWait, EnvStoreTimeout)
	}

	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return cfg, nil
}

// logLevels are the accepted values of APP_LOG_LEVEL.
var logLevels = map[string]slog.Level{
	"debug": slog.LevelDebug, "info": slog.LevelInfo, "warn": slog.LevelWarn, "error": slog.LevelError,
}

// Upper bounds of the integer settings: realistic limits that also keep
// derived values (a duration in days, allocations) from overflowing.
const (
	maxBodyBytes   = 64 << 20
	maxPastDays    = 3650
	maxQueueSize   = 100000
	maxBatchEvents = 100000
)

// intUpTo parses an integer within 1..limit.
func intUpTo(s string, limit int64) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || n > limit {
		return 0, fmt.Errorf("must be an integer from 1 to %d", limit)
	}
	return n, nil
}

func parseTokens(s string) ([]string, error) {
	var tokens []string
	for _, t := range strings.Split(s, ",") {
		if t = strings.TrimSpace(t); t == "" {
			continue
		}
		if len(t) < MinTokenLength {
			return nil, fmt.Errorf("every token must be at least %d characters", MinTokenLength)
		}
		tokens = append(tokens, t)
	}
	if len(tokens) == 0 {
		return nil, errors.New("at least one token is required")
	}
	return tokens, nil
}
