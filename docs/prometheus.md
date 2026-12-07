# Prometheus metrics

This document explains where the metrics of `metering` are served, how they are produced inside the application, and how to use them. For the short version see the "Observability" section of [README.md](../README.md). The decisions behind it are [ADR 0038](adr/0038-metrics-and-pprof-on-an-internal-port.md) (internal port), [ADR 0039](adr/0039-prometheus-metrics-carry-no-tenant-label.md) (no tenant label) and [ADR 0040](adr/0040-json-slog-logs-with-a-request-id.md) (logs).

## Where metrics are served

A second HTTP server listens on `APP_INTERNAL_LISTEN_ADDR` (`:9090` in the environment files) and serves `GET /metrics` and `/debug/pprof/`. It is started in `serve()` (`cmd/metering/main.go`) next to the public server and wired by `newInternalHandler`. No compose file publishes the port, and the public mux (`newHandler`) has neither route: `GET /metrics` on the public port is the `404 not_found` envelope. Importing `net/http/pprof` registers handlers on `http.DefaultServeMux` as a side effect; no server of this service uses that mux, and the pprof handlers are registered by name on the internal mux.

The internal server has no write timeout: a CPU profile streams for its whole duration (30 seconds by default).

### Reaching `/metrics` locally

The port exists only on the compose network. With the local stack running (`make up`):

```sh
# In the dev image, which has curl:
docker exec metering-app-1 curl -s http://127.0.0.1:9090/metrics

# From a one-off container on the compose network (works with the distroless prod image too):
docker run --rm --network metering_default curlimages/curl:latest -s http://app:9090/metrics
```

`metering-app-1` is the container of the `app` service of the compose project `metering`; the network is `metering_default`.

### Scrape configuration

A Prometheus that runs on the compose network scrapes the service name and the internal port:

```yaml
scrape_configs:
  - job_name: metering
    scrape_interval: 15s
    static_configs:
      - targets: ['app:9090']
```

For example: `docker run --rm --network metering_default -p 127.0.0.1:9091:9090 -v "$PWD/prometheus.yml:/etc/prometheus/prometheus.yml:ro" prom/prometheus`. Only the published port belongs to Prometheus itself; the service port stays private.

### pprof

The dev image has the Go toolchain, so a profile is taken inside the container:

```sh
docker exec metering-app-1 go tool pprof -top http://127.0.0.1:9090/debug/pprof/heap
docker exec metering-app-1 go tool pprof -top "http://127.0.0.1:9090/debug/pprof/profile?seconds=10"   # CPU, under load
docker exec metering-app-1 curl -s "http://127.0.0.1:9090/debug/pprof/goroutine?debug=1"
```

The prod image has no toolchain: fetch the profile with the one-off `curl` container above (`-o cpu.pb.gz`) and open it on a machine that has Go.

## How the metrics are produced

The packages that do the work do not import Prometheus. `internal/metrics` owns the registry and consumes two small interfaces that the other packages already offer: hooks of the ingester and a record of every HTTP request. `internal/ingest` stays testable with fake time (`testing/synctest`) and a different monitoring system would touch only `internal/metrics`.

```
request
  httpapi.Observe             assigns the request id, starts the clock, puts a record into the context
  httpapi.EnvelopeRouting     stores the route pattern in the record               (routing.go)
  httpapi.Authenticate        401 -> an error envelope
  httpapi.IngestHandler       validation (400/413/415 envelopes); noteTenants(...); in.Submit
        |                     (handler.go)
        v
  ingest.Submit               full queue -> ErrOverloaded -> 503 overloaded
        |                     the queue length is read when Prometheus scrapes
        v
  ingest writer goroutine     collects whole requests into a batch (run)
        |
        v
  ingest.flush                times store.WriteBatch, then calls Hooks.OnBatch(BatchStats)
        |                     BatchStats: requests, events, inserted, duration, failed
        v
  store.WriteBatch            one SQL statement; returns the number of rows the INSERT inserted
        |
        v
  every request of the batch is released -> response
        |
  httpapi.Observe (deferred)  writes the log line and calls RequestInfo callback
                              -> metrics.ObserveRequest
```

How each value reaches the registry:

- **Events.** `store.WriteBatch` counts the rows its `INSERT ... ON CONFLICT DO NOTHING RETURNING` really inserted (`writeBatchSQL` ends with `SELECT count(*) FROM inserted`). `ingest.flush` puts that number into `BatchStats.Inserted`. `Metrics.IngestHooks` (`internal/metrics/metrics.go`) turns every committed batch into `received += events`, `written += inserted`, `duplicates += events - inserted`. They are counted per committed batch, not per HTTP request, so `received - written = duplicates` always holds, even when a client timed out and retried: the retried events are counted again, as duplicates. A failed batch (`BatchStats.Failed`) counts only in the batch metrics.
- **Queue.** `Metrics.ObserveQueue` registers two `GaugeFunc`s over `Ingester.QueueDepth` (the length of the channel) and `QueueCapacity`. They run when `/metrics` is scraped; nothing happens on the request path.
- **Batches.** `Hooks.OnBatch` observes the batch size in events and in requests, the duration of the write and the result.
- **HTTP.** `httpapi.Observe` wraps the response writer to learn the status, the body size and, through `reportError` in `writeEnvelope`, the error code of any error envelope. When the request is over it builds a `RequestInfo` and passes it to the log and to `Metrics.ObserveRequest`, which increments the request counter, observes the duration and, for an error envelope on a non-probe route, increments the rejection counter by code.
- **Usage read.** `Metrics.TimeUsage` wraps the store's usage reader in `newHandler`, so the database time is measured separately from the HTTP time.

### Why a dedicated registry and an internal listener

The registry is created by `metrics.New`, not the global default: tests build several apps in one process without registration collisions, and nothing gets registered by a dependency behind our back. It includes the Go runtime and process collectors (`go_*`, `process_*`). The listener is separate so that the credential-less endpoints (metrics, pprof) are not reachable by client applications; see ADR 0038.

## Metric reference

Labels come from small fixed sets. There is no `tenant_id` label and no other unbounded one (ADR 0039): per-tenant questions are answered from the request log, which carries `tenant_id`.

| Metric | Type | Labels | Meaning and what it answers |
|---|---|---|---|
| `metering_events_received_total` | counter | none | Events of committed batches, duplicates included. "How much traffic is committed?" |
| `metering_events_written_total` | counter | none | Events actually inserted. "How much usage was added to the database?" |
| `metering_events_duplicates_total` | counter | none | `received - written`: events skipped as already stored or repeated inside a batch. "Are clients retrying too much?" A rising ratio means timeouts or a client bug. |
| `metering_requests_rejected_total` | counter | `code`: one of the 13 error codes of the contract (`invalid_json`, `validation_failed`, `range_too_large`, `unauthorized`, `not_found`, `method_not_allowed`, `payload_too_large`, `unsupported_media_type`, `internal_error`, `overloaded`, `commit_timeout`, `store_unavailable`, `shutting_down`) | Requests answered with an error envelope. Every code has a series from start, at 0. Probes are not counted. "Why are requests failing?" `unauthorized` is a client with a wrong token; `overloaded` is the queue; `store_unavailable` is the database. |
| `metering_ingest_queue_depth` | gauge | none | Requests waiting in the ingest queue. |
| `metering_ingest_queue_capacity` | gauge | none | `APP_INGEST_QUEUE_SIZE`. Depth over capacity is the saturation: at 1 the next request is `503 overloaded`. |
| `metering_ingest_batch_events` | histogram | none | Events per flushed batch (failed ones included). Shows whether group commit batches at all: size 1 under load means the flush interval is too short or the writer is not the bottleneck. |
| `metering_ingest_batch_requests` | histogram | none | Requests per flushed batch. |
| `metering_ingest_flush_duration_seconds` | histogram | none | Duration of the batch write to the store, failed writes included. "Is the database slow?" This is the commit path that a request waits for. |
| `metering_ingest_batches_total` | counter | `result`: `ok`, `failed` | Flushed batches. A `failed` batch fails every request in it with `503 store_unavailable`. |
| `metering_http_requests_total` | counter | `route`, `method`, `code` | Requests. `route` is the mux pattern without the method (`/v1/events`, `/v1/usage`, `/healthz`, `/readyz`) or `unmatched` for 404 and 405, never the raw path. `method` is one of `GET POST PUT PATCH DELETE HEAD OPTIONS` or `other`. `code` is the HTTP status as a number (`0` for an aborted connection). The error ratio: `5..` over all. |
| `metering_http_request_duration_seconds` | histogram | `route`, `method`, `code` | Request duration as the client sees it from the server, including the wait for the commit. The same labels as the counter, so a fast `401` does not hide a slow `200`. |
| `metering_usage_read_duration_seconds` | histogram | none | Database time of a usage read, failed reads included. Separates a slow query from a slow request. |
| `metering_shutting_down` | gauge | none | 1 from the shutdown signal to the exit, else 0 (ADR 0041). The internal server closes last, so the drain is scrapable: `shutting_down` rejections and the queue going to 0 while this is 1 are a normal stop, not an incident. |
| `go_*`, `process_*` | various | | Standard Go runtime and process collectors: goroutines, GC, memory, file descriptors. |

### Buckets

Chosen in `internal/metrics/metrics.go`, where each list has a comment:

- `flush` and `usage read` (seconds): `0.5 ms` to `5 s`, finest between `0.5 ms` and `100 ms`. A batch closes after `APP_INGEST_FLUSH_INTERVAL` (5 ms) and a write to a local PostgreSQL takes a few milliseconds, so that is where the percentiles move. The tail up to `5 s` is the default `APP_STORE_TIMEOUT`; anything slower lands in `+Inf`, which is already a failure.
- `http request` (seconds): `1 ms` to `10 s`. An ingest request adds the flush interval, the body read and the validation to the write, and it may wait up to `APP_INGEST_COMMIT_WAIT` (2 s by default).
- `batch events`: `1, 5, 10, 50, 100, 250, 500, 1000`, then `2500 .. 10000`. `1000` is the largest request and the default batch maximum; the tail covers a raised `APP_INGEST_BATCH_MAX_EVENTS`.
- `batch requests`: powers of two up to `256`, the default queue size.

## Useful queries

The same metrics are on a ready dashboard: `deploy/grafana/metering.json`, served locally by Grafana at http://127.0.0.1:3202 after `make up` ([grafana.md](grafana.md)).

```promql
# Ingest rate, events per second
sum(rate(metering_events_received_total[5m]))

# Share of duplicates
rate(metering_events_duplicates_total[5m]) / rate(metering_events_received_total[5m])

# Rejected requests per second by reason
sum by (code) (rate(metering_requests_rejected_total[5m]))

# Queue saturation, 0..1
metering_ingest_queue_depth / metering_ingest_queue_capacity

# p99 of the batch write
histogram_quantile(0.99, sum by (le) (rate(metering_ingest_flush_duration_seconds_bucket[5m])))

# p99 of requests per route
histogram_quantile(0.99, sum by (le, route) (rate(metering_http_request_duration_seconds_bucket[5m])))

# Share of 5xx answers
sum(rate(metering_http_requests_total{code=~"5.."}[5m])) / sum(rate(metering_http_requests_total[5m]))

# Failed batches per second: the database is refusing or hanging (ADR 0042)
rate(metering_ingest_batches_total{result="failed"}[5m])

# Instances that are draining
sum(metering_shutting_down)
```

Store errors are counted by `metering_ingest_batches_total{result="failed"}` (writes) and `metering_requests_rejected_total{code="store_unavailable"}` (writes and usage reads, per request); no separate store error counter is needed.

Alerts and dashboards are not part of the MVP; the queries above are the starting points for them.
