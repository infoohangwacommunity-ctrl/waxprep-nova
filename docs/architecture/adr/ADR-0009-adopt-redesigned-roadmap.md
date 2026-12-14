> Status: accepted · Owner: project owner · Version: 1.0 · Date: 2026-12-14

# ADR-0009 — Adopt the redesigned construction roadmap as the authoritative roadmap

## Context
The Stage 00 brief requires the repository to hold an **authoritative** construction roadmap
(PDF pp. 4, 8, 13) and forbids inventing stages. Until now the repository recorded the roadmap as
"blocked": the owner had supplied a *redesigned* roadmap that described itself as a proposal
`"not a claim that all the original components are already implemented"`
(`docs/roadmap/redesigned-construction-roadmap-source.md`, line 67), and the **original
71-component roadmap** that it redesigns has never been supplied. The owner has now made an
explicit decision resolving that ambiguity.

## Decision
The owner (final authority; solo-developer project) **adopts the redesigned roadmap as the
authoritative construction roadmap for WaxPrep Nova**, effective 2026-12-14. Specifically:

- The authoritative source is the owner's raw upload,
  `docs/roadmap/redesigned-construction-roadmap-source.md`, pinned byte-exact
  (SHA-256 `983a4c4deba07e89beb4db69c726158f7831c7386ff2c9aeb1ec3de19c37f98d`, 36,585 bytes).
- Consequently the `S00`–`S19` structure in that file **is** the stage list, and the stage ledger
  in `docs/roadmap/ROADMAP-STATUS.md` is authoritative rather than provisional.
- The **original 71-component roadmap is retired as a prerequisite**: it is no longer required,
  because its successor has been adopted. Any reference to the 71-component numbering must carry
  the word "legacy" (PDF p. 4, p. 13).
- Acceptance of this roadmap is **not** acceptance of any stage, and **not** implementation of any
  capability: proposed stage *contents* still require their own charters, and Stage 00 remains
  unaccepted (see `docs/engineering/acceptance-record.md`).

Byte-exactness note: the adopted file is deliberately **not** edited to add a "status" banner,
because its bytes are the artifact. Its authority and status are recorded here and in
`docs/roadmap/SOURCES.md` / `ROADMAP-STATUS.md`, which sit beside it and are linked from it.

## Alternatives considered
- **Keep it as a proposal and wait for the original 71-component roadmap** — rejected by the
  owner: the redesign supersedes it, and waiting indefinitely blocks Stage 00 review on a
  document the owner does not intend to supply.
- **Edit the adopted file to add an "APPROVED" banner** — rejected: it would break the byte-exact
  provenance the owner required, and governance pins the SHA-256.
- **Adopt by editing `ROADMAP-STATUS.md` only, without an ADR** — rejected: a roadmap change is a
  Class C change (`docs/engineering/change-control.md`) and requires an ADR so the decision
  survives as durable history, not chat.

## Consequences
- Positive: the repository now contains an authoritative stage list; the fabrication drill (D7)
  and the roadmap half of the traceability drill (D8) become exercisable; the R-08 blocker closes.
- Cost/risk: the adopted roadmap's stage *contents* are proposals until each stage is chartered;
  adopting a roadmap does not license skipping research per stage. Stage 00 is still not accepted.
- Open: per-stage charters, component→stage assignment (owners are still `UNASSIGNED` until each
  stage begins), and the remaining deps inside the 7-day supply-chain window (F7).

## Status
accepted — approved by the project owner on 2026-12-14 (explicit owner decision; solo-developer
project, no second approver required).
