# 0051. Release tags publish the prod image to GHCR and the include fragment runs it

## Status

Accepted

## Date

2026-12-06

## Context

`deploy/compose.include.yaml` built the `prod` image from this repository ([ADR 0050](0050-the-include-fragment-migrates-with-a-one-shot-service.md) rejected a prebuilt image because the MVP had no registry). Every project that included the fragment therefore needed the sources and a Go build of `metering` in its own stack and its own CI, and ran whatever commit its checkout happened to be on.

The service is going to be used by several projects. Each of them should run a version that was built once and passed CI here, and should change that version deliberately.

The repository is public on GitHub; `refs/tags/v*` are protected by the `tags` ruleset (`scripts/github/ruleset-tags.json`): a release tag cannot be moved or deleted.

## Decision

- Pushing a tag `vX.Y.Z` runs `.github/workflows/release.yml`. It first checks the form of the tag and that the tagged commit belongs to `main`, so every published image is of a commit that went through a pull request and its required checks; otherwise it fails before the build. Then it builds the `prod` target for `linux/amd64` and `linux/arm64` and pushes it to GHCR as `ghcr.io/<owner>/<repository>:<tag>` in lowercase (`ghcr.io/larinoffski/gohl`). No `latest` tag is published. The workflow writes the image reference with its digest to the job summary.
- The fragment no longer builds. Both `metering-migrate` and `metering-app` run `image: ${METERING_IMAGE:?}`; the including project sets `METERING_IMAGE` and pins it by digest (`ghcr.io/larinoffski/gohl@sha256:...`).
- The fragment is included from git at the release tag of the image: `https://github.com/Larinoffski/gohl.git#<tag>:deploy/compose.include.yaml`. Compose clones the repository at that tag, so `envs/production.env` next to the fragment is the one of the same release and the settings decision of ADR 0050 stands.
- Tags follow semantic versioning. A breaking change of `api/openapi.yaml` gets a new major version; the HTTP paths keep their own version (`/v1`).
- Migrations only move forward ([ADR 0037](0037-goose-applies-embedded-sql-migrations.md): `metering migrate` only applies them): after a release with a new migration has run against a database, an older image is not supported on it.
- `make e2e` builds the `prod` image locally and passes it to the fragment as `METERING_IMAGE`, so the fragment is still tested before a release exists.

## Alternatives considered

- Keep building from a checkout of this repository: no registry to maintain, but every including project pays for the build, needs the sources, and nothing ties it to a commit that passed CI.
- Copy the fragment into each including project: no git access at `up`, but the copies and `envs/production.env` drift from the image they run.
- Publish the fragment as an OCI artifact next to the image: one registry for both, but a second publishing step and a second thing to pin; the git tag already versions the fragment together with the image.
- Tags only, without a digest: a tag in a registry can be overwritten; the digest cannot.
- Cross-compile in the `Dockerfile` instead of building `arm64` under emulation: a faster release, at the cost of platform arguments in a `Dockerfile` whose `dev` and `build` targets share one toolchain stage. Emulation needs no `Dockerfile` change; revisit if the release becomes slow.

## Consequences

- An including project needs no sources, no Go build and no checkout; it needs network access to GitHub and GHCR at `up`, and a Compose version that supports git remotes in `include:` (checked with Docker Compose v5.5.0).
- The fragment cannot be started without `METERING_IMAGE`; a local build has to be tagged and passed explicitly, as `scripts/e2e.sh` does.
- A release is two pinned values for the including project: the git tag in `include:` and the digest in `METERING_IMAGE`. They are changed together.
- The alternative "Ship a prebuilt image" and the consequence "including it from a checkout is the supported way" of ADR 0050 describe the state before this decision; the decisions of ADR 0050 are unchanged.
- The GHCR package is created by the first release; its visibility is set once in the package settings on GitHub.
