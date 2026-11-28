# 0023. Go and the standard-library HTTP stack

## Status

Accepted

## Date

2026-11-28

## Context

The service accepts bursts of small usage events over HTTP, deduplicates and aggregates them in the database, and must be cheap to run and to explain. It has a handful of routes, no sessions and no templates.

## Decision

- The service is written in Go, the latest stable release, pinned to a concrete image tag in the `Dockerfile`.
- HTTP uses `net/http` with the Go 1.22+ method-and-path patterns of `http.ServeMux` (`GET /healthz`). No router and no web framework.
- Logging uses `log/slog`.
- A single static binary serves requests and also answers the `healthcheck` subcommand, so the `prod` image needs no shell or curl.
- Libraries are added only when the standard library has no equivalent (the database driver and the metrics client, in later stages).

## Alternatives considered

- A router or framework (chi, gin, echo): saves little for a handful of routes and adds a dependency to track.
- Another language (Ruby, PHP, Python, Java): slower to start, a larger image and a runtime to patch; the service has to show high throughput on little hardware.

## Consequences

Few dependencies and a small attack surface. Routing, middleware and request validation are written by hand and covered by the service's own tests.
