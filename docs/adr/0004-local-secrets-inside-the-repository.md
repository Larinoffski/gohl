# 0004. Local secrets inside the repository

## Status

Accepted

## Date

2026-11-27

## Context

The project must keep secrets out of git and out of reach of AI agents working in the repo. Local secrets need a home that does not depend on a hidden per-machine path: a fresh clone must be self-contained, and backups and moves of the project folder must not miss the secrets.

## Decision

- Local secrets live in `envs/secrets/<env>.env`, inside the repository.
- The directory is ignored by git (`envs/secrets/*`); only `envs/secrets/.gitkeep` is tracked, so the directory exists in every clone.
- `SECRETS_DIR` in the Makefile defaults to `envs/secrets` and stays overridable via the environment or `make SECRETS_DIR=...`.

## Alternatives considered

- Keep secrets outside the repository, e.g. under `~/.config/`: structurally immune to an accidental commit, but the project is not self-contained and the path is per-machine.
- Secrets in git, encrypted (SOPS, git-crypt): adds key management to every clone.

## Consequences

The project folder carries everything, including secrets: backups and repo-scanning tools now see them, and the gitignore entry is the only thing between the secrets and a commit (`git add .` skips ignored files; `git add -f` would not). Tools that scan the working tree must honour the ban on `envs/secrets/`.
