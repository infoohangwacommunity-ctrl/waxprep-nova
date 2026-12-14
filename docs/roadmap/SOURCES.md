> Status: approved · Owner: project owner · Version: 1.0 · Date: 2026-12-14

# Roadmap Source Files — provenance and authority

`docs/roadmap/` holds the **authoritative** roadmap (owner-adopted, ADR-0009).

| File | What it is | Authority |
|------|-----------|-----------|
| `ROADMAP-STATUS.md` | Status + authoritative stage ledger. | **authoritative** |
| `redesigned-construction-roadmap-source.md` | Owner's raw upload, reproduced **byte-exact** (no header, never edited). | **AUTHORITATIVE (adopted by ADR-0009)** |

## Why the adopted file is kept byte-exact and not annotated in place

The owner required the upload be preserved byte-for-byte (SHA-256
`983a4c4deba07e89beb4db69c726158f7831c7386ff2c9aeb1ec3de19c37f98d`, 36,585 bytes). Editing it to
add a banner would break that requirement. Its **authority** therefore lives here and in
`ROADMAP-STATUS.md` (and in ADR-0009), which sit beside it.

## Standing rule
The `S00`–`S19` structure in `redesigned-construction-roadmap-source.md` **is** the authoritative
stage list (ADR-0009). Quote stages from it; do not invent others. Adoption fixes stage
*identity/scope* only — each stage's charter is still written at that stage's start, and nothing is
implemented.

## Provenance integrity
`corepack pnpm governance` pins the SHA-256 above (`raw-source-drift`): the raw file is exempt from
the header rule **and** its bytes are checked, so a silent edit fails the gate.

```bash
sha256sum docs/roadmap/redesigned-construction-roadmap-source.md
# expect: 983a4c4deba07e89beb4db69c726158f7831c7386ff2c9aeb1ec3de19c37f98d
```
