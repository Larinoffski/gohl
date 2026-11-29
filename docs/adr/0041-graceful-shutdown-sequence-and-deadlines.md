# 0041. Graceful shutdown: sequence and deadlines

## Status

Accepted

## Date

2026-11-29

## Context

A `200` means the events are committed (ADR 0029). A stop (deploy, scale-in, `docker stop`) must not turn an in-flight request into a reset after its batch was committed, must not cut off a request that can still get its `200`, and must end before the orchestrator sends SIGKILL. An orchestrator keeps routing to an instance for a while after it starts stopping.

## Decision

- SIGTERM or SIGINT starts the shutdown; a second signal exits at once with code 1.
- The sequence, in `shutdown()` of `cmd/metering/main.go`:
  1. set the shutting-down flag: `/readyz` answers `503 shutting_down` at once, and every new `/v1/*` request is answered `503 shutting_down` with `Retry-After: 1` and `Connection: close`, so that kept-alive clients reconnect elsewhere instead of getting a reset later;
  2. wait `APP_SHUTDOWN_DRAIN_DELAY` (may be `0s`) with the listener open, so that the orchestrator sees the probe and stops routing;
  3. close the listener and wait for in-flight requests (`http.Server.Shutdown`); the ingester keeps writing meanwhile, so every in-flight ingest request gets its real result;
  4. stop the ingester: what is still queued is committed (nobody waits for it any more);
  5. close the database pools;
  6. close the internal server last, so that the drain can be scraped (`metering_shutting_down` is 1).
- One deadline, `APP_SHUTDOWN_TIMEOUT`, counts from the signal and bounds the whole sequence. A step cut by it reports an error; the later steps do not wait. The exit code is 0 for a clean shutdown and 1 when the deadline was hit. One summary line is logged: `shutdown finished` with `duration_ms`, `clean` and `cause`.
- `APP_SHUTDOWN_TIMEOUT` must be at least `APP_SHUTDOWN_DRAIN_DELAY + APP_INGEST_COMMIT_WAIT + APP_STORE_TIMEOUT`: after the drain, the last in-flight request waits at most the commit wait for its batch, and the batch being written then succeeds or fails within the store timeout. A request that is still sending its body when the shutdown starts (up to the 10-second read timeout) is not covered; it has no `200`, and the client retries it.
- `stop_grace_period` of `app` in `compose.yaml` (25s) is above the largest `APP_SHUTDOWN_TIMEOUT` of `envs/` (20s).

## Alternatives considered

- Serve normally during the drain delay: more `200`s for clients that do not go through a balancer, but the brief requires that new requests are refused after SIGTERM, and a kept-alive client would keep using the stopping instance until the listener closes and then get a reset.
- Close the listener at once: clients that are still routed here get "connection refused" instead of a `503` they can act on.
- Separate deadlines per step: more settings, and their sum is what the orchestrator must allow anyway.

## Consequences

An acknowledged event is never lost on a stop, and every in-flight request gets its real answer within the deadline; requests arriving after the signal are retried by clients. A shutdown takes at least the drain delay. If the database hangs, the deadline is hit and the queued, unacknowledged requests are dropped with exit code 1; nothing acknowledged is among them.
