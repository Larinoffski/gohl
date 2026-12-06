# 0015. All environment variables are required

## Status

Accepted

## Date

2026-11-28

## Context

Configuration is passed as environment variables (ADR 0016). With `${VAR:-}` defaults in compose files, a missing or empty variable surfaces late and silently: `make config` passes and the stack fails only at runtime. Without a marked distinction between required and optional variables, in practice every variable is required.

## Decision

- Every variable interpolated in `compose.yaml` and the overlays uses `${VAR:?}`: unset or empty fails any compose command (`make config`, `make up`), locally and in CI alike, naming the variable.
- `${VAR:-default}` is only for an optional variable with a sane default; it is listed in no env or example file.
- Variables that reach a container only through `env_file` are not validated by compose, so required ones are also listed in the service's `environment:` block as `VAR: ${VAR:?}`.
- The single list of required keys is the committed `envs/<env>.env` files, `envs/mock.env` (ADR 0014) and `envs/secrets.env.example` (ADR 0010).

## Alternatives considered

- Keep `${VAR:-}` and validate at application start: the failure moves inside the container, after the build — later and harder to read than a one-line interpolation error.
- A separate manifest of required variables checked by a script: a second source of truth next to the compose files; the `:?`/`:-` syntax already carries the same information in place.

## Consequences

Any compose invocation without the full variable set fails, including `make down` and `make ps` on a fresh clone without mocks. Compose may report only some missing variables per run, so filling them is iterative. New variables are born required.
