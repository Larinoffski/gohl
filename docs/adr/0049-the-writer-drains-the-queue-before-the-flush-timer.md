# 0049. The writer drains the queue before the flush timer

## Status

Accepted

## Date

2026-12-01

## Context

The writer of the group commit ([ADR 0029](0029-respond-after-durable-commit.md)) closes a batch when the next request would exceed `APP_INGEST_BATCH_MAX_EVENTS` or when `APP_INGEST_FLUSH_INTERVAL` has passed since the first request of the batch was queued. The interval is counted from queueing, so that a request does not wait longer than the interval in total.

Under backlog the first request of the next batch has waited in the queue longer than the interval, so the timer of the batch is created already expired. The writer then waited in one `select` on the queue and on the timer; both were ready, and Go chooses among ready cases at random. A batch took on average two requests before the timer won. The baseline `single` run (`docs/performance.md`) showed exactly that: queue full (256 of 256), about two events per batch, CPU of the service and of Postgres under 20%, throughput capped at about 1100–1200 events per second. The service was bound by the number of commits, which is what group commit exists to avoid.

## Decision

While collecting a batch, the writer first takes a request that is already in the queue without waiting; only when the queue is empty does it wait on the queue and the timer. A batch is therefore closed by the timer only when nothing is waiting, by size otherwise. Under backlog a batch takes everything queued, up to `APP_INGEST_BATCH_MAX_EVENTS`.

With an empty queue (a trickle of requests) nothing changes: the batch waits for the timer as before. Under backlog the first request of a batch is already older than the interval, so its total wait is bounded not by the interval but by the batches ahead of it, each bounded by `APP_INGEST_BATCH_MAX_EVENTS` and its write time, and in the end by `APP_INGEST_COMMIT_WAIT`.

## Alternatives considered

- Count the interval from the moment the writer starts the batch, not from queueing: the timer is never expired at creation, but every batch under backlog waits the full interval even though its requests are already late, adding latency for nothing.
- A larger `APP_INGEST_FLUSH_INTERVAL`: does not help, the timer is expired anyway under backlog.
- Several writers: more commits in parallel, but the order of rows within a tenant and the single-writer reasoning of ADR 0029 are lost; the commit count was the problem, not the lack of parallelism.

## Consequences

- Under backlog batches grow to the available requests and the commit count drops; the before/after numbers are in `docs/performance.md`.
- A sustained backlog yields large batches; their write duration grows, bounded by `APP_INGEST_BATCH_MAX_EVENTS` and `APP_STORE_TIMEOUT`.
- `internal/ingest` has a test for it: `TestBacklogIsTakenIntoOneBatch`.
