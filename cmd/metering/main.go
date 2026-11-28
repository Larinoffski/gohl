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
	"metering/internal/migrate"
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
	addr, err := listenAddr()
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           newMux(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	slog.Info("listening", "addr", addr)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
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
