# 0046. The compose stop grace period stays above the shutdown timeout

## Status

Accepted

## Date

2026-11-29

## Context

Docker sends SIGKILL when a container outlives `stop_grace_period`. If that period were shorter than the service's own deadline (ADR 0041), the process would be killed before it could finish or report its shutdown.

## Decision

- `stop_grace_period` of `app` in `compose.yaml` (25s) stays above the largest `APP_SHUTDOWN_TIMEOUT` of the files in `envs/` (20s).
- Raising `APP_SHUTDOWN_TIMEOUT` in any environment requires raising `stop_grace_period` with it; the same holds for an orchestrator other than compose.

## Alternatives considered

- A `stop_grace_period` per environment: more places to keep in step; one value above the maximum is enough.
- Derive it from the setting: compose cannot compute a value from another variable.

## Consequences

The service's deadline is what ends a stuck shutdown, not SIGKILL. The 5s margin is a convention, not checked by a test.
