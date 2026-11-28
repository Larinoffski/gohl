# 0036. Redocly CLI validates the contract in `make lint`

## Status

Accepted

## Date

2026-11-28

## Context

The contract is the source of truth (ADR 0028) and must not break silently: invalid OpenAPI, broken references, or examples that do not match their schemas. ADR 0021 requires the check in `make lint`, and nothing may be installed on the host (ADR 0018).

## Decision

- `make lint` runs `redocly lint api/openapi.yaml` in the `redocly/cli` image, pinned by tag and digest in the `Makefile`, before the Go checks.
- The container runs without network, with telemetry off and the repository mounted read-only.
- Ruleset: `recommended-strict` in `redocly.yaml` (every warning is an error), with only the rules turned off that do not apply, each with its reason in the file.

## Alternatives considered

- Spectral: a comparable linter with a comparable built-in ruleset; no advantage for one file, and Redocly's ready `recommended-strict` set needs no custom severity configuration.
- A Go validator run in the `dev` container: adds a dependency to `go.mod` for a check that is not service code.

## Consequences

One more image to pull and to update. Examples in the contract are validated against their schemas, so they stay usable as documentation.
