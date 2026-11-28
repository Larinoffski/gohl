# 0005. Test and CI run without secrets

## Status

Accepted

## Date

2026-11-21

## Context

The project must keep secrets out of the repository, and test and CI are among its environments.

## Decision

Test and CI need no secrets; external services are stubbed.

## Alternatives considered

- None recorded.

## Consequences

Test and CI run without any secrets, because external services are stubbed.
