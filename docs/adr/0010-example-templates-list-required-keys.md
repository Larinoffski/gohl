# 0010. Example templates list required keys

## Status

Accepted

## Date

2026-11-27

## Context

Agents do not read secrets (ADR 0007), yet the list of required keys must stay current.

## Decision

`*.example` templates hold keys without values; agents may read and edit them to keep the list of required keys current.

## Alternatives considered

- None recorded.

## Consequences

The `*.example` templates remain the single list of required keys.
