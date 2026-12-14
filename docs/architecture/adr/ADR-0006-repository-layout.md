> Status: accepted · Owner: developer · Version: 0.1 · Date: 2026-12-14

# ADR-0006 — Repository layout approach

## Context
Stage 00 must **not** pre-create the source tree; a folder is created by the stage that owns
it. Pre-creating empty folders makes agents fill them with whatever is nearest (PDF p. 2,
pp. 15–16).

## Decision
- Documentation lives under `docs/` in six sections: `product`, `roadmap`, `architecture`
  (principles, repository map, ADRs, charters), `registries`, `engineering` (workflow, change
  control, agent handbook, templates, handovers, status), `research`.
- Product source code does **not** exist yet. Its future location is reserved in the
  component registry, not created as folders.
- The only code in Stage 00: the toolchain fixture (`src/toolchain-fixture/`) and the
  governance check (`scripts/`), both labelled Stage 00 property.

## Alternatives considered
- **Pre-create `src/domain|application|infrastructure/...`** — rejected: pre-decides systems
  not yet researched (the exact anti-pattern in the brief).
- **Everything flat at root** — rejected: no ownership map for discovery.

## Consequences
- Positive: no premature structure; the map tells discovery where to look.
- Cost: the first code stage creates its folders and updates the repository map.

## Status

accepted

Accepted by the project owner on 2026-12-14 (explicit owner decision; solo-developer project).
