# 0018. Everything runs in Docker, `make` is the entry point

## Status

Accepted

## Date

2026-11-28

## Context

Developers and agents work on different machines. Tools installed on the host drift between machines and from CI, and onboarding turns into a setup checklist.

## Decision

- Nothing is installed on the host except Docker with Compose v2 and `make`: no language runtimes, package managers or build tools.
- `make <target>` is the single entry point for building, running, testing and linting; `make help` lists the targets.
- Ad-hoc commands go through `docker compose exec`, not through host tools.
- CI runs the same `make` targets.

## Alternatives considered

- Host-installed toolchains with a version manager: faster on the host, but a per-machine setup that CI does not reproduce.
- Dev containers tied to one editor: couples the workflow to an IDE.

## Consequences

A fresh clone needs Docker and `make` only. Commands are a little slower through containers, and every tool a developer needs must exist in an image.
