> Status: draft · Owner: project owner · Version: 0.2 · Date: 2026-12-14

# Stage 00 Acceptance Record

> **NOT ACCEPTED.** Stage 00 is **not** formally accepted. This record separates four things
> that are easy to conflate:
>
> | Claim | Status |
> |-------|--------|
> | Owner **authorized opening the PR** | **Yes** (owner direction, 2026-12-14) |
> | Owner **reviewed** the work and reports having run the tests (and another agent's run) | **Owner-reported** — not an independent verification artifact in this repo |
> | **Architecture/document approval** (ADRs, governance docs) | **ADRs approved by owner** (all eight, 2026-12-14); governance docs still `draft` pending owner sign-off |
> | **Stage 00 acceptance** | **NOT accepted** — acceptance tests + evidence still required (see below) |
>
> Acceptance (of the *stage*, not of opening a PR) still requires: the acceptance drills run with
> recorded evidence, all open decisions made or explicitly deferred with the owner, and the
> **project owner's explicit acceptance**. PR-open authorization and owner-reported test runs are
> **not** stage acceptance. Agents cannot approve or accept.
>
> **Solo-developer workflow.** WaxPrep Nova has **one** human (the owner). There is no second
> developer or maintainer. The brief's "second person runs the drills" independence rule is
> adapted per owner direction (see `docs/engineering/acceptance-drills.md` §Independence): an
> **independent fresh AI session** may run the drills and produce evidence; it still does not
> replace the owner's authority to accept.
>
> **Source update (2026-12-14):** the **product identity** (`docs/product/product-identity.md`) and
> a **roadmap redesign** (`docs/roadmap/redesigned-construction-roadmap-source.md`) is supplied and was **adopted as authoritative by the owner (ADR-0009)**
> verbatim. This unblocks the product-definition / ECI / CMT items. It does **not** unblock stage
> acceptance: the roadmap question is **resolved (ADR-0009)**; what remains is the acceptance drills
> with independent evidence and final owner stage acceptance.

## Architectural approval vs stage acceptance (important distinction)

- **Approved (architecture):** all eight ADRs (ADR-0001…ADR-0008) — owner-approved 2026-12-14.
- **Not implied by that approval:** that the capabilities described in the ADRs are implemented, or
  that Stage 00 is accepted. Implementation and acceptance must be supported by repository
  evidence (see `docs/engineering/traceability.md` and the drills).

## Delivered (this local pass — 2026-12-14)

- Repository foundation and workflow docs (`docs/engineering/workflow.md`), secrets rule,
  `.env.example` (names only), `.gitignore`.
- Acceptance drills defined **before** the artifacts (`docs/engineering/acceptance-drills.md`).
- Product definition (provisional), glossary (with open ambiguities), principle register.
- Roadmap: **adopted as authoritative** (ADR-0009) + charter template + S00 charter.
- ADR system + 8 seed ADRs (**accepted** by owner 2026-12-14).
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
| Full gate (pin) | `corepack pnpm check` | **26.15.0** (`.nvmrc`) | PASS (exit 0) — tsc + biome 13 files + **16/16** tests + governance 0 errors |
| Full gate (sandbox) | `corepack pnpm check` | 24.22.3 | PASS (exit 0) — same result; sandbox default, below the pin |
| Typecheck (strict) | `corepack pnpm typecheck` | 26.15.0 | PASS (exit 0) |
| Planted type error caught | `tsc` with `_neg.ts` | 24.22.3 | **FAIL as intended** — `TS2322` (exit 1) |
| Biome flags `any` | scratch repo | 24.22.3 | 2 errors on explicit `any` (discriminating) |
| Tests | `corepack pnpm test` | 26.15.0 | PASS — **16/16** (3 files) |
| Governance | `corepack pnpm governance` | 24 & 26 | PASS — **0 errors, 0 warnings** |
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
runs that document's drill; under the solo-developer adaptation an independent fresh AI session
may produce drill evidence (see `acceptance-drills.md`), while the owner retains acceptance
authority.
No such independent run has happened. Do not read this record as acceptance.

## Known limitations
- **Roadmap resolved (R-08).** Owner adopted the redesigned roadmap (ADR-0009); the stage ledger is
  authoritative. Remaining gaps are educational, not roadmap: component→stage owners stay
  `UNASSIGNED` by design until each stage begins, and the drills still need independent evidence.
- Component owners marked `UNASSIGNED` because assigning stages would adopt an unapproved
  roadmap.
- Biome is not type-aware; no type-aware lint until a TS-7-compatible ESLint exists (R-09).
- Branch protection / repo visibility require the owner/dev and GitHub settings — branch
  protection is **active** on `main` (owner-confirmed); real CODEOWNERS now uses the owner
  handle `@infoohangwacommunity-ctrl` (developer handle still unrecorded, not invented).
- No CI pipeline (intentionally out of scope; the assurance stage owns it).

## Dependencies the next stage inherits
- Per-stage charters written at each stage's start (roadmap adopted; nothing implemented yet).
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

Node 26.15.0 (the `.nvmrc` pin) and the sandbox default 24.22.3 both passed the full gate.
This is an **author** run and is **not** independent verification.

## Review corrections applied (2026-12-14, post-review)

Owner-reported review issues were investigated against the files and corrected where confirmed:

1. **ECI/CMT stale claims — CONFIRMED and fixed.** `AGENTS.md` (line ~29), `PROPOSED-PR.md`,
   `components.json` (C-context-understanding, C-student-notebook), `contracts.json` (CT-notebook)
   and the handover still said ECI/CMT were "unresolved"/"expansion". Now they cite the sourced
   definitions from the identity document §5. `glossary.md`, `traceability.md`, `risk-register.md`
   were already correct.

2. **Node version — CONFIRMED and fixed.** `.nvmrc` said `24.22.3` while ADR-0003 claimed it pins
   `26.15.0`, and `package.json engines` was `>=24`. Reconciled to the owner's choice: `.nvmrc`
   `26.15.0`, `engines >=26.0.0`, ADR-0003 and README distinguish **exact pin** vs **range** vs
   **verified evidence** (both 26.15.0 and the sandbox 24.22.3 run the gate, but 26 is authoritative).

3. **Visibility — CONFIRMED and fixed.** Repository is **public** (GitHub API); records said
   "private, all rights reserved". Corrected ADR-0008, LICENSE placeholder, security baseline,
   glossary A-05, risk register A-05. Licence remains an open owner decision (not invented).

4. **Approval/acceptance wording — CONFIRMED and fixed.** The acceptance record now separates:
   owner authorized opening the PR (yes) · owner-reported test runs (owner-reported) · ADR approval
   (granted) · **stage acceptance (still NOT accepted)**.

5. **Solo-developer governance — applied per owner direction.** All eight ADRs flipped
   `proposed → accepted` (owner decision, note added), ADR index updated; change-control,
   workflow, AGENTS.md, CODEOWNERS, drills §Independence and handover adapted to a single owner
   (independent fresh AI session may run drills; authoring session does not count), without
   weakening any check.

## Second review round — findings and disposition (2026-12-14)

An independent cold review of the full PR (head `be8bdcc`) raised findings. Each was verified
against the checked-out tree, then fixed where confirmed. Summary:

| # | Finding | Confirmed? | Disposition |
|---|---------|-----------|-------------|
| F1 | PR head failed the governance gate: the raw roadmap upload had no header → 4 × `doc-header-missing`, tests 15/16 | **Confirmed** | Fixed: raw source uploads are exempt from the header rule via an explicit `RAW_SOURCE_FILES` list in `scripts/governance.ts`; the file stays byte-exact. Any other doc without a header still fails (regression tests added). |
| F2 | Unapproved roadmap sits under `docs/roadmap/` (authority rank 2) with no banner/orphan | **Confirmed** | Mitigated without editing the byte-exact upload: new `docs/roadmap/SOURCES.md` labels it "source content — not approved", linked from `ROADMAP-STATUS.md` and `repository-map.md`; a standing rule added to `AGENTS.md`; and the upload's SHA-256 is now enforced by governance (`raw-source-drift`). |
| F3 | Governance never checks `contractsProvided` against contract `producers` | **Confirmed** | Fixed: added `contract-producer-mismatch` check + planted-defect test. Reproduced before/after. |
| F4 | The one principle→evidence trace cited P-05 (should be P-06, honesty) | **Confirmed** | Fixed in `S00-charter.md` and `components.json`. |
| F5 | Integration map arrows contradicted the registries | **Confirmed** | Fixed: map regenerated from `contracts.json` producers/consumers (cross-checked vs `components.json`). |
| F6 | Contradictory text left by the prior corrections (LICENSE "all rights", "8 proposed ADRs", "empty contract registry", handover "identity not supplied / all ADRs proposed / nothing committed") | **Confirmed** | Fixed across `repository-map.md`, `traceability.md`, `PROPOSED-PR.md`, and the handover; ADRs are `accepted`. |
| F7 | Two deps inside the 7-day supply-chain window (biome 2.6.11 = 2026-12-12; pnpm 12.29.0 = 2026-12-10) | **Confirmed** | **Cannot fix in-session** (time). Biome remains due 2026-12-19; pnpm due 2026-12-17. **Merge-gate blocker until then** per dependency policy. Versions are pinned in the lockfile for reproducibility. |

Non-blocking notes also fixed: fixture path (`fixture.test.ts` → `math.test.ts`), D8 given a
"cannot pass yet" status like D7, D1 table row now includes "next stage", and the branch-protection
wording in `workflow.md` reconciled with `acceptance-record.md`/`CODEOWNERS`.

**Still outstanding for Stage 00 acceptance (unchanged):** authoritative roadmap (or owner approval
of a consolidated roadmap); drills D1–D8 with independent evidence (D4/D6 now materially addressed
by the F2/F6 fixes but not yet re-run); final owner stage acceptance. **Stage 00 is NOT accepted.**
