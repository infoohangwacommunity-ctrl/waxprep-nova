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
- **Database infrastructure:** owns the mechanics of data storage.
- **Engineering assurance:** owns the quality gates and the hardcoding detector (`cmd/waxcheck`, `internal/assurance`).

If work needs a capability owned by another component, it must use that component's agreed interface. It must not reach into private storage or create a competing implementation.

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
- 2026-12-17 — Stage 02 adds engineering assurance in `cmd/waxcheck` and `internal/assurance`, with thresholds and exceptions in `.wax/assurance.json`.
- 2026-12-17 — Opaque content types `StudentText`, `ModelText`, `OutboundText` and `Prompt` live in `internal/contracts`; raw content is readable only inside that package.
- 2026-12-17 — CI tools stay pinned outside `go.mod`; the application keeps zero third-party dependencies.
- 2026-12-17 — Test builds may use the race runtime's cgo support; production builds stay cgo-off.
- 2026-12-17 — Test fixtures, gate configuration, `CODEOWNERS` and workflow files are not project documents.
- 2026-12-17 — Mutation, fuzzing of changed targets and the sealed exam stay manual or nightly until a tool bake-off is measured.
