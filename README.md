> Status: draft · Owner: project owner · Version: 0.1 · Date: 2026-12-14

# Context Intelligence

> Working repository name: **WaxPrep Nova** (a fresh project; no import of old WaxPrep
> history, context, memory, requirements or numbering).
>
> **Stage 00 only.** This repository is currently a **governance skeleton**. It contains **no
> product features**: no channel integration, no student database, no teaching engine, no full
> CI/assurance system. Later stages do not exist here yet.

Context Intelligence is a student-facing educational **tutor** delivered over messaging
(**WhatsApp and Telegram**). It is deliberately an educational tutor with a defined scope, not
a general-purpose assistant. See [`docs/product/product-definition.md`](docs/product/product-definition.md).

## For a person arriving cold — read in this order

1. [`docs/product/product-definition.md`](docs/product/product-definition.md) — what it is, non-goals
2. [`docs/product/glossary.md`](docs/product/glossary.md) — shared vocabulary
3. [`docs/roadmap/ROADMAP-STATUS.md`](docs/roadmap/ROADMAP-STATUS.md) — which stage we are in (**currently blocked**)
4. [`docs/registries/components.json`](docs/registries/components.json) — who owns what
5. [`docs/engineering/change-control.md`](docs/engineering/change-control.md) — how change is approved
6. [`docs/engineering/acceptance-drills.md`](docs/engineering/acceptance-drills.md) — how a stage is accepted

## The six Stage 00 questions — answered in one hop

Stage 00 passes when a cold person or agent can answer these without asking (PDF pp. 1–2):

| Question | Answer lives in |
|----------|-----------------|
| What is this, and what must it never become? | [`docs/product/product-definition.md`](docs/product/product-definition.md) |
| What exists, and who owns each responsibility? | [`docs/registries/components.json`](docs/registries/components.json) |
| Which stage now, and next? | [`docs/engineering/status/README.md`](docs/engineering/status/README.md) (+ [`docs/roadmap/ROADMAP-STATUS.md`](docs/roadmap/ROADMAP-STATUS.md)) |
| What am I forbidden to create? | [`AGENTS.md`](AGENTS.md) §Forbidden actions, [`docs/architecture/principles.md`](docs/architecture/principles.md) |
| How does a change get approved? | [`docs/engineering/change-control.md`](docs/engineering/change-control.md) |
| How is a stage accepted? | [`docs/engineering/acceptance-drills.md`](docs/engineering/acceptance-drills.md) |

## Working commands (verified toolchain)

```bash
corepack pnpm install     # install (pinned via packageManager)
corepack pnpm typecheck   # tsc --noEmit (strict)
corepack pnpm lint        # biome check (no explicit any)
corepack pnpm test        # vitest run
corepack pnpm governance  # Stage 00 structural conformance check
corepack pnpm check       # all of the above in order
```

Runtime: **Node 26 LTS**, exact dev pin `26.15.0` in [`.nvmrc`](.nvmrc) (`engines: >=26`).
Language: TypeScript strict. See [`ADR-0003`](docs/architecture/adr/ADR-0003-technology-baseline.md).

## Current status

Stage 00 is **in verification, not accepted**. PR #1 is open with owner authorization; all eight
ADRs are owner-approved. Still outstanding for **stage acceptance**: the authoritative roadmap (or
owner approval of a consolidated roadmap), and the acceptance drills run with independent
evidence. See [`docs/engineering/acceptance-record.md`](docs/engineering/acceptance-record.md).
