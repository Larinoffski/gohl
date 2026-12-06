# 0026. Quality-gate tools for Go

## Status

Accepted

## Date

2026-11-28

## Context

ADR 0021 requires `make lint` and `make test` to block a commit and a merge, and leaves the concrete tools to a per-stack ADR. This is that ADR for Go.

## Decision

`make lint` runs, in the `dev` container, and fails on any finding:

- `gofmt -l .`: formatting.
- `go vet ./...`: static analysis from the toolchain.
- `golangci-lint run ./...` (v2, configuration in `.golangci.yml`): the `standard` linter set plus `bodyclose`, `errorlint`, `gosec`, `misspell`, `noctx`, `revive`, `unconvert`.
- `govulncheck ./...`: known vulnerabilities in the dependencies and the standard library that the code actually calls.

`make test` runs `go test -race ./...` in the `test` environment. The tools are installed in the `dev` image target at pinned versions. The line-coverage threshold that ADR 0021 asks for is set in a separate ADR once there is code worth measuring.

## Alternatives considered

- `gofmt` alone through `golangci-lint`: the explicit `gofmt` step gives a clearer failure message and costs nothing.
- `staticcheck` standalone: already part of `golangci-lint`.
- `gosec` standalone: same, enabled as a `golangci-lint` linter.

## Consequences

One command locally, in the pre-commit hook and in CI. `govulncheck` needs network access to the vulnerability database. A tool upgrade is a change to the pinned versions in the `Dockerfile`, possibly with new findings to fix.
