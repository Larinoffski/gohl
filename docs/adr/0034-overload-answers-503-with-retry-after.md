# 0034. Overload answers `503` with `Retry-After`, `429` reserved

## Status

Accepted

## Date

2026-11-28

## Context

With responses after commit (ADR 0029), a slow or stopped database backs requests up. Unbounded queues turn that into memory growth and eventually an OOM kill. The client needs a clear signal to back off and retry.

## Decision

- The ingest queue is bounded. When it is full, or a request's commit wait exceeds its timeout, or the database is unavailable, or the instance is shutting down, the service answers `503` on `/v1/*` with a `Retry-After` header in seconds. `/readyz` answers `503` without `Retry-After`: probes are polled by an orchestrator on its own schedule.
- The error code tells the cause: `overloaded`, `commit_timeout`, `store_unavailable`, `shutting_down`. Clients treat them alike: retry with the same body after `Retry-After`.
- `429` is not used in the MVP. It is reserved for future per-tenant limits, where the cause is the caller, not the service.

## Alternatives considered

- `429` for a full queue: tells the client it is sending too much, while the cause is service capacity shared by all tenants.
- Block the handler until there is room: hides overload and grows goroutines and memory.
- An unbounded queue: memory grows while the database is slow.

## Consequences

Memory stays bounded when Postgres is slow or down; this is checked by a test. One noisy tenant can cause `503` for everyone until per-tenant limits exist. After `commit_timeout` the events may already be stored; the retry is deduplicated (ADR 0030).
