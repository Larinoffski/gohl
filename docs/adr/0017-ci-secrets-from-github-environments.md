# 0017. CI secrets come from GitHub Environments

## Status

Superseded by 0054

## Date

2026-11-28

## Context

With every variable required (ADR 0015), the CI jobs that validate the staging and production configs need secret values on the runner. Local secrets never leave the machine (ADR 0004); test needs no secrets (ADR 0005); staging and production secrets belong to the platform (ADR 0006). GitHub Actions offers environment-scoped secrets for exactly this.

## Decision

- GitHub Environments `staging` and `production` each hold their own values under the same secret names: the keys of `envs/secrets.env.example`. A human puts the values in.
- A CI job gets them by declaring `environment: ${{ matrix.env }}` and mapping `${{ secrets.<NAME> }}` into its `env`. Keys defined in no env file reach compose from the shell (see `envs/README.md`).
- `test` runs in a job without a GitHub environment: its values come from the committed `envs/test.env` and `envs/mock.env`.
- `local` does not exist in GitHub: its secrets are only the local secrets file.
- Non-secret variables are never duplicated into GitHub: the runner gets them from the committed `envs/<env>.env` at checkout.
- Deployment branch policies and protection rules on the environments are switched on only together with a real deployment; enabled earlier, they would cut PR branches off from the secrets the validation jobs need.

## Alternatives considered

- Repository-level secrets with `STAGING_`/`PRODUCTION_` prefixes: the split is a naming convention with no protection rules, and the workflow hard-codes prefixed names.
- Dummy values hard-coded in the workflow: validation stops meaning anything; a missing real secret is exactly what the jobs must catch.

## Consequences

CI fails when a secret is missing in GitHub, which makes CI the check that the environments are configured. Secret values exist in three places by design (GitHub Environments, the platform store, a developer's local secrets file), and a rotation touches all of them. A new key in `envs/secrets.env.example` means a new secret in both GitHub environments.
