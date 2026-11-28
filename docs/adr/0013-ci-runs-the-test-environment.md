# 0013. CI runs the test environment

## Status

Accepted

## Date

2026-11-28

## Context

ADR 0002 gives each environment its own compose overlay. A separate `ci` environment would have the same overlay and configuration as `test`: everything specific to CI (secrets from GitHub Secrets, build cache, compose profiles) is set in the workflow, not in an environment file (ADR 0005).
## Decision

- Four environments: `local`, `test`, `staging`, `production`. There is no `ci` environment.
- CI runs the `test` environment: `make <target> ENV=test`.
- Environments are named by purpose, not by who runs them.

## Alternatives considered

- A `ci` environment next to `test`: the name describes the runner and becomes wrong as soon as the same stack runs anywhere else; two identical overlays to keep in sync.
- `ci` instead of `test`: same naming problem.

## Consequences

One overlay and one env file fewer to keep in sync. If CI later needs a different stack, a `ci` environment is added by a new ADR.
