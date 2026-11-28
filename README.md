# metering

A usage-metering service in Go: it ingests usage events and serves per-tenant usage summaries. PostgreSQL is the only store.

At this stage the service is an empty skeleton: it builds, runs and is checked in Docker and CI, and answers `GET /healthz`.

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

## Project structure

```
cmd/metering/     the binary: HTTP server and the `healthcheck` subcommand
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
| `make up` / `make down` | Start the stack and wait until healthy / stop it |
| `make test` | `go test -race ./...` in the `test` environment (separate database), whatever `ENV` is |
| `make lint` | `gofmt` check, `go vet`, `golangci-lint`, `govulncheck` |
| `make fmt` | `gofmt -w .` |
| `make hooks` | Install `.githooks/pre-commit`, which runs `make lint` and `make test` |
| `make config ENV=<env>` | Validate the compose files; `staging` and `production` need `DATABASE_URL` in the shell |

Tests come first: write a failing test, then the code. `make lint` and `make test` must pass before a commit and in CI (ADR 0021).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

TBD
