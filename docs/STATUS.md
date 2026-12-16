# Current status

**Current stage:** 01 — Core Engineering Foundation, in progress. The owner approved Go and asked for implementation on 2026-12-16. The change is proposed in a pull request and is not yet accepted.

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

**Not verified:** the same checks with Go 1.27 itself; that go1.27.5 is the newest 1.27 patch and that Go 1.27 is still supported (the version came from the Go release page on 2026-12-15, and the sandbox could not re-check it); the fresh-agent orientation test for Stage 01.

**Next:** the owner or developer runs the five commands in `docs/ENGINEERING.md` on a clean clone with Go installed, confirms the pinned patch version on go.dev, merges, and runs the fresh-agent test. Stage 02 begins with research only after Stage 01 is accepted.

## Open decisions for later stages

- Student Notebook ownership in Stage 10.
- Explicit owner approval before implementing relationship discovery.
- The product statement describes natural conversations on WhatsApp; Stage 15 plans shared-architecture adapters for WhatsApp and Telegram.

## Handover

Update this file with completed work, checks and evidence, limitations and remaining work. Do not claim a stage is complete merely because its files exist.
