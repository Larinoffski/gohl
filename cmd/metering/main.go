// Command metering is a usage-metering service.
//
// "metering" starts the HTTP server; "metering healthcheck" probes the running
// server and exits 0 (healthy) or 1, for container healthchecks in images
// without a shell or curl; "metering migrate" applies the embedded database
// migrations (ADR 0037) and exits.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"metering/internal/config"
	"metering/internal/httpapi"
	"metering/internal/ingest"
	"metering/internal/migrate"
	"metering/internal/store"
)

const listenAddrEnv = "APP_LISTEN_ADDR"

func main() {
	var err error
	switch {
	case len(os.Args) > 1 && os.Args[1] == "healthcheck":
		err = healthcheck()
	case len(os.Args) > 1 && os.Args[1] == "migrate":
		err = runMigrate()
	default:
		err = serve()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "metering:", err)
		os.Exit(1)
	}
}

func runMigrate() error {
	url := os.Getenv(config.EnvDatabaseURL)
	if url == "" {
		return fmt.Errorf("%s is required", config.EnvDatabaseURL)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := migrate.Up(ctx, url); err != nil {
		return err
	}
	slog.Info("migrations applied")
	return nil
}

func listenAddr() (string, error) {
	addr := os.Getenv(listenAddrEnv)
	if addr == "" {
		return "", fmt.Errorf("%s is required", listenAddrEnv)
	}
	return addr, nil
}

func serve() error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := st.Ping(pingCtx); err != nil {
		return fmt.Errorf("database is unreachable: %w", err)
	}

	in := ingest.New(st.WriteBatch, cfg.Ingest)
	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           newHandler(cfg, in, st.Usage),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		// Counted from the end of the headers: the body, the commit wait, the answer.
		WriteTimeout:   readTimeout + cfg.Ingest.CommitWait + answerMargin,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: maxHeaderBytes,
	}

	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	slog.Info("listening", "addr", cfg.ListenAddr)

	var serveErr error
	select {
	case serveErr = <-errc:
	case <-ctx.Done():
	}
	// Stop order: the server (in-flight requests wait for their commits), then the
	// ingester (flushes what is still queued), then the pool (deferred above), which
	// closes only after the writer has exited or its own deadline has passed.
	if serveErr == nil {
		serverCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		serveErr = srv.Shutdown(serverCtx)
		cancel()
		if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
			serveErr = errors.Join(serveErr, err)
		}
	}
	// The last batch may still be waiting for its timer and then for its write.
	flushCtx, cancel := context.WithTimeout(context.Background(), cfg.Ingest.CommitWait+cfg.Ingest.WriteTimeout)
	defer cancel()
	return errors.Join(serveErr, in.Shutdown(flushCtx))
}

// Server limits. The body of POST /v1/events is limited by APP_MAX_BODY_BYTES (1 MiB);
// readTimeout leaves a slow client enough time to send it.
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 10 * time.Second
	answerMargin      = 5 * time.Second
	maxHeaderBytes    = 16 << 10
	shutdownTimeout   = 10 * time.Second
)

// newHandler is the routed mux with 404 and 405 in the error envelope;
// /v1/* routes are authenticated. A usage read runs with the store timeout
// APP_STORE_WRITE_TIMEOUT: one database deadline for every statement the service issues.
func newHandler(cfg config.Config, in *ingest.Ingester, readUsage httpapi.UsageReader) http.Handler {
	auth := httpapi.Authenticate(cfg.APITokens)
	limits := httpapi.IngestLimits{
		MaxBodyBytes: cfg.MaxBodyBytes,
		Future:       cfg.OccurredAtFuture,
		Past:         cfg.OccurredAtPast,
	}
	mux := newMux()
	mux.Handle("POST /v1/events", auth(httpapi.IngestHandler(in, limits)))
	mux.Handle("GET /v1/usage", auth(httpapi.UsageHandler(readUsage, cfg.Ingest.WriteTimeout)))
	return httpapi.EnvelopeRouting(mux)
}

func newMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

func healthcheck() error {
	addr, err := listenAddr()
	if err != nil {
		return err
	}
	url, err := healthcheckURL(addr)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return checkHealth(ctx, url)
}

// healthcheckURL builds the loopback /healthz URL for a listen address.
func healthcheckURL(listen string) (string, error) {
	// The probe runs inside the container, so it targets loopback on the listen port.
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", err
	}
	return "http://" + net.JoinHostPort("127.0.0.1", port) + "/healthz", nil
}

// probeClient does not follow redirects: only a direct 200 counts as healthy.
var probeClient = &http.Client{
	Timeout: 3 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func checkHealth(ctx context.Context, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := probeClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz: status %d", resp.StatusCode)
	}
	return nil
}
