# 0028. Contract first: `api/openapi.yaml` is the source of truth

## Status

Accepted

## Date

2026-11-28

## Context

The service is used by demo applications in Ruby, PHP and Python. They integrate only through HTTP, without an SDK, so the contract is the whole integration surface. If the contract is derived from the code, it drifts and clients learn the behaviour by trial.

## Decision

- The HTTP API is described in `api/openapi.yaml` (OpenAPI 3.1), written before the code that implements it.
- The file is the source of truth: limits, formats, error codes and guarantees are defined there, and the code follows it. A change of behaviour starts with a change of the contract.
- The contract is validated in `make lint` (ADR 0036).

## Alternatives considered

- Generate the specification from Go code or annotations: the contract follows whatever the code does, and decisions are made implicitly while coding.
- Generate the Go server from the specification: a code generator and its runtime as dependencies for a handful of routes (ADR 0023).
- Describe the API in the README only: not machine-checkable, no examples validated against schemas.

## Consequences

Clients can be written from the contract alone. The service and the file can still diverge, because nothing generates one from the other; the handler tests are written against the contract and the review checks both.
