# 0008. Agents read committed env files

## Status

Accepted

## Date

2026-11-27

## Context

The line between secret and non-secret values is mechanical: everything secret lives in one directory, `envs/secrets/` (ADR 0004), and the committed env files are plain reviewable configuration (ADR 0003). A full ban on reading env files would leave the agent unable to verify the config it is asked to reason about.

## Decision

Agents read the committed `envs/<env>.env` files freely.

## Alternatives considered

- Full ban on reading env files: protects a boundary that is mechanical already and leaves the agent proposing variables blindly while a human copies them over.

## Consequences

Agents can verify and discuss environment configuration instead of guessing at it. A secret mistakenly pasted into a committed env file becomes visible to agents; the guards against that are the `envs/secrets/` discipline (ADR 0004) and the gitleaks job in CI, not agent blindness.
