> Status: accepted · Owner: developer · Version: 0.1 · Date: 2026-12-14

# ADR-0003 — Technology baseline (TypeScript strict, Node LTS, toolchain)

## Context
The old build was Python. The founder wants TypeScript in strict mode on Node LTS, with the
brief's proposed toolchain treated as **recommendations subject to real compatibility
verification**, not facts (PDF pp. 8–10, 12). This ADR records what was actually verified on
2026-12-14 in this environment, and the deviations from the brief's recommendations.

## Decision
- **Language:** TypeScript, `strict` plus extra strictness (`noUncheckedIndexedAccess`,
  `exactOptionalPropertyTypes`, `noImplicitOverride`, `noFallthroughCasesInSwitch`,
  `noPropertyAccessFromIndexSignature`, `noUnusedLocals/Parameters`, `verbatimModuleSyntax`).
- **Compiler:** `typescript@7.0.2` (current stable; the native-port line). **`any` is
  forbidden** and `as` casts must be justified; explicit `any` fails the linter.
- **Runtime:** **Node 26 LTS** (the authoritative choice, per the brief and the founder).
  - **Exact development pin:** `.nvmrc` = `26.15.0` (Node 26 LTS, codename "Lithium").
  - **Supported range:** `package.json` `engines.node` = `>=26.0.0`.
  - **Verified evidence:** the full stack (tsc, vitest, biome, zod) passes on **26.15.0** (the
    pin). It also passes on the build sandbox's default **24.22.3**; that is *below* the pin and
    is **not** the authoritative runtime — the sandbox simply happened to ship it.
- **Package manager:** `pnpm@12.29.0` via `corepack`, committed lockfile.
- **Test runner:** `vitest@5.1.2` (+ `@vitest/coverage-v8`).
- **Formatter + linter:** `@biomejs/biome@2.6.11` (single tool, `noExplicitAny: error`).
- **Schema validation at boundaries:** `zod@4.6.7`.

## Verified evidence (2026-12-14)
| Check | Result |
|-------|--------|
| `tsc -v` on TS 7.0.2 | 7.0.2 ✓ |
| Strict compile of valid code | exit 0 ✓ |
| Deliberate type error caught | `TS2322` ✓ |
| Biome flags explicit `any` | 2 errors ✓ |
| Vitest runs (Node 24 and Node 26) | pass ✓ |
| Zod boundary validation | ok:true / bad:false ✓ |
| **`typescript-eslint@8.75.0` + TS 7** | **ERESOLVE — peer `typescript >=4.8.4 <6.1.0`; incompatible** ✗ |

## Alternatives considered and rejected
- **ESLint + typescript-eslint (brief's alternative).** **Rejected — empirically incompatible
  with TypeScript 7.** Its peer range is `<6.1.0`; it also depends on a compiler programmatic
  API that TS 7.0 does not yet ship (PDF p. 9). The brief itself anticipated this and allowed
  Biome or a compatibility alias; we take Biome.
- **TypeScript 6 to keep typescript-eslint.** Rejected: gives up TS 7's default-strict, fast
  compiler for a linter, contrary to the founder's TypeScript-strict priority. Revisit if a
  type-aware ESLint ruleset becomes a hard requirement.
- **pnpm vs npm.** pnpm chosen for strict, fast, reproducible installs; matches the brief's
  recommendation and confirmed to work via corepack.

## Consequences
- Positive: one formatter+linter, compiler that fails the build on contract mismatches, fast.
- Cost/risk: Biome is not type-aware (it will not use the compiler's type graph); type-level
  guarantees come from `tsc`, lint-level from Biome. Recorded as a limitation.
- A future move to ESLint requires a superseding ADR once typescript-eslint supports TS 7.
- Coverage gate: Stage 00 sets none (no product code); the assurance stage owns coverage policy.

## Status

accepted

Accepted by the project owner on 2026-12-14 (explicit owner decision; solo-developer project).
