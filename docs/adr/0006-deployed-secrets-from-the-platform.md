# 0006. Deployed secrets from the platform

## Status

Accepted

## Date

2026-11-21

## Context

Staging and production are deployed environments, and secrets must stay out of the repository.

## Decision

Staging and production secrets are injected by the platform at deploy time; no secret files on disk.

## Alternatives considered

- None recorded.

## Consequences

Secrets for deployed environments depend on the platform's secret store.
