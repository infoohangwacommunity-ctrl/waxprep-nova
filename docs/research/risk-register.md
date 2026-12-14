> Status: draft · Owner: project owner · Version: 0.1 · Date: 2026-12-14

# Risk & Assumption Register

Seeded from the brief's findings (PDF pp. 2–3, 7, 12). Each risk has an owner and a status.
Volatile external facts carry a "verify again" flag.

| ID | Risk / assumption | Type | Owner | Status | Verify-again |
|----|-------------------|------|-------|--------|--------------|
| R-01 | WhatsApp policy may class the product as a "general-purpose AI assistant" and disallow it. Mitigation: keep scope an educational tutor (product definition). | policy | project owner | open | **yes** |
| R-02 | Provider lock-in (channel/model). Mitigation: adapter rule. | structural | developer | mitigated-by-rule | no |
| R-03 | Agent drift (agents inventing systems/decisions). Mitigation: handbook + drills + governance check. | structural | developer | mitigated-by-rule | no |
| R-04 | Channel scope was ambiguous. **Resolved by founder: WhatsApp + Telegram.** | product | project owner | **resolved** | no |
| R-05 | Student identity ≠ phone number (usernames/BSUID). Student-record stage must design for it. | data | project owner | open | yes |
| R-06 | Messaging cost model uncertain (free vs charged in 24h window). Blocks viability/session design decisions. | business | project owner | open | **yes** |
| R-07 | Audience/jurisdiction/age range unknown; minors may be in scope → privacy/child-safety obligations. | legal/privacy | project owner | open | yes |
| R-08 | **Original 71-component roadmap / owner-approved roadmap still absent.** Product identity and a *proposed* redesign are now supplied, but a proposal is not the authoritative roadmap and not approval. | governance | project owner | **blocker (roadmap only)** | no — resolved only by the original roadmap or explicit approval of a consolidated one |
| R-09 | `typescript-eslint` cannot run on TS 7 → no type-aware ESLint ruleset available. Mitigation: Biome + `tsc`. Revisit at TS 7.1. | tooling | developer | open | yes (track TS 7.1) |

## Assumptions still open (do not treat as decided)
- A-01 · A-02 · A-03 — **RESOLVED (sourced):** ECI and CMT definitions and the "must never
  become" list are supplied verbatim in `docs/product/product-identity.md` (§5, §8).
- A-04 Age range and jurisdiction of students (still open).
- A-05 Repository visibility and licence: visibility is **public** (verified); the **licence**
  remains an open owner decision. (Not "visibility undecided".)
- A-06 Authoritative roadmap / approval of a consolidated roadmap (still open — the supplied
  redesign is a proposal).
