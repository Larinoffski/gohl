# Performance

How `metering` was measured, how to reproduce it, and what the numbers say. The decision behind the setup is [ADR 0048](adr/0048-k6-open-model-load-tests-against-the-prod-image.md).

Numbers from a laptop are relative, not absolute: they compare scenarios and code versions on one machine under stated limits, and say nothing about a server. The method and the bottleneck matter more than the figures.

Status: baseline and before/after runs are filled in below; every number is from a named run.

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

Scenarios: `single` one event per request; `batch` 100 events per request; `duplicates` batches of 100 with a share of repeated ids; `outage` a steady rate (default 200 requests/s, well below saturation) while `postgres` is paused with `docker compose pause postgres` and resumed with `unpause` by `loadtest/run.sh` (not from inside k6). The `outage` report has four phases: `before`, `during` the pause, `recovery` (the first 10 s after the resume) and `after`; phase boundaries are the planned times, counted from just before the scraper and k6 containers start, so the real pause can land a few seconds later than planned; the actual times are in the run's `events.log`.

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

Every number below comes from a run whose directory is named; the directories are git-ignored and stay on the machine that ran them. The baseline is the code before [ADR 0049](adr/0049-the-writer-drains-the-queue-before-the-flush-timer.md); the same scenarios after it are in [Bottleneck and fix](#bottleneck-and-fix-beforeafter).

Statistics of a step are over its hold phase. "Events per batch" and "flush" are averages from `/metrics` over the step.

### single (1 event per request)

Run `single-20261130-005703`. First saturated step: s02 (2000 req/s offered), more than 0.1% of answers not `200`.

| Step | Offered req/s | Achieved req/s | Events/s accepted | `200` % | `overloaded` % | p50 / p95 / p99 ms | Queue max/avg (256) | Events per batch | Flush ms | CPU % app / postgres / k6 |
|---|---|---|---|---|---|---|---|---|---|---|
| s00 | 500 | 500 | 500 | 100.00 | 0.00 | 7.3 / 11.8 / 36.0 | 2 / 0.5 | 3 | 2.0 | 9 / 12 / 20 |
| s01 | 1000 | 1000 | 1000 | 100.00 | 0.00 | 7.7 / 46.0 / 101.0 | 7 / 2.5 | 5 | 2.1 | 13 / 15 / 32 |
| s02 | 2000 | 1995 | 1084 | 54.36 | 45.64 | 221.0 / 357.8 / 424.7 | 256 / 255.8 | 2 | 1.8 | 18 / 19 / 46 |
| s03 | 4000 | 3998 | 1201 | 30.03 | 69.97 | 201.7 / 310.3 / 356.0 | 256 / 255.5 | 2 | 1.7 | 28 / 21 / 78 |
| s07 | 16000 | 11959 | 894 | 7.47 | 92.53 | 270.5 / 479.8 / 662.2 | 256 / 255.0 | 2 | 2.2 | 58 / 19 / 186 |

The ceiling is about 1100–1200 events per second, with the queue full, two events per batch and every container far from its CPU limit. Steps s04–s06 (omitted) only add more `overloaded`. The SQL check: PASS within ambiguity (173 775 acknowledged, 174 614 stored, 839 events of `commit_timeout` answers).

### batch (100 events per request)

Run `batch-20261129-225355`. First saturated step: s06 (300 req/s offered), p99 above 500 ms.

| Step | Offered req/s | Achieved req/s | Events/s accepted | `200` % | `overloaded` % | p50 / p95 / p99 ms | Queue max/avg (256) | Events per batch | Flush ms | CPU % app / postgres / k6 |
|---|---|---|---|---|---|---|---|---|---|---|
| s03 | 100 | 100 | 10000 | 100.00 | 0.00 | 11.9 / 15.3 / 21.7 | 1 / 0.1 | 103 | 4.5 | 11 / 31 / 33 |
| s05 | 200 | 200 | 20005 | 100.00 | 0.00 | 11.5 / 21.9 / 36.0 | 2 / 0.5 | 174 | 5.6 | 17 / 52 / 55 |
| s06 | 300 | 300 | 29995 | 100.00 | 0.00 | 91.7 / 529.7 / 627.9 | 130 / 31.3 | 199 | 6.6 | 24 / 74 / 84 |
| s07 | 400 | 396 | 24975 | 63.03 | 36.97 | 994.9 / 1348.0 / 1650.0 | 256 / 248.6 | 195 | 7.8 | 28 / 70 / 108 |

SQL check: PASS exact (2 665 200 events). Under backlog the batch stays at about two requests (200 events), the same pattern as `single`.

### duplicates (100 events per request, 20% repeats)

Run `duplicates-20261201-014807`. First saturated step: s07 (400 req/s offered). Up to s06 (300 req/s, 30 020 events/s) every answer is `200`, p99 249.8 ms; at s07 34.79% `overloaded`, p99 1465.5 ms, queue 256/254.8, about 200 events per batch. The picture matches `batch`: repeats cost no more than new events (`ON CONFLICT DO NOTHING`). SQL check: PASS within ambiguity (2 152 914 acknowledged, 2 157 856 stored; the upper bound includes rejected requests, whose events a later repeat may store).

### outage (postgres paused and resumed)

Run `outage-20261201-015152`: 200 requests per second of one event, `postgres` paused at 40 s for 30 s (`docker compose pause`).

| Phase | Achieved req/s | `200` % | `overloaded` % | `commit_timeout` % | p99 of `200` ms | Queue max/avg (256) | Failed batches | App RSS MiB max |
|---|---|---|---|---|---|---|---|---|
| before | 197 | 100.00 | 0.00 | 0.00 | 14.1 | 25 / 1.4 | 0 | 23 |
| during | 198 | 1.41 | 94.14 | 4.44 | 12.2 | 256 / 228.0 | 6 | 32 |
| recovery (10 s) | 200 | 94.45 | 5.55 | 0.00 | 120.2 | 39 / 6.8 | 0 | 29 |
| after | 203 | 100.00 | 0.00 | 0.00 | 13.6 | 0 / 0.0 | 0 | 25 |

During the pause the queue fills within the first seconds and new requests get `503 overloaded` at once; the requests already queued wait their `APP_INGEST_COMMIT_WAIT` (2 s) and get `503 commit_timeout` (the `p99 all` of the phase is 2002.6 ms). Each batch write fails at `APP_STORE_TIMEOUT` (5 s): six failed batches over 30 s. No `store_unavailable` was answered, because the commit wait (2 s) ends before the store timeout (5 s). Memory stays flat (32 MiB at most). After the resume the service is back to 100% `200` within the recovery window. SQL check: PASS within ambiguity (17 973 acknowledged, 18 231 stored, upper bound 18 237): some `commit_timeout` events were committed later, as the contract allows. This run is of the code before ADR 0049; the change does not touch the outage path.

### What limits first

Before ADR 0049 the service was bound by the number of commits, not by CPU: in `single` the queue was full while `app` used under 30% and `postgres` about 20% of one core in the first saturated steps, with two events per batch and a flush of about 2 ms, which gives roughly 500 commits and 1000 events per second. `batch` saturated the same way at about 200 events per batch.

## Bottleneck and fix (before/after)

**Finding.** The metrics of the baseline already pointed at the writer (full queue, two events per batch, idle CPUs), so the cause was found by reading `internal/ingest/ingest.go` rather than with a CPU profile: the flush timer of a batch is counted from the queueing of its first request, so under backlog it is created already expired. The writer waited on the queue and the timer in one `select`; with both ready Go picks at random, so a batch took one more request about half of the time. A unit test (`TestBacklogIsTakenIntoOneBatch`) reproduced it: six queued requests went out as a batch of one.

**Change.** [ADR 0049](adr/0049-the-writer-drains-the-queue-before-the-flush-timer.md): the writer takes requests already in the queue without waiting and looks at the timer only when the queue is empty.

**single, before and after** (`single-20261130-005703` / `single-20261201-015612`):

| Step | Offered req/s | Events/s before | Events/s after | `200` % before / after | p99 ms before / after | Events per batch before / after | CPU % app / postgres / k6 after |
|---|---|---|---|---|---|---|---|
| s01 | 1000 | 1000 | 1000 | 100.00 / 100.00 | 101.0 / 15.5 | 5 / 7 | 19 / 20 / 52 |
| s02 | 2000 | 1084 | 2000 | 54.36 / 100.00 | 424.7 / 15.6 | 2 / 14 | 19 / 16 / 60 |
| s03 | 4000 | 1201 | 4000 | 30.03 / 100.00 | 356.0 / 16.0 | 2 / 27 | 20 / 17 / 72 |
| s05 | 8000 | 651 | 7973 | 8.32 / 100.00 | 825.6 / 19.8 | 2 / 52 | 32 / 25 / 114 |
| s06 | 12000 | 898 | 11655 | 7.59 / 99.65 | 538.3 / 31.8 | 2 / 71 | 45 / 32 / 176 |
| s07 | 16000 | 894 | 13027 | 7.47 / 98.22 | 662.2 / 60.6 | 2 / 82 | 46 / 36 / 180 |

After the change `single` holds 8000 events per second with every answer `200` and p99 under 20 ms, and first saturates at 12 000 offered (0.35% `overloaded`). At that point k6 is at about 180% of its 2 CPUs while `app` is under 50% and `postgres` under 40%: **the load generator is the limit now, not the service**, so 13 000 events per second is a lower bound of the ceiling on this machine. SQL check: PASS exact (1 124 215 events).

**batch, before and after** (`batch-20261129-225355` / `batch-20261201-020001`):

| Step | Offered req/s | Events/s before / after | `200` % before / after | p99 ms before / after | Events per batch before / after | Flush ms after | postgres CPU % avg/max after |
|---|---|---|---|---|---|---|---|
| s06 | 300 | 29995 / 30000 | 100.00 / 100.00 | 627.9 / 84.3 | 199 / 286 | 8.3 | 68 / 74 |
| s07 | 400 | 24975 / 34610 | 63.03 / 88.00 | 1650.0 / 1437.0 | 195 / 955 | 28.6 | 87 / 100 |

300 requests per second (30 000 events per second) no longer saturates; 400 still does, now with batches close to `APP_INGEST_BATCH_MAX_EVENTS` (1000) and a flush of about 29 ms, so throughput is bound by the write of one large batch at a time. SQL check: PASS exact (2 881 900 events).

**What would come next** (not done in the MVP): a load generator with more CPU or on another machine to find the real ceiling of `single`; for large batches, `COPY` into a staging table instead of a multi-row `INSERT`, measured the same way.
