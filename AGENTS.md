# AGENTS.md

Guidance for AI coding agents (Claude Code, Codex, Cursor) and humans working in this repository.

## Overview

`metering` is a Go HTTP service that ingests usage events from client applications (`POST /v1/events`, bearer token per application, batches of 1 to 1000 events). It answers only after a durable commit (group commit: bounded queue, single writer), deduplicates events by `(tenant_id, event_id)`, keeps hourly aggregates in PostgreSQL in the same transaction, and serves totals by hour, day or month in UTC (`GET /v1/usage`). The contract is `api/openapi.yaml`; the design is in `docs/architecture.md`.

## Commands

Everything runs in Docker. Nothing is installed on the host: no language runtimes, package managers or build tools.

- Run commands via `make <target>` or `docker compose exec app <cmd>`.
- `make help` lists the available targets.

## Project structure

- `cmd/metering/`: the binary; subcommands `healthcheck` and `migrate`.
- `internal/config/`: configuration from environment variables.
- `internal/event/`: event and usage domain types.
- `internal/httpapi/`: handlers, authentication, validation, errors, readiness, shutdown.
- `internal/ingest/`: bounded queue, single writer, group commit.
- `internal/store/`: PostgreSQL access: batch write, usage reads.
- `internal/migrate/`: applies the embedded migrations (goose).
- `internal/metrics/`: Prometheus metrics, no tenant labels.
- `internal/logging/`: JSON `slog` logger.
- `internal/testdb/`: test access to the compose PostgreSQL.
- `migrations/`: SQL migrations.
- `api/openapi.yaml`: the HTTP contract (contract first).
- `envs/`: per-environment configuration (`envs/README.md`); `compose*.yaml`: compose stack and overlays.
- `loadtest/`: k6 scenarios.
- `docs/`: `architecture.md`, `performance.md`, `prometheus.md`, ADRs in `adr/`.

## Conventions

- Everything committed to the repo is in English: code, comments, commit messages, docs.
- A new file follows the pattern of its neighbours: structure, naming scheme, headings. File names without spaces.
- DRY: knowledge lives in one place; similar-looking code is not duplication by itself.
- Simplest code that passes the tests; no abstraction, option or layer without a current use.
- An interface only where there are two implementations or a deliberate swap point recorded in an ADR.
- One module or class, one responsibility; depend on abstractions, not on concrete implementations.
- Follow `CONTRIBUTING.md`: commit messages, branches, PRs.
- Architecture decisions are recorded in `docs/adr/` (copy `docs/adr/template.md`).
- One ADR records one decision and has one status; related decisions are separate ADRs that reference each other.

## Communicating with the developer

- Call files, jobs and tools by their real names and paths: `.github/workflows/ci.yml`, the `compose` job, `make config` — never "the YAML", "the workflow file" or other improvised shorthand.
- Do not invent new names for existing things; use the names already present in the repo. When referring to a construct for the first time, name the file and line or section it lives in.

## Testing

- Test first: write a failing test, then the code that makes it pass.
- Run tests via `make test`.
- Go `testing` with `-race`; `testing/synctest` for time-dependent tests in `internal/ingest` and `internal/httpapi`. Tests sit next to the code in `*_test.go`.
- Database tests run against the compose PostgreSQL of `ENV=test` through `internal/testdb`; the database is never mocked.
- `make lint`: Redocly on `api/openapi.yaml`, `gofmt`, `go vet`, `golangci-lint`, `govulncheck`.
- Load tests: `make load SCENARIO=single|batch|duplicates|outage|all` (k6, heavy; see `docs/performance.md`).

## Security

- Never read, print or edit secrets: `envs/secrets/` (local secrets), `.env`, `.env.*`. Committed `envs/<env>.env` files may be read; edit one only with the developer's explicit permission, asked for per change. `*.example` templates are fine to read and edit.
- Application bearer tokens come from `METERING_API_TOKENS` (each at least 32 characters); digests are compared in constant time, tokens are never logged.
- `tenant_id` is trusted from the authenticated application (ADR 0032).
- The body of `POST /v1/events` is limited by `APP_MAX_BODY_BYTES`.
- The internal port 9090 (`/metrics`, pprof) and the PostgreSQL port are never published.
- Fake tokens live only in `envs/mock.env`.
