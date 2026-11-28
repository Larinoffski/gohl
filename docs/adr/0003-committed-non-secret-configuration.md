# 0003. Committed non-secret configuration

## Status

Accepted

## Date

2026-11-21

## Context

The project runs in several environments and must keep non-secret configuration reviewable.

## Decision

Non-secret configuration per environment lives in `envs/<env>.env` and is committed.

## Alternatives considered

- Single `.env` in the repo root, git-ignored: config changes are not reviewed.

## Consequences

Configuration changes go through review like code.
