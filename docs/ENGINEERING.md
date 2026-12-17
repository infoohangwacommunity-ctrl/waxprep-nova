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

Build with `go build ./...`, vet with `go vet ./...`, test with `go test ./...`, and check formatting with `gofmt -l .`, which must print nothing. `go mod tidy` must leave no changes. Stage 02 adds `go run ./cmd/waxcheck all --test-report report.json --coverage coverage.out` and the CI workflows in `.github/workflows/`.

## Enforcement

Rules are enforced by `cmd/waxcheck` in CI unless marked review-only.

- Enforced by hygiene gate: seven-file guide, no Python or TypeScript files, retired terms absent, no third-party dependencies, package comments, no empty packages, no `init`, no mutable package vars except error sentinels, no cgo, `context.Context` first, no `testing` in production, every test has a failure path. Code owners review covers protected paths.
- Enforced by format, test, coverage and workflow gates: gofmt-clean files, test audit (no skips, no silence, no truncation, count ratchet), per-package coverage floors, threshold ratchet, pinned actions, read-only token, timeouts, no swallowed failures, aggregator gate.
- Enforced by architecture gate: new package fails until classified, capability bans per profile, intelligence components cannot import each other, string matching calls banned in intelligence packages.
- Enforced by the detector: natural-language lists, word switches, word regexes, word-keyed function maps, hash sets, encoding tricks, embeds, test-literal leaks, always-true comparators, test-mode checks. Opaque content types prevent compile-time access to raw student and model text.
- Enforced by the behavioral harness: components must not branch on student content and must not send canned replies.
- Review-only: whether a new exported domain type describes students as categories, prompt wording quality, and the honest limits of the detector. Each needs owner review in the pull request.
- Not yet gated: mutation score (threshold is 0 until a tool bake-off is measured), full fuzzing in nightly, sealed exam and blind red team.

## Branches and commits

Work on a branch named `stageNN/short-topic`. Commit messages are short and in the imperative, with a prefix such as `docs` or `feat`. One pull request per stage topic. Never merge your own pull request.
