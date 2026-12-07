# 0053. Prometheus and Grafana for ENV=local, and a dashboard shipped as an artifact

## Status

Accepted

## Date

2026-12-06

## Context

The service exposes Prometheus metrics on its internal port ([ADR 0038](0038-metrics-and-pprof-on-an-internal-port.md), [ADR 0039](0039-prometheus-metrics-carry-no-tenant-label.md)), documented in `docs/prometheus.md`. Nothing collects them: `/metrics` is a snapshot without history, so the behaviour the metrics were designed for (queue fill, batch size under backlog, `503` by reason, write duration) cannot be seen.

Monitoring belongs to the platform a service runs on, not to the service: a production Prometheus and Grafana are shared and operated elsewhere. What a service can own is the dashboard of its own metrics, versioned with them.

## Decision

- `deploy/grafana/metering.json` is the dashboard of the service: overview, HTTP, group commit, process. It selects its data source through a variable, so it can be imported into any Grafana with a Prometheus data source. It changes together with the metrics it shows.
- `compose.local.yaml` adds, in `ENV=local` only:
  - `prometheus`, which scrapes `app:9090` every 5 s and is not published;
  - `grafana`, published on `127.0.0.1:${GRAFANA_HOST_PORT}` (3202), with the Prometheus data source and the dashboard provisioned from files (`docker/grafana/provisioning/`), anonymous read-only access, no login form, the dashboard as the home page.
- Both images are pinned by tag and digest. No Go code and no dependency of the service change.

## Alternatives considered

- Prometheus and Grafana in the staging and production compose files: the service repository would operate monitoring that a platform provides.
- No local stack, only the dashboard file: correct for production, but the dashboard could not be seen or checked without a Grafana at hand.
- A login with a password: a secret to manage for a page bound to `127.0.0.1` that shows no tenant data.

## Consequences

- `make up` starts Grafana at `http://127.0.0.1:3202` with the dashboard; traffic from Swagger UI, `curl` or the example clients shows up within seconds.
- Prometheus keeps its data inside its container: `make down` drops the history.
- A metric renamed or removed in `internal/metrics` needs the same change in `deploy/grafana/metering.json`.
- `test`, `load`, `staging`, `production` and `deploy/compose.include.yaml` are unchanged.
