# 0021. Code quality gates block a merge

## Status

Accepted

## Date

2026-11-28

## Context

Agents and humans commit quickly. Style problems, N+1 queries, known-vulnerable dependencies and untested code should fail before review, not in it.

## Decision

These gates block a commit (a pre-commit hook installed by `make hooks`, a plain script in `.githooks/`) and a merge (the `lint` and `test` jobs in `.github/workflows/ci.yml`, required status checks):

- `make lint`: formatter check, linter, static analysis, security scan and dependency audit. Zero offenses and warnings.
- `make test`: the test suite with a line-coverage threshold, no external network calls, and N+1 detection where the stack offers it.
- The concrete tools and the threshold are chosen per stack in a later ADR.

## Alternatives considered

- CI only: slow feedback and broken commits on branches.
- A hook manager installed on the host: breaks ADR 0018; a plain script runs through `make`.

## Consequences

Every change passes the same checks locally and in CI. A deliberate exception is written down in the code with a reason. Until the stack is chosen, the targets are stubs that exit 1 and the CI jobs stay commented out.
