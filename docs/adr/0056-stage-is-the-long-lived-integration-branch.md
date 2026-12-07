# 0056. `stage` is the long-lived integration branch

## Status

Accepted

## Date

2026-12-07

## Context

Work reaches `main` through squash-merged pull requests ([ADR 0022](0022-main-changes-land-through-squash-merged-prs.md)), so `main` has one commit per change and no branch history. [ADR 0055](0055-stage-is-a-protected-long-lived-integration-branch.md) recorded the flow through `stage` together with its protection; per [ADR 0012](0012-one-adr-records-one-decision.md) the two are separate decisions, and the protection changes (ADR 0057). This ADR restates the flow on its own.

## Decision

- Branches start from `stage`, are merged into it with `--no-ff` once their checks pass locally, and `stage` goes to `main` through a squash-merged pull request.
- Before the next round `main` is merged into `stage`, so both stay at the same content.
- `stage` takes direct pushes: merges into it happen locally, and its checks run on the pull request to `main`.
- The flow is described in `CONTRIBUTING.md`, section "Branches".

## Alternatives considered

- Pull requests from each branch straight to `main`, without `stage`: simpler, but the branch history of the project is lost in the squash merges.

## Consequences

- The branch history lives on `stage`; `main` stays one commit per pull request.
- `stage` must exist on GitHub between pull requests (ADR 0057).
