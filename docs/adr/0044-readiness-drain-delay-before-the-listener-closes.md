# 0044. A readiness drain delay precedes the listener close

## Status

Accepted

## Date

2026-11-29

## Context

An orchestrator keeps routing to an instance for a while after it starts stopping. The shutdown sequence and its deadline are in ADR 0041.

## Decision

- `APP_SHUTDOWN_DRAIN_DELAY` (a Go duration, `0s` allowed) is the wait between setting the shutting-down flag and closing the listener.
- During it the listener stays open: `/readyz` answers `503 shutting_down` and every new `/v1/*` request is answered `503 shutting_down` with `Retry-After: 1` and `Connection: close`, so that kept-alive clients reconnect elsewhere instead of getting a reset later.
- `local` and `test` use `0s` (no load balancer to wait for); `staging` and `production` use `5s`.
- A server error at start skips the delay: nobody routes to an instance that failed to serve.

## Alternatives considered

- Serve normally during the delay: more `200`s for clients that do not go through a balancer, but the brief requires that new requests are refused after SIGTERM, and a kept-alive client would keep using the stopping instance until the listener closes and then get a reset.
- Close the listener at once: clients that are still routed here get "connection refused" instead of a `503` they can act on.

## Consequences

A shutdown takes at least the drain delay, and `APP_SHUTDOWN_TIMEOUT` must cover it (ADR 0041). Compose's `stop_grace_period` must cover both (ADR 0046).
