> Status: draft · Owner: developer · Version: 0.1 · Date: 2026-12-14

# Agent Handbook

Three parts, plus three standing rules (PDF p. 6).

## Part 1 — AGENTS.md
The root [`AGENTS.md`](../../AGENTS.md) is the canonical agent instruction file. It stays
short and current and **points to** authoritative documents; it does not copy them. Any
tool-specific file is a thin pointer, never a copy (drift risk — PDF p. 6).

## Part 2 — Task brief
No agent starts work without a brief. It states: the goal, the stage, the paths the agent may
touch, the paths it may not, the contracts to consume, the acceptance checks, and the
deliverables. Template: [`templates/task-brief.md`](templates/task-brief.md).
*A task without a brief does not start.*

## Part 3 — Handover protocol
At the end of every session, a dated handover note records: what was attempted, what changed,
what is unfinished, what decisions were made, what was discovered, what questions remain, and
how to verify the work. Template: [`templates/handover.md`](templates/handover.md).
A handover note is **evidence, not authority**: if it conflicts with a charter or ADR, the
charter/ADR wins.

## Three standing rules
1. **Never invent stages, contracts, or decisions.** Where the roadmap does not say, ask.
2. **Never weaken a check, delete a test, or bypass a gate** to make something pass.
3. **Work in a single stage at a time**; never touch another stage's owned modules except
   through contracts.

## Pre-work: discovery
Before creating anything, follow [`discovery-protocol.md`](discovery-protocol.md) and write a
discovery report (in the PR). This is how a cold agent avoids a parallel system.
