> Status: proposed · Owner: project owner · Version: 0.1 · Date: 2026-12-14

# ADR-0008 — Channel scope and repository visibility/licence

## Context
Two decisions the brief left with defaults, now partly overruled by founder instruction.

## Decision
- **Channels: WhatsApp AND Telegram are both in the product boundary.** *Founder override*
  of the brief's "WhatsApp-only launch, channel-agnostic core" default (PDF p. 3, p. 12).
  Consequence: the channel stage must own messaging contracts that are channel-agnostic and
  provide at least two adapters. Do **not** assume phone-number identity (R-05) or free
  messaging (R-06).
- **Repository visibility/licence: private, all rights reserved — PROVISIONAL.** The brief's
  safe default (PDF p. 4, p. 12). Recorded to keep the question open; the owner must confirm.
  See `LICENSE`.

## Alternatives considered
- **WhatsApp-only launch** — overruled by the founder (both channels required).
- **Open-source now** — rejected as a default: closes no door either way, but the safe default
  is private-until-decided.

## Consequences
- Positive: channel scope is settled early, which sets the channel stage's scope.
- Cost: two channel adapters, more surface — the channel-agnostic-core rule keeps the tutoring
  systems untouched.
- Open: final licence/visibility (owner); exact messaging cost model (R-06).

## Status
proposed
