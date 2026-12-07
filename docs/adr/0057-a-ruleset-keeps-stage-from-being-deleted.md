# 0057. A ruleset keeps `stage` from being deleted, and restricts nothing else

## Status

Accepted

## Date

2026-12-07

## Context

The repository deletes head branches after a merge (`delete_branch_on_merge`, set by `scripts/github/setup.sh`). `stage`, the integration branch ([ADR 0056](0056-stage-is-the-long-lived-integration-branch.md)), is the head branch of its pull requests, so GitHub deleted it after every merge. [ADR 0055](0055-stage-is-a-protected-long-lived-integration-branch.md) protected it from deletion and also from force pushes; the force-push ban was not wanted: the goal is only that automatic cleanup leaves `stage` alone.

## Decision

- The `stage` ruleset (`scripts/github/ruleset-stage.json`, applied by `scripts/github/setup.sh`) has one rule: `stage` cannot be deleted.
- Force pushes and direct pushes to `stage` stay allowed.

## Alternatives considered

- Also forbid force pushes (ADR 0055): protects the history of `stage`, but blocks a deliberate rewrite of it and goes beyond the problem.
- Turn off `delete_branch_on_merge`: every merged branch would stay on GitHub and need cleaning by hand.
- Push `stage` again after each merge: a manual step after every merge, and a forgotten push leaves the remote without the integration branch.

## Consequences

- GitHub keeps `stage` when its pull request is merged; other head branches are still deleted automatically.
- `stage` can be deleted only by removing the ruleset first.
- `scripts/github/setup.sh` has to run once after this change to update the ruleset.
