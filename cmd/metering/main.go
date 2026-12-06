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
	"net/http/pprof"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"metering/internal/config"
	"metering/internal/httpapi"
	"metering/internal/ingest"
	"metering/internal/logging"
	"metering/internal/metrics"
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
	logger := logging.New(os.Stdout, cfg.LogLevel)
	slog.SetDefault(logger)
	// The first signal starts the shutdown, a second one exits at once (ADR 0045).
	// Registered before anything starts, so an early signal is not lost.
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)

	startCtx, cancel := context.WithTimeout(context.Background(), startupPingTimeout)
	defer cancel()
	st, err := store.Open(startCtx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	if err := st.Verify(startCtx); err != nil {
		st.Close()
		return fmt.Errorf("database is unreachable: %w", err)
	}

	// shuttingDown is set when the shutdown starts: /readyz then answers 503 shutting_down
	// and new /v1/* requests get 503 shutting_down.
	shuttingDown := new(atomic.Bool)
	a := newApp(cfg, st, logger, shuttingDown)
	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           a.public,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		// Counted from the end of the headers: the body, the commit wait, the answer.
		WriteTimeout:   readTimeout + cfg.Ingest.CommitWait + answerMargin,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: maxHeaderBytes,
	}

	// The internal server has no write timeout: a CPU profile streams for its whole duration.
	internalSrv := &http.Server{
		Addr:              cfg.InternalListenAddr,
		Handler:           a.internal,
		ReadHeaderTimeout: readHeaderTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}

	errc := make(chan error, 1)
	internalErrc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	go func() { internalErrc <- internalSrv.ListenAndServe() }()
	slog.Info("listening", "addr", cfg.ListenAddr, "internal_addr", cfg.InternalListenAddr)

	var startErr error
	drain := cfg.DrainDelay
	cause := "signal"
	select {
	case sig := <-sigs:
		cause = sig.String()
	case err := <-errc:
		startErr = fmt.Errorf("server: %w", err)
	case err := <-internalErrc:
		startErr = fmt.Errorf("internal server: %w", err)
	}
	if startErr != nil {
		// Nobody routes to an instance that failed to serve: no readiness drain.
		cause, drain = "server error", 0
	}
	go func() {
		sig := <-sigs
		slog.Error("second signal, exiting at once", "signal", sig.String())
		os.Exit(1)
	}()
	return errors.Join(startErr, shutdown(cfg.ShutdownTimeout, drain, cause, shuttingDown, srv, internalSrv, a.ingester, st))
}

// shutdown is the stop sequence of ADR 0041, bounded by timeout from its start:
//  1. set shuttingDown: /readyz answers 503 at once, new /v1/* requests get 503 shutting_down;
//  2. wait drain, so that an orchestrator stops routing here;
//  3. close the listener and wait for in-flight requests (srv.Shutdown); the ingester keeps
//     writing, so every in-flight ingest request gets its real result;
//  4. stop the ingester: what is still queued is committed (nobody waits for it any more);
//  5. close the pools;
//  6. close the internal server last, so that the drain can be scraped.
//
// A step cut by the deadline is reported in the returned error; the later steps still run
// but do not wait. It logs one summary line.
func shutdown(timeout, drain time.Duration, cause string, shuttingDown *atomic.Bool,
	srv, internalSrv *http.Server, in *ingest.Ingester, st *store.Store) error {
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	shuttingDown.Store(true)
	slog.Info("shutdown started", "cause", cause, "drain_delay_ms", drain.Milliseconds(), "timeout_ms", timeout.Milliseconds())

	var errs []error
	select {
	case <-time.After(drain):
	case <-ctx.Done():
	}
	slog.Info("closing the listener, waiting for in-flight requests")
	if err := srv.Shutdown(ctx); err != nil {
		errs = append(errs, fmt.Errorf("in-flight requests: %w", err))
		_ = srv.Close()
	}
	if err := in.Shutdown(ctx); err != nil {
		errs = append(errs, fmt.Errorf("ingest queue: %w", err))
	}
	// Close waits for acquired connections, which a write stuck past the deadline still holds.
	closed := make(chan struct{})
	go func() { st.Close(); close(closed) }()
	select {
	case <-closed:
	case <-ctx.Done():
		errs = append(errs, fmt.Errorf("database pools: %w", ctx.Err()))
	}
	_ = internalSrv.Close()

	err := errors.Join(errs...)
	level := slog.LevelInfo
	if err != nil {
		level = slog.LevelError
	}
	slog.Log(context.Background(), level, "shutdown finished",
		"duration_ms", time.Since(start).Milliseconds(), "clean", err == nil, "cause", cause)
	return err
}

// Server limits. The body of POST /v1/events is limited by APP_MAX_BODY_BYTES (1 MiB);
// readTimeout leaves a slow client enough time to send it.
const (
	readHeaderTimeout  = 5 * time.Second
	readTimeout        = 10 * time.Second
	answerMargin       = 5 * time.Second
	maxHeaderBytes     = 16 << 10
	startupPingTimeout = 5 * time.Second
)

// app is the wired service: the public handler, the internal handler and what they share.
type app struct {
	public, internal http.Handler
	ingester         *ingest.Ingester
	metrics          *metrics.Metrics
}

// newApp wires the store, the ingester with its metrics, and both handlers.
// Whoever starts the shutdown sets shuttingDown, which /readyz reports.
func newApp(cfg config.Config, st *store.Store, logger *slog.Logger, shuttingDown *atomic.Bool) *app {
	m := metrics.New()
	in := ingest.NewWithHooks(st.WriteBatch, cfg.Ingest, m.IngestHooks())
	m.ObserveQueue(in.QueueDepth, in.QueueCapacity())
	m.ObserveShuttingDown(shuttingDown)
	obs := observability{Logger: logger, Metrics: m, Ping: st.Ping, ShuttingDown: shuttingDown}
	return &app{
		public:   newHandler(cfg, in, st.Usage, obs),
		internal: newInternalHandler(m),
		ingester: in,
		metrics:  m,
	}
}

// observability is what the public handler reports to: the request log, the metrics
// and the readiness inputs.
type observability struct {
	Logger       *slog.Logger
	Metrics      *metrics.Metrics
	Ping         func(context.Context) error
	ShuttingDown *atomic.Bool
}

// readyPingTimeout bounds the database ping of /readyz: a probe must answer quickly.
const readyPingTimeout = 2 * time.Second

// newHandler is the routed mux with 404 and 405 in the error envelope;
// /v1/* routes are authenticated and refused once the shutdown has started. A usage read runs with the store timeout
// APP_STORE_TIMEOUT: one database deadline for every statement the service issues.
// The outermost middleware logs and measures every request. The mux holds no
// /metrics and no pprof: those live on the internal server only (ADR 0038).
func newHandler(cfg config.Config, in *ingest.Ingester, readUsage httpapi.UsageReader, obs observability) http.Handler {
	auth := httpapi.Authenticate(cfg.APITokens)
	refuse := httpapi.RefuseWhenShuttingDown(obs.ShuttingDown)
	limits := httpapi.IngestLimits{
		MaxBodyBytes: cfg.MaxBodyBytes,
		Future:       cfg.OccurredAtFuture,
		Past:         cfg.OccurredAtPast,
	}
	mux := newMux()
	mux.Handle("GET /readyz", httpapi.ReadyzHandler(obs.Ping, obs.ShuttingDown, readyPingTimeout))
	mux.Handle("POST /v1/events", auth(refuse(httpapi.IngestHandler(in, limits))))
	mux.Handle("GET /v1/usage", auth(refuse(httpapi.UsageHandler(obs.Metrics.TimeUsage(readUsage), cfg.Ingest.WriteTimeout))))
	return httpapi.Observe(obs.Logger, obs.Metrics.ObserveRequest)(httpapi.EnvelopeRouting(mux))
}

// newInternalHandler serves /metrics and pprof. Handlers are registered by name:
// importing net/http/pprof also registers on http.DefaultServeMux, which no server uses.
func newInternalHandler(m *metrics.Metrics) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", m.Handler())
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return mux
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
