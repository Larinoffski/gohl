# 0002. Compose overlay per environment

## Status

Accepted

## Date

2026-11-21

## Context

The project runs in several environments (local, test, staging, production; ADR 0013).

## Decision

Docker Compose: a base `compose.yaml` plus one overlay per environment, `compose.<env>.yaml`. `make` assembles them by `ENV` (default `local`).

## Alternatives considered

- None recorded.

## Consequences

Each environment is defined by its own `compose.<env>.yaml` on top of the shared `compose.yaml`. `make` selects the overlay by `ENV`, which defaults to `local`.
