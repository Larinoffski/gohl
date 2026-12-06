# 0035. Export of aggregates to a broker is out of the MVP

## Status

Accepted

## Date

2026-11-28

## Context

Billing systems (for example Stripe Billing Meters) need usage pushed to them. Pushing aggregates means deciding when a period is final, what to do with events that arrive after that, and how to publish exactly the committed state.

## Decision

- The MVP does not export aggregates. Consumers read them through `GET /v1/usage`.
- Export is a separate stage after the load measurements. It needs a period-close rule, a rule for late events (the ingest window accepts events up to 31 days old), and a transactional outbox so that a published aggregate matches the committed one.

## Alternatives considered

- Publish each batch's aggregate delta to a broker from the writer: not atomic with the commit without an outbox, and adds a broker (ADR 0024).
- Send events to the billing provider directly: provider rate limits, no aggregation before sending, one consumer only.

## Consequences

The MVP has one dependency and simpler semantics. Billing integration needs polling of `GET /v1/usage` until the export stage exists.
