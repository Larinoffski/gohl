# Project template

Starting point for a web application or web service demo. It is stack-neutral: it carries the repository foundations (agent configs, CI, compose overlays, env and secrets layout, ADRs) and leaves the language, framework and tooling to the first stack ADRs.

Target stacks: Go, Ruby, PHP, Python, Node.js/TypeScript. Also fits: Elixir, Rust.

## What is inside

```
AGENTS.md, CLAUDE.md          agent guidance (stack sections are TBD placeholders)
CONTRIBUTING.md               Conventional Commits, branches, PRs
README.md                     project readme (placeholders)
Makefile                      single entry point; compose wrapper with env-file load order
compose.yaml, compose.<env>.yaml   base + overlay for local, test, staging, production
envs/                         committed <env>.env, mock.env, secrets.env.example, README.md
envs/secrets/                 git-ignored local secrets (see "Start a project", step 3)
docs/adr/                     ADRs 0001-0022 + template.md; docs/architecture.md
.github/                      CI workflow, PR template, dependabot
scripts/github/               rulesets and setup.sh (protected main, required checks)
.claude/                      settings, guard hook, subagents, skills, references
.codex/, .agents/             Codex config; symlinks to the shared skills and references
CLAUDE.local.md               personal rules (git-ignored in a real project)
.local/                       status.md, todo.md (git-ignored in a real project)
.claude/settings.local.json   personal settings (git-ignored in a real project)
.claude/agents/docs-editor.md user-level subagent used by CLAUDE.local.md, kept for self-containment
```

## Start a project

1. Copy the directory: `cp -R <template> <new-project> && cd <new-project>`.
2. Replace the placeholder: `grep -rl __PROJECT__ . | xargs sed -i '' 's/__PROJECT__/myproject/g'` (macOS `sed`; on Linux use `sed -i`).
3. Create `envs/secrets/.gitkeep` by hand. Agents cannot create it: the guard hook blocks that path. The directory is git-ignored except for this file.
4. `git init -b main`.
5. When the GitHub repository exists, run `scripts/github/setup.sh` (rulesets for `main` and tags).

## Fill in first

- `AGENTS.md`: Overview, Commands, Project structure, Testing and the Security TBD.
- `README.md` and `docs/architecture.md` placeholders.
- `CLAUDE.md`: the model table stays as is.
- First stack ADRs, numbered after 0022: language and runtime, framework, and the tools for the quality gates of ADR 0021.
- Then wire the stack: compose services, `make test` / `lint` / `fmt` / `hooks`, the commented `lint` and `test` jobs in `.github/workflows/ci.yml`, ecosystem entries in `.github/dependabot.yml`.

## Per-stack first steps

The first stack ADR decides the language/runtime version, the framework, and for the quality gates of ADR 0021 the formatter, linter, static analysis, security scan, test runner and dependency manager. Typical options:

- Go: modules; gofmt, golangci-lint (staticcheck), `go test`, govulncheck.
- Ruby: Bundler; RuboCop, Brakeman, bundler-audit, Minitest or RSpec.
- PHP: Composer; Pint or PHP-CS-Fixer, PHPStan or Psalm, PHPUnit or Pest, `composer audit`.
- Python: uv or pip-tools/Poetry; Ruff, mypy or pyright, pytest, pip-audit.
- Node.js/TypeScript: npm, pnpm or yarn; Prettier, ESLint, `tsc`, Vitest or Jest, `npm audit`.
- Elixir, Rust (also fit): Mix with `mix format`, Credo, Dialyzer, ExUnit; Cargo with rustfmt, Clippy, `cargo test`, cargo-audit.

## Template ADRs

| ADR | Decision |
|---|---|
| 0001 | Architecture decisions are recorded as ADRs |
| 0002 | One compose base plus an overlay per environment |
| 0003 | Non-secret configuration is committed in `envs/<env>.env` |
| 0004 | Local secrets live in git-ignored `envs/secrets/` |
| 0005 | Test runs without secrets |
| 0006 | Deployed secrets come from the platform |
| 0007 | Agents do not read secrets |
| 0008 | Agents read committed env files |
| 0009 | Agents edit env files only with per-change permission |
| 0010 | `*.example` templates list the required keys |
| 0011 | Claude Code enforces the secrets rules (deny rules, guard hook) |
| 0012 | One ADR records one decision |
| 0013 | Four environments; CI runs `ENV=test` |
| 0014 | Mocked keys live in committed `envs/mock.env` (local and test only) |
| 0015 | All environment variables are required (`${VAR:?}`) |
| 0016 | Configuration through environment variables, not framework secret stores |
| 0017 | CI secrets come from GitHub Environments |
| 0018 | Everything runs in Docker; `make` is the entry point |
| 0019 | One compose project until the first real deployment |
| 0020 | Development containers run as the host user |
| 0021 | Code quality gates block a commit and a merge |
| 0022 | Main changes land through squash-merged PRs |

## Conventions the template encodes

- One ADR records one decision and has one status; a changed decision gets a new ADR.
- Secrets layout: committed `envs/<env>.env`, fake keys in `envs/mock.env` (local/test only), real secrets in git-ignored `envs/secrets/<env>.env`, keys listed in `envs/secrets.env.example`. Load order and precedence (files win over the shell for file-defined keys) are in `envs/README.md`.
- Agents' env rules: never read, print or edit secrets; committed `envs/<env>.env` may be read and edited only with explicit per-change permission; `*.example` templates are free to edit. Enforced by `.claude/settings.json` deny rules and `.claude/hooks/guard.sh`.
- Commits follow Conventional Commits; branches are `<type>/<task-id>-<short-description>`; PRs are squash-merged and the PR title is the commit message.
- Quality gates (formatter, linter, static analysis, security scan, dependency audit, coverage threshold, pre-commit hook) are added per stack, behind `make lint`, `make test`, `make hooks`.
- Test first: a failing test, then the code.
