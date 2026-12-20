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
| Static security analysis | gosec | **Deferred, with re-evaluation dates.** | gosec's high-value rules target web handlers, cryptography and SQL string building. The module currently has no network, crypto or database surface; `go vet`, the architecture check (imports, cgo, embeds), the hygiene check and the hardcoding detector cover the surface that exists. Re-evaluate at Stage 03 (runtime), Stage 06 (database) and Stage 07 (identity and crypto), each time by appending a dated addendum to this file. |
| General linting | golangci-lint, staticcheck | **Deferred.** | They overlap `go vet`, gofmt and the hygiene rules. Adopting a meta-linter without a demonstrated gap would weaken the zero-dependency discipline for no measured gain. Re-evaluate when a concrete class of defect slips through the existing gates. |
| Secret scanning | gitleaks and similar | **Deferred to Stage 19** | There are no secrets in the repository today; Stage 03 owns the secrets subsystem and Stage 19 owns production readiness scanning. |

## What CI enforces

- **Per pull request:** the `supply-chain` job runs `waxcheck sbom`, which fails the build when `go.mod` requires anything without a governed, licensed approval (or when an approval entry goes stale), and writes the SPDX 2.3 document. The aggregate gate maps the job like every other required check, so a merge cannot skip it.
- **Nightly:** `govulncheck ./...` at the pinned version scans the standard library surface (and, automatically, future dependencies), the SBOM is regenerated, and the nightly gate requires both jobs to have run and passed.
- **Always:** actions are pinned to full 40-character SHAs, permissions are `contents: read`, checkout credential persistence is off, and the workflow audit rejects `pull_request_target`, swallowed failures and missing timeouts.

## Open items

- The repository declares no licence yet. `waxcheck sbom` records `NOASSERTION` and a low finding until the owner chooses one.
- The nightly vulnerability scan has not executed on a hosted runner yet; it is scheduled with the rest of `nightly.yml` and will run on its own cadence after merge.
