# Engineering foundation

This file holds the engineering rules every stage must follow. It decides how WaxPrep is built, not what it does. It contains no designs for later stages.

## Language and version

Go is the only application language. Python and TypeScript are excluded everywhere, including scripts, tools and notebooks. Any helper script is written in Go. The project pins Go 1.27 with the newest 1.27 patch in `go.mod`. The `go` line is the minimum version needed to build. The `toolchain` line names the exact version the go command will fetch and use automatically. After each Go release, around February and August, review the new version. Upgrade within about three months, and always before the version in use loses support. Apply patch releases promptly. Each upgrade is its own pull request with a decisions-log entry.

## Runtime and environment

Go has no separate runtime to install. Production builds run on Linux with cgo off, so the program is one self-contained binary. Nothing may use cgo without the owner's approval. Time inside the system is always UTC, converted to a student's local time only at the edge. Student text is opaque UTF-8. Never cut it by byte count and never change a stored original message.

## Dependencies

Use Go modules, and commit `go.sum`. Prefer the standard library. Stages 01 and 02 added no third-party dependencies; Stage 03 approved the OpenTelemetry set below. Each later addition needs a named stage, a one-line reason, a licence on the allow list in `docs/SECURITY-TOOLS.md` and the owner's approval, and is recorded in the approved list below. The `dependencies` map in `.wax/assurance.json` governs every `go.mod` require and every third-party import (an approved module and its subpackages may be imported; nothing else), and the supply-chain check fails on any disagreement. Do not vendor dependencies. Do not disable the checksum database. `go mod tidy` must leave no changes.

Approved third-party dependencies:

- Stage 03 (2026-12-21), Apache-2.0: `go.opentelemetry.io/otel` and the trace/metric API packages, the SDK and its metric half, and the two OTLP-over-HTTP exporters — the one approved third-party group, solving vendor-neutral tracing and metrics for every later stage.
- The transitive requirements of those modules (all permissive licences, all listed with their SPDX identifiers in `.wax/assurance.json`): go-logr, stdr, cenkalti/backoff, cespare/xxhash, google/uuid, grpc-ecosystem/grpc-gateway, protobuf, grpc, the genproto API/RPC packages, golang.org/x/net, x/sys and x/text, the OTLP proto modules and go.opentelemetry.io/auto/sdk — recorded in one governed map that the supply-chain check verifies in both directions.
- Stage 05 (2026-12-22), MIT: `github.com/jackc/pgx/v5` — the one approved database driver, solving PostgreSQL wire access for the job and schedule stores; writing our own protocol and security code would be a poor risk. Its transitive requirements are recorded in the same governed map with verified licences: `github.com/jackc/puddle/v2`, `github.com/jackc/pgpassfile` and `github.com/jackc/pgservicefile` (all MIT), and `golang.org/x/sync` (BSD-3-Clause, the Go authors' licence already carried by x/net, x/sys and x/text). At the stage's v5.7.6 the driver also required `golang.org/x/crypto`; the security bump below dropped that requirement, and the governed map dropped its entry with it, because the supply-chain check fails on an approval with no matching require exactly as it fails on a require with no approval.
- Stage 05 closeout (2026-12-23), MIT: `github.com/jackc/pgx/v5` moves from v5.7.6 to v5.9.2, the version that fixes GO-2026-5004 — SQL injection through placeholder confusion with dollar-quoted string literals — which the nightly govulncheck traced from `internal/persistence/migrate.go` into the driver's statement sanitizer. No module enters the graph and none joins the approved set; one leaves it. The bump is a version step of an already-approved module, not a new dependency, so it needs no new approval — but it is outside `waxdep update --patch`'s same-major.minor scope, so it is recorded here rather than applied silently by the bot.
- Stage 05 (2026-12-22): `github.com/google/uuid` moves from an approved indirect module to a direct dependency for time-ordered identifiers (UUIDv7); the licence (BSD-3-Clause) and the governed map entry are unchanged.
- Stage 06 (2026-12-23), MIT: `github.com/jackc/pgx/v5` moves from v5.9.2 to v5.13.0, the version the Stage 06 direction selected (its change log records a security fix among the releases in between), with the transitive `github.com/jackc/puddle/v2` stepping to v2.2.3 inside the driver's own requirements. No module enters the graph and none joins the approved set. The step is a version step of an already-approved module, so it needs no new approval — but it is outside `waxdep update --patch`'s same-major.minor scope, so it is recorded here rather than applied silently by the bot, exactly like the step before it.

## Stage 08 dependency

- Stage 08 (2026-12-24), Apache-2.0: `github.com/aws/aws-sdk-go-v2` and its `service/s3` module, plus `github.com/aws/smithy-go` and the eight internal companions the service module requires — the S3-compatible object-storage client; chosen as the reference client every candidate provider (R2, B2, MinIO, AWS) documents its Go users against. The filesystem and in-memory drivers import nothing. The full module list carries governed approvals verified in both directions by the supply-chain check.

## Layout

One Go module at the repository root. `cmd/` has one folder per executable. `internal/` holds all application code. There is no `pkg/` folder. Documents are in `docs/`. Each component in the responsibility map in `docs/ARCHITECTURE.md` gets one top-level package under `internal/`, created by the stage that builds it. Never create empty placeholder packages. Reserved names, spelled in full and provisional until built: conversationhistory, studentmemory, relationshipdiscovery, knowledge, contextintelligence, maintutor, qualityjudge, messaging, channels, modelgateway, identity, datalifecycle, retrieval, persistence, config, logging, observability, contracts, jobs, scheduler; added by Stage 03: faults, secrets, runtime; added by Stage 04: composition. Renaming one needs a decisions-log entry. The retired terms ECI, CMT and Teacher must not appear in names or comments.

## Boundaries and new components

A component's public surface is what its top-level package exports. Private parts go in a nested `internal` folder, so the compiler stops outsiders importing them. Other components import only the top-level package. The package that needs a capability defines the small interface it needs. Never create your own storage for something another component owns. Every package starts with a package comment stating which responsibility line from `docs/ARCHITECTURE.md` it implements and what it does not own. A new component may be created only if the responsibility map names an owner for it or the owner approved adding one, you have searched the repository for an existing owner, it has the package comment, and it is created in the stage that owns it. Application assembly goes through the composition root (`internal/composition`, Stage 04): executable packages keep signals and exit codes and hand construction to it, ordinary application components never import it, and nothing may depend on a cmd package. Which internal packages a classified package may import is an explicit, owner-reviewed declaration in `.wax/assurance.json` — a new internal dependency enters the graph only by adding a reviewed `internalDependencies` entry, never by being discovered in an import statement.

## Code conventions

Follow Effective Go and Go Code Review Comments. gofmt is the only style authority. Anything that can block, such as network, database or model calls, takes `context.Context` as its first parameter. No global mutable state, no hidden singletons, and no work in `init` functions. Every goroutine has an owner and a way to stop. Prefer plain code over clever generics. Never write code that decides what a student means, their subject, level or intent, by matching fixed lists of words, phrases or patterns. Fixed technical states, such as a message being delivered or failed, are fine. Never invent facts about a student or present uncertainty as certainty.

## Types

Define distinct types for identifiers, such as a student ID or a conversation ID, so the compiler rejects mix-ups. Avoid `any` except where outside data is decoded, and convert to real types immediately. Inject the clock and any randomness. Treat all outside input, including webhook payloads and model replies, as untrusted until validated.

## Naming and documentation

Package names are short, lowercase and have no underscores. Do not repeat the package name in a type name. File names are lowercase with underscores. Every exported name has a doc comment starting with that name. Use CI, MT and QJ in prose, but spell packages in full. Comments explain why, not what.

## Errors

Never ignore an error. Wrap errors with context as they travel up. Do not log and also return the same error. Panic only for programmer bugs, never for expected failures. Never put student message content into error text. Error classification and retry advice are owned by `internal/faults` (Stage 03): operational errors carry a stable category and machine-readable code, and no component invents its own taxonomy or infers meaning from error-message text.

## Commands

Build with `go build ./...`, vet with `go vet ./...`, test with `go test ./...`, and check formatting with `gofmt -l .`, which must print nothing. `go mod tidy` must leave no changes. Race testing runs locally with `go test -race ./...` (a C compiler is needed) and in the nightly workflow.

## Enforcement (Stage 02)

The rules above are enforced, not merely documented. `cmd/waxcheck` runs the assurance system against the contract in `.wax/assurance.json`, and CI runs the same checks through the same code.

- `waxcheck all` runs every source gate, the audited test run, the coverage floors and the supply-chain check locally. Individual checks (`format`, `hygiene`, `architecture`, `hardcoding`, `assets`, `workflow`, `test-evidence`, `coverage`, `ratchet`, `mutate`, `sbom`, `gate`) run alone with the same logic.
- The aggregate decision is fail-closed: a required check that is missing, duplicated, skipped, cancelled or unknown fails; findings override claimed passes. CI's gate job feeds every job's result through `waxcheck gate`, so a green merge means every check actually ran and passed.
- Package classification fails closed: a new package that is not in the contract's `packages` map fails the architecture check until it is classified consciously.
- The internal dependency policy fails closed with it: every classified package needs an explicit `internalDependencies` declaration (an empty list permits nothing), every declared target must itself be a classified non-executable package, and an import outside the declaration — or of any `cmd` package — is an architecture finding against the importing package (`ARCH-DEP-UNDECLARED`, `ARCH-DEP-DENIED`). The policy is enforced against the repository's actual production imports, so the permitted graph and the real graph cannot drift apart silently.
- Coverage floors are per package and may only rise; mutation floors are measured baselines with the same ratchet. Missing evidence is never a pass.
- Student-derived content is opaque (`internal/assurance/provenance`). Raw content leaves only through the governed `Reveal` (caller verified from the call stack) or the provider transport edge; the architecture check restricts who may reference either.
- The hardcoding detector combines a taint engine (any string derived from provenance types reaching a fixed decision is a finding, across packages) with structural rules (vocabularies, word-keyed dispatch, word-alternation regexes, encoded and hashed vocabularies, test-literal leaks). The sanctioned patterns are distinct types and named constants; inline word-like literals in plain-string comparisons fail until they are typed, named, excepted or removed. Every exception is a ledger entry with an owner and an expiry, and the ledger may only shrink.
- The adversarial corpus in `internal/assurance/hardcoding/testdata` binds each evasion fixture to the rule that must catch it. A new evasion becomes a new fixture; a detector regression fails the corpus test.
- `.wax/**`, `.github/workflows/**`, the gate, the detector and the provenance package are protected paths: changes require owner review (see `.github/CODEOWNERS`).
- The taint engine runs to a fixed point, bounded by budgets derived from the program's own facts (summary bits, markable variables). Reaching a budget is reported as `HCD-TAINTNONCONVERGENCE` instead of silently stopping short of what content can reach; the same fail-closed rule governs the per-function sweep.
- Asset inspection fails closed: an asset directory that cannot be walked and a file that cannot be read are findings, not skips, and malformed JSON assets are reported. Discovery walks the whole repository, so a data asset outside the registered roots is a finding until its location is registered or the file is moved.
- Mutation runs are exclusive and crash-recoverable: the lock marker is created atomically, every mutated file is recorded in a hash manifest with a backup before the first mutant, an interrupted run is recovered and verified on the next start, and a recovery that cannot be completed is a failure, never a successful run.
- Components that carry student content (the `application` and `contracts` profiles) may not receive it as plain strings: content-shaped parameter and field names must use the opaque provenance types or declared distinct types.
- Every `go.mod` require needs a governed, licensed approval entry; `waxcheck sbom` verifies the map in both directions and emits the SPDX 2.3 bill of materials. Security-tooling decisions and deferrals are recorded in `docs/SECURITY-TOOLS.md`.

## Database recovery (Stage 06)

The launch targets the Stage 06 research set: at most five minutes of recent data may be lost (RPO) and the service must be back within an hour (RTO). Both require point-in-time recovery, which the hosting choice must provide; a plain nightly dump does not meet the targets. Free development tiers (Neon, Supabase) do not meet them either — restore windows, pause behaviour and compute budgets all fall short — so they are for development only.

The restore procedure, practised rather than assumed (the first drill ran on 2026-12-23 and is recorded in `docs/STATUS.md`):

1. Start with background execution off (`WAXPREP_BACKGROUND_ENABLED` unset or false): the application must come up, verify the database and serve, without executing recovered background work.
2. Restore into a **new** database, never over the live one.
3. Check the migration history: the application's start in verify mode (`WAXPREP_DATABASE_MIGRATIONS=verify`, the production default) proves every recorded fingerprint matches and nothing breaking sits ahead of the application — a restore of yesterday's database against a newer application is caught here.
4. Review the waiting and overdue work before enabling background execution: a restored database brings back yesterday's waiting jobs, and the at-least-once engine will run them. The review counts the pending jobs, the lapsed-lease running jobs and the recorded occurrences, and re-applies any student deletions that happened after the backup (the deletion record arrives with the post-deployment deletion stage; until then this step re-applies nothing, by design, because no deletion mechanics exist). After restoring the database to time T, also restore the object bucket to the same point where the provider supports point-in-time selection, or note the bucket as fully-versioned-forward; then run the objectstore reconciliation sweep (objectstore-reconcile) before enabling background execution, so post-T provider bytes are classified as orphans and metadata-without-bytes as danglings before traffic arrives.
5. Only then enable background execution, and watch the recovered work complete.

A backup that has never been restored is only a hope: practise the drill on a schedule the owner sets, and record each run in `docs/STATUS.md`.

Two operational rules from the same stage: the migration release step (`waxprep migrate`) must run against the database's direct address, because pooled connection services break the session advisory lock that serialises migrations; and the pool's connection ceiling is `slots × 2 + 1` per server, so the database's own connection limit must be sized for every server, doubled during a release, plus the migration step and admin sessions.

## Branches and commits

Work on a branch named `stageNN/short-topic`. Commit messages are short and in the imperative, with a prefix such as `docs` or `feat`. One pull request per stage topic. Never merge your own pull request.
