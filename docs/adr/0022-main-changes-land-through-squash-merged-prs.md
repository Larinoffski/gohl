# 0022. Changes to main land through squash-merged pull requests

## Status

Accepted

## Date

2026-11-28

## Context

A linear, readable history on `main` needs one commit per change with a well-formed message, and nobody pushing around review and CI.

## Decision

- `main` is protected by a ruleset (`scripts/github/ruleset-main.json`, applied by `scripts/github/setup.sh`): no direct pushes, no deletion, no force pushes, merges only through a pull request, squash only.
- The required status checks are `secrets`, `pr-title` and the `compose` job for each environment.
- The PR title becomes the commit message, so it follows Conventional Commits (`CONTRIBUTING.md`); the `pr-title` job enforces types and subject format.
- Work happens on branches named `<type>/<task-id>-<short-description>`.

## Alternatives considered

- Merge commits: a noisy history with intermediate commits.
- Rebase merges: keep every branch commit, so each must be well-formed.
- Unprotected `main`: relies on discipline.

## Consequences

One commit per PR, a changelog-friendly history, and CI as a gate for every change. A fix needs a PR even when it is one line.
