# 0019. One compose project until the first real deployment

## Status

Accepted

## Date

2026-11-28

## Context

ADR 0002 gives each environment its own compose overlay. All of them share one compose project name (`name:` in `compose.yaml`), so they share containers, volumes and the image name. Until there is a real deployment the environments differ only in connections and secrets; the code and the stack are the same.

## Decision

- One compose project for every `ENV`. Environments are not run side by side locally.
- CI runs its own stack on a clean runner.
- A project, image and volume per environment are introduced with the first real deployment, not before.

## Alternatives considered

- A project per environment (`docker compose -p <name>_<env>`): separate containers and volumes, environments can run at the same time. Not needed yet; it multiplies local builds and data for no current use.

## Consequences

`make up ENV=<env>` replaces the running stack instead of starting another one. Building a production-like image locally may overwrite the development image; rebuild afterwards.
