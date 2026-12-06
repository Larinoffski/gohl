# 0038. Metrics and pprof on an internal port that is never published

## Status

Accepted

## Date

2026-11-28

## Context

Prometheus scrapes `/metrics`, and profiling needs `net/http/pprof`. Both reveal internals: queue depth, traffic per route, goroutine stacks, memory contents of a heap profile. They are unauthenticated by convention. The public port is published on the host and reachable by client applications, which hold only an application bearer token (ADR 0032).

## Decision

- A second HTTP server listens on its own address, `APP_INTERNAL_LISTEN_ADDR` (required, different from `APP_LISTEN_ADDR`), and serves `GET /metrics` and `/debug/pprof/`.
- No compose file publishes this port. It is reachable on the compose network only, through `docker compose exec` or a one-off container (README, `docs/prometheus.md`).
- The public mux has neither route; a request for them gets the usual `404 not_found` envelope. The pprof handlers are registered by name on the internal mux, never on `http.DefaultServeMux`.
- The internal server has no write timeout, because a CPU profile streams for its whole duration; it keeps the header read timeout.

## Alternatives considered

- `/metrics` on the public port behind the bearer token: Prometheus needs a credential, pprof would be reachable by every client application, and one mistake in routing exposes both.
- A path prefix that is blocked at a reverse proxy: depends on a proxy that this repository does not define.
- Metrics only, no pprof: the plan needs profiles under load (stage 6).

## Consequences

A network boundary replaces authentication, so the port must never be published in a deployment; the deployment platform has to keep it private. A scraper must run on the compose network. One more listener to start and stop.
