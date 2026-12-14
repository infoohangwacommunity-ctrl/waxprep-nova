> Status: draft · Owner: developer · Version: 0.1 · Date: 2026-12-14

# Research Record — Stage 00

Dated notes with sources and a "verify again" flag for anything volatile (PDF p. 7, p. 12).
The most volatile claims from the brief are recorded here as **unverified**, not as facts.

## Coverage of the source

- **Attachment read:** `1797259983859-21d20e12.pdf`, 17 pages, fully extracted and read
  (Chromium/Skia PDF, title "Research project for audio output").
- **Facts vs recommendations:** the brief mixes both. Its own words: the toolchain picks are
  "conventional choices I did not research in this session, so the toolchain check is what
  confirms them" (PDF p. 10). We treated those as recommendations and verified them
  empirically (ADR-0003).

## Claims recorded as UNVERIFIED (do not rely without checking)

| ID | Claim (from brief) | Source per brief | Flag |
|----|--------------------|------------------|------|
| U-1 | Meta Business Solution Terms (since Jan 15, 2026) bar "AI Providers" from general-purpose AI assistants on WhatsApp Business Platform. | Meta policy | **verify again before implementing** |
| U-2 | WhatsApp usernames / business-scoped user IDs (BSUID), phone number may be omitted. | Meta docs | verify again |
| U-3 | WhatsApp pricing: free-form replies in 24h window charged after first 1,000/number/month from Oct 1, 2026. Brief itself notes conflicting sources. | Meta pricing | **verify against Meta pricing page** |
| U-4 | Telegram Bot API at v10.4 (fast-moving). | Telegram changelog | verify again |
| U-5 | OWASP LLM Top 10 (2026) — prompt injection #1; separate Agentic Applications Top 10 (Dec 2025). | OWASP | verify version/date before citing in a stage |
| U-6 | TypeScript 7 native port (~8–12× faster builds); 7.1 API status uncertain at time of writing. | brief | partially resolved: 7.0.2 stable, 7.1 at rc on 2026-12-14 |
| U-7 | Node 26 LTS (scheduled Oct 2026). | nodejs.org | **verified**: 26.15.0 is LTS "Lithium" |
| U-8 | GitHub Octoverse 2026 TypeScript ranking stats. | Octoverse | not re-verified this session; not load-bearing |

## What WAS verified this session (2026-12-14, local)

See ADR-0003 for the table. Summary: TS 7.0.2 strict compile ✓, deliberate type error caught ✓,
Biome flags `any` ✓, Vitest 5 runs on Node 24 and 26 ✓, Zod boundary validation ✓,
`typescript-eslint@8.75` **incompatible** with TS 7 (ERESOLVE) ✗.

## Sources not available
- ~~Original roadmap document~~ — the **redesigned** roadmap was supplied and adopted as authoritative (ADR-0009); the original 71-component roadmap is retired as a prerequisite.
- Original product identity document — **not supplied**.
- Meta/Telegram/OWASP primary pages — not fetched this session; claims kept flagged.
