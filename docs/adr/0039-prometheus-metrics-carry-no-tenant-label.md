# 0039. Prometheus metrics carry no tenant label

## Status

Accepted

## Date

2026-11-28

## Context

`tenant_id` runs through keys, records and logs (brief). The number of tenants is not bounded by the service: a client application creates them. A Prometheus label with an unbounded value set creates one time series per value, and memory and query cost of Prometheus grow with it. A request-time label such as a raw path or an id has the same problem.

## Decision

- No metric has a `tenant_id` label, and no other label with an unbounded value set. Labels come from small fixed sets: the route pattern of the mux (never the raw path), the method (collapsed to `other` when unknown), the status code, the stable error code, the batch result.
- Per-tenant questions ("who sends this traffic", "whose requests fail") are answered from the logs: every request log line carries `tenant_id` when the handler knows it (ADR 0040).
- A test fails when a `metering_*` metric has a label outside the allowed set.

## Alternatives considered

- A tenant label with a top-N cut-off: needs bookkeeping of "other" and still grows with the tail.
- A per-tenant metric behind a switch: an option without a current use.

## Consequences

The series count is fixed by the code, not by the data. Metrics say that something is wrong; the logs say for whom. Per-tenant dashboards need a log aggregator.
