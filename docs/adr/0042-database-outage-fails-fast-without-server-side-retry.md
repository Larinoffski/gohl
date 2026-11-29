# 0042. A database outage fails fast with `503`; failed batches are not retried by the service

## Status

Accepted

## Date

2026-11-29

## Context

PostgreSQL can refuse connections (restart, failover) or hang (network partition, a frozen or paused container). Requests wait for their commit (ADR 0029), so an outage holds requests, and a service that buffers or retries on its own grows memory and can answer `200` for events it has not written. The client already retries with the same `event_id`s (ADR 0030), and its queue is the durable place to wait.

## Decision

- Every database operation runs with `APP_STORE_TIMEOUT` as its deadline, connection acquisition included (the pgx pool returns to the caller on the deadline of the statement's context, also while it is still connecting). A hung write returns on that deadline: pgx closes the connection, the batch fails, and the writer takes the next batch.
- A failed batch is answered `503 store_unavailable` to every request in it and is never retried by the service. The only retry inside the store is the bounded retry of a deadlock or serialization failure within the same deadline (`store.withRetry`), which is a lock conflict, not an outage.
- Requests that wait past `APP_INGEST_COMMIT_WAIT` get `503 commit_timeout`; a full queue answers `503 overloaded` at once. All carry `Retry-After: 1`. Never `200` for an unwritten event, never `500`.
- `/readyz` answers `503 store_unavailable` while its ping fails, so an orchestrator stops routing; it recovers by itself.
- Recovery needs no restart: the pools open new connections once the database answers again.
- Tested with an in-test TCP proxy between the service and PostgreSQL (`cmd/metering/proxy_test.go`), which refuses connections or stops forwarding bytes; no Docker control from inside the test container.

## Alternatives considered

- Retry a failed batch inside the service: holds requests longer than their commit wait, and retries the same events the client will retry anyway.
- Buffer events in memory during the outage and answer `200`: loses acknowledged events on a crash (rejected in ADR 0029).
- A circuit breaker that rejects without trying the database: one more state to tune; the queue bound and the store timeout already bound the cost of trying.

## Consequences

Memory stays bounded by the queue capacity and the concurrency of waiting requests. A hung database costs each batch the store timeout, so most requests get `overloaded` quickly. After `commit_timeout` an event may still be committed (when the database answers late); the retry is deduplicated.
