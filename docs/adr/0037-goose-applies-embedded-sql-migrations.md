# 0037. goose applies SQL migrations embedded in the binary

## Status

Accepted

## Date

2026-11-28

## Context

The schema (`events`, `usage_hourly`, ADR 0030 and 0031) must be created and changed in every environment. The production image is distroless: no shell, no `psql`, no migration CLI (ADR 0018, `Dockerfile` target `prod`). Migrations must therefore run from the application binary, and the same files must run locally, in tests and in deployed environments.

## Decision

- Migrations are plain SQL files in `migrations/` (`NNNNN_name.sql`, `-- +goose Up` / `-- +goose Down`), embedded in the binary with `go:embed`.
- `metering migrate` applies pending migrations in order with the library `github.com/pressly/goose/v3` (v3.30.2), used in-process through its `Provider` API on a `pgx` connection (`pgx/v5/stdlib`). A PostgreSQL session lock makes concurrent runs safe.
- `make migrate` runs it for the selected `ENV`; `make test` runs it against the test database before the tests; `make up` runs it for `ENV=local` after the stack is healthy. Staging and production run `metering migrate` (`make migrate ENV=...`) as a deliberate deploy step, not at application start.
- Migrations are forward-only in practice: a `Down` section exists for local use, and a released migration is never edited.

## Alternatives considered

- `golang-migrate`: equally capable, but its CLI-oriented design and a separate driver package per database add dependencies for no gain; goose's `Provider` takes an `fs.FS` and a `*sql.DB` directly.
- Migrations at application start: removes a deploy step, but several instances race, a failed migration blocks serving, and the application needs schema-owner rights.
- A migration CLI in a separate image or `psql` scripts: needs a second image or a shell, which the distroless `prod` target deliberately lacks.

## Consequences

The schema ships inside the same binary and image as the code that uses it. goose and its transitive dependencies enter `go.mod`. A deploy must run `metering migrate` before starting a new version that needs a new schema.
