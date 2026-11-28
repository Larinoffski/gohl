# 0024. PostgreSQL is the only store of the MVP

## Status

Accepted

## Date

2026-11-28

## Context

The service must not lose a confirmed event, must not count an event twice, and must keep hourly aggregates consistent with the events. Each extra datastore is one more thing to run, secure, back up and keep consistent with the others.

## Decision

- PostgreSQL (`postgres:18-alpine`, a pinned tag) is the only store of the MVP: events, deduplication and aggregates.
- There is no Redis, no message broker and no separate analytics database.
- Deduplication and aggregation happen in the same transaction as the insert, so they cannot disagree.
- In `staging` and `production` the database comes from the platform (`DATABASE_URL`); the `postgres` compose service runs in `local` and `test` only.

## Alternatives considered

- Redis for a deduplication window: not atomic with the write to Postgres; after a failed batch a retry would be dropped as a duplicate.
- Kafka or another broker in front of the database: a second system and a second failure mode, without a measured need.
- ClickHouse or a time-series database for aggregates: another dependency; revisit only if measurements show Postgres is the limit.

## Consequences

One dependency and one source of truth. Write throughput is bounded by a single Postgres instance; scaling past it needs a new decision backed by measurements.
