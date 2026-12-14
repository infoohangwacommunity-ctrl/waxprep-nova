> Status: draft · Owner: project owner · Version: 0.1 · Date: 2026-12-14

# Stage Charter Template

Every stage fills this in **at its start, after that stage's research**. Boundaries are
decided up front; detail is decided just in time (PDF pp. 2, 4, 13). Stage 00 fills its own
charter first, because it is the template's first test.

---

## Charter fields

**Stage ID:** `S__`
**Stage name:**
**Owner:** (human)
**Status:** not-started | in-research | in-design | tests-designed | in-implementation | in-integration | in-verification | accepted | accepted-with-limitations
**Charter version / date:**

### 1. Purpose of the system
(One paragraph: the job this stage exists to do.)

### 2. Components included
(Named responsibilities this stage builds or changes. Each must exist in the component
ownership registry.)

### 3. Responsibilities statement
- **Owns:** …
- **Does NOT own:** …  (explicit exclusions — the boundary that stops drift)

### 4. Contracts
- **Consumes:** (registry IDs)
- **Provides:** (registry IDs)

### 5. Data owned
(The data this stage is the sole writer of. One writer per piece of data.)

### 6. Principles enforced
(Principle IDs from `docs/product/principles.md` and, for each, how it will be proven.)

### 7. Test strategy (written BEFORE implementation)
(What will be tested, at what level, and how. No implementation starts without this.)

### 8. Acceptance criteria and required evidence
(What "done" means, and the linked evidence that will prove it. "Implemented" = merged,
integrated and verified, never just "code exists".)

### 9. Remaining dependencies this stage leaves open
(What later stages inherit. Feeds the integration map.)

### 10. Status
(Current status + link to the stage status file.)
