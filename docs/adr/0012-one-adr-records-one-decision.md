# 0012. One ADR records one decision

## Status

Accepted

## Date

2026-11-28

## Context

A status is only precise when it covers exactly one decision. An ADR that bundles several decisions has no honest status once one of them changes: it is neither accepted nor superseded, and an amendment has to describe which part it touches.

## Decision

- One ADR holds one decision and one status.
- A set of related decisions becomes several ADRs that reference each other, not one bundled file.
- A changed decision gets a new ADR; the old ADR's Status section changes to `Superseded by NNNN` and nothing else in it is edited.

## Alternatives considered

- Per-decision statuses inside a bundled ADR: statuses split, but Context, Alternatives and Consequences stay shared, and a reference like "ADR 0002" still points at several decisions at once.
- Bundling until a decision changes: every future change starts with working out what exactly is superseded.

## Consequences

More and smaller ADR files, with cross-references instead of one shared context. A status change is atomic, and a reference names exactly one decision.
