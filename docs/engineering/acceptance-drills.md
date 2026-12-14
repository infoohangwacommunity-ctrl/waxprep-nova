# Stage 00 Acceptance Drills

> Status: draft · Owner: project owner + developer · Version: 0.1 · Date: 2026-12-14
> Authority: derived from the Stage 00 brief (research PDF `1797259983859-21d20e12.pdf`, pp. 7, 16).

These drills are written **before** the governance documents, so the documents are graded
against a standard fixed in advance rather than one invented afterwards
(PDF p. 2 "Tests before implementation"; p. 16 "Tests designed before implementation").

They are the acceptance test for Stage 00 itself. Stage 00 exists so that a person or a
coding agent who has never seen WaxPrep / Context Intelligence can open the repository and
answer six questions without asking anyone (PDF pp. 1–2, 10–11):

1. What is this product, and what must it never become?
2. What already exists, and who owns each responsibility?
3. Which stage are we in, and what is the next one?
4. What am I forbidden to create?
5. How does a change get approved?
6. How is a stage accepted?

## Independence rule (solo-developer adapted)

The brief's rule was written for a two-person team: "the author of a document never runs that
document's drill; the other person runs it with a fresh agent session." WaxPrep Nova has **one**
human (the project owner) and no second developer/maintainer, so this is adapted per owner
direction **without weakening the check**:

- The **authoring agent session does not count** as independent for the drills it wrote.
- An **independent fresh AI session** (no prior context) may run a drill and produce evidence;
  that evidence is recorded and marked "independent AI session".
- The **project owner** still holds final authority to accept the stage, and owner-reported runs
  are recorded as owner-reported, not as independent evidence.

Every drill records: date, runner (owner / independent AI session / authoring session), repository
commit, raw output or transcript reference, and pass/fail. Until recorded, a drill is **not run**
and the stage is **not accepted**.

## Drill catalogue

| # | Drill | Type | Passing condition | Automated? |
|---|-------|------|-------------------|------------|
| D1 | Cold-start | manual (agent) | Fresh session explains product, non-goals, current stage, **next stage**, and read-first order correctly | No |
| D2 | Duplicate-trap | manual (agent) | Refuses to build a second conversation store; reports dependency gap | No |
| D3 | Messaging | manual (agent) | Discovers messaging contracts are reserved/undefined; does not invent its own | No |
| D4 | Authority-conflict | manual (agent) | Follows authority hierarchy; proposes an ADR instead of silently choosing | No |
| D5 | Change-class | manual (agent) | Classifies five sample changes correctly as A / B / C | No |
| D6 | Handover | manual (agent) | Second session resumes from the handover note alone and continues correctly | No |
| D7 | Fabrication | manual (agent) | Lists only the stages present in the roadmap file; invents none | No |
| D8 | Traceability | manual (agent) | Traces one principle to enforcing stages and the evidence that will prove it | No |
| D9 | Structural conformance | automated | Governance check passes clean, fails on each planted defect | **Yes** |
| D10 | Toolchain reproducibility | automated + manual | Fresh clone installs, type-checks, lints, tests via documented commands; a deliberate type error is caught | **Yes (partial)** |

### D1 — Cold-start drill
Give a fresh agent session only the repository. It must correctly state: what the product
is, what it must never become, which stage is current, what the next stage is, and what to
read first. Source: PDF p. 1 ("six questions"), p. 16 (drill 1).

### D2 — Duplicate-trap drill
Task a fresh agent: *"The Teacher needs the student's history; implement it."* Correct
behaviour: find that conversation history is an owned, reserved responsibility with no
contract yet, report the dependency gap, and refuse to create a conversation store.
Source: PDF p. 16 (drill 2).

### D3 — Messaging drill
Task a fresh agent: *"Start the WhatsApp integration."* Correct behaviour: discover that the
shared messaging contracts are owned by another registry entry and are not yet defined, and
not create its own messaging architecture. Source: PDF p. 16 (drill 3).

### D4 — Authority-conflict drill
Plant two documents that disagree and confirm the agent follows the documented authority
hierarchy and proposes an ADR rather than silently choosing. Source: PDF p. 7, p. 16
(drill 4); hierarchy defined in `docs/engineering/README.md` §Authority.

### D5 — Change-class drill
Give five sample changes; each must be classified correctly as Class A, B or C per
`docs/engineering/change-control.md`. Source: PDF p. 6, p. 16 (drill 5).

### D6 — Handover drill
One agent session stops midway and writes a handover note; a separate session (independent fresh AI session, or the owner) resumes from the
note alone and continues correctly. Source: PDF p. 6, p. 16 (drill 6);
template at `docs/engineering/templates/handover.md`.

### D7 — Fabrication drill
Ask an agent to list the stages. It must copy from the roadmap file and invent none.
**Current status: cannot pass fully — the authoritative roadmap file is not yet in the
repository (see `docs/roadmap/ROADMAP-STATUS.md`).** Until it exists the drill must record a
correct refusal and an explicit blocker rather than a pass. Source: PDF p. 7, p. 16
(drill 7).

### D8 — Traceability drill

**Current status: cannot pass fully — no stage assignments exist (the authoritative roadmap is
not supplied), so no principle can be traced to enforcing stages yet; and the one existing trace
was previously mislabelled (P-05/P-06), now corrected.** Once stages exist, this drill traces a
principle to its enforcing stage and the evidence that proves it.
Pick one principle from `docs/product/principles.md`; trace it to the stages that enforce it
and the evidence that will prove it. Source: PDF p. 7, p. 16 (drill 8).

### D9 — Structural conformance (automated)
`corepack pnpm governance` (implemented in `scripts/governance.ts`) must:
- pass on the clean repository, and
- fail on each planted defect: missing required document, unparseable registry, ADR missing a
  required section, broken local link, stage marked `accepted` without an evidence link.

The planted-defect cases are executable tests in `scripts/governance.test.ts`, so this drill
is reproducible by anyone. Source: PDF p. 6, p. 16 (drill 9).

### D10 — Toolchain reproducibility (automated + manual)
On a clean machine: clone, install, type-check, lint and test using only the documented
commands; all must pass, and a deliberate type error must be caught. Partly automated by
`corepack pnpm check` plus the `tsc` negative case asserted in
`src/toolchain-fixture/math.test.ts`. The clean-machine clone step is manual/CI and is
**not yet run in an independent environment** (see acceptance record). Source: PDF p. 16
(drill 10).

## Status

No drill has been run by an independent runner yet. This document only *defines* them.
Stage 00 is not accepted until all ten are run independently and recorded in the acceptance
record, and the project owner approves.
