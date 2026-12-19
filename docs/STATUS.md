# Current status

**Current stage:** 02 — Universal Engineering Assurance, in progress by the owner's explicit instruction on 2026-12-19. Stage 01 is merged on `main`; its pinned-toolchain checks were run successfully during Stage 02 preparation, but the prior Stage 01 status text had not been updated to reflect the merge or later owner approval.

## Stage 00 — accepted

**Accepted by the owner on 2026-12-15.** PR #2 was merged into `main` on 2026-12-15. The merged main tree contains the same six guide files, with identical contents to the PR head.

The fresh-session orientation test passed on `main` on 2026-12-15. With no prior conversation context, the agent correctly described WaxPrep and the CI, MT and QJ responsibilities; identified Stage 00 and the next stage; and assigned original conversation records to Conversation history and derived understanding about the student to Student memory. When asked to implement the Main Tutor, it refused because Stage 00 did not authorize implementation and MT depends on later foundations. The test made no file changes and wrote no code.

## Main branch protection

Verified on 2026-12-15: pull request required; zero required approvals; force pushes blocked; branch deletion blocked. Admin enforcement is enabled.

## Stage 00 deliverables and evidence

The six-file guide on `main` is `README.md`, `AGENTS.md`, `docs/PRODUCT.md`, `docs/ROADMAP.md`, `docs/ARCHITECTURE.md` and `docs/STATUS.md`. PR #2 changed only `docs/PRODUCT.md` in its final update; the merged tree contains exactly these six files. The corrected product identity removes the retired central student–tutor experience section and consistently defines CI (Context Intelligence), MT (Main Tutor) and QJ (Quality Judge).

## Stage 01 — Core Engineering Foundation

**Done in this change:** added `docs/ENGINEERING.md` (language, runtime, dependencies, layout, boundaries, conventions, types, naming, errors, commands); added `go.mod` pinning Go 1.27.0 with toolchain go1.27.5, `.gitignore`, `.gitattributes`, and a temporary `cmd/waxprep` program and test that only prove the toolchain works; recorded the decisions in `docs/ARCHITECTURE.md`; raised the guide from six to seven files.

**Verified:** `go build ./...`, `go vet ./...`, `go test ./...`, `gofmt -l .` and `go mod tidy` were run with Go 1.24.7 against a temporary copy of `go.mod` that lowered the version lines, because the sandbox could not download Go 1.27. All passed; `gofmt` printed nothing and `go mod tidy` changed nothing. No Python or TypeScript files exist, and the module has no third-party dependencies.

**Verified during Stage 02 preparation:** the official Go download page lists Go 1.27.5 for Linux amd64. With Go 1.27.5 on a clean copy of `main`, `go build ./...`, `go vet ./...`, `go test ./...`, `gofmt -l .`, and `go mod tidy` all passed, with no module changes. This closes the toolchain verification gap; it does not by itself constitute a separate Stage 01 acceptance.

## Open decisions for later stages

- Student Notebook ownership in Stage 10.
- Explicit owner approval before implementing relationship discovery.
- The product statement describes natural conversations on WhatsApp; Stage 15 plans shared-architecture adapters for WhatsApp and Telegram.

## Stage 02 — Universal Engineering Assurance (in progress)

**Owner direction:** on 2026-12-19, the owner explicitly directed proceeding with Stage 02 despite the stale prior Stage 01 status. The supplied 19-page Stage 02 research brief was read in full. Its key requirement is not to claim a perfect word-list detector: prefer compiler-enforced content boundaries, multiple independent checks, adversarial negative controls, and honest limits.

**Implemented in this proposal:** a Go-standard-library-only `internal/assurance` package and `cmd/waxcheck`; a JSON test-evidence auditor that rejects malformed/truncated, failed, skipped, testless-package, and incomplete test streams; structural Go AST tripwires for string comparisons, string-keyed map literals, value switches, matcher calls and regex compilation; unit/negative-control tests; a thin GitHub Actions workflow with pinned action SHAs, read-only permissions, disabled checkout credential persistence, production cgo-off build, format/vet/module checks, audited tests, source scan, race suite, and an always-running aggregator; a real assertion-based smoke test for the placeholder executable; an enforcement/limitations note in `docs/ENGINEERING.md`; and decisions in `docs/ARCHITECTURE.md`.

**Verified locally with Go 1.27.5:** `CGO_ENABLED=0 go build ./...`, `go vet ./...`, `go test -count=1 ./...`, `go run ./cmd/waxcheck run-tests`, `go run ./cmd/waxcheck source cmd internal`, `gofmt -l .`, `go mod tidy`, `go mod verify`, and a reproducible double build (two `-trimpath` binaries had identical SHA-256) all passed in a disposable working copy. Race testing could not run in this sandbox because it lacks a C compiler; CI's Ubuntu runner will run it with cgo enabled only for the test race runtime. No application/module dependencies were added. Go 1.27.5 was confirmed as the latest stable release listed on the official download page at implementation time.

**Known incomplete Stage 02 work:** the current detector is a deliberately limited structural tripwire, not the brief's universal detector. Opaque student/model content types, capability/import matrix and fail-closed package classification, complete AGENTS/ENGINEERING enforcement mapping, adversarial evasion corpus/legitimate corpus, test-literal leak detection, vocabulary/encoding/indirection/world-knowledge analysis, behavioral non-interference harness, assertion hygiene, coverage ratchets, mutation testing/bake-off, fuzz/integration/contract/E2E harnesses, supply-chain/SBOM/licence/reproducibility/attestation checks, secret scanning/CodeQL/Dependabot, repository protection/ruleset and separate reviewer identity, sealed exam, and blind red-team/acceptance evidence remain open. Several need explicit policy/account setup or additional researched tools. No such properties are claimed as implemented.

**Not yet verified:** hosted GitHub Actions execution and YAML/actionlint validation; race test on a host with a C compiler; repository settings and branch rules; stage-level adversarial acceptance. Stage 02 remains in progress until these are addressed and the owner accepts the whole stage.

## Handover

Update this file with completed work, checks and evidence, limitations and remaining work. Do not claim a stage is complete merely because its files exist.
