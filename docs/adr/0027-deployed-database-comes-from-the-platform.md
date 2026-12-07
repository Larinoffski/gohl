# 0027. The database of deployed environments comes from the platform

## Status

Superseded by 0054

## Date

2026-11-28

## Context

ADR 0024 makes PostgreSQL the only store. In `staging` and `production` secrets come from the platform (ADR 0006), and the database is a platform resource too, not a container next to the app.

## Decision

- In `staging` and `production` the app gets the connection string from `DATABASE_URL`, injected from the environment.
- The `postgres` compose service runs in `local` and `test` only; the `compose.staging.yaml` and `compose.production.yaml` overlays disable it through a profile.

## Alternatives considered

- A Postgres container in every environment: the platform's backups, upgrades and failover would not apply to it.

## Consequences

`DATABASE_URL` is required in the deployed environments (`${DATABASE_URL:?}`, ADR 0015), including for `make config`. Local and test data never reach the platform database.
