> Status: draft · Owner: developer · Version: 0.1 · Date: 2026-12-14

# Status Tracking

One status index and one status file per stage (PDF p. 6). Status advances **only with linked
evidence**.

Values: `not-started` · `in-research` · `in-design` · `tests-designed` · `in-implementation` ·
`in-integration` · `in-verification` · `accepted` · `accepted-with-limitations`.

## Index

| Stage | Status | Evidence | Updated |
|-------|--------|----------|---------|
| [S00](S00.json) | in-verification | owner-approved ADRs; `corepack pnpm check` passes on Node 26.15.0; acceptance drills PENDING | 2026-12-14 |

Per-stage files are JSON so the governance check can enforce "accepted ⇒ has evidence link"
(D9). A stage marked `accepted` / `accepted-with-limitations` with an empty `evidence` array
fails the check.
