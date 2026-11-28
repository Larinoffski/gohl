# 0032. Authentication by an application bearer token, `tenant_id` trusted

## Status

Accepted

## Date

2026-11-28

## Context

The clients of the service are backend applications (the demos), each serving many tenants. End users never call the service directly. Issuing a credential per tenant would push tenant management into the service.

## Decision

- Every request to `/v1/*` carries `Authorization: Bearer <token>`. A token identifies a client application, not a tenant.
- `tenant_id` in the request body or query is trusted from an authenticated application: it may write events for and read usage of any tenant.
- Tokens are configured through environment variables (ADR 0016) and compared in constant time. A missing or unknown token is `401 unauthorized`.
- `/healthz` and `/readyz` are unauthenticated.

## Alternatives considered

- A token per tenant, binding `tenant_id` to the credential: isolates tenants inside the service, but the service then owns tenant provisioning, which the demos already do.
- mTLS between services: stronger identity, but certificate management is out of proportion for the MVP.
- No authentication on an internal network: one misconfigured port exposes writes to billing data.

## Consequences

The service is simple to integrate and has no tenant registry. A leaked application token gives access to all tenants of that application; tenant isolation is the client application's responsibility. Tenant-scoped credentials can be added later without changing the request format.
