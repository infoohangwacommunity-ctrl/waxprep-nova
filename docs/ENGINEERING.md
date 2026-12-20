# Engineering foundation

This file holds the engineering rules every stage must follow. It decides how WaxPrep is built, not what it does. It contains no designs for later stages.

## Language and version

Go is the only application language. Python and TypeScript are excluded everywhere, including scripts, tools and notebooks. Any helper script is written in Go. The project pins Go 1.27 with the newest 1.27 patch in `go.mod`. The `go` line is the minimum version needed to build. The `toolchain` line names the exact version the go command will fetch and use automatically. After each Go release, around February and August, review the new version. Upgrade within about three months, and always before the version in use loses support. Apply patch releases promptly. Each upgrade is its own pull request with a decisions-log entry.

## Runtime and environment

Go has no separate runtime to install. Production builds run on Linux with cgo off, so the program is one self-contained binary. Nothing may use cgo without the owner's approval. Time inside the system is always UTC, converted to a student's local time only at the edge. Student text is opaque UTF-8. Never cut it by byte count and never change a stored original message.

## Dependencies

Use Go modules, and commit `go.sum`. Prefer the standard library. Stage 01 has no third-party dependencies. Each later one needs a named stage, a one-line reason and the owner's approval, and is recorded in the approved list below. Do not vendor dependencies. Do not disable the checksum database. `go mod tidy` must leave no changes.

Approved third-party dependencies: none yet.

## Layout

One Go module at the repository root. `cmd/` has one folder per executable. `internal/` holds all application code. There is no `pkg/` folder. Documents are in `docs/`. Each component in the responsibility map in `docs/ARCHITECTURE.md` gets one top-level package under `internal/`, created by the stage that builds it. Never create empty placeholder packages. Reserved names, spelled in full and provisional until built: conversationhistory, studentmemory, relationshipdiscovery, knowledge, contextintelligence, maintutor, qualityjudge, messaging, channels, modelgateway, identity, datalifecycle, retrieval, persistence, config, logging, observability, contracts, composition, jobs and scheduler. Renaming one needs a decisions-log entry. The retired terms ECI, CMT and Teacher must not appear in names or comments.

## Boundaries and new components

A component's public surface is what its top-level package exports. Private parts go in a nested `internal` folder, so the compiler stops outsiders importing them. Other components import only the top-level package. The package that needs a capability defines the small interface it needs. Never create your own storage for something another component owns. Every package starts with a package comment stating which responsibility line from `docs/ARCHITECTURE.md` it implements and what it does not own. A new component may be created only if the responsibility map names an owner for it or the owner approved adding one, you have searched the repository for an existing owner, it has the package comment, and it is created in the stage that owns it.

## Code conventions

Follow Effective Go and Go Code Review Comments. gofmt is the only style authority. Anything that can block, such as network, database or model calls, takes `context.Context` as its first parameter. No global mutable state, no hidden singletons, and no work in `init` functions. Every goroutine has an owner and a way to stop. Prefer plain code over clever generics. Never write code that decides what a student means, their subject, level or intent, by matching fixed lists of words, phrases or patterns. Fixed technical states, such as a message being delivered or failed, are fine. Never invent facts about a student or present uncertainty as certainty.

## Types

Define distinct types for identifiers, such as a student ID or a conversation ID, so the compiler rejects mix-ups. Avoid `any` except where outside data is decoded, and convert to real types immediately. Inject the clock and any randomness. Treat all outside input, including webhook payloads and model replies, as untrusted until validated.

## Naming and documentation

Package names are short, lowercase and have no underscores. Do not repeat the package name in a type name. File names are lowercase with underscores. Every exported name has a doc comment starting with that name. Use CI, MT and QJ in prose, but spell packages in full. Comments explain why, not what.

## Errors

Never ignore an error. Wrap errors with context as they travel up. Do not log and also return the same error. Panic only for programmer bugs, never for expected failures. Never put student message content into error text. Error classification is designed in Stage 03.

## Commands

Build with `go build ./...`, vet with `go vet ./...`, test with `go test ./...`, and check formatting with `gofmt -l .`, which must print nothing. `go mod tidy` must leave no changes. Race testing runs locally with `go test -race ./...` (a C compiler is needed) and in the nightly workflow.

## Enforcement (Stage 02)

The rules above are enforced, not merely documented. `cmd/waxcheck` runs the assurance system against the contract in `.wax/assurance.json`, and CI runs the same checks through the same code.

- `waxcheck all` runs every source gate, the audited test run and the coverage floors locally. Individual checks (`format`, `hygiene`, `architecture`, `hardcoding`, `assets`, `workflow`, `test-evidence`, `coverage`, `ratchet`, `mutate`, `gate`) run alone with the same logic.
- The aggregate decision is fail-closed: a required check that is missing, duplicated, skipped, cancelled or unknown fails; findings override claimed passes. CI's gate job feeds every job's result through `waxcheck gate`, so a green merge means every check actually ran and passed.
- Package classification fails closed: a new package that is not in the contract's `packages` map fails the architecture check until it is classified consciously.
- Coverage floors are per package and may only rise; mutation floors are measured baselines with the same ratchet. Missing evidence is never a pass.
- Student-derived content is opaque (`internal/assurance/provenance`). Raw content leaves only through the governed `Reveal` (caller verified from the call stack) or the provider transport edge; the architecture check restricts who may reference either.
- The hardcoding detector combines a taint engine (any string derived from provenance types reaching a fixed decision is a finding, across packages) with structural rules (vocabularies, word-keyed dispatch, word-alternation regexes, encoded and hashed vocabularies, test-literal leaks). The sanctioned patterns are distinct types and named constants; inline word-like literals in plain-string comparisons fail until they are typed, named, excepted or removed. Every exception is a ledger entry with an owner and an expiry, and the ledger may only shrink.
- The adversarial corpus in `internal/assurance/hardcoding/testdata` binds each evasion fixture to the rule that must catch it. A new evasion becomes a new fixture; a detector regression fails the corpus test.
- `.wax/**`, `.github/workflows/**`, the gate, the detector and the provenance package are protected paths: changes require owner review (see `.github/CODEOWNERS`).

## Branches and commits

Work on a branch named `stageNN/short-topic`. Commit messages are short and in the imperative, with a prefix such as `docs` or `feat`. One pull request per stage topic. Never merge your own pull request.
