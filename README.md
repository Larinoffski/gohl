# metering

A usage-metering service in Go: it ingests usage events and serves per-tenant usage summaries. PostgreSQL is the only store.

At this stage the service ingests events (`POST /v1/events`, answered after the commit), serves usage by hour, day and month (`GET /v1/usage`) and answers `GET /healthz`; readiness comes next.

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

The contract is [api/openapi.yaml](api/openapi.yaml) (OpenAPI 3.1): the single source of truth for endpoints, limits, error codes and guarantees (ADR 0028). At this stage `POST /v1/events`, `GET /v1/usage` and `GET /healthz` are implemented; `/readyz` is designed, not built yet.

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
curl -i http://127.0.0.1:3200/readyz    # 200: ready; 503: database unreachable or shutting down
```

Retry on `503`, other `5xx` and timeouts with the same `event_id`s, honouring `Retry-After`; do not retry `400`, `401`, `413`, `415`.

## Project structure

```
api/openapi.yaml  the HTTP API contract
cmd/metering/     the binary: HTTP server, the `healthcheck` and `migrate` subcommands
internal/         config, httpapi (handlers, auth, validation), ingest (group commit), store (PostgreSQL)
migrations/       SQL migrations, embedded in the binary
redocly.yaml      OpenAPI lint rules for `make lint`
Dockerfile        targets: dev (toolchain, linters, host user) and prod (static binary, distroless, non-root)
compose.yaml      services app and postgres; compose.<env>.yaml overlays per environment
envs/             per-environment configuration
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
| `make test` | Migrate the test database, then `go test -race ./...` in the `test` environment (separate database), whatever `ENV` is |
| `make lint` | Redocly CLI on `api/openapi.yaml`, `gofmt` check, `go vet`, `golangci-lint`, `govulncheck` |
| `make fmt` | `gofmt -w .` |
| `make hooks` | Install `.githooks/pre-commit`, which runs `make lint` and `make test` |
| `make config ENV=<env>` | Validate the compose files; `staging` and `production` need `DATABASE_URL` and `METERING_API_TOKENS` in the shell |

Tests come first: write a failing test, then the code. `make lint` and `make test` must pass before a commit and in CI (ADR 0021).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

TBD
