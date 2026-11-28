# 0031. Hourly aggregates updated in the ingest transaction, day and month at read time

## Status

Accepted

## Date

2026-11-28

## Context

`GET /v1/usage` returns sums per hour, day or month. Summing raw events on every read gets slower as the events table grows. A separate aggregation job lags behind and can disagree with the events.

## Decision

- Table `usage_hourly`, primary key `(tenant_id, meter, bucket)`, columns `quantity` and `events`; `bucket` is the start of the UTC hour (ADR 0033).
- In the batch transaction, the rows actually inserted (ADR 0030) are summed per key and upserted into `usage_hourly`. A duplicate is never inserted, so it never changes an aggregate.
- `usage_hourly.quantity` is PostgreSQL `numeric` (arbitrary precision), so no sum of valid events can overflow and fail a batch.
- `day` and `month` are computed at read time by summing hourly rows.

## Alternatives considered

- Aggregate raw events at read time: no write amplification, but reads scan events and get slower with history.
- Daily and monthly tables updated in the same transaction: three upserts per key instead of one, more lock contention, for reads that summing at most 744 hourly rows per month already serves.
- An asynchronous aggregation job: aggregates lag and need their own bookkeeping of what was processed.

## Consequences

Aggregates are consistent with events by construction. Each batch also upserts hot aggregate rows, which may become the write bottleneck under load; this is measured in the load test stage. `subject_id` is not part of the aggregate.
