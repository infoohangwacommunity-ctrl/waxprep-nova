> Status: accepted · Owner: developer · Version: 0.1 · Date: 2026-12-14

# ADR-0001 — Use Architecture Decision Records

## Context
Agents arriving cold need the history of *why* the codebase is shaped as it is. Chat
decisions that are not written down do not exist (PDF p. 5, p. 13). The old project failed
partly because intent lived nowhere durable.

## Decision
Record every architecture-level decision as a short, dated ADR: context, decision,
alternatives considered and rejected, consequences, status. An **accepted ADR is never
edited**; a change creates a new superseding ADR that links back.

## Alternatives considered
- **A wiki / long design doc** — rejected: not reviewable per-decision, hard to supersede cleanly.
- **Commit messages only** — rejected: not discoverable for a cold agent.
- **No records (chat only)** — rejected: this is the exact failure mode we are preventing.

## Consequences
- Positive: durable, reviewable "why"; clean supersession history.
- Cost: one small file per decision; discipline to write it.
- Enforcement: governance check requires each ADR to carry its required sections (D9).

## Status

accepted

Accepted by the project owner on 2026-12-14 (explicit owner decision; solo-developer project).
