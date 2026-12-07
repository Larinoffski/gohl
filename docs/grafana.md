# Grafana

A dashboard of the `metering` metrics, and a local Prometheus and Grafana to look at it. The local stack exists in `ENV=local` only; the dashboard itself is an artifact of the service that any Grafana can import. The decision is [ADR 0053](adr/0053-prometheus-and-grafana-for-env-local-and-a-dashboard-as-an-artifact.md); the metrics are described in [prometheus.md](prometheus.md).

## Using it

1. Start the local stack:

   ```sh
   make up
   ```

2. Open http://127.0.0.1:3202. The `metering` dashboard is the home page; there is no login (anonymous, read-only). It refreshes every 5 s and shows the last 15 minutes, in UTC.
3. Send traffic, and the graphs fill within a scrape or two (5 s each):
   - by hand from Swagger UI at http://127.0.0.1:3201 ([swagger.md](swagger.md));
   - from the example clients, `make e2e` (a separate stack: it does not feed this Prometheus);
   - with a burst from the shell, for example 2000 single-event requests, 50 in parallel:

     ```sh
     T=mock-token-not-a-secret-0000000000000001
     seq 2000 | xargs -P 50 -I{} sh -c 'curl -s -o /dev/null http://127.0.0.1:3200/v1/events \
       -H "Authorization: Bearer '$T'" -H "Content-Type: application/json" \
       -d "{\"events\":[{\"event_id\":\"$(uuidgen | tr A-Z a-z)\",\"tenant_id\":\"demo\",\"meter\":\"api_calls\",\"quantity\":1,\"occurred_at\":\"$(date -u +%FT%TZ)\"}]}"'
     ```

`make down` stops everything; the Prometheus history is kept inside its container and is gone after that.

## The dashboard

`deploy/grafana/metering.json`. Probes (`/healthz`, `/readyz`) are excluded from the HTTP panels.

**Overview**

| Panel | Shows | Read it as |
|---|---|---|
| API requests/s | HTTP requests per second | the load the service receives |
| Events written/s | events actually inserted per second | the useful throughput; duplicates are not counted |
| Queue fill | ingest queue depth over its capacity | near 100% new requests get `503 overloaded` |
| 503 share | share of answers with status `503` | above 0.1% the service is saturated or the database is unhealthy |

**HTTP**

| Panel | Shows |
|---|---|
| Requests by status | requests per second by HTTP status |
| Rejections by error code | error answers per second by the error code of the contract (`overloaded`, `commit_timeout`, `store_unavailable`, `shutting_down`, `validation_failed`, `unauthorized`, …) |
| POST /v1/events latency | p50, p95, p99 of the request; a `200` is answered only after the batch is committed |
| GET /v1/usage latency | p50 and p99 of the request, p99 of the store read under it |

**Group commit**

| Panel | Shows | Read it as |
|---|---|---|
| Ingest queue | depth and capacity of the queue | depth climbing to capacity is the backlog the writer cannot drain |
| Batch size | average events and requests per flushed batch | grows with the backlog: the writer takes everything queued (ADR 0049) |
| Batch write duration | p50, p95, p99 of one batch transaction | grows with the batch size; bounded by `APP_STORE_TIMEOUT` |
| Batches by result | flushed batches per second, `ok` or `failed` | `failed` means the database errored or timed out |
| Events | received, written and duplicate events per second | received minus written are duplicates of an already stored `event_id` |

**Process**

| Panel | Shows |
|---|---|
| Memory | resident memory and Go heap in use |
| CPU | CPU time per second (1 = one core) |
| Goroutines and shutdown | goroutines; `metering_shutting_down` is 1 from the shutdown signal to the exit |

## How it works

```
app:9090/metrics ◄── scrape every 5 s ── prometheus ◄── PromQL ── grafana ──► 127.0.0.1:3202
 (internal port,                         (not published)          (dashboard and data source
  never published)                                                  provisioned from files)
```

- `prometheus`: the `prom/prometheus` image, pinned by tag and digest. Config: [docker/prometheus/prometheus.yml](../docker/prometheus/prometheus.yml), one job `metering`, target `app:9090`. Not published.
- `grafana`: the `grafana/grafana` image, pinned by tag and digest, published on `127.0.0.1:${GRAFANA_HOST_PORT}` (3202, set in `envs/local.env`). Provisioning from [docker/grafana/provisioning/](../docker/grafana/provisioning/): the Prometheus data source (default, read-only) and a file provider that loads `deploy/grafana/`. The dashboard cannot be changed or deleted from the UI: the file is the source.

## Using the dashboard elsewhere

Import `deploy/grafana/metering.json` into any Grafana (Dashboards → New → Import) and pick a Prometheus data source in the `Data source` variable. The Prometheus must scrape the internal port of the service (9090) with a job named `metering`: the process panels filter on `job="metering"`.

## Changing it

The dashboard JSON is the source. Edit it, then `make up` (Grafana re-reads the files) and check the panels. A metric renamed or removed in `internal/metrics` needs the same change here.

## What it is not

- Not in `test`, `load`, `staging`, `production` or `deploy/compose.include.yaml`.
- Not alerting: there are no alert rules yet.
- `make load` runs its own stack and records its own samples ([performance.md](performance.md)); it does not feed this Prometheus.

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| The page does not open | The stack is not running or port 3202 is taken: `make ps`; change `GRAFANA_HOST_PORT` in `envs/local.env` if needed. |
| "No data" on every panel | No traffic yet, or Prometheus cannot reach `app`: `docker exec metering-prometheus-1 wget -qO- http://127.0.0.1:9090/api/v1/targets` must show the target `up`. |
| Process panels empty, the others filled | The Prometheus job is not named `metering` (imported dashboard): rename the job or edit the `job` filter. |
