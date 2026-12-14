<!--
PR template for Context Intelligence. Stage 00 governance (PDF p. 4).
Keep PRs small. One stage at a time. Unfinished work is never merged.
-->

## What changed
<!-- One or two sentences. What and why. -->

## Stage
<!-- S00, S01, ... Agents work one stage at a time. -->

## Change class (see docs/engineering/change-control.md)
- [ ] **Class A** — routine work inside a stage's charter / owned modules (ordinary review)
- [ ] **Class B** — touches a shared contract or crosses a boundary (contract change proposal + owner review)
- [ ] **Class C** — architecture / roadmap / principles / ownership (ADR + project owner approval)

## Discovery report (required — docs/engineering/templates/discovery-report.md)
- **What exists:** …
- **What I will reuse:** …
- **What I found missing:** …
- **What I propose:** …

## New-system trigger (ADR-0002)
- [ ] This change does **not** create a datastore, queue, service, integration, new top-level
      module, or duplicate an existing contract.
- [ ] If it does, a component registry entry **and** an ADR were added first.

## Checks
- [ ] `corepack pnpm check` passes (typecheck + lint + tests + governance)
- [ ] No secrets, no real student data, no invented stages/contracts/decisions
- [ ] Docs and code agree (or the conflict is resolved via ADR, never a silent edit)

## Not done / follow-ups
<!-- Unfinished work is never merged. If closing instead, write the reason here; it becomes a lesson. -->
