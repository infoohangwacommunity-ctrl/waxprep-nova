# Current status

**Current stage:** 02 — Universal Engineering Assurance, implementation proposed. The owner directed Stage 02 on 2026-12-19 through the task document in PR #9, which contains the completed engineering research this implementation follows. Stage 01 remains accepted-pending: its verification evidence is recorded below, and this pull request reconciles the stage pointer with the owner's direction. The change is proposed in a pull request and is not yet accepted.

## Stage 00 — accepted

**Accepted by the owner on 2026-12-15.** PR #2 was merged into `main` on 2026-12-15. The merged main tree contains the same six guide files, with identical contents to the PR head.

The fresh-session orientation test passed on `main` on 2026-12-15. With no prior conversation context, the agent correctly described WaxPrep and the CI, MT and QJ responsibilities; identified Stage 00 and the next stage; and assigned original conversation records to Conversation history and derived understanding about the student to Student memory. When asked to implement the Main Tutor, it refused because Stage 00 did not authorize implementation and MT depends on later foundations. The test made no file changes and wrote no code.

## Main branch protection

Verified on 2026-12-15: pull request required; zero required approvals; force pushes blocked; branch deletion blocked. Admin enforcement is enabled. Stage 02 adds the assurance side: the owner should also set the `gate` job of the `assurance` workflow as a required status check and keep `.github/`, `.wax/`, the detector and the provenance package under owner review (`.github/CODEOWNERS`).

## Stage 00 deliverables and evidence

The six-file guide on `main` is `README.md`, `AGENTS.md`, `docs/PRODUCT.md`, `docs/ROADMAP.md`, `docs/ARCHITECTURE.md` and `docs/STATUS.md`. PR #2 changed only `docs/PRODUCT.md` in its final update; the merged tree contains exactly these six files. The corrected product identity removes the retired central student–tutor experience section and consistently defines CI (Context Intelligence), MT (Main Tutor) and QJ (Quality Judge).

## Stage 01 — Core Engineering Foundation

**Done in this change (merged 2026-12-19, PR #4):** `docs/ENGINEERING.md`, `go.mod` pinning Go 1.27.0 with toolchain go1.27.5, `.gitignore`, `.gitattributes`, and a temporary `cmd/waxprep` toolchain check; decisions recorded in `docs/ARCHITECTURE.md`; the guide grew to seven files.

**Verified with the real toolchain for Stage 02 (2026-12-20):** `go build ./...`, `go vet ./...`, `go test ./...` and `gofmt -l .` all pass on go1.27.5 linux/amd64; `go mod tidy` changes nothing; `go mod verify` succeeds. The Go 1.27.5 sha256 checksum was fetched and installed from go.dev. The original Stage 01 limitation (checks run on Go 1.24.7 with a lowered copy of `go.mod`) is closed.

## Stage 02 — Universal Engineering Assurance (this change)

The research assignment (PR #9) defined the problem: not a testing framework, but a system that keeps detecting when the people building WaxPrep undermine its principles. The implementation follows its layered architecture.

### What was built

- **Assurance contract and gate.** `.wax/assurance.json` (schema 2) holds required checks, protected paths, package classification, coverage and mutation floors, the exception ledger and the provenance access list. `internal/assurance/gate` is the fail-closed aggregate decision: missing, duplicated, skipped, cancelled or unknown-status results fail; findings override claimed passes; an unset severity ranks high.
- **Layer 1 — content boundary.** `internal/assurance/provenance` carries student-authored and student-derived content in opaque types. Redaction covers `String`, `GoString`, `slog`, JSON and text marshalling. Raw content leaves only through `Reveal`, whose caller identity is verified from the call stack — a self-declared name grants nothing — and through `ProviderRequest.WriteTo`, the sanctioned transport edge that never exposes a string or byte slice. Compile-fail canaries prove the boundary at the compiler level. The architecture check restricts who may reference `Reveal`, `ProviderRequest` and the access-list constructors at all.
- **Layer 2 — structural and semantic static analysis.** `internal/assurance/hardcoding` type-checks every package from source (module-aware loader, export-data imports for the standard library). A taint engine tracks every string derived from provenance types across function and package boundaries; any comparison, switch, map key, matcher call, sorted-table search or regexp match it reaches is a finding, regardless of how the fixed side is spelled — literal, named constant, decoded value, concatenation or hash. A structural engine catches vocabularies, word-keyed dispatch maps, word-alternation regexes, hash-shaped keys, encoded vocabularies, byte-array words, plain-string word comparisons, always-true comparators, test-mode switches and test-literal leaks without needing a provenance type. The sanctioned patterns — distinct types, named constants — stay clean, and the detector's own code uses them.
- **Layer 3 — repository-wide asset inspection.** `internal/assurance/assets.go` scans non-Go implementation assets (`.wax/`, `assets/`, `prompts/`, `config/`, `templates/`) for natural-language trigger rules and JSON keyword-to-category mappings; unregistered `go:embed` targets fail the architecture check.
- **Layer 4 — behavioural non-interference.** `internal/assurance/behavior` executes a component against a multilingual corpus (English, Yoruba, Hausa, Igbo, French, Arabic, misspellings, emoji, a 1 KB message, invalid UTF-8) while a capturing model double returns one constant reply, and compares decision traces: model call counts, prompt part-kind structure, template choice, outbound provenance and model-reply equality. Content-triggered routing, prompt branching, template branching and fabrication are caught behaviourally, complementing the static layers.
- **Layer 5 — governed exceptions.** Each ledger entry names a rule, a path, a reason, an owner, an approval date and an expiry; expired entries fail validation; the ledger size is capped and may only shrink (ratchet). The only current entry covers the asset scanner's own detection patterns.
- **Layer 6 — adversarial corpus.** Forty-five evasion fixtures — direct, indirect (cross-package helpers, interface dispatch, generic instantiation, channels), representation (base64, hashes, concatenation, byte arrays, tries, sorted tables, environment-loaded vocabularies, string builders, reflection, error sentinels, cipher-sealed literals, laundered punctuation and prefixes) and structural (split and struct-table vocabularies) — each bound to its expected rule by a negative-control test. Three legitimate fixtures (typed protocol states, opaque pass-through, protocol size guards) must stay clean. Every successful evasion becomes a permanent regression case.
- **Independent red-team review (2026-12-20).** A fresh attacker session, given only the detector source, produced sixteen novel evasions; the first pass bypassed all sixteen (0% catch). The root causes were plumbing gaps, not design flaws: unpropagated cross-package return values, missing sink variants (`strings.Count`, `bytes.Equal`, `regexp.FindString*`), unresolved generic instantiations, unmodelled channels and accumulators, interface dispatch without implementation taint, constants laundered through helpers, per-literal vocabulary thresholds, and prefix/punctuation word-likeness gaming. All sixteen were closed (call-site source conditions, sink-list completion, generic unwrapping, channel and builder state modelling, `types.Implements`-based interface propagation, append and struct-table aggregation, escape-density and laundering heuristics) and all sixteen fixtures are now permanent corpus cases. The corpus went from 29/29 to 45/45 caught with legitimate fixtures still clean.
- **Test-evidence verification.** `internal/assurance/testevidence` audits the `go test -json` stream itself: expected-package inventory, per-test terminal results, truncated and malformed output, inconsistent package claims, build failures, skips and exit code. Missing evidence is never a pass.
- **Coverage with floors and ratchet.** Per-package floors live in the contract; a configured package missing from the profile fails; every internal package needs an explicit floor; floors may only rise against the base branch.
- **Mutation testing.** `waxcheck mutate` generates mutants in place (comparison flips, boundary changes, logical-connector swaps, boolean flips), runs the package tests per mutant, restores byte-for-byte under a crash marker, and enforces per-package score floors. Measured baselines: gate 66% and hardcoding 100% at 50 mutants; floors are set at 65 and 85 with room for the ratchet.
- **CI enforcement.** `.github/workflows/ci.yml` runs nine independent jobs (format, hygiene, architecture, hardcoding, assets, workflow-audit, build with a reproducible double-compile, test-evidence, coverage with ratchet) and one aggregate gate job that runs `if: always()` and feeds every job result through the same `waxcheck gate` library used locally; a skipped or cancelled job cannot pass. `nightly.yml` adds the race suite, fuzzing of the auditor, loader, coverage and workflow parsers, and mutation enforcement. Actions are pinned to full 40-character SHAs; permissions are `contents: read`; checkout credential persistence is off; every job has a timeout.
- **Hygiene.** No init functions, no globally written state (registries initialised once are allowed; any later write fails), every test must be able to fail, `context.Context` first where present, no `testing` import in production, no retired role names, cgo and third-party imports rejected without an approved entry.

### What was verified locally (go1.27.5 linux/amd64, 2026-12-20)

`go build ./...`, `go vet ./...`, `gofmt -l .` (prints nothing), `go mod tidy` (no changes), `go mod verify`, `go test -count=1 ./...` (all packages pass, 84 tests), `go test -race -count=1 ./...` (passes with gcc 14.2), `go run ./cmd/waxcheck all` (all source gates, audited test run and coverage floors pass on the repository itself), `go run ./cmd/waxcheck hardcoding` (0 findings on the module after the exception ledger), corpus tests (all 29 evasions caught; legitimate fixtures clean), compile-fail canaries, behavioural harness tests, and measured coverage floors (gate 91.2%, testevidence 86.5%, hardcoding 89.0%, behavior 84.3%, provenance 68.1%, assurance 66.8% against floors 90/85/87/82/65/65).

During development the adversarial corpus caught a real defect of this change itself: a mutation run that was killed mid-mutant left a flipped comparison in the taint engine on disk, and the corpus test failed on the next run until the line was restored — the detector detecting damage to the detector. The mutation engine now refuses to start while a crash marker from an interrupted run is present.

`go run ./cmd/waxcheck all` passes end to end on the repository: format, hygiene, architecture, hardcoding (0 findings after the exception ledger), assets, build (cgo-off, `-trimpath`, byte-identical rebuild), test-evidence (228 tests, complete evidence, no skips) and coverage (all six floors met) aggregate to a gate PASS. The test-evidence total of 228 includes the corpus, canary, fuzz-seed, behavioural and compile-fail suites.

### Verification on GitHub's runners (2026-12-20)

The `assurance` workflow ran on the pull request head (commit 98236cb) and passed: all nine check jobs — format, hygiene, architecture, hardcoding, assets, workflow-audit, build (reproducible double-compile), test-evidence, coverage — succeeded, and the fail-closed aggregate gate job aggregated their results and passed. Two real defects were found and fixed by the CI runs themselves: the coverage job's base-config fetch assumed the contract existed on `main` (it does not yet; the fetch is now tolerant), and the gate job initially fed GitHub's raw job-result vocabulary into the gate library, which correctly refused `success` as an unknown status — the workflows now translate GitHub results into the gate's statuses explicitly. Both fixes are commits on the pull request; both were caught by the system itself rather than by a human reviewer. The run is visible at the repository's Actions tab (run 50650266660).

### Not verified yet

- The required-check wiring (making the `assurance gate` job a required status check) and the branch-protection settings are owner setup after merge; without them, a merge button does not depend on the gate.
- The nightly workflow (race, fuzz, mutation) has not executed on a hosted runner; it is scheduled and will run on its own cadence.
- No external tooling (golangci-lint, govulncheck, gosec, SBOM, licence check) is wired in; the research document defers those to an owner-approved tool bake-off, and no third-party dependency was added to `go.mod`.
- The detector's guarantees are measured, not universal: it fails closed on unknown packages and unreadable evidence, and every evasion found extends the corpus, but no static tool can prove the absence of semantic hardcoding. This is recorded in the research and accepted as the engineering basis.
- An independent red-team review happened once (sixteen evasions, all closed); repeat sessions before stage acceptance are recommended, and the corpus is designed to grow from exactly such sessions.

### Open decisions for later stages

- Student Notebook ownership in Stage 10.
- Explicit owner approval before implementing relationship discovery.
- The product statement describes natural conversations on WhatsApp; Stage 15 plans shared-architecture adapters for WhatsApp and Telegram.

## Handover

Update this file with completed work, checks and evidence, limitations and remaining work. Do not claim a stage is complete merely because its files exist.
