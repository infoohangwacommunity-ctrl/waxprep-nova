# Security and supply-chain tooling

This file records the Stage 02 security-tool bake-off the owner directed: what was evaluated, what was decided, and what CI actually enforces. It is part of the project guide and changes only with a dated decisions-log entry in `docs/ARCHITECTURE.md`.

## What Stage 02 must guarantee

1. Known vulnerabilities in the Go standard library and in module dependencies are found.
2. A newly introduced dependency cannot merge silently: it needs an owner-approved entry and a licence.
3. A machine-readable software bill of materials (SBOM) can be produced from the module at any time.
4. Dependency changes are detected (`go mod tidy` + `git diff --exit-code` already fail the build job; the supply-chain job adds the approval check).
5. CI never accepts a new security risk by silence.

## Evaluation and decisions

| Need | Candidate | Decision | Reason |
| --- | --- | --- | --- |
| Vulnerability scanning | govulncheck (golang.org/x/vuln) | **Adopted, nightly.** Version pinned at v1.11.0. | Official Go team tool; call-graph aware, so it reports reachable vulnerabilities instead of drowning the signal. Installed with `go install` at a pinned version, verified against the checksum database, and it leaves `go.mod` untouched: it is not a product dependency. |
| SBOM | syft, cyclonedx-gomod, built-in | **Built-in: `waxcheck sbom`.** | The module has zero third-party dependencies, so the bill is the module itself plus governed approvals. `waxcheck sbom` emits SPDX 2.3 JSON using only the standard library, runs on every pull request, and cannot go stale behind a tool upgrade. Full-image SBOM tools (syft) belong to deployment work in Stage 19. |
| Licence verification | google/go-licenses, built-in | **Built-in: the governed `dependencies` map.** | Every `go.mod` require must match an approval entry in `.wax/assurance.json` whose licence is on the permissive allow list (MIT, BSD-2-Clause, BSD-3-Clause, Apache-2.0, ISC). Copyleft and proprietary licences need an explicit owner decision beyond the list. Automated licence extraction is deferred until a dependency exists to extract from. |
| Static security analysis | gosec | **Deferred again after the Stage 03 runtime bake-off (see addendum).** Re-evaluate at Stage 06 (database) and Stage 07 (identity and crypto), each time by appending a dated addendum to this file. | The Stage 03 bake-off ran v2.30.0 on the real runtime code: zero true positives beyond the existing gates, six false positives in the privacy-critical files, and a source-build incompatibility with the pinned Go toolchain. The evidence is in the addendum below. |
| General linting | golangci-lint, staticcheck | **Deferred.** | They overlap `go vet`, gofmt and the hygiene rules. Adopting a meta-linter without a demonstrated gap would weaken the zero-dependency discipline for no measured gain. Re-evaluate when a concrete class of defect slips through the existing gates. |
| Secret scanning | gitleaks + GitHub native | **Adopted in Stage 03 (see addendum).** gitleaks v8.30.1 nightly over history and working tree; GitHub secret scanning and push protection enabled at repository level. | Stage 03 owns the secrets subsystem, so accidental credential commits must be caught before real integrations arrive, not at Stage 19. The test probes are keyword-free by design, so no allowlist is needed. |

## What CI enforces

- **Per pull request:** the `supply-chain` job runs `waxcheck sbom`, which fails the build when `go.mod` requires anything without a governed, licensed approval (or when an approval entry goes stale), and writes the SPDX 2.3 document. The aggregate gate maps the job like every other required check, so a merge cannot skip it.
- **Nightly:** `govulncheck ./...` at the pinned version scans the standard library surface (and, automatically, future dependencies), the SBOM is regenerated, the gitleaks secret scan runs (see the Stage 03 addendum below), and the nightly gate requires all of those jobs to have run and passed, selected by name through the contract's `nightly` suite.
- **Weekly (`dependency-bot`) plus on demand:** `waxdep outdated` reports every available update and marks which are governed; `waxdep update --patch` applies patch-level updates of approved modules only, and the update opens a pull request only after the full assurance aggregate, the race suite and govulncheck pass on the updated tree.
- **Always:** actions are pinned to full 40-character SHAs, top-level permissions are `contents: read`, job-level elevation is audited against the closed `contents`/`pull-requests` + `read`/`write` surface (WF-JOBPERMISSIONS), checkout credential persistence is off, and the workflow audit rejects `pull_request_target`, swallowed failures and missing timeouts.

## Stage 03 addendum (2026-12-21): the runtime bake-off

The owner directed two Stage 03 re-evaluations; both ran against the real Stage 03 runtime code (configuration, secrets, logging, observability, lifecycle and the two new commands) on the pinned go1.27.5 toolchain.

**gosec (static security analysis): deferred again, with evidence.** The bake-off ran gosec v2.30.0 against the whole module (102 files, 14,310 lines): 50 findings, of which 6 fall in the new Stage 03 code and every one of those is a false positive — four G101 "potential hardcoded credentials" fire on the `[redacted secret]` and `[redacted log value]` marker constants themselves, one G304 fires on the secrets file-reader doing its validated, path-escape-fail-closed job, and one G204 fires on `waxdep`'s deliberate, approval-gated `go get` invocation. The remaining 44 findings sit in the Stage 02 assurance tooling (file-by-path reading is what the whole system does) and were shaped by the same patterns. No true positive appeared that `go vet`, the hygiene, architecture and hardcoding checks had missed. Operationally, gosec built from source with the pinned toolchain could not load the Go 1.27 standard library export data and crashed ("package without types"); only the 96 MB prebuilt binary runs. Adopting it would add a supply-chain surface and per-finding suppressions in exactly the privacy-critical files for zero measured gain. Re-evaluate at Stage 06 (database) and Stage 07 (identity and crypto), where gosec's SQL, crypto and auth rules become relevant.

**Secret scanning: adopted now, ahead of the old Stage 19 date.** The repository is about to own the architecture that will eventually hold API keys, so accidental credential commits must be caught before real integrations arrive. Two layers are now active: gitleaks v8.30.1 (MIT) runs nightly, scanning both the full git history and the working tree with `--exit-code 1`, installed via `go install` at a pinned version exactly like govulncheck so `go.mod` stays untouched; the deliberate redaction probes in the tests are keyword-free by design, so no allowlist is needed and the scan stays maximally strict. GitHub's repository-level secret scanning and push protection are enabled through the API and read back as active, so provider-shaped credentials (which gitleaks cannot know about) are caught at push time as a second layer. The `secrets` check is a required member of the nightly suite in the assurance contract.

**Dependency automation: the dependency bot.** Because dependency changes are now governed by a 25-module approved map, the maintenance burden is automated inside the governance instead of around it. `cmd/waxdep` (the `outdated` and `update --patch` subcommands) is the tool; the `dependency-bot` workflow runs it weekly and on demand with a read-only report job and a write-scoped update job. The bot updates approved modules within their current patch line only, runs the full fail-closed assurance aggregate plus the race suite and govulncheck on the updated tree before opening any pull request, and never merges anything: the owner decides, as always, under the required `assurance gate` check.

## Open items

- The repository declares no licence yet. `waxcheck sbom` records `NOASSERTION` and a low finding until the owner chooses one.
- The nightly vulnerability scan and the new gitleaks job have run on a hosted runner only through the first dispatch after Stage 03; the weekly dependency-bot run is scheduled and will fire on its own cadence.
- gosec's re-evaluation dates: Stage 06 and Stage 07, each time by appending a dated addendum to this file.
