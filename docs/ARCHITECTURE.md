# Responsibilities, vocabulary and decisions

This file records ownership and project-wide decisions. It does not prescribe technical designs; those belong to the stage where they are researched and approved.

## Responsibility map

- **Conversation history:** owns original conversation records.
- **Student memory:** owns derived understanding about the student.
- **Relationship discovery:** proposes candidate relationships; proposals are not accepted knowledge.
- **Knowledge system:** owns accepted claims supported by evidence.
- **CI:** investigates relevant information and supplies context.
- **MT:** teaches from the student's question and supplied context.
- **QJ:** independently evaluates investigation and teaching work.
- **Messaging orchestration:** owns a message's or tutoring turn's lifecycle.
- **Channel adapters:** own communication details specific to WhatsApp or Telegram.
- **Model gateway:** owns model execution and provider routing.
- **Identity and security:** own student identity and access decisions.
- **Data lifecycle:** owns retention, correction and deletion.
- **Retrieval:** owns searching across sources.
- **Database infrastructure:** owns the mechanics of data storage (`internal/persistence`): the connection pool, the transaction runner and the migration runner for the tables each stage brings. Stage 05 builds it for its own job and schedule tables; Stage 06 owns the wider database design (schema strategy, integrity, performance and recovery as one system).
- **Background execution:** owns the job engine — registration, queues, claiming, leases, retries and safe repeats of at-least-once background work (`internal/jobs`). It does not own when work runs (scheduling owns that), what the work means (the intelligence stages own that), or the storage mechanics (database infrastructure owns those).
- **Scheduling:** owns schedules, the composable time grammar, occurrence records and recovery of missed runs (`internal/scheduler`). It hands each occurrence to background execution through an idempotent dispatch and does not own job execution, transport or the meaning of scheduled instructions.
- **Configuration and environment:** owns the one typed, validated, immutable description of how an application process operates (`internal/config`); every component receives its operating settings through it and nothing reads environment variables on its own.
- **Secrets and credentials:** owns how credential material is obtained, represented and consumed (`internal/secrets`); secret values cannot escape through ordinary logging, errors or serialization, and each consumer sees only the credentials it owns.
- **Structured logging:** owns the application's logging implementation and redaction discipline (`internal/logging`); every component logs through the same constructed, injected logger, never a global one.
- **Observability:** owns tracing, metrics and telemetry lifecycle (`internal/observability`); vendor-neutral OTLP export, bounded resources, and never a single point of failure for the application.
- **Fault classification:** owns the stable operational error vocabulary and the retry dispositions every component must share (`internal/faults`); no component invents its own error taxonomy.
- **Application lifecycle:** owns startup order, readiness, liveness, drain, shutdown deadlines and the resource-ownership registry (`internal/runtime`); the executable boundary owns signals and exit codes and starts it.
- **Dependency composition:** owns the one controlled construction root that builds the approved application graph from the validated configuration (`internal/composition`): it constructs the approved concrete implementations, supplies the shared operational dependencies, connects each consumer capability to its implementation, registers lifecycle-owning components with the runtime, and releases every resource it acquired when construction fails partway. It is assembly, not product behaviour: it owns no component responsibility, it is not a service locator, components cannot fetch anything from it by name, and only executable packages may import it — the dependency policy enforces that.

If work needs a capability owned by another component, it must use that component's agreed interface. It must not reach into private storage or create a competing implementation.

## Contract vocabulary and registry (Stage 04)

Six kinds of agreement cross package boundaries, and confusing them is how disconnected systems appear. Every later stage must say which kind it is creating before creating it:

- **Service capability contract:** the small, consumer-owned Go interface that describes exactly the behaviour one consumer needs (`Name`, `Start`, `Report`, `Stop`; `Prober`; the future retrieval-search capability Context Intelligence will own). The interface belongs to the consumer's package; the concrete implementation is returned by the package that owns the capability; the composition root connects them. No interface is created speculatively before a real consumer demonstrates the need.
- **Data-transfer structure:** a typed struct that carries exactly the information one boundary requires — not a provider's storage model, not a consumer's whole world. A DTO exposes only what its boundary needs, and its data-ownership meaning (independent value, read-only view, identifier, foreign-lifecycle reference) is stated in its doc comment.
- **Serialized message contract:** a DTO that crosses a process, persistence or durable-transport boundary, where the Go compiler can no longer guarantee the reader understands the bytes. Only these carry schema versions and explicit compatibility policies; every contract here must declare which changes are additive and which are incompatible, and both old and new representations are tested against the promise. None exists yet.
- **Event envelope:** the technical envelope (identity, source, type, schema version, UTC occurrence time, correlation and causation identifiers, typed payload) around a statement that something happened. Envelopes exist only for real event transports with durable identity, serialization or replay — commands, responses and events are never conflated into one universal message type, `map[string]any` payloads are never the contract mechanism, and no broker or event bus is introduced before a real boundary exists. None exists yet: Stage 05 owns background execution and Stage 14 the messaging lifecycle where the first real ones appear; CloudEvents is the reference envelope when a genuinely cross-process boundary arrives.
- **Lifecycle contract:** `runtime.Component` — components attach before the run, start in order, report readiness, and stop in reverse; a failed `Start` owns its own partial cleanup. Ownership stays with `internal/runtime`; the composition root registers components with it and never starts a second lifecycle.
- **Composition and implementation selection:** the construction path (`composition.Settings` to `*composition.App`) — the composition root decides which approved concrete implementation fulfils each consumer capability, and an unknown or missing selection fails construction with a stable fault instead of silently substituting a default. Dependency composition and lifecycle registration stay separate responsibilities: registering a component with the runtime never makes it fetchable by name.

### Registry of live contracts

The registry records the contracts that actually exist, each with its owner, consumers, failure behaviour, validation, lifecycle and compatibility obligations. The Go types remain the compile-time agreement; this registry records the ownership and compatibility decisions the types alone cannot express:

| Contract | Kind | Owner | Consumers | Compatibility |
| --- | --- | --- | --- | --- |
| `runtime.Component` (`Name`/`Start`/`Report`/`Stop`) | Lifecycle | `internal/runtime` | every resource-owning component; today the health service | compile-time within one build; no version field |
| `runtime.Prober` (liveness/readiness) | Service capability | `internal/runtime` (consumer: the health service) | `internal/runtime` health service | compile-time |
| `composition.Settings` → `*composition.App` | Composition | `internal/composition` | executable packages (`cmd/waxprep`) | compile-time; the executable keeps signals and exit codes |
| Telemetry settings mapping (`config.Telemetry` → `observability.Settings`) | Data-transfer | `internal/composition` (mapping), `internal/observability` (settings contract) | the construction path | compile-time; the endpoint base-address contract is enforced on both sides |
| Fault vocabulary (`faults.New`/`Wrap`/`Join`/`Classify`/`CodeOf`) | Service capability | `internal/faults` | every package | stable categories, codes and retry advice; codes never renamed, only added |
| Validated configuration (`*config.Config`) | Data-transfer | `internal/config` | the composition path hands it to components | compile-time; no component reads environment variables on its own |
| Credential acquisition (`secrets.Requirement`/`Resolve`/`Scope`/`Secret.Use`) | Service capability | `internal/secrets` | the composition path and the first credential consumer (persistence) | compile-time; secret material is consumed only inside `Use` callbacks and never rendered |
| Job store operations (`jobs.Store`: enqueue, claim, complete, renew lease, recover, count) | Service capability | `internal/jobs` (consumer: the job engine) | the job engine; the in-memory and PostgreSQL stores implement it for the shared contract suite | compile-time within one build; SQL and memory implementations must behave identically under the contract suite |
| Job registration (`jobs.Registration`: kind, payload versions, decoder, handler, policy) | Data-transfer + lifecycle | `internal/jobs` | the composition root (the only registrar) | registration freezes at startup; kinds, payload versions and idempotency-key meaning are additive; a payload may never gain student-content fields |
| Job payload formats (versioned encodings, one per kind and version) | Serialized message | the kind's owning stage (Stage 05: the scheduler handoff and housekeeping) | the job engine (decode), the stores (opaque bytes) | additive only: a new field is a new decoder version; old representations must keep decoding; both directions are pinned by fixed format examples |
| Scheduler handoff payload (`scheduler.TurnPayload`, version 1) | Serialized message | `internal/scheduler` | `internal/jobs` via the composition adapter; the scheduler stores | additive only; carries occurrence, schedule and revision identifiers and technical values only, never student content |
| Schedule rule grammar (`recurrence.Rule` set, versioned storage encoding) | Serialized message | `internal/scheduler` (calculation in `internal/scheduler/internal/recurrence`) | the scheduler stores (persist), the scheduler service (validate and preview) | additive only; stored rules are recalculated from local intent, so future timezone data changes re-derive instants rather than corrupting them |
| Scheduler dispatch (`scheduler.Dispatcher`: dispatch one occurrence) | Service capability | `internal/scheduler` (consumer) | the composition adapter over the job engine's enqueue | compile-time; dispatch is idempotent on the occurrence key, so the firing loop and the recovery pass may repeat it safely |

The first serialized message contracts arrive with Stage 05, exactly when their real persistence boundary appears: the job payload formats, the scheduler handoff payload and the stored schedule-rule encoding, each declared above. No event envelope, message broker or `internal/contracts` package is created: Stage 14 owns the messaging lifecycle where the first cross-process boundaries appear, and the `contracts` package name stays reserved; when the first genuinely shared boundary appears, its types get a real owner here first.

Student-content protection is inherited, not weakened: any future contract in the `application` or `contracts` profiles still receives student-originated content only through the opaque provenance types or declared distinct types — the plain-content architecture rule applies to every DTO and interface this registry ever lists.

## Intelligence boundaries

CI supplies relevant context; it does not write the final teaching response. MT teaches from the question and supplied context; it does not take over investigation. QJ evaluates CI and MT independently; it does not teach or silently rewrite their work. They remain separate responsibilities serving one student experience.

## Open ownership question

The Student Notebook appears in Stage 10. It is not yet decided whether it belongs inside student memory or is a separate component. Research this during Stage 10 and settle ownership before implementation.

## Vocabulary

- **CI — Context Intelligence:** investigates which relevant student information is needed and makes useful context available.
- **MT — Main Tutor:** uses the student's question and relevant context to teach and guide.
- **QJ — Quality Judge:** independently evaluates the work of CI and MT, including evidence and teaching quality.
- **Student Notebook:** the student's evolving educational identity and useful learning context; ownership remains open until Stage 10 research.
- **TTKY:** “The Tutor That Actually Knows You,” WaxPrep's motto and product identity.
- **SCI:** Secure, Comfortable, Interactive, the qualities of the student–tutor experience.
- **Stage:** one complete engineering system, accepted as a unit by the owner.

## Decisions log

Each decision is one dated line. Add a line only after the owner approves the decision.

- 2026-12-15 — Construction uses twenty stages, numbered 00–19, taken one at a time; the owner accepts each before the next starts.
- 2026-12-15 — The Stage 00 project guide contains six files and no more, to keep it readable and maintainable.
- 2026-12-15 — The owner is the sole approver of architecture changes.
- 2026-12-15 — The earlier repository is research material only; review any proposed reuse against this project before carrying it forward.
- 2026-12-15 — Use CI, MT and QJ as the canonical intelligence names, to keep project language consistent.
- 2026-12-15 — TypeScript is excluded by the owner.
- 2026-12-15 — Original evaluation components 67 and 68 belong to Stage 12.
- 2026-12-15 — Relationship discovery, original component 33B, requires the owner's explicit approval before implementation.
- 2026-12-15 — Student Notebook ownership remains open until Stage 10 research.
- 2026-12-16 — Go is the only application language, chosen for simple self-contained binaries, built-in concurrency, compiler-enforced package privacy, official Anthropic and OpenAI SDKs, and strong standard-library tooling for Stage 02.
- 2026-12-16 — Python and TypeScript are excluded everywhere, including scripts and tools.
- 2026-12-16 — Go 1.27 is pinned with the newest patch and reviewed twice a year, around February and August.
- 2026-12-16 — Cgo is off for production builds; using it needs the owner's approval.
- 2026-12-16 — Stage 01 adds zero third-party dependencies; each later one needs the owner's approval and an entry in `docs/ENGINEERING.md`.
- 2026-12-16 — Component package names in `docs/ENGINEERING.md` are provisional until the stage that builds each one.
- 2026-12-16 — The project guide grows from six to seven files by adding `docs/ENGINEERING.md`.
- 2026-12-20 — The owner directed Stage 02 to begin (task document, PR #9), reconciling the stage pointer while Stage 01 acceptance evidence is recorded in `docs/STATUS.md`.
- 2026-12-20 — Stage 02 adds `internal/assurance` (with the `gate`, `testevidence`, `provenance`, `hardcoding` and `behavior` packages) and `cmd/waxcheck` as engineering infrastructure; they implement the Stage 02 roadmap responsibility and are not product components.
- 2026-12-20 — Student-derived content is carried in opaque provenance types; raw content leaves only through stack-verified `Reveal` or the `ProviderRequest` transport edge, and references to both are architecture-checked.
- 2026-12-20 — Stage 02 adds zero third-party dependencies; the detector and tooling are standard-library only, and external linters and scanners wait for an owner-approved bake-off.
- 2026-12-20 — Package classification, coverage floors, mutation floors and the exception ledger live in `.wax/assurance.json` (a protected path) and fail closed on unknown packages and missing evidence.
- 2026-12-20 — CI aggregates nine required jobs through the same `waxcheck gate` library used locally; nightly adds race, fuzz and mutation enforcement.
- 2026-12-21 — The project guide grows from seven to eight files by adding `docs/SECURITY-TOOLS.md`, the Stage 02 security-tool bake-off record, with the owner's approval.
- 2026-12-21 — Taint analysis is convergence-based: propagation runs to a fixed point bounded by budgets derived from the program's own facts, and non-convergence is the fail-closed finding `HCD-TAINTNONCONVERGENCE`, never a silent stop.
- 2026-12-21 — Asset inspection fails closed on unwalkable directories, unreadable files and malformed JSON; discovery walks the repository so data assets must live in registered, inspected roots.
- 2026-12-21 — Mutation runs are exclusive (atomic lock marker) and crash-recoverable (hash manifest, backups, verified restoration); a failed recovery is never reported as a successful run.
- 2026-12-21 — Student-originated content enters components as opaque provenance types or declared distinct types; content-shaped plain-string parameters and struct fields fail the architecture check in application and contracts packages.
- 2026-12-21 — Supply-chain enforcement: `go.mod` requires need governed, licensed approvals (permissive allow list in `docs/SECURITY-TOOLS.md`), `waxcheck sbom` emits SPDX 2.3 and becomes the tenth required check, and nightly runs the official govulncheck at v1.11.0.
- 2026-12-21 — The owner accepts Stage 02: PR #10 is merged into `main` (merge commit 117e6dc) after the acceptance-review corrections and a green assurance workflow on the final head; the owner directed the merge because GitHub refuses a formal self-approval review on the pull request.
- 2026-12-21 — The `assurance gate` check is a required status check on `main` through the active ruleset `assurance-gate-required`; protected paths stay under owner review through `.github/CODEOWNERS`.
- 2026-12-21 — The owner directs Stage 03 (Application Runtime and Operational Infrastructure) through the Stage 03 research delivered in PR #12; the stage pointer moves to 03 and Stage 02's acceptance record stays.
- 2026-12-21 — Stage 03 adds the operational owners `internal/config`, `internal/secrets`, `internal/logging`, `internal/observability`, `internal/faults` and `internal/runtime`, plus `cmd/waxdep`; the responsibility map above records each boundary.
- 2026-12-21 — Configuration, structured logging, health endpoints, signal handling, lifecycle and error handling use the Go standard library only; OpenTelemetry is approved as the single third-party group for traces and metrics, exported over OTLP/HTTP with bounded resources and no baggage propagation.
- 2026-12-21 — The `dependencies` map in `.wax/assurance.json` (schema 3) is the import boundary: an approved, licensed module and its subpackages may be imported without a per-package exception, and the supply-chain check verifies go.mod against the map in both directions.
- 2026-12-21 — Named check suites live in the assurance contract: `ci` mirrors requiredChecks and `nightly` names what the nightly gate aggregates (`waxcheck gate --suite NAME`), so the nightly workflow requires exactly the checks it runs and fails closed on anything else.
- 2026-12-21 — Workflow-level job permission elevation is audited (WF-JOBPERMISSIONS): only `contents` and `pull-requests` may ever be granted at job level, and only `read` or `write`.
- 2026-12-21 — Repository secret scanning: gitleaks v8.30.1 is adopted nightly (git history and working tree, pinned via `go install`, no allowlist needed because the test canaries are keyword-free probes), and GitHub's native secret scanning and push protection are enabled at the repository level.
- 2026-12-21 — The `dependency-bot` workflow is the governed automation surface for dependency maintenance: patch-level updates of approved modules only, verified by the full assurance aggregate, the race suite and govulncheck before a pull request is opened; nothing else about dependencies is automated.
- 2026-12-21 — The Stage 03 PR #10 merge-date discrepancy in `docs/STATUS.md` is reconciled against GitHub's metadata: the merge occurred 2026-12-20 18:17 UTC and the closeout record PR #11 landed 2026-12-21.
- 2026-12-21 — The owner directs the pre-merge review corrections for PR #13 (credential boundaries, log privacy, endpoint contract, lifecycle honesty, dynamic readiness, indirect dependency coverage); the decisions below record the ones that change architecture, and `docs/STATUS.md` records the evidence.
- 2026-12-21 — Secret files load through root-confined filesystem access only (`os.OpenRoot`): paths, symbolic links and linked directories cannot escape the configured root, and permission bits are judged on the same descriptor the material is read through.
- 2026-12-21 — `Secret.Use` hands out an independent temporary copy cleared at callback return, and `Vault.Close` (io.Closer) is the aggregate cleanup that wipes every secret and refuses further scopes and grants with `SECRET-VAULT-CLOSED`.
- 2026-12-21 — Unclassified errors never render their own text in application logs: they render their classification and Go type only (context sentinels keep fixed tokens), while causes stay reachable through the programmatic error chain.
- 2026-12-21 — Log records correlate with OpenTelemetry through the central trace handler (`trace_id` and `span_id`, never baggage); every later component inherits the convention by logging through the contexts it is handed.
- 2026-12-21 — The telemetry endpoint is the collector base address — no embedded credentials, query, fragment or signal path, enforced identically at configuration load and system construction; a plain-http base requires the explicit `WAXPREP_TELEMETRY_INSECURE` permission, production rejects it, and collector authentication belongs to `internal/secrets`.
- 2026-12-21 — `WAXPREP_ENV` has no default and must be selected explicitly; the `WAXPREP_SECRET_` namespace is reserved to `internal/secrets` and skipped by the configuration loader, proven to coexist by the cross-package integration test.
- 2026-12-21 — `secrets.PolicyFor` is the one authoritative acquisition-policy constructor from the validated environment and `FileSourceFor` derives the matching file source, so the policy and the source cannot disagree.
- 2026-12-21 — A failed `Start` owns its own partial cleanup (the runtime never stops a component whose Start failed); startup rollback runs under one overall stop budget guarded by the same watchdog as a normal shutdown.
- 2026-12-21 — Readiness is dynamic after startup: components publish readiness updates through `Runtime.SetReadiness`, the health endpoints answer from the live aggregate, and a withdrawal stops new work without touching liveness.
- 2026-12-21 — The health service force-closes listeners and active connections when its drain budget expires, and a stop result — failure included — is returned to every later `Stop` caller; observability shutdown likewise reports one result to every caller.
- 2026-12-21 — `waxdep` reports and applies governed updates to indirect modules exactly like direct ones; workflow actions run on Node 24 runtimes (checkout v7.0.1, setup-go v7.1.0, full 40-character SHA pins).
- 2026-12-21 — The owner accepts Stage 03: PR #13 is merged into `main` (merge commit 3c48999) with a green assurance run on the merge head; the pre-merge review corrections are recorded in `docs/STATUS.md`, and the stage's deferred evidence items (first scheduled nightly on the merged `main`, first dependency-bot run, production collector, first real credential consumer) stay honestly classified there.
- 2026-12-21 — The owner directs Stage 04 (Internal Communication, Contracts and Dependency Composition) through the Stage 04 research delivered in PR #14 ("Create stage 04"); the stage pointer moves to 04 and Stage 03's acceptance record stays.
- 2026-12-21 — Stage 04 adds `internal/composition` as the dependency-composition owner: one controlled construction root that receives the validated configuration and the log destination, constructs the approved implementations, connects them, registers lifecycle-owning components with `internal/runtime`, and releases every acquired resource in reverse order when construction fails partway. The executable keeps signals, process entry and exit codes; only executable packages may import the root, which is not a service locator.
- 2026-12-21 — Interfaces are consumer-owned and sized to the consumer's real need; providers return concrete implementations; DTOs carry only what their boundary requires; no speculative interfaces, no universal message type, no `map[string]any` contract payloads. The contract vocabulary and the registry of live contracts are recorded above, in this file, not in a ninth project guide.
- 2026-12-21 — Dependency injection is manual constructor injection through the composition root; no DI framework or container is introduced (Uber Fx/Dig would compete with the Stage 03 lifecycle owner, and Google Wire was archived by Google on 2025-08-25), and Stage 04 adds zero third-party dependencies.
- 2026-12-21 — The explicit internal dependency policy lives in `.wax/assurance.json` (schema 4, `internalDependencies`): every classified package declares exactly the other classified packages its production code may import, an empty list means none, and validation rejects a missing declaration, an unclassified key or target, a cmd target, a self-reference and a duplicate. The architecture check enforces the policy against actual production imports (fail-closed `ARCH-DEP-UNDECLARED` and `ARCH-DEP-DENIED`), and nothing may depend on a cmd package. The required map is an incompatible addition to the live schema-3 contract, so the schema version bumps to 4 and the ratchet's typed tolerance covers exactly one case — a base branch still carrying schema 3.
- 2026-12-21 — No `internal/contracts` package, no event envelope, no message broker and no serialization versioning are created in Stage 04: none is built before the real boundary that needs it exists (Stage 05, Stage 14 and the stages beyond own the first real ones), and the registry above names each live contract's owning package instead.
- 2026-12-21 — Unknown or missing implementation selections fail construction with a stable fault; the composition root never silently substitutes a default implementation, and the honest-selection rule is checked by the composition test suite.
- 2026-12-21 — The owner's pre-merge review of PR #15 directed two corrections, now enforced: the construction plan is validated complete before any constructor runs — a missing constructor is the first missing step's stable `COMPOSITION-MISSING-*` fault, never a nil-function panic — and the ownership rule for a constructor that returns an implementation together with an error is fixed: the error never returns ownership, so the root registers the handed-over resource for release before it inspects the error, preserves the constructor's error as the primary fault, and joins any release failure to it; nothing is released twice. The logger and the bare runtime own nothing the root must release (the log destination belongs to the executable, and the runtime acquires nothing until Run), which the rule records rather than assumes; the evidence is in `docs/STATUS.md`.
- 2026-12-22 — The owner accepts Stage 04: PR #15 is merged into `main` (merge commit a581db4) with the assurance workflow green on the merge head (CI run 51021021442, all ten required jobs and the aggregate gate) and the nightly suite green on the same head (run 51026624970); the owner directs Stage 05 (Background Execution and Scheduling) through the Stage 05 research delivered in PR #16 ("Create stage 5"), and the stage pointer moves to 05.
- 2026-12-22 — Stage 05 uses its own job, scheduling and recurrence engine: no job-execution library is introduced, and the earlier rrule-go option is dropped; the recurrence calculation is pure time code owned by `internal/scheduler/internal/recurrence`.
- 2026-12-22 — PostgreSQL and `pgx/v5` are approved early, limited to persistence basics and Stage 05's jobs and schedules tables: `internal/persistence` owns the connection pool, transaction runner and migration runner, and Stage 06 keeps the wider database design.
- 2026-12-22 — Scheduler and jobs stay separate packages connected by an idempotent handoff keyed by the occurrence ID: the scheduler declares the `Dispatcher` interface, never imports the job engine, and the composition root adapts enqueue to it.
- 2026-12-22 — Execution is at-least-once, with fenced leases and declared effect safety: every claim raises a fence that never goes back, every renewal and completion matches job ID and fence, and a once-only effect that already started is never silently repeated — it becomes `uncertain` until a deliberate requeue.
- 2026-12-22 — The scheduler stores instructions as opaque model-derived content and job payloads carry only identifiers and technical values; only the scheduler's PostgreSQL store joins the governed reveal list (`.wax/provenance-access.json`), and the job engine's registration rejects payloads that could carry student content.
- 2026-12-22 — The database URL reaches `internal/persistence` only through `internal/secrets` (requirement `database-url`, consumer `persistence`), and background execution is an explicit setting: when it is enabled a database is required, with no silent in-memory fallback — the in-memory stores exist to prove contract parity with PostgreSQL.
- 2026-12-22 — CI hosts the store tests against a real PostgreSQL service (test-evidence, coverage, the nightly race job and the dependency-bot verification); no check is weakened, skipped or made optional to accommodate the database tests.
- 2026-12-22 — `github.com/google/uuid`, approved as an indirect module in Stage 03, becomes a direct dependency for time-ordered identifiers; `testing/synctest` covers time-dependent testing and `time/tzdata` keeps timezone lookups self-contained in the production binary.
- 2026-12-22 — `provenance.GovernedAccess` is the one sanctioned way the application obtains the reveal access instance: it loads the owner-governed allow list from the configured path with the same strict decoding, the architecture check gates the new constructor name to the provenance package exactly like `NewAccess` and `LoadAccessFile` (the Stage 05 direction authorises extending the assurance tool where it could not support the stage), and the composition root hands the instance to the scheduler's PostgreSQL store, the only package on the reveal list.
- 2026-12-22 — The build-reproducibility gate compiles with `-trimpath -buildvcs=false`, approved by the owner: the toolchain's VCS stamp records the checkout's revision and dirty bit, which the build does not determine and which a concurrently running package's transient fixture can flip between the gate's two builds, so the comparison now covers only what the build itself controls. Nothing else about the gate changes, and the CI `build` job's own double-compile keeps its flags because it runs alone on a checkout nothing else writes to.
