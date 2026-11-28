# AGENTS.md

Guidance for AI coding agents (Claude Code, Codex, Cursor) and humans working in this repository.

## Overview

TBD: one-paragraph description of the web application or web service.

## Commands

Everything runs in Docker. Nothing is installed on the host: no language runtimes, package managers or build tools.

- Run commands via `make <target>` or `docker compose exec app <cmd>`.
- `make help` lists the available targets.

## Project structure

TBD

## Conventions

- Everything committed to the repo is in English: code, comments, commit messages, docs.
- A new file follows the pattern of its neighbours: structure, naming scheme, headings. File names without spaces.
- DRY: knowledge lives in one place; similar-looking code is not duplication by itself.
- Simplest code that passes the tests; no abstraction, option or layer without a current use.
- An interface only where there are two implementations or a deliberate swap point recorded in an ADR.
- One module or class, one responsibility; depend on abstractions, not on concrete implementations.
- Follow `CONTRIBUTING.md`: commit messages, branches, PRs.
- Architecture decisions are recorded in `docs/adr/` (copy `docs/adr/template.md`).
- One ADR records one decision and has one status; related decisions are separate ADRs that reference each other.

## Communicating with the developer

- Call files, jobs and tools by their real names and paths: `.github/workflows/ci.yml`, the `compose` job, `make config` — never "the YAML", "the workflow file" or other improvised shorthand.
- Do not invent new names for existing things; use the names already present in the repo. When referring to a construct for the first time, name the file and line or section it lives in.

## Testing

- Test first: write a failing test, then the code that makes it pass.
- Run tests via `make test`.
- TBD: test layout and tooling once the stack is configured.

## Security

- Never read, print or edit secrets: `envs/secrets/` (local secrets), `.env`, `.env.*`. Committed `envs/<env>.env` files may be read; edit one only with the developer's explicit permission, asked for per change. `*.example` templates are fine to read and edit.
- TBD
