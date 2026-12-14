> Status: accepted · Owner: project owner · Version: 0.1 · Date: 2026-12-14

# ADR-0005 — Documentation authority hierarchy

## Context
When two documents disagree an agent must know which wins, rather than silently choosing
(PDF pp. 6, 16, drill D4). Code is the truth about behaviour; documentation is the truth
about intent.

## Decision
Authority, highest first:
1. Product principles (`docs/product/principles.md`)
2. Roadmap and stage charters
3. ADRs
4. Registries
5. Stage design documents
6. Status files and handover notes

When code and documentation conflict, resolve with an ADR or a fix — **never** by quietly
editing one to match the other. Every document carries Owner, Status, Version, Date; every
fact lives in exactly one place and everything else links to it.

## Alternatives considered
- **Newest-wins** — rejected: no durability, rewards last edit.
- **No hierarchy** — rejected: agents pick arbitrarily (the drift we are fixing).

## Consequences
- Positive: conflicts are decidable; D4 has a defined answer.
- Cost: some edits require touching the authoritative source, not a copy.
- Enforcement: governance check requires the header fields; D4 drill.

## Status

accepted

Accepted by the project owner on 2026-12-14 (explicit owner decision; solo-developer project).
