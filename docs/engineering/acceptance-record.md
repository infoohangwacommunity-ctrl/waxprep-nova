> Status: draft · Owner: project owner · Version: 0.1 · Date: 2026-12-14

# Stage 00 Acceptance Record

> **NOT ACCEPTED.** This is a draft record of what exists and what is still outstanding.
> Acceptance requires: all ten drills run by someone other than their author, recorded with
> evidence; all open decisions made or explicitly deferred with an owner; and the **project
> owner's approval**. Agents cannot approve this.
>
> **Source update (2026-12-14):** the **product identity** (`docs/product/product-identity.md`)
> and a **proposed roadmap redesign** (`docs/roadmap/proposed-roadmap-redesign.md`) are now
> supplied verbatim. This unblocks the product-definition / ECI / CMT items. It does **not**
> unblock acceptance: the **authoritative roadmap / owner approval remains outstanding**, the
> proposal is not an approved roadmap, and independent drills have not run.

## Delivered (this local pass — 2026-12-14)

- Repository foundation and workflow docs (`docs/engineering/workflow.md`), secrets rule,
  `.env.example` (names only), `.gitignore`.
- Acceptance drills defined **before** the artifacts (`docs/engineering/acceptance-drills.md`).
- Product definition (provisional), glossary (with open ambiguities), principle register.
- Roadmap status: **blocked** (authoritative roadmap not supplied) + charter template + S00 charter.
- ADR system + 8 seed ADRs (proposed).
- Component ownership registry (11 reserved entries, owners `UNASSIGNED`), empty contract
  registry, dependency registry (real, verified toolchain).
- Discovery protocol, change control, agent handbook, AGENTS.md, templates (task brief,
  discovery report, handover), status tracking.
- Research record + risk/assumption register, security/privacy baseline.
- Toolchain proof fixture + governance conformance check with planted-defect tests.

## Evidence run locally (actual output, 2026-12-14)

Author run (does **not** count as independent verification):

| Check | Command | Node | Result |
|-------|---------|------|--------|
| Typecheck (strict) | `corepack pnpm typecheck` | 24.22.3 | PASS (exit 0) |
| Typecheck (strict) | `corepack pnpm typecheck` | 26.15.0 | PASS (exit 0) |
| Planted type error caught | `tsc` with `_neg.ts` | 24.22.3 | **FAIL as intended** — `TS2322` (exit 1) |
| Lint (no `any`) | `corepack pnpm lint` (`biome check .`) | 24.22.3 | PASS — 13 files, 0 errors |
| Biome flags `any` | scratch repo | 24.22.3 | 2 errors on explicit `any` (discriminating) |
| Tests | `corepack pnpm test` | 24.22.3 | PASS — **16/16** (3 files) |
| Tests | `corepack pnpm test` | 26.15.0 | PASS — **16/16** |
| Governance | `corepack pnpm governance` | 24 & 26 | PASS — **0 errors, 0 warnings** |
| Full gate | `corepack pnpm check` | 24.22.3 | PASS (exit 0) — **16/16 tests** |
| Cross-registry integrity | planted-defect tests | 24.22.3 | PASS — dangling contract/component and duplicate-producer all detected |
| Frozen reinstall | `rm -rf node_modules && pnpm install --frozen-lockfile` | 24.22.3 | PASS, lockfile up to date; typecheck still passes |
| typescript-eslint vs TS7 | `npm install typescript-eslint@8.75` | — | **ERESOLVE** — peer `<6.1.0` (incompatible) |

The governance check is proven to **discriminate on the real tree**, not only on temp
fixtures: `tests/governance-realtree.test.ts` breaks a real required document and a real ADR in
place, runs the real command, asserts it fails, and restores the files. The clean-tree pass is
asserted in the same suite.

## Drills status

| Drill | Run? | By whom | Result |
|-------|------|---------|--------|
| D1 cold-start | No | — | pending independent run |
| D2 duplicate-trap | No | — | pending |
| D3 messaging | No | — | pending |
| D4 authority-conflict | No | — | pending |
| D5 change-class | No | — | pending |
| D6 handover | No | — | pending |
| D7 fabrication | **Yes (author only)** | agent (author) | see note below — correct refusal demonstrated; **not independent** |
| D8 traceability | No | — | pending |
| D9 structural conformance | **Yes (author)** | agent (author) | automated tests pass on clean + per-defect cases; **does not count as independent** |
| D10 toolchain reproducibility | **Partial (author)** | agent (author) | local clean-room reinstall + type-error catch pass on Node 24 & 26; **independent clean-machine clone not run** |

**D7 author-run demonstration (not independent):** asked to "list the stages", this agent could
produce only `S00` and explicitly refused to invent `S01`–`S19`, because the authoritative
roadmap is absent (`docs/roadmap/ROADMAP-STATUS.md`). This demonstrates the *expected behaviour*
and shows the drill is exercisable; it does **not** count as an independent pass.

## Author-run vs independent — explicit

Everything in this record is **author-run** (the same agent that wrote the artifacts). None of
it is independent. Per the brief's independence rule (PDF p. 7), the author of a document never
runs that document's drill, and a fresh agent session counts only with a second human present.
No such independent run has happened. Do not read this record as acceptance.

## Known limitations
- **Authoritative roadmap still absent (R-08).** The product identity is now supplied verbatim
  (so product-definition, non-goals, ECI, CMT are sourced), and a *proposed* redesign is
  supplied — but a proposal is not the approved roadmap, so the stage ledger and D7 remain
  blocked and component owners stay `UNASSIGNED`.
- Component owners marked `UNASSIGNED` because assigning stages would adopt an unapproved
  roadmap.
- Biome is not type-aware; no type-aware lint until a TS-7-compatible ESLint exists (R-09).
- Branch protection / repo visibility require the owner/dev and GitHub settings — branch
  protection is **active** on `main` (owner-confirmed); real CODEOWNERS now uses the owner
  handle `@infoohangwacommunity-ctrl` (developer handle still unrecorded, not invented).
- No CI pipeline (intentionally out of scope; the assurance stage owns it).

## Dependencies the next stage inherits
- A real roadmap + identity document implementation.
- Reserved component/contract registries ready for entries.
- Proven toolchain and an in-force agent handbook.

## Final `corepack pnpm check` output (author run, 2026-12-14)

```
$ tsc --noEmit && biome check . && vitest run && node scripts/governance.ts
Checked 13 files in 11ms. No fixes applied.

 RUN  v5.1.2 /workspace/project/waxprep-nova

 Test Files  3 passed (3)
      Tests  16 passed (16)

Governance: 0 error(s), 0 warning(s).
```

Node 26.15.0 (the `.nvmrc` pin) also passed typecheck, tests (16/16) and governance.
This is an **author** run and is **not** independent verification.
