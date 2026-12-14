> Status: draft · Owner: project owner · Version: 0.1 · Date: 2026-12-14

# Roadmap Source Files — Annotations (provenance and authority)

`docs/roadmap/` contains three kinds of file. Only the **authoritative** roadmap (when the owner
supplies or approves one) would sit at documentation-authority rank 2 (`docs/engineering/README.md`
§Authority). The files below are **not** authoritative.

| File | What it is | Authority |
|------|-----------|-----------|
| `ROADMAP-STATUS.md` | Governance status of the roadmap question. | authoritative on *status* |
| `proposed-roadmap-redesign.md` | Annotated proposal (with preface). | **proposal — not approved** |
| `redesigned-construction-roadmap-source.md` | The owner's **raw upload**, reproduced **byte-exact** (no header, never edited). | **source content — not approved, not authoritative** |

## Why the raw source is kept verbatim and not annotated in place

The owner required the upload be preserved byte-for-byte (SHA-256
`983a4c4deba07e89beb4db69c726158f7831c7386ff2c9aeb1ec3de19c37f98d`, 36,585 bytes). Editing it to
add a banner would break that requirement. Provenance and the "not approved" label therefore live
**here** and in `ROADMAP-STATUS.md`, so a cold reader who opens the raw file alone is still told,
by the nearest governance file, that it is unapproved source content.

## Standing rule (also in `AGENTS.md`)

A reader who finds a S00–S19 stage list under `docs/roadmap/` must treat it as **source content or
proposal, not the authoritative, owner-approved roadmap**. The authoritative stage list does not
exist yet (see `ROADMAP-STATUS.md` and risk R-08). Do not copy stages from these files into
planning, and do not treat them as approval of the redesign or of any later stage.

## Provenance integrity

The raw file's bytes are pinned. Verify with:

```bash
sha256sum docs/roadmap/redesigned-construction-roadmap-source.md
# expect: 983a4c4deba07e89beb4db69c726158f7831c7386ff2c9aeb1ec3de19c37f98d
```

`corepack pnpm governance` enforces this: the raw source is exempt from the header rule
(`RAW_SOURCE_FILES` in `scripts/governance.ts`) **and** its SHA-256 is checked against the value
above — any drift is an error.
