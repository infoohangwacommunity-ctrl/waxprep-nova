> Status: draft · Owner: developer · Version: 0.1 · Date: 2026-12-14

# Existing-System Discovery Protocol

Every agent follows this **before creating anything** (PDF p. 5, p. 13).

## Procedure
1. Read the stage charter: `docs/architecture/charters/`.
2. Read the ownership registry: `docs/registries/components.json`.
3. Read the contract registry: `docs/registries/contracts.json`.
4. Read the ADR index: `docs/architecture/adr/README.md`.
5. Search the code for the responsibility by **name and by behaviour** (grep for synonyms too).
6. Check the composition root for existing wiring. *(No composition root exists yet — Stage 00
   has no product code. When the first code stage adds one, record its location in the
   repository map.)*
7. Write a short discovery report: **what exists, what I will reuse, what I found missing, and
   what I propose to do about it.**

## Rule
The discovery report goes **into the pull request**. For now the repository is nearly empty and
the report will be short — the habit and the format are what Stage 00 delivers. Template:
[`templates/discovery-report.md`](templates/discovery-report.md).

## When discovery finds a gap
If the responsibility is owned by another system but has no contract yet, **stop and file a
proposal**. Do not build a workaround and do not create a parallel system (this is the
duplicate-trap and messaging drills, D2/D3).
