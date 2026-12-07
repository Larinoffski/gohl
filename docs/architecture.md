# Architecture

Status: **the MVP is implemented.** The binary serves `POST /v1/events` (authentication, validation, the bounded queue, the group commit, the batch write), `GET /v1/usage`, `GET /healthz` and `GET /readyz`, and has the `healthcheck` and `migrate` subcommands. Around it: the configuration, the migrations, metrics, logs and the internal port, the graceful shutdown, the behaviour under a database outage, load tests ([performance.md](performance.md)), the Compose fragment and the example clients (see "Deployment" below). Not built, and out of the MVP: export of aggregates to billing (ADR 0035). The HTTP contract is [api/openapi.yaml](../api/openapi.yaml).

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
| HTTP server | `cmd/metering` | Listens (public and internal), routes, server timeouts, wiring, `healthcheck` subcommand | implemented (`/healthz`, `/readyz`, `POST /v1/events`, `GET /v1/usage`) |
| Config | `internal/config` | Reads and validates environment variables at start (ADR 0016) | implemented |
| HTTP API | `internal/httpapi` | Authentication, body limit, JSON decoding, all-or-nothing validation, error envelope, `POST /v1/events` and `GET /v1/usage` handlers, `/readyz`, request id and request log | implemented |
| Ingest | `internal/ingest` | Bounded request queue, single writer, batch assembly by size or timer, group commit, result fan-out | implemented |
| Store | `internal/store` | pgx: batch write on a one-connection write pool, usage read and ping on a read pool (ADR 0043) | implemented |
| Migrations | `migrations/`, `internal/migrate` | Tables `events`, `usage_hourly`; goose, embedded SQL, `metering migrate` (ADR 0037) | implemented |
| Metrics | `internal/metrics` | Dedicated Prometheus registry; turns `ingest.Hooks` and `httpapi.RequestInfo` into metrics without `tenant_id` labels | implemented |
| Logging | `internal/logging` | `slog` JSON logger that adds the request id of the context to every line | implemented |
| Internal server | `cmd/metering` | `/metrics` and `/debug/pprof/` on `APP_INTERNAL_LISTEN_ADDR`, never published | implemented |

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
- Drain rule (ADR 0049): while collecting a batch the writer first takes a request that is already in the queue, without waiting; it waits on the queue and the flush timer only when the queue is empty. Under backlog a batch therefore takes everything queued up to the size limit, and the timer closes a batch only when nothing is waiting. Without the rule the expired timer raced the queue and a batch held about two requests, which capped throughput by the number of commits.
- The writer has its own one-connection pool, separate from the read pool used by `GET /v1/usage` and `/readyz` (ADR 0043), so heavy reads never delay a commit.
- Duplicates are not inserted, so they never change `usage_hourly`. A repeat with a different payload keeps the first record.
- The queue is bounded (`APP_INGEST_QUEUE_SIZE` requests) and a full queue is answered at once, so memory does not grow when Postgres is slow or down (ADR 0034).
- A request waits for its batch at most `APP_INGEST_COMMIT_WAIT`, counted from queueing (`503 commit_timeout`). A request whose client goes away gets the same answer. Either way the events may still be committed, and the retry is deduplicated.
- The batch write runs with its own timeout (`APP_STORE_TIMEOUT`, shared with the usage read), not with a request context: one client going away does not fail the other requests of its batch. A failed write is logged once per batch; the client gets the fixed `503 store_unavailable` text.
- The HTTP server's write timeout is the read timeout plus the commit wait plus a margin, so a request waiting for its commit is never cut off by the server.

### Read: `GET /v1/usage`

```
request -> auth                                                    401
        -> parameter validation (httpapi.ParseUsage)               400 validation_failed
             unknown parameter, required, repeated, format,
             UTC alignment, to after from
        -> bucket count of the range, at most 1000                 400 range_too_large
        -> SELECT from usage_hourly for [from, to), regrouped      503 store_unavailable
           by UTC hour, day or month
        -> 200, empty buckets omitted, ordered by start
```

- Validation is a pure function over the raw query string. `validation_failed` outranks `range_too_large`: the bucket count is checked only for otherwise valid parameters. `from` and `to` are converted to UTC; a literal `+` in an offset decodes to a space and is `invalid_format` (the client sends `%2B`). A query string that does not parse (bad percent-encoding, `;`) is one `invalid_format` detail on the field `query`, which the contract does not define.
- One statement, `store.Usage`: a range scan of the primary key `(tenant_id, meter, bucket)` of `usage_hourly`, grouped by `date_trunc(<unit>, bucket, 'UTC')` with the zone written out, so the session time zone never matters (ADR 0033). No further index is needed (`EXPLAIN` shows an index scan on `usage_hourly_pkey` with all four conditions as index conditions).
- `quantity` is `numeric` in the database and may exceed `int64`. It is selected as text and written into the JSON as an integer literal (`json.Number`), never through `float64`. `events` is `int64`.
- A read runs with the database deadline `APP_STORE_TIMEOUT`, the one deadline of every statement the service issues. A failed read is the fixed `503 store_unavailable` with `Retry-After`; the driver error goes only to the server log.

### Shutdown

Implemented in `shutdown()` of `cmd/metering/main.go` (ADR 0041; drain delay ADR 0044; exit codes and second signal ADR 0045). One deadline, `APP_SHUTDOWN_TIMEOUT`, counts from the first signal.

```
SIGTERM / SIGINT
  1. shutting-down flag set     /readyz -> 503 shutting_down (no Retry-After)
                                new /v1/* -> 503 shutting_down, Retry-After: 1, Connection: close
                                metering_shutting_down = 1
  2. APP_SHUTDOWN_DRAIN_DELAY   listener still open, so routed requests get a 503, not a reset
  3. http.Server.Shutdown       listener closed; in-flight requests finish; the ingester
                                keeps writing, so each gets its real answer (200 or 503)
  4. ingester Shutdown          queued requests nobody waits for any more are committed
  5. pools closed
  6. internal server closed     last, so the drain can be scraped
  -> log "shutdown finished" {duration_ms, clean, cause}; exit 0, or 1 if the deadline was hit
second signal at any point -> log "second signal, exiting at once"; exit 1
```

- **Guaranteed:** every event of a `200` is committed before the `200` is written, so no stop, clean, deadline-cut or `kill -9`, loses an acknowledged event (ADR 0029). A request whose handler started before the signal gets its real answer, provided the deadline is not hit. `APP_SHUTDOWN_TIMEOUT >= APP_SHUTDOWN_DRAIN_DELAY + APP_INGEST_COMMIT_WAIT + APP_STORE_TIMEOUT` is validated at start: after the drain, the last in-flight request waits at most the commit wait, and the batch being written ends within the store timeout.
- **Not guaranteed:** a request that is still sending its body when the shutdown starts (up to the 10-second read timeout) may be cut off when the deadline is hit. Requests queued but abandoned by their clients (they already got `503 commit_timeout`) are committed in step 4 if the database allows; if the deadline is hit first they are dropped. Neither has a `200`.
- **What a client does:** treat `503 shutting_down`, a connection refused and a reset alike: retry with the same body (the same `event_id`s), honouring `Retry-After` when present. A load balancer must take the instance out on `/readyz` `503` within `APP_SHUTDOWN_DRAIN_DELAY`.
- **Operations:** `stop_grace_period` of `app` in `compose.yaml` (25s) is above every `APP_SHUTDOWN_TIMEOUT` (`10s` in `local`/`test`, `20s` in `envs/production.env`, where the drain delay is `5s`; ADR 0046). An orchestrator's grace period must be likewise.
- **Tested** (`cmd/metering/shutdown_test.go`, `outage_test.go`), with the real `main()` in a child process: SIGTERM under concurrent load (every acknowledged event stored exactly once, `usage_hourly` equal to the stored events, events of `shutting_down` and `overloaded` answers absent, no answer outside `200` and the contract's `503`s, transport errors only after the drain, `/readyz` `503` observed before the port was refused, exit 0 within the deadline, clean summary line); an in-flight request whose commit is held across the listener close still gets `200`; a second signal exits at once; a hit deadline exits 1 with `clean: false`.

## Deployment

- One binary, one process, one Postgres. The `prod` image is a static binary on distroless, non-root; the `dev` image has the toolchain (ADR 0020).
- Two listeners: the public one (`APP_LISTEN_ADDR`, published on `127.0.0.1:3200` by the `local` overlay) and the internal one (`APP_INTERNAL_LISTEN_ADDR`, `/metrics` and pprof, never published, ADR 0038).
- Migrations are not applied on start: `metering migrate` runs as a separate step (ADR 0037), in the Compose fragment as the one-shot `metering-migrate` service the app waits for.
- [deploy/compose.include.yaml](../deploy/compose.include.yaml) runs the service with its own Postgres for another project to `include:` (ADR 0050). It runs the `prod` image that `.github/workflows/release.yml` publishes to GHCR on a release tag `vX.Y.Z` of `main`, and is included from git at the same tag (ADR 0051). `make e2e` (`scripts/e2e.sh`) tests it, with a locally built image, with the three clients of [examples/clients/](../examples/clients/) in their official images.
- There are no staging or production compose overlays: the environments of `make` are `local`, `test` and `load`, and production is the published image run through the fragment (ADR 0054).
- Sizing and the measured limits: [performance.md](performance.md).

## Failure modes

Implemented behaviour when PostgreSQL is unavailable (ADR 0042, ADR 0034; tests ADR 0047).

| Situation | Ingest answer | `/readyz` | Notes |
|---|---|---|---|
| Connections refused (restart, failover) | `503 store_unavailable` at once | `503 store_unavailable` | The batch fails on dial; nothing of it is written. |
| Database hangs (partition, paused container) | `503 commit_timeout` after `APP_INGEST_COMMIT_WAIT`, then `503 overloaded` once the queue is full | `503 store_unavailable` after the 2 s ping timeout | Each batch fails after `APP_STORE_TIMEOUT`; the writer takes the next one. |
| Slow database | `503 commit_timeout` for requests whose batch is late | 200 while the ping answers | The events may still commit; the retry is deduplicated. |
| Heavy usage reads | unaffected | unaffected | The writer has its own one-connection pool (ADR 0043); reads queue only among themselves. |

- `/readyz` pings the read pool only (ADR 0043): a broken write path shows up as `store_unavailable` answers and `metering_ingest_batches_total{result="failed"}`, not in `/readyz`. Startup verifies both pools and fails fast.
- Every `503` carries `Retry-After: 1`; there is never a `200` for an unwritten event and never a `500`.
- The service does not retry a failed batch; the client does. The only retry inside the store is the bounded deadlock / serialization retry within one store timeout.
- Memory is bounded by `APP_INGEST_QUEUE_SIZE` and by the number of requests waiting at most the commit wait; it does not grow with the length of the outage.
- Recovery needs no restart: the pools open new connections once the database answers.
- **Tested** through an in-test TCP proxy between the child process and PostgreSQL (`cmd/metering/proxy_test.go`), in both modes, under sustained load from 16 (refused) or 128 (hung) concurrent clients for 3 s: only contract `503`s, the queue depth metric never above the capacity, the heap of the service flat (the maximum of the second half within 16 MiB of the first half), `/readyz` `503 store_unavailable`, recovery without a restart, events of `store_unavailable` and `overloaded` answers not written before the client retried, and after the client retries every event stored exactly once with `usage_hourly` equal to the stored events. A hung write returns on the store deadline.
- Outside the test, `docker compose pause postgres` produces the hung mode and `docker compose stop postgres` makes connections fail at once, like the refused mode.

## Observability

- **Probes.** `/healthz` is liveness: 200 while the process runs. `/readyz` is readiness: 200 with an empty body when the shutting-down flag is not set and a database ping (2-second timeout) succeeds, else `503` with `shutting_down` or `store_unavailable`, without `Retry-After`. Neither needs a token.
- **Internal port.** A second server on `APP_INTERNAL_LISTEN_ADDR` serves `GET /metrics` and `/debug/pprof/`. No compose file publishes it, and the public mux serves neither (ADR 0038).
- **Metrics.** A dedicated Prometheus registry in `internal/metrics`. `internal/ingest` and `internal/httpapi` do not import Prometheus: the ingester calls `Hooks.OnBatch` with the statistics of every batch, including the number of inserted rows that `store.WriteBatch` reports, and `httpapi.Observe` reports a `RequestInfo` per request. No metric has a tenant label (ADR 0039). The metric list, the data flow, the buckets and example queries are in [prometheus.md](prometheus.md).
- **Logs.** `slog` JSON on stdout at `APP_LOG_LEVEL`, one line per request with the request id and, when known, the tenant; never tokens, bodies or query strings (ADR 0040). `X-Request-Id` is accepted only when it matches a strict pattern and is echoed in the response.

Decisions behind this design are recorded in [adr/](adr/).
