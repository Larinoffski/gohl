# 0050. The include fragment migrates with a one-shot service and takes its settings from production.env

## Status

Accepted

## Date

2026-12-01

## Context

`deploy/compose.include.yaml` lets another project run `metering` with its own Postgres through `include:`, without knowing the service's configuration. Two things have to be decided: how the schema gets applied, and how the many `APP_*` settings reach the container ([ADR 0015](0015-all-environment-variables-are-required.md) makes every interpolated variable required, so 15 interpolated settings would mean 15 variables for the including project to define).

The `prod` image has no shell and only the `metering` binary; `metering migrate` applies the embedded migrations ([ADR 0037](0037-goose-applies-embedded-sql-migrations.md)). Nothing applies them on service start.

## Decision

- Migrations: a one-shot service `metering-migrate` runs the same `prod` image with `command: ["migrate"]` once Postgres is healthy; `metering-app` depends on it with `condition: service_completed_successfully`. A failed migration keeps the application from starting, and the including project needs no step of its own.
- Settings: the non-secret `APP_*` settings are read with `env_file` from `envs/production.env` of this repository, the same file the production deployment uses, so the fragment and production cannot drift. The application validates them at start and names a missing one ([ADR 0016](0016-configuration-through-environment-variables.md)).
- The including project supplies only the secrets, both interpolated with `${VAR:?}`: `METERING_POSTGRES_PASSWORD` and `METERING_API_TOKENS`. The database name and user are fixed (`metering`).
- The fragment publishes no port. Postgres and the internal port are never reachable from outside the compose network; the API is `http://metering-app:8080` inside it.

## Alternatives considered

- Migrate inside `metering-app` on start: the prod image has no shell, and the application would need a mode that migrates and then serves, so two replicas would race on the schema.
- Interpolate every `APP_*` setting as a required variable: this follows ADR 0015 to the letter but puts 15 settings on every including project and lets the fragment drift from `envs/production.env`.
- Ship a prebuilt image: there is no registry in the MVP; the fragment builds from this repository.

## Consequences

- The fragment must stay in the repository next to `envs/production.env`; including it from a checkout of `metering` is the supported way.
- A change of a setting in `envs/production.env` reaches every project that includes the fragment on its next `up`.
- ADR 0015 is applied to what the including project sets (the secrets). The settings of `env_file` are not checked by compose, only by the application at start.
- `make e2e` exercises the fragment end to end.
