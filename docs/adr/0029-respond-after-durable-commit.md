# 0029. Respond after the durable commit (group commit), at-least-once delivery

## Status

Accepted

## Date

2026-11-28

## Context

A usage event that the service confirmed and then lost is lost revenue. Writing every request in its own transaction does not reach the throughput the service needs; batching writes means some requests wait for others.

## Decision

- An ingest request is put into a bounded queue; a single writer collects requests into a batch and commits it in one transaction (group commit).
- The handler waits for the commit of the batch that contains its request and only then answers `200`. A request is never split across batches.
- Delivery is at-least-once: a `200` means the events are stored; without a `200` the client retries with the same `event_id`s, and deduplication (ADR 0030) makes the retry safe.
- There are no confirmed but unwritten events in memory, so a process crash (`kill -9`, OOM) loses none.

## Alternatives considered

- `202 Accepted` from an in-memory buffer, written later: lower latency, but every acknowledged event still in the buffer is lost on a process crash.
- One transaction per request: simplest, but throughput is bounded by commit latency.

## Consequences

Response latency includes the flush interval and the commit, so p99 depends on the database. Overload and database failure become visible to the client as `503` (ADR 0034) instead of silent loss. Clients must retry, and must keep the same `event_id` across retries.
