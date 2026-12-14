<!--
PROPOSED PR DESCRIPTION — LOCAL ONLY. Not submitted. Nothing has been committed,
branched, pushed, or opened as a PR. This file lives in docs/ as a review artifact.
The owner or developer should move/trim it into a real PR body when ready.
-->

> Status: draft · Owner: developer · Version: 0.1 · Date: 2026-12-14

# Stage 00 — Project Definition, Architecture Governance & Development Control

> 🤖 This PR description was drafted by an AI agent (OpenHands, DeepSeekFree profile) on the
> owner's behalf and is **awaiting human review**. Agents do not approve or merge.

## What this is
The complete, locally-buildable **Stage 00** skeleton for **Context Intelligence** (working repo
name WaxPrep Nova): the rules, maps, registries and repository foundation every later stage and
coding agent must operate inside. It builds **no product feature** — no channel integration,
student database, teaching engine, or CI/assurance pipeline.

## Why
The old failure was independently-built systems, parallel systems, and docs/code drift. Stage 00
makes ownership and rules explicit and checkable before any product code exists.

## Scope guardrails (respected)
- Stage 00 only; Stages 01–19 are **not implemented** here (roadmap is authoritative via ADR-0009, but no stage is built).
- No later-stage responsibilities invented.
- No assurance/CI system built (only the minimal governance conformance check; the assurance
  stage takes the pipeline over later).
- Fresh project identity; **no** import of old WaxPrep history/requirements/numbering.

## Founder directions applied (and labelled as founder overrides)
- **Channels: WhatsApp *and* Telegram** (ADR-0008) — overrides the brief's WhatsApp-only default.
- **Name: Context Intelligence**; **ECI/CMT are sourced** from the owner-supplied identity
  document §5 (ECI = Context Understanding and Investigation; CMT = The Central Student–Tutor
  Experience) — not invented.
- **TypeScript strict, Node LTS**, brief's toolchain treated as recommendation and **verified**.

## What is included
- **Foundation:** `README.md`, `AGENTS.md`, `LICENSE` (provisional), `CODEOWNERS`,
  `.gitignore` (ignores `.env*`, `.openhands/`, the task PDF), `.env.example` (names only),
  `.nvmrc`, PR template, issue templates.
- **Toolchain (proven):** `package.json`, `pnpm-lock.yaml`, `tsconfig.json` (strict, no `any`),
  `biome.json`, `vitest.config.ts`, `src/toolchain-fixture/`.
- **Product:** definition (provisional/blocked), glossary, principle register.
- **Roadmap:** status doc + authoritative stage ledger (adopted via ADR-0009) + charter template + filled S00 charter.
- **Architecture:** principles, repository map, security/privacy baseline, ADRs 0001–0008.
- **Registries:** components (11 reserved, owners `UNASSIGNED`), contracts (9 **reserved**,
  undefined), dependencies (real), integration map.
- **Engineering:** workflow, change control, agent handbook, discovery protocol, acceptance
  drills, acceptance record, **traceability matrix**, lessons, status, templates, handover.
- **Research:** research record (unverified flags), risk/assumption register.
- **Governance check:** `scripts/governance.ts` + tests (required docs, registry parse/schema,
  ADR sections, broken links, accepted-without-evidence, **cross-registry integrity**).

## Key verified technical finding
`typescript-eslint@8.75` is **incompatible with TypeScript 7** (peer `typescript <6.1.0`; npm
ERESOLVE). The brief's "ESLint + typescript-eslint" alternative therefore cannot run on the
required TS 7. **Decision: Biome** for format+lint, with `tsc` for type guarantees (ADR-0003).

## Evidence (author-run — NOT independent)
```
corepack pnpm check  →  tsc ✓ · biome 13 files ✓ · vitest 16/16 ✓ · governance 0 errors ✓ (exit 0)
```
Also verified: Node **24.22.3** and **26.15.0** (the `.nvmrc` pin); clean
`rm -rf node_modules && pnpm install --frozen-lockfile`; a planted type error is caught
(`TS2322`); the governance check discriminates on the **real tree** (plants a defect, sees it
fail, restores).

## What is NOT done / blocked (accurate status)
1. **Roadmap + identity:** both supplied since drafting; roadmap adopted as authoritative (ADR-0009).
   Remaining: per-stage charters, not roadmap text.
2. **Acceptance drills D1–D8 not independently run yet** (an independent fresh AI session may run them; the authoring session does not count).
   D9/D10 are author-run only. **Stage 00 is not accepted.**
3. **Stage acceptance** — all eight ADRs are owner-**accepted**; stage acceptance (drills + roadmap) is still outstanding.
4. **GitHub-only items** — branch protection, real CODEOWNERS handles, repo visibility/licence —
   need settings changes, intentionally **not** done in this local-only pass.

## Review guide
- Read order + the six questions: `README.md`.
- Requirement-by-requirement mapping: `docs/engineering/traceability.md`.
- Decisions: `docs/architecture/adr/README.md`.
- Risks/open assumptions: `docs/research/risk-register.md`.

## Checklist
- [ ] `corepack pnpm check` passes
- [ ] No secrets, no real student data, no invented stages/contracts/expansions
- [ ] No GitHub actions performed (local-only)
- [ ] Owner approval required (agents cannot approve)
