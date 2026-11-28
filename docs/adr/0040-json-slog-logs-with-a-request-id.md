# 0040. JSON `slog` logs with a request id

## Status

Accepted

## Date

2026-11-28

## Context

Operators need to find the log lines of one failed request and to see which tenant sent it, without reading secrets. Request bodies and the `Authorization` header contain tokens and customer data.

## Decision

- Logs are `log/slog` JSON on stdout. The minimum level comes from `APP_LOG_LEVEL` (`debug`, `info`, `warn`, `error`; required, validated at start).
- Every request gets an id: an incoming `X-Request-Id` is kept only when it is 8 to 64 characters of `A-Z a-z 0-9 . _ -`, otherwise a random one is generated. It is echoed in the `X-Request-Id` response header and put into the request context; a logging handler adds `request_id` to every line logged with a context.
- One line per request, from a middleware, with an allowlist of fields: `request_id`, `method`, `route` (the mux pattern), `status`, `duration_ms`, `bytes`, `error_code` for an error envelope, and `tenant_id` when the handler knows it. For an ingest request with events of several tenants the line carries `tenants` (the count) instead. Tokens, the `Authorization` header, bodies and query strings are never logged.
- Probe requests (`/healthz`, `/readyz`) are logged at `debug`; `5xx` at `warn`.
- A batch is written for many requests, so the batch error log has no request id.

## Alternatives considered

- Text logs: not machine-readable for an aggregator.
- Log the body at debug level: tokens and customer data in logs, even if "only in debug".
- A logging framework (zap, zerolog): `slog` is in the standard library (ADR 0023).

## Consequences

A failed request is found by its id, which the client can quote from the response header. Per-tenant analysis works from the logs (ADR 0039). A client can choose its own id only within the safe pattern; anything else is replaced silently.
