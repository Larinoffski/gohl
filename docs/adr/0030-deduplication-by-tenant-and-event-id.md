# 0030. Deduplication by the unique key `(tenant_id, event_id)` in PostgreSQL

## Status

Accepted

## Date

2026-11-28

## Context

At-least-once delivery (ADR 0029) means the same event arrives more than once. A repeat must not be counted twice. Tenants must not be able to collide with or block each other's identifiers.

## Decision

- The events table has the primary key `(tenant_id, event_id)`.
- Events are inserted with `INSERT ... ON CONFLICT (tenant_id, event_id) DO NOTHING RETURNING ...`; only the returned rows count as new.
- A repeat with the same key and a different payload keeps the first record; the repeat is accepted without an error and without being distinguished in the response.
- The check runs in the same transaction as the aggregate update (ADR 0031).

## Alternatives considered

- A deduplication window in Redis: not atomic with the write to Postgres; if the batch transaction fails after the key was recorded, the retry is dropped as a duplicate and the event is lost. Also a second store (ADR 0024).
- A unique key on `event_id` alone: one tenant could occupy another tenant's identifiers.
- Reject a repeat with a different payload as a conflict: needs a read and a compare per event, and gives the client an error it cannot fix by retrying.

## Consequences

Deduplication is exact and has no time window, at the cost of a unique index that grows with the events table. A client bug that reuses an `event_id` for different events loses the later ones silently.
