> Status: draft · Owner: project owner · Version: 0.3 · Date: 2026-12-14

# Roadmap Status — authoritative roadmap still BLOCKED; source + proposal supplied

> **Files in this directory and their authority:** see [`SOURCES.md`](SOURCES.md). The raw upload
> `redesigned-construction-roadmap-source.md` and the annotated `proposed-roadmap-redesign.md` are
> **source content / proposal — not the authoritative, owner-approved roadmap**. Any S00–S19 list
> among them is unapproved and must not be treated as the stage list.

## Status summary (three distinct facts)

| # | Fact | Status |
|---|------|--------|
| (a) | **Product identity** supplied by the owner, verbatim. | **SUPPLIED** — `docs/product/product-identity.md` |
| (b) | **Redesigned roadmap** supplied by the owner as a raw upload; annotated proposal alongside. | **SUPPLIED (source + proposal only)** — `redesigned-construction-roadmap-source.md`, `proposed-roadmap-redesign.md` |
| (c) | **Original approved 71-component roadmap** / owner approval of any roadmap. | **STILL ABSENT / UNVERIFIED** — blocked |

> The proposed redesign (`proposed-roadmap-redesign.md`) says of itself: *"This is a proposed
> redesign based on your uploaded roadmap, not a claim that all the original components are
> already implemented."* It is **not** the original roadmap and **not** owner-approved. Its
> proposed stages, boundaries, mappings and "recommended starting sequence" remain
> **proposals**, not decisions (ADR-0001, ADR-0002, ADR-0005). Receiving it is **not** owner
> approval. The ownership/approval gate remains closed.

## What the proposal *does* establish for Stage 00

- It corroborates the Stage 00 purpose and the governance harness (its §"Stage 00" matches
  `docs/architecture/charters/S00-charter.md`).
- It corroborates the no-duplicate-ownership and one-stage-one-system rules already recorded
  in ADR-0002.
- It is a **candidate** stage structure (00–19) that the owner may later approve or override;
  until then it is a reference, not the authoritative stage list.

## Still missing / unverified

- The **authoritative** 71-component roadmap (original), or the owner's explicit approval of a
  consolidated roadmap.
- Therefore the **stage ledger S01–S19 cannot be filled authoritatively**, and the fabrication
  drill (D7) cannot truly pass (see acceptance record).

## Stage ledger (provisional — from the proposal only; NOT approved)

The proposal groups work as Stage 00–19. This is preserved here only so discovery knows what the
proposal *says*; it is **not** an approved stage list and must not be treated as one. See the
verbatim proposal for exact wording.

| Stage | Proposal's name (verbatim source) | Authoritative? |
|-------|-----------------------------------|----------------|
| S00 | Project Definition, Architecture Governance and Development Control | Defined (this repo) |
| S01 | Core Engineering Foundation | Proposal only |
| S02 | Universal Engineering Assurance and Quality Control | Proposal only |
| S03 | Application Runtime and Operational Infrastructure | Proposal only |
| S04 | Internal Communication, Contracts and Dependency Composition | Proposal only |
| S05 | Background Execution and Scheduling Infrastructure | Proposal only |
| S06 | Database, Persistence and Transaction Infrastructure | Proposal only |
| S07 | Identity, Authentication, Authorization and Data Security | Proposal only |
| S08 | Object Storage and Complete Data Lifecycle Management | Proposal only |
| S09 | Unified AI Model Infrastructure | Proposal only |
| S10 | Conversation History, Student Memory and Knowledge Infrastructure | Proposal only |
| S11 | Unified Search, Retrieval, Embedding and Semantic Intelligence Infrastructure | Proposal only |
| S12 | Unified Learning Intelligence Core | Proposal only |
| S13 | Student Learning Assessment, Learning State and Curriculum Intelligence | Proposal only |
| S14 | Unified Messaging, Turn Orchestration and Delivery Infrastructure | Proposal only |
| S15 | Multi-Channel Communication Integrations | Proposal only |
| S16 | Response Experience, Streaming and Interactive Presentation | Proposal only |
| S17 | Multimodal Input and Understanding Infrastructure | Proposal only |
| S18 | Student Workspace, Artifacts and Learning Calendar | Proposal only |
| S19 | Production Deployment, Security, Reliability and Operations | Proposal only |

> Internal caveats in the proposal are preserved: e.g. "Stage 33B remains subject to your
> explicit approval", and "treat the old repository as research material".

## Systems the brief/proposal name (for ownership reservation only)

Reserved in the component registry as "not started", owners `UNASSIGNED`: channel layer, message
lifecycle, conversation history, context understanding & investigation (ECI), the Teacher, the
Quality Judge, the Student Notebook, memory, knowledge relationships, relationship discovery,
assurance system. These are **not** a stage list.

## Unblock action (owner)

Either (1) provide the original 71-component roadmap, or (2) explicitly approve a consolidated
roadmap (e.g. this proposal, possibly amended). Until one of these happens, roadmap-dependent
acceptance stays blocked.
