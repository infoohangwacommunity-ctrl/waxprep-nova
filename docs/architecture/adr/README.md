> Status: draft · Owner: developer · Version: 0.1 · Date: 2026-12-14

# Architecture Decision Records

Short, dated, one decision per file. Each states context, decision, alternatives considered
and rejected, consequences, and status (`proposed` | `accepted` | `superseded`). **An accepted
ADR is never edited**; a change is a new ADR that supersedes it and links back (PDF p. 5).

Status note: all eight seed ADRs were **accepted by the project owner on 2026-12-14** (explicit
owner decision; WaxPrep Nova is a solo-developer project). Approval records the architectural
direction only — it does **not** mean the described capabilities are implemented or that Stage 00
is accepted (see `docs/engineering/acceptance-record.md`). An accepted ADR is never edited; a
later change creates a superseding ADR that links back.

## Index

| ADR | Title | Status | Supersedes |
|-----|-------|--------|-----------|
| [ADR-0001](ADR-0001-use-adrs.md) | Use ADRs | accepted | — |
| [ADR-0002](ADR-0002-one-stage-one-system.md) | One stage at a time; no duplicate ownership | accepted | — |
| [ADR-0003](ADR-0003-technology-baseline.md) | Technology baseline (TypeScript strict / Node 26 LTS / toolchain) | accepted | — |
| [ADR-0004](ADR-0004-architecture-style.md) | Architecture style: modular monolith, single deployable | accepted | — |
| [ADR-0005](ADR-0005-documentation-authority.md) | Documentation authority hierarchy | accepted | — |
| [ADR-0006](ADR-0006-repository-layout.md) | Repository layout approach | accepted | — |
| [ADR-0007](ADR-0007-secrets-and-data.md) | Secrets and student-data handling baseline | accepted | — |
| [ADR-0008](ADR-0008-channels-and-licence.md) | Channel scope (WhatsApp + Telegram) and repo visibility/licence | accepted | — |
| [ADR-0009](ADR-0009-adopt-redesigned-roadmap.md) | Adopt the redesigned construction roadmap as authoritative | accepted | retires the 71-component roadmap as a prerequisite |
