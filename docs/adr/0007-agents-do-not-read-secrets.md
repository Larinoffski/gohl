# 0007. Agents do not read secrets

## Status

Accepted

## Date

2026-11-27

## Context

All secrets live in one directory, `envs/secrets/` (ADR 0004). An agent that reads a secret can print it into its output or spread it into other files.

## Decision

AI agents never read, print or edit secrets: `envs/secrets/`, `.env`, `.env.*`, private keys.

## Alternatives considered

- None recorded.

## Consequences

Secrets are not exposed through agents.
