# Swagger UI

A browser page for trying the `metering` API by hand, generated from [api/openapi.yaml](../api/openapi.yaml). It exists in `ENV=local` only. The decision is [ADR 0052](adr/0052-swagger-ui-behind-a-local-proxy.md).

## Using it

1. Start the local stack:

   ```sh
   make up
   ```

2. Open http://127.0.0.1:3201.
3. Press **Authorize** and enter a token of `METERING_API_TOKENS` from `envs/mock.env`, for example `mock-token-not-a-secret-0000000000000001`. The page keeps it across reloads (`PERSIST_AUTHORIZATION`).
4. Open an operation, press **Try it out**, edit the parameters or the body, press **Execute**. The request goes to the running app; the page shows the `curl` equivalent, the status, the headers and the body of the answer.

A short tour of the guarantees:

- `POST /v1/events` with one event answers `{"accepted":1}`. Execute it again with the same `event_id`: the answer is the same, and the usage does not grow (deduplication by `(tenant_id, event_id)`).
- `GET /v1/usage` for that tenant and meter, `granularity=day`, `from` and `to` around today (UTC), returns the sum.
- A body with an unknown field, a wrong token or no token shows the error envelope of the contract (`400`, `401`).

`make down` stops everything, the page included.

## How it works

```
browser ──► 127.0.0.1:3201  swagger (nginx)
                │  /openapi.yaml           api/openapi.yaml, server URL rewritten to http://127.0.0.1:3201
                │  /v1/*, /healthz, /readyz ──► app:8080
                │  everything else          ──► swagger-ui:8080 (the page)
```

`compose.local.yaml` adds two services next to `app` and `postgres`:

- `swagger-ui`: the official `swaggerapi/swagger-ui` image, pinned by tag and digest. It serves the page and is told to load the contract from `/openapi.yaml`. It is not published.
- `swagger`: an `nginx` image, pinned by tag and digest, published on `127.0.0.1:${SWAGGER_HOST_PORT}` (3201, set in `envs/local.env`). Its config is [docker/swagger/nginx.conf](../docker/swagger/nginx.conf).

**Why a proxy.** A page served from another origin than the API may call the API only if the service answers CORS preflight requests. `metering` does not: it is called by other services, not by browsers, and CORS would be a browser concern in every environment for a local tool. The proxy serves the page, the contract and the API from one origin, so no CORS is involved.

**Why the server URL is rewritten.** The contract names the local app as its server, `http://127.0.0.1:3200`; "Try it out" would send requests there, to another origin. The proxy rewrites that URL to the origin the page was opened from, so the requests go back through the proxy. Only the copy the proxy serves is rewritten; `api/openapi.yaml` itself is unchanged.

**What the page shows.** Whatever `api/openapi.yaml` says, read at each page load. A change of the contract needs no change here: reload the page.

## What it is not

- Not in `test`, `load`, `staging`, `production` or `deploy/compose.include.yaml`. The service has no UI and no CORS anywhere.
- Not a client: retries, `Retry-After` and backoff are not applied; for those see [examples/clients/](../examples/clients/).
- The internal port (`/metrics`, pprof, 9090) is not reachable through it; see [prometheus.md](prometheus.md).

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| The page does not open | The stack is not running or port 3201 is taken: `make ps`; change `SWAGGER_HOST_PORT` in `envs/local.env` if needed. |
| `401` on every request | No token or a wrong one: Authorize with a token of `METERING_API_TOKENS` from `envs/mock.env`. |
| `502 Bad Gateway` | The proxy is up but `app` is not ready yet or stopped: `make ps`, `make logs`. |
| `400` on `occurred_at` | It must be RFC 3339 in UTC and inside the accepted window (`APP_OCCURRED_AT_PAST_DAYS`, `APP_OCCURRED_AT_FUTURE`). |
