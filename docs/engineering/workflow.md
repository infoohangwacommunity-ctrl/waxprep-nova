> Status: draft · Owner: developer · Version: 0.1 · Date: 2026-12-14

# Engineering Workflow

Derived from the Stage 00 brief (research PDF pp. 4, 6, 13).

## Branches and pull requests
- `main` is the default branch. **Nothing reaches it without review.** Branch protection is
  configured as repository settings; per owner direction it is active on `main` (PR required,
  1 approval). See `acceptance-record.md`.
- **Branches are short-lived. PRs are small.** A stage is **many small PRs followed by one
  acceptance record**, never one giant PR (PDF p. 4).
- **One stage at a time.** Do not mix stages in one branch.
- Commit message convention: `type(scope): summary` (e.g. `feat(channel): …`,
  `docs(adr): …`, `chore(toolchain): …`), imperative mood, body explains *why*.
- **Unfinished work is never merged.** If work does not feel right, close it and write down in
  the PR *why*. That reason is a lesson; it goes in `docs/engineering/lessons.md`.

## Secrets rule (day one)
- **No credentials in the repository, ever.** `.env.example` lists **names only**; real `.env*`
  is git-ignored. Never paste real values into issues, logs, tests, or fixtures.
- No real student data anywhere in the repo or fixtures. Test data is synthetic.

## Merging
- The **project owner merges** (solo-developer project). Agents propose and implement; they
  never approve or merge their own work (PDF p. 6).
- Required checks before merge: `corepack pnpm check` passes.

## Review routing
- `CODEOWNERS` routes review. Class B and Class C changes need the owner of the affected
  system / the project owner respectively (see `change-control.md`).

## What does not belong in Stage 00
Product features, channel integrations, databases, the teaching engine, and the full CI/
assurance pipeline. Touching those means you are outside Stage 00 (stop and file a proposal).
