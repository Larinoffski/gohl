# 0047. Outage tests use an in-test TCP proxy

## Status

Accepted

## Date

2026-11-29

## Context

The outage behaviour (ADR 0042) must be tested against a real PostgreSQL in the refused and in the hung form. The tests run inside the dev container, which has no Docker control.

## Decision

- `cmd/metering/proxy_test.go` has a TCP proxy between the service (a child process) and PostgreSQL, with three modes: refused (the listener is closed), hung (bytes are held, nothing is closed) and severed (open connections are closed).
- The service gets the proxy address as its `DATABASE_URL`; recovery is the proxy accepting or forwarding again.

## Alternatives considered

- Control Docker (`pause`, `stop`) from the tests: needs the Docker socket inside the container, and ties the tests to the compose stack.
- A mocked database: does not exercise the real driver behaviour on a hang (ADR 0042).

## Consequences

The tests are self-contained and run under `make test`. The proxy models the network, not a frozen database process.
