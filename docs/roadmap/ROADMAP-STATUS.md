> Status: approved · Owner: project owner · Version: 1.0 · Date: 2026-12-14

# Roadmap Status — the redesigned roadmap is AUTHORITATIVE (owner-adopted)

> **Owner decision (ADR-0009, 2026-12-14):** the redesigned construction roadmap is adopted as the
> **authoritative** roadmap. The original 71-component roadmap is **retired as a prerequisite**
> (its successor supersedes it). See [`docs/architecture/adr/ADR-0009-adopt-redesigned-roadmap.md`](../architecture/adr/ADR-0009-adopt-redesigned-roadmap.md).

## Status

| # | Fact | Status |
|---|------|--------|
| (a) | **Product identity** — owner-supplied, verbatim. | **SUPPLIED** — `docs/product/product-identity.md` |
| (b) | **Construction roadmap** — owner-supplied, verbatim, **adopted**. | **AUTHORITATIVE** — `docs/roadmap/redesigned-construction-roadmap-source.md` (SHA-256 `983a4c4d…f98d`, byte-exact) |
| (c) | **Original 71-component roadmap.** | **RETIRED as a prerequisite** — superseded by (b) per ADR-0009 |

Byte-exactness: the adopted file is not edited (its bytes are the artifact); authority is recorded
here and in [`SOURCES.md`](SOURCES.md), linked from beside it.

## Stage ledger — AUTHORITATIVE (from the adopted roadmap)

The adopted roadmap defines Stage 00–19. Names below are quoted from it. **"Authoritative" here
means the stage *identity/scope* is fixed; each stage's detailed charter is still written at that
stage's start, after its own research.** Nothing here is implemented.

| Stage | Name (from the adopted roadmap) | Status |
|-------|--------------------------------|--------|
| S00 | Project Definition, Architecture Governance and Development Control | in-verification (this repo) |
| S01 | Core Engineering Foundation | not started |
| S02 | Universal Engineering Assurance and Quality Control | not started |
| S03 | Application Runtime and Operational Infrastructure | not started |
| S04 | Internal Communication, Contracts and Dependency Composition | not started |
| S05 | Background Execution and Scheduling Infrastructure | not started |
| S06 | Database, Persistence and Transaction Infrastructure | not started |
| S07 | Identity, Authentication, Authorization and Data Security | not started |
| S08 | Object Storage and Complete Data Lifecycle Management | not started |
| S09 | Unified AI Model Infrastructure | not started |
| S10 | Conversation History, Student Memory and Knowledge Infrastructure | not started |
| S11 | Unified Search, Retrieval, Embedding and Semantic Intelligence Infrastructure | not started |
| S12 | Unified Learning Intelligence Core | not started |
| S13 | Student Learning Assessment, Learning State and Curriculum Intelligence | not started |
| S14 | Unified Messaging, Turn Orchestration and Delivery Infrastructure | not started |
| S15 | Multi-Channel Communication Integrations | not started |
| S16 | Response Experience, Streaming and Interactive Presentation | not started |
| S17 | Multimodal Input and Understanding Infrastructure | not started |
| S18 | Student Workspace, Artifacts and Learning Calendar | not started |
| S19 | Production Deployment, Security, Reliability and Operations | not started |

The roadmap also preserves two internal caveats that remain in force: **Stage 33B remains subject
to explicit owner approval**, and the old repository is **research material** — a component is
reused only after its design and implementation pass review against the new architecture.

## What adoption does NOT do
- It does **not** accept Stage 00 (still in verification; see the acceptance record).
- It does **not** implement any stage or capability.
- It does **not** assign component owners to stages: `docs/registries/components.json` keeps
  `UNASSIGNED` until each stage begins, so ownership is reserved, not fabricated.

## Superseded duplicate
An earlier, separately annotated copy (`proposed-roadmap-redesign.md`) has been **superseded and
removed**; its verbatim body was the same source document, preserved byte-exact in
`redesigned-construction-roadmap-source.md`. Nothing is lost.
