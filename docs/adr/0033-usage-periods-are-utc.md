# 0033. Usage periods are UTC only

## Status

Accepted

## Date

2026-11-28

## Context

Hourly aggregates (ADR 0031) fix the period boundaries at write time. Per-tenant time zones would need per-zone aggregates or raw-event reads, and daylight-saving transitions create 23- and 25-hour days.

## Decision

- `occurred_at` is stored in UTC. Hour, day and month boundaries are UTC boundaries.
- The hour is truncated in UTC explicitly, independent of the database session time zone.
- `GET /v1/usage` accepts `from` and `to` with any offset, converts them to UTC, and requires them to lie on a UTC boundary of the granularity. Responses return timestamps in UTC (`Z`).

## Alternatives considered

- Periods in the tenant's time zone: matches local billing cycles, but needs a time-zone registry and either finer aggregates or reads from raw events.
- Periods in the server's local time zone: depends on deployment configuration and breaks on DST.

## Consequences

Aggregates are unambiguous and independent of configuration. A client that bills in a local time zone must convert, and a local day that does not align with UTC cannot be read exactly in this version.
