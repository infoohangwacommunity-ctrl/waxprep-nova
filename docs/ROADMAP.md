# WaxPrep construction roadmap

This is the project's construction plan. It describes intended work, not completed software. There are twenty stages, 00–19. Only one stage is active at a time; the owner accepts each stage before the next begins. The old repository is research material only; do not carry work forward without checking it against this plan and the current project.

## How a stage works

Each stage is one complete engineering system. It may contain multiple components, but the whole system is researched, designed, built, integrated and tested together. For each stage: research the complete system and relevant technology options; define subsystem responsibilities and boundaries; agree interfaces; design tests before implementation; build the stage's parts; integrate them with each other and existing systems; perform independent and integration verification; and record limits, evidence and remaining dependencies. Work may be divided internally, but the owner accepts the stage as a whole.

## Order rules

Stages 00–04 are a protected foundation. Do not begin database work before shared interfaces and engineering protections exist. Do not implement MT before the memory, retrieval and model foundations it needs have been designed. Components use one another's agreed interfaces, not one another's private storage. No task advances into a later stage without owner approval and acceptance of the current stage.

## Stages

### Stage 00 — Project Definition and Development Control

Create the six-file project guide, confirm protection for the main branch, and run the orientation test. This stage is documentation only: no application code, tools, configuration or technology choices.

### Stage 01 — Core Engineering Foundation

Consolidates original components 1–4: choose the language and version, runtime, package management, project and module structure, component boundaries, coding and naming conventions, error handling, type-safety, development environment and rules for introducing components. Choose through research and record the decision. The language is decided as Go, with Python and TypeScript excluded; the details are in `docs/ENGINEERING.md`.

### Stage 02 — Universal Engineering Assurance

Consolidates original components 5–10: testing, static analysis, type checking, formatting, architecture checks, security and supply-chain checks, licence verification, continuous integration, quality gates and a universal hardcoding detector. The detector uses several strategies rather than one word list; distinguishes prohibited hardcoding from legitimate policy and configuration; covers CI, MT and QJ; and is tested against deliberately evasive examples. It protects every later stage.

### Stage 03 — Application Runtime and Operational Infrastructure

Consolidates original components 11–16: application and environment configuration, secrets, structured logging and redaction, observability, error and retry classification, startup, readiness, shutdown and health. Design these as one operational system.

### Stage 04 — Internal Communication, Contracts and Dependency Composition

Consolidates original components 17–18: message and data shapes, validation, versioning, compatibility and dependency composition (wiring parts together in one place). Create the formal contract registry here, when real contracts exist.

### Stage 05 — Background Execution and Scheduling

Consolidates original components 19–20: jobs, workers, retries, idempotency (safe repeats), schedules, leases and recovery of missed runs. The scheduler decides when work runs; background execution handles how.

### Stage 06 — Database, Persistence and Transactions

Consolidates original components 21–24: choose the database, design schemas and migrations, data access, transactions, integrity, concurrency, connections, performance and recovery as one system.

### Stage 07 — Identity, Authentication, Authorization and Data Security

Consolidates original components 25–26: student and request identity, access rules, tenant isolation, encryption and privacy enforcement. Authentication establishes who is making a request; authorization determines what they may access.

### Stage 08 — Object Storage and Data Lifecycle

Consolidates original components 27–28: file and object storage, retention, correction, deletion, archival and recovery. Include propagation of lifecycle changes to derived data such as embeddings and relationships.

### Stage 09 — Unified AI Model Infrastructure

Consolidates original components 29–32: model gateway and provider adapters, capabilities, routing, fallback, token budgets, context-window management, usage tracking and timeouts. Keep model-provider decisions here.

### Stage 10 — Conversation History, Student Memory and Knowledge Infrastructure

Consolidates original components 33, 33B, 35 and 36. History preserves what happened; memory holds useful derived understanding; knowledge represents evidence-backed claims and relationships; relationship discovery proposes connections for verification. Original component 33B requires the owner's explicit approval before implementation; including it here does not grant that approval. Research and settle Student Notebook ownership before implementation.

### Stage 11 — Unified Search, Retrieval and Embeddings

Consolidates original components 37–38: exact, phrase, lexical, fuzzy, filtered, temporal and semantic retrieval through a shared interface, with ranking, provenance, authorization and index synchronization.

### Stage 12 — Unified Learning Intelligence Core

Consolidates original components 34, 39, 40, 67 and 68. CI investigates and supplies context; MT teaches; QJ independently evaluates both. They share research, design, evaluation scenarios and stage acceptance, but remain distinct modules. QJ does not teach, CI does not write the final teaching response, and MT does not independently investigate sources. Define what happens when evidence is missing or contradictory, MT makes an unsupported claim, QJ or a model provider fails or is uncertain, or human review is needed. Original evaluation components 67 and 68 belong here, not Stage 19.

### Stage 13 — Learning Assessment, Learning State and Curriculum

Consolidates original components 41–43: assess understanding, gaps, misconceptions and progress; represent learning state; and model subjects and curricula. Expose these capabilities to CI, MT and QJ through agreed interfaces.

### Stage 14 — Messaging, Turn Orchestration and Delivery

Consolidates original components 44–46 and 53–55: manage incoming tutoring turns, bursts, grouping, late arrivals and continuation; deliver reliably with an outbox, idempotency, duplicate prevention, retries and cancellation. Address partial-turn and duplicate-message failures here.

### Stage 15 — Multi-Channel Integrations

Consolidates original components 47–48. Research WhatsApp and Telegram together and build two channel adapters over one shared messaging architecture, not separate messaging systems.

### Stage 16 — Response Experience, Streaming and Interactive Presentation

Consolidates original components 49–52: streaming, buffering, completion and cancellation, formatting, mathematics and code presentation, channel rendering, and interactive controls with their state.

### Stage 17 — Multimodal Input and Understanding

Consolidates original components 56–60 and 62: audio, speech, images, documents, PDFs and diagrams, connected to the same intelligence core with provenance and QJ evaluation.

### Stage 18 — Student Workspace, Artifacts and Learning Calendar

Consolidates original components 61, 63 and 64: student-created and generated materials, versioning, ownership and access control, calendar, learning dates, activities and reminders.

### Stage 19 — Production Readiness

Consolidates original components 65, 66, 69, 70 and 71: security monitoring, performance and recovery testing, backups and restoration, deployment, operations, alerting and capacity. Components 67 and 68 are assigned to Stage 12.

## Construction safeguards

- Inspect existing code, data structures, interfaces, composition points and tests before creating a subsystem.
- One component owns each responsibility; other components use its agreed interface.
- Agree shared interfaces before parallel work.
- Isolated checks do not prove integration; integration is part of completion.
- Do not change an accepted boundary, dependency, provider or responsibility without the owner's approval and a dated entry in `docs/ARCHITECTURE.md`.
