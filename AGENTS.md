# AGENTS.md — agent entry point (canonical)

> Status: draft · Owner: developer · Version: 0.1 · Date: 2026-12-14
>
> This is the single canonical agent-instruction file. Tool-specific files (e.g. `CLAUDE.md`)
> must be thin pointers to this file, never copies, to avoid drift (PDF p. 6, p. 14).

## What this project is

**Context Intelligence** (working repo name WaxPrep Nova) — a student-facing educational
**tutor** on **WhatsApp and Telegram**, delivered through a channel-agnostic core. It must be
an educational tutor with a defined scope, **never** a general-purpose assistant.

**Stage 00 only.** This repo is a governance skeleton: no product features, no channel code,
no student data, no teaching engine. Do not build product features here.

## Pre-flight checklist (before you touch anything)

1. Read the stage charter: `docs/architecture/charters/S00-charter.md`.
2. Read the ownership registry: `docs/registries/components.json`.
3. Read the contract registry: `docs/registries/contracts.json` (currently empty).
4. Read the ADR index: `docs/architecture/adr/README.md`.
5. Follow the discovery protocol: `docs/engineering/discovery-protocol.md` and write a
   discovery report before creating anything.
6. Confirm what you are allowed to touch from the task brief: `docs/engineering/templates/task-brief.md`.

## Forbidden actions (hard rules)

- **The roadmap is authoritative** — `docs/roadmap/redesigned-construction-roadmap-source.md`,
  adopted by ADR-0009. Quote S00–S19 from it; do not invent stages. Adoption fixes stage identity
  only; each stage's charter is written at that stage's start.
- **Never invent stages, contracts, or decisions.** Where the roadmap does not say, stop and ask.
  (ECI and CMT are **sourced** from the owner-supplied identity document §5: ECI = *Context
  Understanding and Investigation*; CMT = *The Central Student–Tutor Experience*. Do not invent
  other expansions.)
- **Never weaken a check, delete a test, or bypass a gate** to make something pass.
- **Never work in more than one stage**, and never touch another stage's owned modules except
  through contracts.
- **Never create a system without a registry entry + ADR first** (datastore, queue, service,
  integration, new top-level module, or any duplicate existing contract).
- **Never write secrets or real student data** into any file, fixture, or log.
- **Never approve or merge your own work.** The project owner approves and merges; agents have
  no approval authority.
- **Never push to remote or open PRs** without explicit human instruction for that specific action.

## Authority

The documentation authority hierarchy is in `docs/engineering/README.md` §Authority
(highest: product principles → roadmap/charters → ADRs → registries → design docs → status).
If two documents disagree, follow the hierarchy and **propose an ADR**; do not silently choose.

## The commands

```bash
corepack pnpm install
corepack pnpm typecheck && corepack pnpm lint && corepack pnpm test && corepack pnpm governance
```

## Where the truth lives

Point, do not copy. Start from `README.md` and the "read in this order" list.
