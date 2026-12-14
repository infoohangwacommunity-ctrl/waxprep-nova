> Status: draft · Owner: developer · Version: 0.1 · Date: 2026-12-14

# Stage 00 Requirement Traceability

Every Stage 00 requirement in the attached 17-page brief, mapped to a concrete file and an
evidence status. Status key: **done** · **partial** · **blocked** · **n-a** (not applicable,
with reason). Nothing here is marked "done" without a real artifact.

> **Independence caveat:** every automated check below is **author-run**. No drill has been run
> by an independent human/agent, and the project owner has **not** approved. See
> `docs/engineering/acceptance-record.md`.

## Deliverables (PDF pp. 4–7, 13–15)

| # | Requirement | Source | Artifact | Status | Evidence |
|---|-------------|--------|----------|--------|----------|
| R1 | Repository foundation + engineering workflow (default branch, branch protection, PR template, issue templates, ownership file, commit convention, branch size/lifetime) | p.4,13 | `.github/PULL_REQUEST_TEMPLATE.md`, `.github/ISSUE_TEMPLATE/*`, `CODEOWNERS`, `docs/engineering/workflow.md` | **partial** | Branch protection + real CODEOWNERS handles are GitHub **settings**, not files — **blocked** in a local-only pass. Files exist. |
| R2 | Secrets rule day one (no creds; `.env.example` names only; ignore rule) | p.4,13 | `.env.example`, `.gitignore`, `docs/engineering/workflow.md` | **done** | `.gitignore` ignores `.env*` except `.env.example`; `.env.example` has names only. |
| R3 | Unfinished work never merged; lessons file | p.4,13 | `docs/engineering/workflow.md`, `docs/engineering/lessons.md` | **done** | — |
| R4 | Technology baseline + toolchain proof (pinned Node, strict compiler, no `any`, lockfile, install/typecheck/lint/format/test, throwaway fixture) | p.10,15 | `package.json`, `.nvmrc`, `tsconfig.json`, `biome.json`, `pnpm-lock.yaml`, `src/toolchain-fixture/`, ADR-0003 | **done** | `corepack pnpm check` green on Node 24 & 26; planted type error caught. |
| R5 | Linter works with the chosen compiler; lockfile reproduces on fresh clone | p.15 | ADR-0003 (typescript-eslint incompatible → Biome), `pnpm-lock.yaml` | **done** | ERESOLVE proof; `--frozen-lockfile` clean reinstall verified. |
| R6 | Product definition from identity document (verbatim) + non-goals | p.4,12 | `docs/product/product-identity.md` (verbatim), `docs/product/product-definition.md` | **done** | Identity document now supplied verbatim; non-goals sourced from its §8. (Was blocked; unblocked by owner-supplied Document 1.) |
| R7 | Principle register with stable IDs | p.4,12 | `docs/product/principles.md` | **done** | P-01…P-08 sourced from identity document §7. |
| R8 | Glossary; reconcile ECI; record CMT | p.4,12 | `docs/product/glossary.md` | **done** | ECI = *Context Understanding and Investigation*; CMT = *The Central Student–Tutor Experience* (identity doc §5). No invention. |
| R9 | Roadmap verbatim + charter template + Stage 00 charter filled first | p.4,13 | `docs/roadmap/ROADMAP-STATUS.md`, `docs/roadmap/proposed-roadmap-redesign.md`, charters | **blocked** (authoritative roadmap) / **partial** (proposal supplied) | Product identity supplied; **proposed** redesign supplied verbatim; **original approved roadmap still absent**, owner approval outstanding. S01–S19 in ROADMAP-STATUS is marked "proposal only". |
| R10 | ADR system + seed ADRs (use ADRs, one-stage/one-system, no-dup-ownership, authority, tech, style, layout) | p.5,14 | `docs/architecture/adr/README.md` + ADR-0001…0008 | **done** | Index + 8 ADRs (owner-approved 2026-12-14). |
| R11 | Architecture principles document | p.5,14 | `docs/architecture/principles.md` | **done** | 9 rules incl. contracts-only, one-writer, adapters, boundary validation, no-prompt-only logic. |
| R12 | Component ownership registry (reserved, not-started) | p.5,14 | `docs/registries/components.json` | **done** | 11 reserved entries; owners `UNASSIGNED` (not invented). |
| R13 | New-system trigger rule | p.5 | `docs/architecture/principles.md`, `docs/registries/README.md`, ADR-0002 | **done** | — |
| R14 | Shared contract registry (empty except reserved names) | p.5,14 | `docs/registries/contracts.json` | **done** | 9 **reserved** contracts (undefined), version `0.0.0-reserved`. |
| R15 | Contract rules (defined before impl; breaking → new version + ADR; consume registry not impl) | p.5 | `docs/registries/README.md` | **done** | — |
| R16 | Dependency + external-service registry | p.5,14 | `docs/registries/dependencies.json` | **done** | Real toolchain with reason/version/licence/owner/replacement. |
| R17 | Integration map (which stage/system depends on which) | p.5,14 | `docs/registries/integration-map.md` | **done** | Mermaid graph + text fallback + open deps. |
| R18 | Existing-system discovery protocol | p.5,13 | `docs/engineering/discovery-protocol.md` + template | **done** | — |
| R19 | Living repository map (what each dir is for, who owns it) | p.5,13 | `docs/architecture/repository-map.md` | **done** | — |
| R20 | Change control A/B/C + agents never approve/merge | p.6 | `docs/engineering/change-control.md` | **done** | 5 illustrative samples (official D5 set is independent). |
| R21 | Agent handbook (AGENTS.md + task brief + handover) + 3 standing rules | p.6 | `AGENTS.md`, `docs/engineering/agent-handbook.md`, `templates/task-brief.md`, `templates/handover.md` | **done** | Drift note: AGENTS.md canonical, tool files are pointers. |
| R22 | Status tracking (index + per-stage file; advances only with evidence) | p.6 | `docs/engineering/status/README.md`, `status/S00.json` | **done** | Governance enforces "accepted ⇒ evidence". |
| R23 | Documentation authority hierarchy + per-doc owner/status/version/date | p.6 | ADR-0005, `docs/engineering/README.md` | **done** | Governance enforces header fields. |
| R24 | Research record (dated, sources, verify-again flags) | p.7,12 | `docs/research/research-record.md` | **done** | U-1…U-8 flagged unverified. |
| R25 | Risk & assumption register (five findings incl. WhatsApp policy, identity≠phone, cost, Telegram, OWASP) | p.2,3,7,12 | `docs/research/risk-register.md` | **done** | R-01…R-09; R-08 refined (identity supplied, roadmap still blocked). |
| R26 | Security/privacy/data baseline, policy level | p.7 | `docs/architecture/security-privacy-baseline.md` | **done** | — |
| R27 | Governance checks (missing doc, bad registry, ADR sections, broken link, accepted-without-evidence) | p.6,15 | `scripts/governance.ts` (+ tests) | **done** | All five + cross-registry integrity; planted-defect tests. |
| R28 | Stage 00 acceptance record | p.7,15 | `docs/engineering/acceptance-record.md` | **partial** | Draft; not accepted (independent drills + owner approval outstanding). |
| R29 | Repository structure in prose (6 doc sections; root files) | pp.15–16 | `docs/architecture/repository-map.md`, all § | **done** | — |

## Stage 00 exclusions respected (PDF pp. 2, 11–12)

| Exclusion | Respected? | Evidence |
|-----------|-----------|----------|
| Do not design product contracts | **yes** | contracts.json has only *reserved* placeholders, no schemas (`schemaLocation: null`). |
| Do not build the assurance system / CI | **yes** | only the governance conformance check exists; S00 charter says assurance stage takes it over. No CI pipeline. |
| Do not pre-create the source tree | **yes** | only `src/toolchain-fixture/` + `scripts/`; registry reserves ownership, not folders (ADR-0006). |
| Do not write charters for S01–S19 | **yes** | ROADMAP-STATUS lists them as "proposal only"; none written as charters. |

## Acceptance drills (PDF p. 16) — see `docs/engineering/acceptance-drills.md`

| Drill | Possible locally? | Status |
|-------|-------------------|--------|
| D1 cold-start, D2 duplicate-trap, D3 messaging, D4 authority-conflict, D5 change-class, D6 handover, D8 traceability | Via an **independent fresh AI session** (authoring session does not count); owner may also run | **not yet run** (cannot self-certify as independent) |
| D7 fabrication | Needs the **authoritative** (approved) roadmap; a proposal is not sufficient | **blocked** (proposal supplied ≠ authoritative roadmap) |
| D9 structural conformance | Yes (automated) | **author-run pass**; real-tree discrimination proven; independent run pending |
| D10 toolchain reproducibility | Yes (automated part) | **author-run pass** on Node 24 & 26; independent clean-machine pending |

## Reconciliation notes (founder overrides, recorded not silently applied)
- Channels: **WhatsApp + Telegram** (ADR-0008), overriding the brief's and identity document's WhatsApp-only framing.
- Name: **Context Intelligence** (founder); identity document's own name is **WAXPREP**.
- ECI/CMT: **now sourced** from identity document §5 (ECI = Context Understanding and Investigation; CMT = The Central Student–Tutor Experience) — no invention.
- Roadmap: **authoritative roadmap still absent**; the supplied redesign is a **proposal**, not approval.
- Language: TypeScript strict + Node LTS **verified**; `typescript-eslint`+TS7 **incompatible** → Biome (ADR-0003).
