> Status: accepted · Owner: project owner · Version: 0.1 · Date: 2026-12-14

# ADR-0007 — Secrets and student-data handling baseline

## Context
No credentials in the repository, ever; no real student data in the repo, test fixtures, or
logs (PDF p. 6, p. 7). If minors are in scope there are privacy/child-safety obligations that
differ by country (PDF p. 3). Stage 00 sets policy, not security design.

## Decision
- No credentials in the repository. `.env.example` lists **names only**; `.env*` is git-ignored
  (only `.env.example` is allowed).
- No real student conversation data in the repository, in test fixtures, or in logs.
  Test data is synthetic.
- Student identity is **not** assumed to equal a phone number (WhatsApp usernames/BSUIDs —
  PDF p. 3). Recorded as a constraint for the student-record stage (risk R-05).
- Anything with tools/data access gets **least privilege** (PDF pp. 3, 12).
- Detailed security design belongs to the stages that own each system.

## Alternatives considered
- **Commit an example `.env` with dummy values** — rejected: invites real values; names-only
  is safer.
- **Defer all data rules** — rejected: the baseline must exist before any data is handled.

## Consequences
- Positive: secrets cannot leak into history; later stages inherit clear rules.
- Cost: none material; a secrets scan is recommended once the assurance stage exists.
- Unknown: jurisdiction/minors decision is open (risk R-07).

## Status

accepted

Accepted by the project owner on 2026-12-14 (explicit owner decision; solo-developer project).
