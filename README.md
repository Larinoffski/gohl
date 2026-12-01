# metering

A usage-metering service in Go: it ingests usage events and serves per-tenant usage summaries. PostgreSQL is the only store.

At this stage the service ingests events (`POST /v1/events`, answered after the commit), serves usage by hour, day and month (`GET /v1/usage`), answers the probes `GET /healthz` and `GET /readyz`, exposes Prometheus metrics and pprof on an internal port, shuts down gracefully on SIGTERM and answers `503` while the database is unavailable.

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

Environments and secrets: [envs/README.md](envs/README.md). `make help` lists all targets.

## API

The contract is [api/openapi.yaml](api/openapi.yaml) (OpenAPI 3.1): the single source of truth for endpoints, limits, error codes and guarantees (ADR 0028). `POST /v1/events`, `GET /v1/usage`, `GET /healthz` and `GET /readyz` are implemented.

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
2. the listener stays open for `APP_SHUTDOWN_DRAIN_DELAY` (`0s` in `local`/`test`, `5s` in `staging`/`production`) so that a load balancer stops routing;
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
compose.yaml      services app and postgres; compose.<env>.yaml overlays per environment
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
| `make build` | Build the app image (`dev` target for `local`/`test`, `prod` for `staging`/`production`) |
| `make up` / `make down` | Start the stack and wait until healthy (`local` also applies migrations) / stop it |
| `make migrate` | Apply database migrations for `ENV` (`metering migrate`, ADR 0037) |
| `make test` | Migrate the test database, then `go test -race ./...` in the `test` environment (separate database), whatever `ENV` is; includes the shutdown and database-outage tests, which run the service as a child process (about 20 s) |
| `make lint` | Redocly CLI on `api/openapi.yaml`, `gofmt` check, `go vet`, `golangci-lint`, `govulncheck` |
| `make fmt` | `gofmt -w .` |
| `make hooks` | Install `.githooks/pre-commit`, which runs `make lint` and `make test` |
| `make load SCENARIO=<name>` | k6 load test against the `prod` image in `ENV=load` (see Load testing); leaves nothing running |
| `make config ENV=<env>` | Validate the compose files; `staging` and `production` need `DATABASE_URL` and `METERING_API_TOKENS` in the shell |

Tests come first: write a failing test, then the code. `make lint` and `make test` must pass before a commit and in CI (ADR 0021).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

TBD
