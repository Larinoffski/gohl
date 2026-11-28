# 0014. Mocked keys in a committed file

## Status

Accepted

## Date

2026-11-28

## Context

A fresh clone must start without secrets: compose interpolates every variable with `:?` (ADR 0015), and test runs without secrets (ADR 0005). The stack will need keys no developer has yet, for example credentials of services that are still stubbed. Empty placeholders in the secrets file would make the first `make up` fail; asking everyone to invent values adds nothing. This extends ADR 0004 (local secrets) and ADR 0005.

## Decision

- `envs/mock.env` is committed and holds obviously fake values (`mock`) for every key the stack would otherwise miss, each commented.
- It is loaded for `local` and `test` only: after `envs/<env>.env` and before the secrets file, in the `--env-file` list of the Makefile. A real value in the secrets file overrides the mock.
- It is never loaded for `staging` and `production`: a missing deployed secret must fail, not fall back to a mock.
- It holds no real secret. A real key goes into the secrets file; `envs/secrets.env.example` lists such keys commented out, because an empty value would override the mock with an empty one.

## Alternatives considered

- Defaults in application code only: compose interpolation needs the values in the environment, and a default hides a missing key in every environment.
- Empty placeholders in `envs/secrets.env.example`: the first `make up` fails until the developer fills them with invented values.
- Mocks inside `envs/local.env` and `envs/test.env`: those files are edited only with permission (ADR 0009), and mock values would be mixed with real configuration.

## Consequences

A fresh clone runs `make up` and `make test` with no secrets and no accounts. A new service that needs a credential adds a mocked value to `envs/mock.env`. A stub never calls a real provider, so a mock key cannot reach one. Staging and production stay strict because the file is not on their load path.
