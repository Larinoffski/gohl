# 0048. Load tests: k6 open-model scenarios against the prod image, results not committed

## Status

Accepted

## Date

2026-11-29

## Context

The service promises a latency and a durability trade (ADR 0029) and a bounded behaviour under overload and database outage (ADR 0034, ADR 0042). Those claims need measured numbers, a saturation point and a reproducible method. A load test is easy to get wrong in ways that flatter the service: a closed loop of virtual users slows down together with the server (coordinated omission), a dev image or a tmpfs database changes what is measured, an unbounded load generator becomes the bottleneck, and a run that only counts `200`s cannot tell lost events from slow ones.

## Decision

- **Tool and image.** k6 from the pinned `grafana/k6` image (2.4.0, digest in `compose.load.yaml`), run on the compose network; nothing is installed on the host (ADR 0018). Scenarios are JavaScript in `loadtest/`, sharing `loadtest/lib.js`.
- **Open model.** Every scenario uses `ramping-arrival-rate` (steps up to saturation) or `constant-arrival-rate` (outage), never a loop of virtual users. Saturation is read from the data: queue depth towards capacity, `503 overloaded` or `commit_timeout`, p99 above the threshold, k6 `dropped_iterations`.
- **System under test.** `ENV=load`: `compose.load.yaml` and `envs/load.env`, the `prod` image, migrations applied by the run, a dedicated database (`metering_load`) in its own compose project `metering-load`, never the local or test database. Fake tokens come from `envs/mock.env`, which is now loaded for `load` too.
- **Resource limits.** `app`, `postgres` and `k6` have explicit CPU and memory limits, set in `envs/load.env` and recorded in `docs/performance.md`, so that results are comparable between runs and k6 cannot starve the service.
- **Postgres storage.** A real named volume, not tmpfs, so fsync and WAL cost are part of the commit path. `make load` removes the volume before and after every scenario so each run starts empty.
- **Correctness under load.** A run is also a test: the events the service acknowledged must be what is stored for the run's tenants (checked through `GET /v1/usage` and in SQL). A `503` with a contract code is a tracked outcome, not a script error; any other answer fails a threshold.
- **Results.** Written to `loadtest/results/<scenario>-<timestamp>/` (k6 JSON summary, `docker stats` samples, `/metrics` scrapes, `summary.md`), git-ignored and not committed. `docs/performance.md` records the numbers that matter and how to reproduce them.
- CI does not run load tests.

## Alternatives considered

- Closed-model VU loops (`constant-vus`): simpler, but latency and throughput are hidden when the server slows down; rejected.
- A Go load generator in the repository: more code to maintain and test for no gain over k6.
- tmpfs for Postgres: faster and less noisy, but hides the commit cost that the service is bound by; rejected.
- Running the generator on the host: depends on host installs and competes with the containers for CPU without a limit.
- Committing the results: raw samples are large and tied to one machine; the document keeps the curated numbers.

## Consequences

`make load` reproduces a run on any machine with Docker; numbers from a laptop are relative, not absolute, and the limits shown in the document are part of every result. The Docker VM, other containers and thermal state add noise; `docker stats` of k6 is recorded to show that the generator was not the limit. A saturated run exits k6 with a failed threshold, which the rig records instead of failing. The load environment is a fifth environment next to the four of CI; CI validates only the four.
