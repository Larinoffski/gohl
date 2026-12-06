# 0025. Integration tests run against the compose Postgres

## Status

Accepted

## Date

2026-11-28

## Context

Anything that touches the database is tested against a real PostgreSQL, not a mock. Everything runs in Docker (ADR 0018), and tests run inside the `app` container of the `test` environment.

## Decision

- Integration tests connect to the `postgres` service of `compose.yaml` through `DATABASE_URL`, in the `test` environment, which uses its own database (`POSTGRES_DB` in `envs/test.env`), separate from `local`.
- `make test` starts the service and waits for its healthcheck before running `go test -race ./...`.
- Tests prepare and clean their own data; they do not rely on the order of tests.
- No testcontainers and no database mocks.

## Alternatives considered

- testcontainers: needs the Docker socket inside the test container, which conflicts with the rule that everything runs in Docker under the host user (ADR 0018, ADR 0020).
- Mocks or an in-memory database: they hide the behaviour the service depends on (`ON CONFLICT`, transactions, time zones).

## Consequences

Tests exercise the same Postgres version as production. The test run needs the compose stack and is a little slower than a pure unit run; logic without I/O stays in plain unit tests.
