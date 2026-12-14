> Status: draft · Owner: project owner · Version: 0.1 · Date: 2026-12-14

# Stage Charter — S00: Project Definition, Architecture Governance & Development Control

## 1. Purpose of the system
Build the control system every later stage and coding agent operates inside: the rules, maps,
registries and repository skeleton that stop the old failure (independent systems that did not
line up, parallel systems, docs/code drift) from repeating. **Stage 00 builds no product
feature** — no message sent, no model called, no database created (PDF p. 1).

## 2. Components included
None product-facing. Stage 00 builds governance only: documents, registries, and two small
pieces of Stage 00-owned code — the **toolchain fixture** and the **governance check**
(PDF pp. 7, 15, 16).

## 3. Responsibilities statement
- **Owns:** the governance documents, the registries and their rules, the repository map, the
  ADR system, the agent handbook, status tracking, the governance conformance check, and the
  toolchain proof.
- **Does NOT own:** product contracts (owned by later stages), the assurance pipeline
  (owned by the assurance stage), the source tree (created by the stage that owns each
  folder), and charters for Stages 01–19 (written at each stage's start).

## 4. Contracts
- **Consumes:** none (registry is empty except reserved names).
- **Provides:** none. Stage 00 owns the *contract registry and its rules*, not any product
  contract.

## 5. Data owned
No product data. Owns the registry files and status files (governance metadata only). No
student data, ever (see security/privacy baseline).

## 6. Principles enforced
Indirectly, all — by making them testable. Directly: **P-05** honesty-about-knowledge is
encoded as the honesty requirement in the product definition's non-goals. Evidence: principle
register + traceability drill (D8).

## 7. Test strategy (written BEFORE implementation)
The ten acceptance drills in `docs/engineering/acceptance-drills.md`, authored before the
documents. D9 (structural conformance) and D10 (toolchain reproducibility) are automated;
D1–D8 are independent-agent drills. See also `scripts/governance.test.ts`.

## 8. Acceptance criteria and required evidence
- All required documents exist and the governance check passes. Evidence: `corepack pnpm governance`.
- Typecheck, lint, tests pass on the pinned toolchain. Evidence: `corepack pnpm check`.
- Every drill run by someone other than its author, recorded in the acceptance record.
- Every open decision made/recorded or explicitly deferred with an owner.
- Acceptance record reviewed and approved by the **project owner**.

**Current state: not accepted.** Open blockers: missing roadmap + identity documents;
independent verification not yet run; owner approval pending.

## 9. Remaining dependencies left open
- Original roadmap + product identity document (owner).
- Toolchain upgrade path: when `typescript-eslint` supports TS 7, the linter choice may be
  revisited (ADR-0003).
- Branch protection and repository visibility (owner/dev, requires GitHub settings — out of
  scope for the local-only pass).

## 10. Status
`in-verification` (local checks passing; independent drills + owner approval outstanding).
See `docs/engineering/status/S00.json`.
