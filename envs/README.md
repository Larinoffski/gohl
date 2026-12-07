# envs/

Per-environment configuration. Files here are committed and contain no secrets, except the git-ignored `secrets/`.

Environments of `make` (`ENV`): `local`, `test` (ADR 0013) and `load` for load tests (ADR 0048; not part of CI). There are no staging or production overlays (ADR 0054): the published image runs through `deploy/compose.include.yaml`, which reads `production.env`.

| File | Purpose |
|---|---|
| `local.env` | Local development |
| `test.env` | Test run; CI uses it too (`ENV=test`) |
| `production.env` | Settings of the published image; read by `deploy/compose.include.yaml` (`env_file`), not an `ENV` of `make` |
| `load.env` | Load tests (`make load`): the prod image, a dedicated database, `LOAD_*` CPU and memory limits |
| `mock.env` | Obviously fake values for keys a fresh clone does not have; loaded for `local`, `test` and `load`, never for `production.env` |
| `secrets.env.example` | Template listing the keys of a secrets file; real keys commented out |
| `secrets/` | Local secrets, ignored by git (only `.gitkeep` is tracked) |

## Load order

Later wins; the `--env-file` list is built in the `Makefile`.

```
envs/<env>.env
      |
      v
envs/mock.env
      |
      v
$(SECRETS_DIR)/<env>.env (if present; SECRETS_DIR defaults to envs/secrets)
      |
      v
shell environment        (only for keys defined in no file above)
```

## Where a variable goes

- Non-secret configuration: `envs/<env>.env`.
- Fake placeholders so that a fresh clone starts: `envs/mock.env`, one commented entry per key.
- Real secrets: the secrets file for the environment. List the keys, commented out, in `secrets.env.example`.
- The published image: the including project passes `METERING_POSTGRES_PASSWORD` and `METERING_API_TOKENS` to `deploy/compose.include.yaml` (ADR 0050, ADR 0054). No secret files on disk.
- `test`: no secrets; external services are stubbed.

All variables used by compose are required (`${VAR:?}`, ADR 0015); the env files, `secrets.env.example` and the header of `deploy/compose.include.yaml` are the single list of required keys.

## Application variables

The application validates all of them at start and fails with a message naming the variable (`internal/config`).

| Variable | Where | Meaning |
|---|---|---|
| `APP_LISTEN_ADDR` | the environment file | Listen address inside the container |
| `APP_INTERNAL_LISTEN_ADDR` | the environment file | Listen address of the internal server with `/metrics` and `/debug/pprof/`, inside the container; differs from `APP_LISTEN_ADDR`. Never published in compose (ADR 0038) |
| `APP_LOG_LEVEL` | the environment file | Minimum level of the JSON log: `debug`, `info`, `warn` or `error` (ADR 0040) |
| `DATABASE_URL` | built in the compose overlays and in `deploy/compose.include.yaml` | PostgreSQL connection string |
| `METERING_API_TOKENS` | `mock.env` for `local`, `test` and `load`; a variable of the including project for `deploy/compose.include.yaml` | Comma-separated application bearer tokens, at least one, each at least 32 characters |
| `APP_MAX_BODY_BYTES` | the environment file | Body limit of `POST /v1/events`, at most 67108864 (64 MiB) (default 1048576) |
| `APP_OCCURRED_AT_FUTURE` | the environment file | How far in the future `occurred_at` may be, a Go duration (default `5m`) |
| `APP_OCCURRED_AT_PAST_DAYS` | the environment file | How many days in the past `occurred_at` may be, at most 3650 (default `31`) |
| `APP_INGEST_QUEUE_SIZE` | the environment file | Capacity of the ingest queue, in requests; a full queue answers `503 overloaded`; at most 100000 (default `256`) |
| `APP_INGEST_BATCH_MAX_EVENTS` | the environment file | A batch closes when the next request would exceed this many events; at least 1000, the largest request, at most 100000 (default `1000`) |
| `APP_INGEST_FLUSH_INTERVAL` | the environment file | A batch closes this long after its first request was queued, a Go duration, shorter than `APP_INGEST_COMMIT_WAIT` (default `5ms`) |
| `APP_INGEST_COMMIT_WAIT` | the environment file | How long a request waits for its commit before `503 commit_timeout`, a Go duration (default `2s`). It may be shorter than `APP_STORE_TIMEOUT` on purpose: the client gets the `503` early while the write may still land, and its retry is deduplicated |
| `APP_STORE_TIMEOUT` | the environment file | Timeout of one database operation: a batch write or a usage read, a Go duration (default `5s`) |
| `APP_SHUTDOWN_DRAIN_DELAY` | the environment file | After SIGTERM, how long the listener stays open while `/readyz` answers `503 shutting_down` and new `/v1/*` requests get `503 shutting_down`, so that an orchestrator stops routing; a Go duration, `0s` allowed (`0s` in `local` and `test`, `5s` in `production.env`) (ADR 0044) |
| `APP_SHUTDOWN_TIMEOUT` | the environment file | Deadline of the whole shutdown, from the signal to the exit; at least `APP_SHUTDOWN_DRAIN_DELAY` + `APP_INGEST_COMMIT_WAIT` + `APP_STORE_TIMEOUT`. Exit code 1 when it is hit. `stop_grace_period` of `app` in `compose.yaml` (25s) must stay above it (`10s` in `local` and `test`, `20s` in `production.env`) (ADR 0041, ADR 0046) |

## Precedence

For a key defined in any loaded file, the file wins over the shell: the Makefile unsets those keys in the environment of every compose call. A key defined in no file passes through from the shell,.

## Local setup

1. Create the secrets file from the template:
   ```sh
   cp envs/secrets.env.example envs/secrets/local.env
   ```
2. Fill in the keys listed in the template, if any. Without one, mocks from `mock.env` apply.
