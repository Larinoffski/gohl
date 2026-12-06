# 0043. The single writer has its own connection pool

## Status

Accepted

## Date

2026-11-28

## Context

Batch writes (ADR 0029) and usage reads (`GET /v1/usage`) used one `pgxpool` of the default size (`max(4, NumCPU)` connections). A usage read has no concurrency limit, so a burst of reads queues on the pool, and the writer waits for a connection behind all of them. Every ingest request of the batch waits with it, up to `APP_INGEST_COMMIT_WAIT`, and gets `503 commit_timeout`: read load turns into ingest failures. A test that holds every connection of the pool made the batch write fail on its deadline without touching the database.

## Decision

- `store.Open` opens two pools on the same `DATABASE_URL`: a read pool of the default size (or `pool_max_conns` of the URL) for `Usage` and `Ping`, and a write pool of one connection for `WriteBatch`. One connection, because there is one writer.
- The pool size is not a new setting: nothing measured needs it yet. Stage 6 revisits it if several writers are introduced.
- `/readyz` pings on the read pool, so a probe never waits behind a batch. Readiness therefore reflects the read path, and a burst of usage reads can delay the ping. A broken write path shows up as `store_unavailable` answers and `metering_ingest_batches_total{result="failed"}`, not in `/readyz`.
- Startup checks both pools (`Store.Verify`): it pings the read pool, then acquires the write connection and pings it, and the service does not start when either fails.

## Alternatives considered

- One pool with a reserved connection held by the writer: the writer must detect a broken connection and re-acquire it itself, which the pool already does.
- A concurrency limit on usage reads: protects the writer only indirectly and adds a setting.
- A configurable pool size: an option without a measured use.

## Consequences

Read load can no longer delay commits; it only slows reads. The service holds one more database connection per instance. A write pool of one connection means a write waits only for the previous write, which the single writer already serialises.
