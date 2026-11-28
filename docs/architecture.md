# Architecture

Status: **partly implemented.** Implemented so far: the binary with `GET /healthz` and the `healthcheck` and `migrate` subcommands, the Docker images and the compose stack, the configuration, the migrations, and the ingest path `POST /v1/events` end to end (authentication, validation, the bounded queue, the group commit, the batch write). Everything else below is the design that later stages build; parts not built yet are marked *(designed)*. The HTTP contract is [api/openapi.yaml](../api/openapi.yaml).

## Context

`metering` records usage events (search requests, LLM tokens, jobs) sent by client applications and serves usage summaries per tenant, meter and period.

```
client applications (Rails, Laravel, Python demos)
   |  HTTP + bearer token, own retry queue (Sidekiq, Laravel queue)
   v
metering  ----------------->  PostgreSQL (the only store, ADR 0024)
   |
   +-- internal port: /metrics, pprof (not published)
```

- Clients are backend applications, not end users. A token identifies an application; `tenant_id` in the request is trusted (ADR 0032).
- Clients send from their own background queue with a timeout and retries, so a slow or failing `metering` never blocks their users. Together with responses after commit this gives at-least-once delivery end to end (ADR 0029).
- Export of aggregates to billing is out of scope (ADR 0035).

## Components

| Component | Package | Responsibility | State |
|---|---|---|---|
| HTTP server | `cmd/metering` | Listens, routes, server timeouts, `healthcheck` subcommand | implemented (`/healthz`, `POST /v1/events`) |
| Config | `internal/config` | Reads and validates environment variables at start (ADR 0016) | implemented |
| HTTP API | `internal/httpapi` | Authentication, body limit, JSON decoding, all-or-nothing validation, error envelope, `POST /v1/events` handler, `/readyz` | implemented; `GET /v1/usage` and `/readyz` *(designed)* |
| Ingest | `internal/ingest` | Bounded request queue, single writer, batch assembly by size or timer, group commit, result fan-out | implemented |
| Store | `internal/store` | pgx: batch write (implemented), usage read *(designed)* | partly implemented |
| Migrations | `migrations/`, `internal/migrate` | Tables `events`, `usage_hourly`; goose, embedded SQL, `metering migrate` (ADR 0037) | implemented |
| Metrics and pprof | internal port | Prometheus metrics without `tenant_id` labels, pprof | *(designed)* |

Tables:

- `events`: primary key `(tenant_id, event_id)` (ADR 0030); `subject_id`, `meter`, `quantity`, `occurred_at`, `received_at`.
- `usage_hourly`: primary key `(tenant_id, meter, bucket)`, `quantity`, `events`; `bucket` is the UTC hour (ADR 0031, ADR 0033).

## Data flow

### Ingest: `POST /v1/events`

```
request
  -> auth: bearer token, constant-time compare           401
  -> body limit (1 MiB), Content-Type, JSON decode       413 / 415 / 400 invalid_json
  -> validation, all or nothing                          400 validation_failed
  -> enqueue into the bounded queue                      503 overloaded if full
  -> wait for the batch result (with timeout)            503 commit_timeout
        |
        v
  single writer: collects whole requests into a batch until the size limit or the flush timer
        |
        v
  one transaction per batch:
    1. INSERT INTO events ... ON CONFLICT (tenant_id, event_id) DO NOTHING RETURNING ...
    2. sum the returned (actually inserted) rows per (tenant_id, meter, UTC hour)
    3. upsert usage_hourly: quantity += sum, events += count
    COMMIT
        |
        v
  every request of the batch is released:
    commit ok       -> 200 {"accepted": n}
    commit failed   -> 503 store_unavailable to every request of the batch
```

- A request is never split across batches; it is committed or failed as a whole. A batch closes when the next request would exceed `APP_INGEST_BATCH_MAX_EVENTS` (at least 1000, the largest request) or `APP_INGEST_FLUSH_INTERVAL` after its first request was queued.
- Duplicates are not inserted, so they never change `usage_hourly`. A repeat with a different payload keeps the first record.
- The queue is bounded (`APP_INGEST_QUEUE_SIZE` requests) and a full queue is answered at once, so memory does not grow when Postgres is slow or down (ADR 0034).
- A request waits for its batch at most `APP_INGEST_COMMIT_WAIT`, counted from queueing (`503 commit_timeout`). A request whose client goes away gets the same answer. Either way the events may still be committed, and the retry is deduplicated.
- The batch write runs with its own timeout (`APP_STORE_WRITE_TIMEOUT`), not with a request context: one client going away does not fail the other requests of its batch. A failed write is logged once per batch; the client gets the fixed `503 store_unavailable` text.
- The HTTP server's write timeout is the read timeout plus the commit wait plus a margin, so a request waiting for its commit is never cut off by the server.

### Read: `GET /v1/usage` *(designed)*

```
request -> auth -> parameter validation (UTC alignment, from < to, at most 1000 buckets)
        -> SELECT from usage_hourly for [from, to), grouped by hour, day or month in UTC
        -> 200, empty buckets omitted
```

### Shutdown

SIGTERM → `/readyz` answers `503` *(designed)* → new requests are refused (`503 shutting_down`) → in-flight requests wait for their commits → the writer stops → the pool closes. One overall deadline bounds the sequence. Confirmed events are already committed; unconfirmed ones are retried by clients.

Implemented so far: on SIGINT or SIGTERM the server stops accepting connections and waits for in-flight requests, then the ingester stops accepting (`ErrShuttingDown`), commits what is still queued, and the pool closes; one 10-second deadline covers it. The readiness probe and a test of shutdown under load are later work.

Decisions behind this design are recorded in [adr/](adr/).
