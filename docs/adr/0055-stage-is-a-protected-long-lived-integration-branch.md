# 0055. `stage` is a protected long-lived integration branch

## Status

Superseded by 0056, 0057

## Date

2026-12-07

## Context

Work reaches `main` through squash-merged pull requests ([ADR 0022](0022-main-changes-land-through-squash-merged-prs.md)), so `main` has one commit per change and no branch history. The branch history is kept on `stage`: branches are merged into it with `--no-ff`, and `stage` goes to `main` through a pull request.

The repository deletes head branches after a merge (`delete_branch_on_merge`, set by `scripts/github/setup.sh`). `stage` is the head branch of its pull requests, so GitHub deleted it after every merge, and it had to be pushed again each time. The flow itself was recorded nowhere in the repository.

## Decision

- `stage` is the long-lived integration branch: branches start from it, are merged into it with `--no-ff`, and it goes to `main` through a squash-merged pull request. Before the next round `main` is merged into `stage`. The flow is in `CONTRIBUTING.md`, section "Branches".
- The `stage` ruleset (`scripts/github/ruleset-stage.json`, applied by `scripts/github/setup.sh`) forbids its deletion and force pushes. GitHub does not delete a branch a ruleset protects from deletion, so `stage` survives the merge of its pull request; other head branches are still deleted automatically.
- `stage` takes direct pushes: merges into it happen locally, and its checks run on the pull request to `main`.

## Alternatives considered

- Turn off `delete_branch_on_merge`: every merged branch would stay on GitHub and need cleaning by hand.
- Push `stage` again after each merge: works, but it is a manual step after every merge, and a forgotten push leaves the remote without the integration branch.
- Pull requests from each branch straight to `main`, without `stage`: simpler, but the branch history of the project is lost in the squash merges.

## Consequences

- `stage` stays on GitHub between pull requests.
- A rewrite of `stage` history (for example, dropping a commit) needs the ruleset to be lifted first; it is a deliberate act, not a slip.
- `scripts/github/setup.sh` has to run once after this change to create the ruleset.
