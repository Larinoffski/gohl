# Performance

How `metering` was measured, how to reproduce it, and what the numbers say. The decision behind the setup is [ADR 0048](adr/0048-k6-open-model-load-tests-against-the-prod-image.md).

Numbers from a laptop are relative, not absolute: they compare scenarios and code versions on one machine under stated limits, and say nothing about a server. The method and the bottleneck matter more than the figures.

Status: the rig is built and smoke-tested; the baseline tables below are filled from full runs and are marked where still empty.

## Environment

Measured on the developer's laptop; the values are from `sysctl`, `sw_vers` and `docker info`.

| | |
|---|---|
| Machine | Apple M4 Pro, 12 cores (12 physical), 48 GiB RAM |
| OS | macOS 27.2.1 |
| Docker | OrbStack, server 29.8.2, Compose 5.5.0, linux/arm64 VM with 12 CPUs and 15.66 GiB memory |
| k6 | `grafana/k6:2.4.0` (v2.4.0, go1.27.3), the latest stable release at the time of writing |
| PostgreSQL | `postgres:18.7-alpine3.24`, default settings (`shared_buffers` 128 MB, `fsync` on, `synchronous_commit` on) |
| Service | the `prod` image: Go 1.27.4, static binary on distroless, settings of `envs/load.env` |

Other containers of the developer (other projects) were running on the same Docker VM during the runs; they were idle but are a source of noise. Close them for cleaner numbers.

## Container limits

Set in `envs/load.env`, applied by `compose.load.yaml`.

| Container | CPUs | Memory | Why |
|---|---|---|---|
| `app` | 2 | 512 MiB | Two cores are enough to saturate a single-writer service while leaving the VM room; memory is far above the observed need (about 20 MiB at idle), so a leak would show before the limit. |
| `postgres` | 2 | 1 GiB | The same CPU as the service: the database must not be the unlimited party. Memory holds the default `shared_buffers` and the working set of a few minutes of events. |
| `k6` | 2 | 2 GiB | Generation of events (string building, hashing) costs CPU; two cores, and its CPU is recorded so that a saturated generator is visible. |
| `scraper` | 0.25 | 64 MiB | Scrapes `/metrics` every 2 s. |

Total 6.25 of 12 CPUs, leaving the other half for the VM, `docker stats` and the rest of the host. If k6 turns out to be the limit (its CPU near 200%), lower `LOAD_APP_CPUS` and `LOAD_POSTGRES_CPUS` in `envs/load.env` rather than chase higher rates, and say so with the results.

`docker stats` reports CPU in percent of one core: 200% is two cores, the limit of `app` and `postgres`.

Postgres data lives on a real named volume, not tmpfs: commits pay the real fsync and WAL cost of the Docker VM's disk. A tmpfs would make the database look faster than it is. The volume is removed before and after every scenario, so every run starts with empty tables.

## Methodology

- **Open model.** k6 `ramping-arrival-rate` starts requests at a given rate whether or not earlier ones finished. A closed loop of virtual users waits for each response, so a slow server receives fewer requests and its latency is under-reported (coordinated omission). With an arrival rate, queueing shows up as latency and as `dropped_iterations` when k6 has no free virtual user.
- **Steps to saturation.** Each step ramps for `LT_RAMP` s (default 5) and holds for `LT_HOLD` s (default 20). Statistics of a step are over requests started in its hold phase. The default rates are in `loadtest/single.js`, `batch.js`, `duplicates.js` and can be replaced with `LT_RATES=...`. Raise them if the report says "no step saturated".
- **Saturation** means the first step in which any of these holds: achieved rate below 97% of the offered rate (k6 dropped iterations or the service answered slower than it was asked), the share of non-`200` answers above `LT_MAX_ERROR_RATE` (0.1%), p99 of `200` answers above `LT_P99_MS` (500 ms). Supporting evidence from the service: queue depth approaching its capacity (`metering_ingest_queue_depth` over `metering_ingest_queue_capacity`), `503 overloaded` and `commit_timeout`, the flush duration, events per batch.
- **Two throughputs.** Requests per second and events per second (`events_accepted`, the sum of `accepted` of `200` answers) are both reported.
- **Outcomes.** A `503` with a contract code (`overloaded`, `commit_timeout`, `store_unavailable`, `shutting_down`) is a tracked outcome counted per code and per step, not a script error. Anything else (other statuses, a missing `Retry-After`, transport errors) fails the `unexpected` threshold.
- **Correctness under load.** After the run `lib.js` reads `GET /v1/usage` for every tenant and meter of the run and sums the stored events, and `loadtest/run.sh` counts the rows in SQL. Acknowledged events must be stored: exactly, when no request had an ambiguous outcome. A `503 commit_timeout` or `store_unavailable` may leave events stored (the commit can land after the answer), so the stored count must then lie between the acknowledged count and the acknowledged plus ambiguous count; the verdict says which case applied. In `duplicates` the stored count equals the unique `event_id`s. SQL also checks that `usage_hourly` agrees with `events`.
- **What is captured**, per run, in `loadtest/results/<scenario>-<timestamp>/`: `docker stats` samples of the containers (every ~2 s), the service series from `/metrics` (every 2 s: queue depth and capacity, events per batch, flush duration, failed batches, rejections by code, process CPU and memory, goroutines), the k6 JSON summary, and `summary.md` that joins them per step.

## Data shape

All parameters are environment variables (`loadtest/lib.js` documents them); `make load` passes every `LT_*` variable through.

| Parameter | Default | Meaning |
|---|---|---|
| `LT_TENANTS` | 10 | Tenants of the run, `<run id>-t<k>`, unique per run so the check sees only its own data |
| `LT_METERS` | 5 | Meters per tenant, `meter_0` .. `meter_4` |
| `LT_SPREAD_HOURS` | 6 | `occurred_at` is uniform over this many hours before the start of the run, inside the accepted window (31 days back, 5 minutes forward); events land in several `usage_hourly` buckets |
| `LT_BATCH` | 1 / 100 / 100 | Events per request in `single` / `batch` / `duplicates` |
| `LT_DUP_SHARE` | 0.2 | Share of events of a `duplicates` request that repeat an earlier `event_id` of the same tenant, at least `LT_DUP_LAG` (2000) slots back |
| `LT_RATES`, `LT_RAMP`, `LT_HOLD` | per scenario, 5, 20 | Request rates of the steps, ramp and hold seconds |
| `LT_VUS`, `LT_MAX_VUS` | 200, 3000 | Pre-allocated and maximum virtual users |
| `LT_P95_MS`, `LT_P99_MS`, `LT_MAX_ERROR_RATE` | 200, 500, 0.001 | Thresholds |
| `LT_OUTAGE_RATE`, `LT_OUTAGE_DURATION` | 200, 120 | `outage`: requests per second and seconds |
| `LT_OUTAGE_PAUSE_AT`, `LT_OUTAGE_PAUSE_FOR` | 40, 30 | `outage`: seconds after the start of k6 when `postgres` is paused, and for how long |

Events are generated deterministically from their slot number: tenant, meter, quantity (1 to 10) and `occurred_at` depend only on it, so a duplicate is the same event again. `event_id` is a UUID v7 built in the script: the 48-bit millisecond timestamp is the event's `occurred_at`, then the version, hash bits and, in the last 48 bits, the slot number (unique, no random state). Requests carry the bearer token of the first entry of `METERING_API_TOKENS` of `envs/mock.env`.

Scenarios: `single` one event per request; `batch` 100 events per request; `duplicates` batches of 100 with a share of repeated ids; `outage` a steady rate (default 200 requests/s, well below saturation) while `postgres` is paused with `docker compose pause postgres` and resumed with `unpause` by `loadtest/run.sh` (not from inside k6). The `outage` report has four phases: `before`, `during` the pause, `recovery` (the first 10 s after the resume) and `after`; phase boundaries are the planned times, accurate to about a second.

## How to reproduce

```sh
make load SCENARIO=single       # one event per request, ramp to saturation
make load SCENARIO=batch        # 100 events per request
make load SCENARIO=duplicates   # 100 events per request, 20% repeats
make load SCENARIO=outage       # steady load, postgres paused and resumed
make load SCENARIO=all          # the four in sequence
```

Each scenario builds the `prod` image, starts a fresh stack, runs, and removes everything, the volume included; nothing is left running. It prints the k6 table and the verdict, and writes `loadtest/results/<scenario>-<timestamp>/summary.md` (start there), `summary.json` (k6), `docker-stats.csv`, `metrics.txt`, `verify-sql.txt`, `config.txt` (limits, versions, parameters). A short smoke run, for example:

```sh
LT_RATES=20,50 LT_RAMP=2 LT_HOLD=6 make load SCENARIO=single
```

To change limits edit `envs/load.env`. k6 exits with a failed threshold when the ramp saturates the service; the rig records that and does not treat it as an error.

### Profiling during a saturated run

The internal port is not published; reach it from a container on the compose project network `metering-load_default` while `make load` runs in another terminal (service `app`, container `metering-load-app-1`):

```sh
mkdir -p loadtest/results/profiles
docker run --rm --network metering-load_default -v "$PWD/loadtest/results/profiles:/out" curlimages/curl:latest \
  -s -o /out/cpu.pb.gz "http://app:9090/debug/pprof/profile?seconds=20"          # CPU; start it in a saturated step
docker run --rm --network metering-load_default -v "$PWD/loadtest/results/profiles:/out" curlimages/curl:latest \
  -s -o /out/heap.pb.gz "http://app:9090/debug/pprof/heap"
docker run --rm --network metering-load_default -v "$PWD/loadtest/results/profiles:/out" curlimages/curl:latest \
  -s -o /out/goroutine.txt "http://app:9090/debug/pprof/goroutine?debug=1"
docker run --rm -v "$PWD/loadtest/results/profiles:/out" golang:1.27.4-trixie go tool pprof -top /out/cpu.pb.gz
```

`mutex` and `block` profiles are empty unless the service calls `runtime.SetMutexProfileFraction` and `runtime.SetBlockProfileRate`; it does not today.

## Baseline

To be filled from full runs of `make load SCENARIO=...`; every number comes from a run.

### single (1 event per request)

_Placeholder: per-step table (offered req/s, achieved req/s and events/s, p50/p95/p99, outcomes by code, dropped iterations), saturation point, app and postgres CPU and memory at saturation._

### batch (100 events per request)

_Placeholder._

### duplicates (100 events per request, 20% repeats)

_Placeholder._

### outage (postgres paused and resumed)

_Placeholder: timeline of phases (before, during, recovery, after) with outcomes by code, queue depth, failed batches, app memory._

### What limits first

_Placeholder: the evidence (CPU of app, postgres and k6 per step, queue depth, flush duration, events per batch) and file paths of the runs._

## Bottleneck and fix (before/after)

_Placeholder for part B: the profile that found the bottleneck, the change, and the same scenario before and after._
