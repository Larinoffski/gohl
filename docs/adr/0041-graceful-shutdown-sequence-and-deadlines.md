# 0041. Graceful shutdown: sequence under one deadline

## Status

Accepted

## Date

2026-11-29

## Context

A `200` means the events are committed (ADR 0029). A stop (deploy, scale-in, `docker stop`) must not turn an in-flight request into a reset after its batch was committed, must not cut off a request that can still get its `200`, and must end within a bounded time.

## Decision

- SIGTERM or SIGINT starts the shutdown.
- The sequence, in `shutdown()` of `cmd/metering/main.go`:
  1. set the shutting-down flag: `/readyz` and every new `/v1/*` request answer `503 shutting_down` (ADR 0044);
  2. wait `APP_SHUTDOWN_DRAIN_DELAY` with the listener open (ADR 0044);
  3. close the listener and wait for in-flight requests (`http.Server.Shutdown`); the ingester keeps writing meanwhile, so every in-flight ingest request gets its real result;
  4. stop the ingester: what is still queued is committed (nobody waits for it any more);
  5. close the database pools;
  6. close the internal server last, so that the drain can be scraped (`metering_shutting_down` is 1).
- One deadline, `APP_SHUTDOWN_TIMEOUT`, counts from the signal and bounds the whole sequence. A step cut by it reports an error; the later steps do not wait. The exit code and the summary line are in ADR 0045.
- `APP_SHUTDOWN_TIMEOUT` must be at least `APP_SHUTDOWN_DRAIN_DELAY + APP_INGEST_COMMIT_WAIT + APP_STORE_TIMEOUT`: after the drain, the last in-flight request waits at most the commit wait for its batch, and the batch being written then succeeds or fails within the store timeout. A request that is still sending its body when the shutdown starts (up to the 10-second read timeout) is not covered; it has no `200`, and the client retries it.
- The orchestrator's grace period must stay above `APP_SHUTDOWN_TIMEOUT` (ADR 0046).

## Alternatives considered

- Separate deadlines per step: more settings, and their sum is what the orchestrator must allow anyway.

## Consequences

An acknowledged event is never lost on a stop, and every in-flight request gets its real answer within the deadline; requests arriving after the signal are retried by clients. If the database hangs, the deadline is hit and the queued, unacknowledged requests are dropped with exit code 1; nothing acknowledged is among them.
