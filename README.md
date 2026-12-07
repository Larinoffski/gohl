# metering

A usage-metering service in Go: it ingests usage events (search requests, LLM tokens, jobs) from client applications and serves per-tenant usage summaries by hour, day and month. PostgreSQL is the only store. Clients are backend applications that send from their own background queue; an end user never calls the service.

Besides the two endpoints, `POST /v1/events` and `GET /v1/usage`, the service answers the probes `GET /healthz` and `GET /readyz`, exposes Prometheus metrics and pprof on an internal port, shuts down gracefully on SIGTERM and answers `503` while the database is unavailable. Export of aggregates to billing is out of scope (ADR 0035).

## Guarantees

- **Response after the durable commit.** `200` is sent only after the events are committed to PostgreSQL; no stop, `kill -9` included, loses an acknowledged event (ADR 0029).
- **At-least-once, deduplicated.** A client retries with the same `event_id`; the service stores an event once per `(tenant_id, event_id)` and a duplicate changes no total (ADR 0030). The effect is exactly-once counting on top of at-least-once delivery.
- **Overload and outage are `503` with `Retry-After`.** A full queue, a late commit, an unavailable database and a shutdown answer `503` with a stable error code; never a `200` for an unwritten event (ADR 0034, ADR 0042).
- **A request is all or nothing:** one invalid event rejects the whole request with `400`.

The details and limits are in [api/openapi.yaml](api/openapi.yaml).

## How it works

```mermaid
flowchart LR
    A[Client application<br/>background queue] -- "POST /v1/events<br/>Bearer token, event_id" --> H[HTTP API<br/>auth, validation]
    H -- 503 overloaded if full --> Q[(bounded queue)]
    Q --> W[single writer<br/>group commit]
    W -- "one transaction per batch:<br/>events ON CONFLICT DO NOTHING,<br/>usage_hourly += inserted" --> P[(PostgreSQL)]
    W -- "released after COMMIT" --> H
    H -- "200 accepted, or 503 + Retry-After" --> A
    A2[Client / dashboard] -- "GET /v1/usage" --> H
    H -- "read usage_hourly" --> P
```

The client retries `503` and timeouts with the same `event_id`s. A single writer collects whole requests into a batch and commits it in one transaction, which keeps the commit count low under load. The design is in [docs/architecture.md](docs/architecture.md).

## Getting started

Prerequisites: Docker with Compose v2, `make`. Nothing else is installed on the host (ADR 0018).

```sh
cp envs/secrets.env.example envs/secrets/local.env   # optional: the template lists only overrides of the mock values
make build
make up                                              # starts app and postgres, waits until both are healthy
curl http://127.0.0.1:3200/healthz                   # 200
make down
```

The app is published on `127.0.0.1:3200` only; Postgres is not published.

To try the API in a browser, open Swagger UI at http://127.0.0.1:3201 (ENV=local only, ADR 0052): Authorize with a token of `METERING_API_TOKENS` from `envs/mock.env`, then "Try it out" on any operation; the requests go to the running app. Details: [docs/swagger.md](docs/swagger.md).

To watch the service, open Grafana at http://127.0.0.1:3202 (ENV=local only, ADR 0053): the `metering` dashboard of queue, batches, `503` by reason and latency, read-only, no login. Details: [docs/grafana.md](docs/grafana.md).

Environments and secrets: [envs/README.md](envs/README.md). `make help` lists all targets.

## Using it from another project

[deploy/compose.include.yaml](deploy/compose.include.yaml) is a Compose fragment that runs `metering` with its own Postgres. Its services and volume are prefixed `metering-` (`metering-app`, `metering-postgres`, `metering-migrate`, `metering-postgres-data`), it runs the image published to GHCR, applies the migrations with the one-shot `metering-migrate` before the app starts, and publishes no port (ADR 0050, ADR 0051). Include it from your own `compose.yaml`, from git at a release tag:

```yaml
include:
  - path: https://github.com/Larinoffski/gohl.git#v1.0.0:deploy/compose.include.yaml
    env_file: metering.env   # METERING_IMAGE, METERING_POSTGRES_PASSWORD and METERING_API_TOKENS
```

All three variables are required. `METERING_IMAGE` is the image of the same release, pinned by digest: `ghcr.io/larinoffski/gohl@sha256:...`; the `image` job of [.github/workflows/release.yml](.github/workflows/release.yml) prints it in its summary. Your containers reach the API at `http://metering-app:8080` with `Authorization: Bearer <one of METERING_API_TOKENS>`; add `ports:` to `metering-app` in your own file if you also need it on the host. The non-secret settings come from `envs/production.env` of the same tag.

A release is a tag `vX.Y.Z` (semantic versioning) on a commit of `main`: pushing it publishes the `prod` image for `linux/amd64` and `linux/arm64`; the workflow refuses a tag of another form or on a commit outside `main`. `v1.0.0` above stands for the release you use. The GHCR package is created private by the first release; make it public once in its settings on GitHub, or give the including project a token that can read it. Migrations only move forward, so an older image is not supported on a database a newer one has migrated.

Clients, without an SDK, for Ruby, PHP and Python are in [examples/clients/](examples/clients/): timeout, bounded retry on `5xx` with `Retry-After` or backoff, an `event_id` created at the moment of the business event. `make e2e` builds the `prod` image, starts the fragment with it, sends one event from each client in its official image, asserts that `GET /v1/usage` returns their sum, and removes everything it started.

## API

The contract is [api/openapi.yaml](api/openapi.yaml) (OpenAPI 3.1): the single source of truth for endpoints, limits, error codes and guarantees (ADR 0028). `POST /v1/events`, `GET /v1/usage`, `GET /healthz` and `GET /readyz` are implemented.

Documentation: [api/openapi.yaml](api/openapi.yaml) (the contract), [docs/architecture.md](docs/architecture.md), [docs/performance.md](docs/performance.md) (load-test method and numbers), [docs/prometheus.md](docs/prometheus.md) (metrics), [docs/swagger.md](docs/swagger.md) (Swagger UI, local), [docs/grafana.md](docs/grafana.md) (dashboard, local), [docs/adr/](docs/adr/) (decisions).

`/v1/*` needs `Authorization: Bearer <token>`; the token identifies the client application (ADR 0032). `$METERING_TOKEN` below is the application token configured for the service, see [envs/README.md](envs/README.md); with `make up` and no secrets file it is the first mock token in `envs/mock.env`.

Ingest events (1 to 1000 per request; `200` is sent after the events are committed):

```sh
curl -i -X POST http://127.0.0.1:3200/v1/events \
  -H "Authorization: Bearer $METERING_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"events":[{"event_id":"01936f2e-6b7a-7c3d-9a41-2f5e8b0c4d17","tenant_id":"acme","meter":"search_request","quantity":1,"occurred_at":"'"$(date -u +%FT%TZ)"'"}]}'
# 200 {"accepted":1}
```

Read usage (`from` inclusive, `to` exclusive, both on a UTC boundary of the granularity; `hour`, `day` or `month`; at most 1000 buckets; empty buckets are omitted):

```sh
curl -i -G http://127.0.0.1:3200/v1/usage \
  -H "Authorization: Bearer $METERING_TOKEN" \
  --data-urlencode tenant_id=acme --data-urlencode meter=search_request \
  --data-urlencode from=2026-11-01T00:00:00Z --data-urlencode to=2026-12-01T00:00:00Z \
  --data-urlencode granularity=day
# 200 {"tenant_id":"acme",...,"buckets":[{"start":"2026-11-28T00:00:00Z","quantity":1,"events":1}]}
```

A `+` in an offset must be sent as `%2B` (`--data-urlencode` does it); `Z` avoids the issue. `quantity` is an integer that may exceed 2^63: parse it with arbitrary-precision integers.

Probes, unauthenticated:

```sh
curl -i http://127.0.0.1:3200/healthz   # 200: the process is alive
curl -i http://127.0.0.1:3200/readyz    # 200: ready; 503: database unreachable or shutting down, without Retry-After
```

Every response carries `X-Request-Id`; a client may send its own (8 to 64 characters of `A-Z a-z 0-9 . _ -`).

Retry on `503`, other `5xx` and timeouts with the same `event_id`s, honouring `Retry-After`; do not retry `400`, `401`, `413`, `415`.

## Observability

Logs are JSON on stdout, one line per request with `request_id`, `method`, `route`, `status`, `duration_ms`, `bytes` and `tenant_id` when known; tokens, bodies and query strings are never logged. `APP_LOG_LEVEL` sets the level; `/healthz` and `/readyz` are logged at `debug` (ADR 0040).

Metrics and pprof are served by a separate internal server on `APP_INTERNAL_LISTEN_ADDR` (`:9090`), which no compose file publishes; the public port serves neither (ADR 0038). Reach it from inside the compose network:

```sh
docker exec metering-app-1 curl -s http://127.0.0.1:9090/metrics
docker run --rm --network metering_default curlimages/curl:latest -s http://app:9090/metrics
```

A Prometheus on the compose network scrapes the target `app:9090`. There is no `tenant_id` label (ADR 0039). The metrics, in brief:

| Metric | Meaning |
|---|---|
| `metering_events_received_total`, `_written_total`, `_duplicates_total` | Events of committed batches; actually inserted; the difference |
| `metering_requests_rejected_total{code}` | Error responses by the stable error code |
| `metering_ingest_queue_depth`, `metering_ingest_queue_capacity` | Queue length and its limit |
| `metering_ingest_batch_events`, `_batch_requests`, `_flush_duration_seconds`, `_batches_total{result}` | Group commit: batch sizes, write duration, ok or failed |
| `metering_http_requests_total`, `metering_http_request_duration_seconds` | By route pattern, method and status |
| `metering_usage_read_duration_seconds` | Database time of a usage read |
| `go_*`, `process_*` | Go runtime and process |

Take a profile of the running service (the dev image has the Go toolchain):

```sh
docker exec metering-app-1 go tool pprof -top "http://127.0.0.1:9090/debug/pprof/profile?seconds=10"   # CPU
docker exec metering-app-1 go tool pprof -top http://127.0.0.1:9090/debug/pprof/heap
```

The full reference, how the values are produced, the buckets and example queries: [docs/prometheus.md](docs/prometheus.md).

## Load testing

`make load SCENARIO=single|batch|duplicates|outage|all` runs k6 scenarios (open model, ramp to saturation; `outage` pauses Postgres) against the `prod` image with fixed CPU and memory limits and a dedicated database, then checks that the stored events equal the acknowledged ones. Results go to `loadtest/results/` (git-ignored); the method, limits, data shape, how to reproduce and the baseline are in [docs/performance.md](docs/performance.md) (ADR 0048).

## Operations

**Stopping.** SIGTERM or SIGINT starts a graceful shutdown; `docker stop` and `make down` send SIGTERM (ADR 0041, ADR 0044, ADR 0045, ADR 0046):

1. `/readyz` answers `503 shutting_down` at once, new `/v1/*` requests get `503 shutting_down` with `Retry-After: 1` and `Connection: close`;
2. the listener stays open for `APP_SHUTDOWN_DRAIN_DELAY` (`0s` in `local`/`test`, `5s` in `envs/production.env`) so that a load balancer stops routing;
3. the listener closes and in-flight requests get their real answers; then the queue is flushed, the pools and the internal server close.

`APP_SHUTDOWN_TIMEOUT` (`10s` / `20s`) bounds all of it and must be at least drain delay + `APP_INGEST_COMMIT_WAIT` + `APP_STORE_TIMEOUT` (checked at start). The deadline is ADR 0041. The exit code is `0` for a clean shutdown and `1` if the deadline was hit; one line `shutdown finished` with `duration_ms` and `clean` is logged either way. A second signal exits at once with `1`. `stop_grace_period` of `app` in `compose.yaml` is `25s`, above every `APP_SHUTDOWN_TIMEOUT`; keep it so when raising the timeout, and give an orchestrator the same margin. An acknowledged event is never lost on any stop, `kill -9` included: a `200` is sent only after the commit.

```sh
docker stop metering-app-1; docker inspect -f '{{.State.ExitCode}}' metering-app-1   # 0
docker logs metering-app-1 2>&1 | grep 'shutdown finished'
```

**Database outage.** Ingest answers `503 store_unavailable`, `commit_timeout` or `overloaded`, all with `Retry-After: 1`, and `/readyz` answers `503 store_unavailable`; memory stays bounded by the queue. Failed batches are not retried by the service: clients retry with the same `event_id`s. The service recovers by itself when the database is back (ADR 0042). `docker compose pause postgres` / `unpause` reproduces a hung database. Watch `metering_ingest_batches_total{result="failed"}`, `metering_requests_rejected_total{code}` and `metering_shutting_down` (see [docs/prometheus.md](docs/prometheus.md)); the details are in [docs/architecture.md](docs/architecture.md), "Shutdown" and "Failure modes".

## Project structure

```
api/openapi.yaml  the HTTP API contract
cmd/metering/     the binary: HTTP server, the `healthcheck` and `migrate` subcommands
internal/         config, httpapi (handlers, auth, validation, request log), ingest (group commit), store (PostgreSQL), metrics (Prometheus), logging (slog)
migrations/       SQL migrations, embedded in the binary
redocly.yaml      OpenAPI lint rules for `make lint`
Dockerfile        targets: dev (toolchain, linters, host user) and prod (static binary, distroless, non-root)
compose.yaml      services app and postgres; compose.<env>.yaml overlays for local, test and load
docker/swagger/   nginx config of the local Swagger UI proxy (ADR 0052)
docker/prometheus/, docker/grafana/  local Prometheus config and Grafana provisioning (ADR 0053)
deploy/grafana/   metering.json: the dashboard of the service, importable into any Grafana
deploy/           compose.include.yaml: the fragment other projects include (ADR 0050, ADR 0051)
examples/clients/ Ruby, PHP and Python clients, standard library only
scripts/          e2e.sh behind `make e2e`
envs/             per-environment configuration
loadtest/         k6 scenarios, `run.sh` and the result summariser behind `make load`; results in `loadtest/results/` (git-ignored)
compose.load.yaml overlay for ENV=load: limits, k6 and scraper services
docs/adr/         architecture decision records
.githooks/        pre-commit script installed by `make hooks`
```

## Development

All commands run in Docker through `make`:

| Target | What it does |
|---|---|
| `make build` | Build the app image (`dev` target for `local`/`test`, `prod` for `load`) |
| `make up` / `make down` | Start the stack and wait until healthy (`local` also applies migrations) / stop it |
| `make migrate` | Apply database migrations for `ENV` (`metering migrate`, ADR 0037) |
| `make test` | Migrate the test database, then `go test -race ./...` in the `test` environment (separate database), whatever `ENV` is; includes the shutdown and database-outage tests, which run the service as a child process (about 20 s) |
| `make lint` | Redocly CLI on `api/openapi.yaml`, `gofmt` check, `go vet`, `golangci-lint`, `govulncheck` |
| `make fmt` | `gofmt -w .` |
| `make hooks` | Install `.githooks/pre-commit`, which runs `make lint` and `make test` |
| `make load SCENARIO=<name>` | k6 load test against the `prod` image in `ENV=load` (see Load testing); leaves nothing running |
| `make e2e` | Start the include fragment, send an event from each example client in its official image, assert `GET /v1/usage`; leaves nothing running |
| `make config ENV=<env>` | Validate the compose files of `ENV` (`local`, `test` or `load`) and `deploy/compose.include.yaml` with dummy values (ADR 0054) |

Tests come first: write a failing test, then the code. `make lint` and `make test` must pass before a commit and in CI (ADR 0021).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

TBD
