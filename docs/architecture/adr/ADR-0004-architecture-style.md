> Status: accepted · Owner: project owner · Version: 0.1 · Date: 2026-12-14

# ADR-0004 — Architecture style: modular monolith, single deployable

## Context
For a solo developer plus agents, many small services multiply integration surface — exactly
where the old project failed (PDF p. 3, p. 12). It will be tempting to reverse later, so the
reasoning is recorded.

## Decision
One repository, one deployable unit, built as a **modular monolith with firm internal
boundaries**: systems depend on contracts, never on each other's internals; one writer per
piece of data; adapters at every external boundary; one composition root.

## Alternatives considered
- **Microservices** — rejected: integration surface, ops burden, wrong for team size.
- **Unstructured monolith** — rejected: no enforced boundaries, drift returns.
- **Serverless-per-feature** — rejected: same integration-surface problem in a different coat.

## Consequences
- Positive: small integration surface, compiler-enforced boundaries within one build.
- Cost: boundaries are enforced by convention + compiler + import discipline, not by network
  partitions; the governance check and (later) import rules carry that weight.

## Status

accepted

Accepted by the project owner on 2026-12-14 (explicit owner decision; solo-developer project).
