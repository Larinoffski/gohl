# 0009. Agents edit env files only with permission

## Status

Accepted

## Date

2026-11-27

## Context

Agents read the committed env files (ADR 0008). Reading is harmless; editing changes the configuration of every environment that loads the file.

## Decision

Agents edit an env file only with the developer's explicit permission, asked for per change; a prior discussion of the change does not stand in for the ask.

## Alternatives considered

- Read and edit freely: an env file change alters the runtime of every service; the per-change permission keeps the human in that loop.

## Consequences

Env file edits stay a deliberate, human-approved step.
