# 0052. Swagger UI behind a local proxy, for ENV=local only

## Status

Accepted

## Date

2026-12-06

## Context

`metering` has no user interface: it is an HTTP API for other services. To try it by hand, a developer needs `curl` and a token, and has to read `api/openapi.yaml` to build every request. A page that lists the operations from the contract and sends real requests makes the service easier to show and to explore.

A page served from another origin than the API can call the API only if the service answers CORS preflight requests. The service does not, and should not for this: it is called by other services, not by browsers.

## Decision

- `compose.local.yaml` adds two services, in `ENV=local` only:
  - `swagger-ui`, the official `swaggerapi/swagger-ui` image, which serves the page and loads the contract from `/openapi.yaml`;
  - `swagger`, an `nginx` proxy published on `127.0.0.1:${SWAGGER_HOST_PORT}` (3201). It serves `api/openapi.yaml`, passes `/v1/*`, `/healthz` and `/readyz` to `app`, and everything else to `swagger-ui`.
- The page, the contract and the API share one origin, so "Try it out" works without CORS in the service. The proxy replaces the server URL of the contract (`http://127.0.0.1:3200`) with the origin the page was opened from, so the requests go through it. The contract file itself is unchanged.
- Both images are pinned by tag and digest. The config is `docker/swagger/nginx.conf`.

## Alternatives considered

- CORS in the service: a browser concern in a service-to-service API, in every environment, for a local tool.
- A static page embedded in the binary: more attack surface in production for a local convenience, and code to maintain.
- A hand-written HTML form page: nicer for a demo, but its forms drift from the contract; Swagger UI is generated from it.
- Swagger UI alone, without the proxy, with a second server entry in the contract: the default server would still fail with CORS, and the contract would carry a tooling detail.

## Consequences

- `make up` starts the page at `http://127.0.0.1:3201`; Authorize takes a token of `METERING_API_TOKENS` (`envs/mock.env` locally) and keeps it across reloads.
- `test`, `load`, `staging`, `production` and `deploy/compose.include.yaml` are unchanged: nothing of this is in them.
- The page shows whatever `api/openapi.yaml` says; it needs no update when the contract changes.
