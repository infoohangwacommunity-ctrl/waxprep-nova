> Status: accepted · Owner: project owner · Version: 0.1 · Date: 2026-12-14

# ADR-0002 — One stage at a time; one owner per responsibility

## Context
The old failure: components built as independent projects, agents building parallel systems,
and docs/code drift (PDF pp. 1, 11). Two rules in the brief prevent recurrence: one stage
finished and accepted before the next begins, and no duplicate ownership of a responsibility.

## Decision
1. **One stage at a time.** A stage is accepted before the next starts. Agents work in a
   single stage and never touch another stage's owned modules except through contracts.
2. **No duplicate ownership.** Every responsibility has exactly one owning system in the
   component registry. Creating a datastore, table family, queue, service, external
   integration, new top-level module, or any abstraction duplicating an existing contract
   **counts as creating a system** and requires a registry entry + ADR first. When an agent
   finds a gap, it stops and files a proposal; it never builds a workaround.

## Alternatives considered
- **Parallel stages** — rejected: multiplies integration surface, the historical failure.
- **Implicit ownership (whoever writes it owns it)** — rejected: that is how second
  conversation stores appear.

## Consequences
- Positive: reserved ownership stops parallel systems before code exists.
- Cost: agents must stop and propose rather than proceed; this is deliberate.
- Enforcement: component registry + new-system trigger (D2, D3 drills).

## Status

accepted

Accepted by the project owner on 2026-12-14 (explicit owner decision; solo-developer project).
