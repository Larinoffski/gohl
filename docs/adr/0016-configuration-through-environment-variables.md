# 0016. Configuration through environment variables

## Status

Accepted

## Date

2026-11-28

## Context

Non-secret configuration is committed in `envs/<env>.env` (ADR 0003) and secrets live outside git (ADR 0004, ADR 0006). Frameworks often bring their own encrypted secret store and master key, which would be a second secret mechanism and a key to distribute, and does not fit platform-injected secrets.

## Decision

- The application reads every setting from environment variables, passed through compose `env_file` or `environment:`.
- Framework secret stores, encrypted credential files and their master keys are not used and not committed. There is no `.env` in the application root.
- A missing variable fails at boot instead of falling back silently; required variables are enforced in compose by ADR 0015.

## Alternatives considered

- The framework's encrypted credentials: one more mechanism and a key to hand out; does not fit secrets injected by the platform.
- A `.env` file in the application root: duplicates the `envs/` layout and is easy to commit by accident.

## Consequences

One mechanism for all environments. The application depends on the container environment only, so the same image runs everywhere with different variables.
