// Package config reads the service settings from environment variables (ADR 0016).
// Every variable is required; a missing or invalid one fails startup (ADR 0015).
package config

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Environment variable names.
const (
	EnvListenAddr      = "APP_LISTEN_ADDR"
	EnvDatabaseURL     = "DATABASE_URL"
	EnvAPITokens       = "METERING_API_TOKENS" //nolint:gosec // a variable name, not a credential
	EnvMaxBodyBytes    = "APP_MAX_BODY_BYTES"
	EnvOccurredFuture  = "APP_OCCURRED_AT_FUTURE"
	EnvOccurredPastDay = "APP_OCCURRED_AT_PAST_DAYS"
)

// MinTokenLength is the minimum length of an application token.
const MinTokenLength = 32

// Config holds the validated settings.
type Config struct {
	ListenAddr  string
	DatabaseURL string
	// APITokens are the accepted application bearer tokens (ADR 0032). Never log them.
	APITokens []string
	// MaxBodyBytes limits the request body of POST /v1/events.
	MaxBodyBytes int64
	// OccurredAtFuture and OccurredAtPast bound occurred_at relative to the server clock.
	OccurredAtFuture time.Duration
	OccurredAtPast   time.Duration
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

	if n, err := positiveInt(getenv(EnvMaxBodyBytes)); err != nil {
		fail("%s: %w", EnvMaxBodyBytes, err)
	} else {
		cfg.MaxBodyBytes = n
	}

	if d, err := time.ParseDuration(getenv(EnvOccurredFuture)); err != nil || d <= 0 {
		fail("%s must be a positive duration such as 5m", EnvOccurredFuture)
	} else {
		cfg.OccurredAtFuture = d
	}

	if days, err := positiveInt(getenv(EnvOccurredPastDay)); err != nil {
		fail("%s: %w", EnvOccurredPastDay, err)
	} else {
		cfg.OccurredAtPast = time.Duration(days) * 24 * time.Hour
	}

	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return cfg, nil
}

func positiveInt(s string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || n > 1<<31 {
		return 0, errors.New("must be a positive integer")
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
