> Status: accepted · Owner: project owner · Version: 0.1 · Date: 2026-12-14

# ADR-0008 — Channel scope and repository visibility/licence

## Context
Two decisions the brief left with defaults, now partly overruled by founder instruction.

## Decision
- **Channels: WhatsApp AND Telegram are both in the product boundary.** *Founder override*
  of the brief's "WhatsApp-only launch, channel-agnostic core" default (PDF p. 3, p. 12).
  Consequence: the channel stage must own messaging contracts that are channel-agnostic and
  provide at least two adapters. Do **not** assume phone-number identity (R-05) or free
  messaging (R-06).
- **Repository visibility: PUBLIC (verified via GitHub API, 2026-12-14).** The brief's default
  was private; the actual repository is public. A public repository does **not** by itself grant
  any licence — see the licence point below.
- **Licence: undecided (owner decision pending).** No licence has been chosen; the repository
  reports no licence. Do not treat the `LICENSE` placeholder as an approved licence.

## Alternatives considered
- **WhatsApp-only launch** — overruled by the founder (both channels required).
- **Open-source now** — rejected as a default: closes no door either way. Note: the repository
  is in fact **public** (verified); this ADR does not assert a licence.
- **Assume private-until-decided** — superseded by the verified fact that the repository is
  public; only the licence remains undecided.

## Consequences
- Positive: channel scope is settled early, which sets the channel stage's scope.
- Cost: two channel adapters, more surface — the channel-agnostic-core rule keeps the tutoring
  systems untouched.
- Open: final licence (owner); repository visibility is **public** (verified); exact messaging
  cost model (R-06).

## Status

accepted

Accepted by the project owner on 2026-12-14 (explicit owner decision; solo-developer project).
