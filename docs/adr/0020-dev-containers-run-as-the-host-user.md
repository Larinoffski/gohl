# 0020. Development containers run as the host user

## Status

Accepted

## Date

2026-11-28

## Context

Development containers mount the checkout from the host (ADR 0018). On macOS, Docker Desktop maps file ownership, so nothing shows. On Linux, including the GitHub runner (uid 1001), a process running as root leaves root-owned files in the checkout that the developer then cannot change or delete, and a process running as another fixed uid cannot write into it.

## Decision

- The Makefile exports `HOST_UID` and `HOST_GID` (`id -u`, `id -g`).
- Services that mount the checkout in `compose.local.yaml` and `compose.test.yaml` set `user: ${HOST_UID:?}:${HOST_GID:?}` (required, ADR 0015), so every process and every `make` command runs with the uid and gid of the user who owns the checkout.
- Images prepare what an arbitrary uid needs (a writable home or cache directory outside the checkout).
- `staging` and `production` are untouched: their images own their code.

## Alternatives considered

- `chown` or `chmod 777` on the host before the run: fixes only some paths and needs a step on every fresh clone.
- Build the image with the host uid as a build argument: ties the image to one user and needs a rebuild when the uid differs, for example between a laptop and CI.
- Keep root in the container and fix ownership after each command: easy to forget and races with running processes.

## Consequences

On Linux the files written by the stack belong to the developer; on macOS nothing changes visibly. Compose is always called through `make`: `docker compose` called directly fails on the missing `HOST_UID`.
