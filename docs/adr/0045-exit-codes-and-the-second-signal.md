# 0045. Shutdown exit codes and the second signal

## Status

Accepted

## Date

2026-11-29

## Context

Whoever starts the service (an orchestrator, a script, a developer) needs to tell a clean stop from one that dropped work, and to be able to force a stop that hangs. The sequence and its deadline are in ADR 0041.

## Decision

- The exit code is 0 for a clean shutdown and 1 when `APP_SHUTDOWN_TIMEOUT` was hit. One summary line, `shutdown finished` with `duration_ms`, `clean` and `cause`, is logged either way.
- A second SIGTERM or SIGINT during the shutdown logs `second signal, exiting at once` and exits with code 1 immediately, without waiting for the sequence.

## Alternatives considered

- Always exit 0: hides that queued work was dropped.
- Ignore further signals: a stuck shutdown could then only be ended by SIGKILL, which skips the log line.

## Consequences

A deploy tool sees a failed stop as a non-zero exit. A developer can end a slow shutdown with a second Ctrl-C; nothing acknowledged is lost, because a `200` is only written after its commit (ADR 0029).
