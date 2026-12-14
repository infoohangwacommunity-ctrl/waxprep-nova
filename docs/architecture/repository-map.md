> Status: draft · Owner: developer · Version: 0.1 · Date: 2026-12-14

# Repository Map

Plain-language: what each directory is for and who owns it (PDF pp. 5, 13). Tells discovery
where to look.

| Path | Purpose | Owner |
|------|---------|-------|
| `README.md` | Human entry point, read order. | project owner |
| `AGENTS.md` | Canonical agent instructions. | developer |
| `LICENSE` | Placeholder — **no licence granted**; owner decision pending (ADR-0008). | project owner |
| `CODEOWNERS` | Review routing (placeholders pending real accounts). | developer |
| `.gitignore`, `.env.example`, `.nvmrc` | Secrets rule, env names, pinned runtime. | developer |
| `package.json`, `pnpm-lock.yaml`, `tsconfig.json`, `biome.json`, `vitest.config.ts` | Toolchain baseline (ADR-0003). | developer |
| `docs/product/` | Product definition, glossary, principles. | project owner |
| `docs/roadmap/` | Roadmap **status + authoritative stage ledger** (`ROADMAP-STATUS.md`) and the byte-exact adopted roadmap (`redesigned-construction-roadmap-source.md`, ADR-0009). See `SOURCES.md`. | project owner |
| `docs/architecture/` | Principles, repository map, ADRs, charters. | project owner |
| `docs/registries/` | Component, contract, dependency registries. | developer |
| `docs/engineering/` | Workflow, change control, handbook, templates, status, drills, record. | developer |
| `docs/research/` | Dated research record, risk & assumption register. | developer |
| `scripts/` | Stage 00 governance check. | developer |
| `src/toolchain-fixture/` | Stage 00 toolchain proof — **not a system**, replaced by the first code stage. | developer |

## Not present (intentionally)
No product source tree. Product code folders are created by the stage that owns them
(ADR-0006). No empty placeholder directories for future systems.
