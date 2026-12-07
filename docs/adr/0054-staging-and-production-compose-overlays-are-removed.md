# 0054. Staging and production compose overlays are removed; production runs the published image through the include fragment

## Status

Accepted

## Date

2026-12-06

## Context

[ADR 0002](0002-compose-overlay-per-environment.md) gave every environment a `compose.<env>.yaml`, including `staging` and `production`. [ADR 0027](0027-deployed-database-comes-from-the-platform.md) made those two overlays disable the `postgres` service and require `DATABASE_URL`; [ADR 0017](0017-ci-secrets-from-github-environments.md) gave the CI jobs that validate them their secrets from GitHub Environments.

Nobody deploys with them. `compose.staging.yaml` and `compose.production.yaml` were byte-identical apart from the comment, `envs/staging.env` differed from `envs/production.env` only in `APP_ENV`, and nothing reads `APP_ENV`. Since [ADR 0051](0051-release-tags-publish-the-prod-image-to-ghcr.md) production runs the image published to GHCR through `deploy/compose.include.yaml` ([ADR 0050](0050-the-include-fragment-migrates-with-a-one-shot-service.md)), with its own Postgres and the settings of `envs/production.env`. The two overlays only added files and CI jobs to keep in sync, and `make config` for them needed dummy secrets.

## Decision

- `compose.staging.yaml`, `compose.production.yaml` and `envs/staging.env` are removed. The environments of `make` are `local`, `test` and `load`.
- `envs/production.env` stays, with all its keys: the application requires them, and `deploy/compose.include.yaml` reads the file through `env_file`. It is no longer an `ENV` of `make`; `envs/mock.env` is now loaded for every `ENV`.
- The deployed database is the Postgres service of the fragment, not a platform resource.
- `make config` validates the compose files of `ENV` and `deploy/compose.include.yaml`, the latter with dummy values for `METERING_IMAGE`, `METERING_POSTGRES_PASSWORD` and `METERING_API_TOKENS`. The `compose` CI job (matrix `local`, `test`, `load`) runs it, so the fragment is checked on every pull request without a new required check.
- The required checks of the `main` ruleset (`scripts/github/ruleset-main.json`) are `secrets`, `pr-title`, `compose (local)`, `compose (test)` and `compose (load)`.

## Alternatives considered

- Keep the overlays for a future platform deployment: unused files that need CI jobs and secrets to stay valid; a real deployment can add its own overlay then, with its own ADR.
- Make `config` a separate target or CI job for the fragment: a second required check for a one-line command; running it inside `make config` is the simplest.
- Remove `envs/production.env` and inline the settings into the fragment: the fragment is included from git and the file is the single list of settings of the image ([ADR 0050](0050-the-include-fragment-migrates-with-a-one-shot-service.md)); inlining would duplicate them.

## Consequences

- Fewer files: the compose files are `compose.yaml`, `compose.local.yaml`, `compose.test.yaml`, `compose.load.yaml` and `deploy/compose.include.yaml`.
- The `compose (staging)` and `compose (production)` checks no longer exist and must be removed from the ruleset (`scripts/github/setup.sh` applies the file). The GitHub Environments `staging` and `production` of ADR 0017 have no user and can be deleted.
- ADR 0027 and ADR 0017 are superseded. ADR 0002 and ADR 0013 stay accepted: the overlay-per-environment decision and the test environment in CI hold, only their lists of environments shrink to `local`, `test` and `load`. ADR 0006 stays: secrets of a deployment still come from the platform, now as the variables of the including project.
- `APP_ENV` in the env files remains an unused label; removing it is a separate change.
