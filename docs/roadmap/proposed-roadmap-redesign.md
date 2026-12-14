> Status: proposal (NOT approved) · Owner: project owner (received) · Version: 1.0 · Date: 2026-12-14

# Proposed Construction Roadmap Redesign (VERBATIM PROPOSAL)

**Provenance.** Supplied as **SOURCE DOCUMENT 2 — PROPOSED CONSTRUCTION ROADMAP REDESIGN**.

**This is a PROPOSAL, not an owner-approved authoritative roadmap.** The document itself says
it is "a proposed redesign based on your uploaded roadmap, not a claim that all the original
components are already implemented." Receiving this file is **not** owner approval and **not**
proof that the referenced original **71-component roadmap** was supplied or approved.

**What this file is and is not:**
- It **is** a sourcing record of the complete proposed redesign, reproduced verbatim.
- It **is not** an accepted stage plan. Proposed stage names, boundaries, mappings and
  "recommended starting sequence" are **proposals**; none is a decision. Decisions still
  require the ADR process and project-owner approval (ADR-0001, ADR-0002, ADR-0005).
- The **original 71-component roadmap** is still **absent**. Any requirement that depends on
  the authoritative stage list therefore **remains blocked** (see
  `docs/roadmap/ROADMAP-STATUS.md` and `docs/engineering/traceability.md`).

**Internal caveats preserved as-is** (do not treat as approved): e.g. "Stage 33B remains
subject to your explicit approval"; "if a standalone model catalogue is unnecessary, do not
build one"; "treat the old repository as research material".

---

<!-- ===== BEGIN VERBATIM — DOCUMENT 2 (PROPOSAL) ===== -->

Bro. Now I understand what you are trying to achieve. And honestly, this changes how I would approach the entire reconstruction.

You're not asking me to put 71 stages into 25 groups just to make the roadmap shorter.

You're asking me to redesign the construction sequence so that components that belong to the same engineering system are researched, architected, implemented, integrated and tested as ONE stage.

That's an important difference.

And I agree with you.

A problem with the original roadmap is that it sometimes treats components as though they are independent projects when, in reality, they need to be designed together.

For example:

* WhatsApp and Telegram have different APIs, but their channel contracts, message lifecycle, delivery handling and integration architecture should be researched together.

* Context Intelligence, Teacher and Quality Judge have different responsibilities, but they need to be designed together so that the Judge evaluates the actual interaction between investigation and teaching.

* Testing, static analysis, hardcoding detection, dependency security and CI are not five unrelated construction projects. They are one integrated engineering assurance system.

* Memory, knowledge relationships and relationship discovery must have agreed ownership before their separate implementations start accumulating overlapping responsibilities.

I think we need a new construction philosophy.

### 1. The new rule for WaxPrep

### One stage = one complete engineering system

A stage can contain multiple components, modules, technologies and internal subsystems.

But all those components must be designed to work together as one coherent system.

Every stage must follow this construction cycle:

* Research the complete system and available technologies.

* Define responsibilities and boundaries of every subsystem.

* Design the architecture and shared contracts.

* Design tests before implementation.

* Implement all components belonging to that stage.

* Integrate the components with each other and existing systems.

* Run independent and integration verification.

* Document limitations, acceptance evidence and remaining dependencies.

One stage must be independently accepted before moving on

There is another rule I would introduce:

No coding agent is allowed to create a new system when an existing system already owns that responsibility.

For example, if an agent is implementing the Teacher and needs student history, it must integrate with the existing conversation-history contract. It must not create another conversation database because that is easier.

Likewise, if another agent is implementing WhatsApp, it must consume the shared messaging contracts. It must not create an independent messaging architecture.

This is how we prevent the disconnected systems you experienced.

### 2. The redesigned WaxPrep construction roadmap

I recommend consolidating your original 71 components into 19 major construction stages, plus a new Stage 00 for project governance.

This is a proposed redesign based on your uploaded roadmap, not a claim that all the original components are already implemented.

### 20 stages

Stage 00–19

Original roadmap

71 numbered components

Proposed construction roadmap

19 integrated systems + governance

The consolidation changes construction boundaries, not the responsibilities that WaxPrep ultimately needs.

### PHASE 0 — Project governance and construction control

### Stage 00 — Project Definition, Architecture Governance and Development Control

New foundational stage

I am adding this because your experience with multiple coding agents demonstrates that WaxPrep needs a mechanism to preserve architectural continuity.

This stage establishes:

* Product definition and system boundaries.

* Authoritative construction roadmap.

* Stage ownership and acceptance rules.

* Architecture Decision Records (ADRs).

* Repository structure and architectural maps.

* Component ownership registry.

* Shared interface and contract registry.

* Development-agent instructions.

* Coding-agent handover protocol.

* Existing-system discovery requirements.

* Change approval requirements.

* Dependency and integration tracking.

* Implementation status tracking.

* Documentation authority and versioning.

Most importantly:

Every coding agent must first understand what already exists before creating anything.

A new agent must not assume that an absent-looking feature needs a new implementation. It must inspect existing contracts, services, repositories, adapters and composition roots.

The output of Stage 00 is the authoritative governance framework for every subsequent stage.

### PHASE 1 — Engineering foundation

### Stage 01 — Core Engineering Foundation

Combines original Stages 01–04

Everything required to establish how WaxPrep is built and executed.

Components:

* Programming language selection.

* Supported language version.

* Runtime and execution environment.

* Dependency and package management.

* Project directory architecture.

* Module and package boundaries.

* Component responsibilities.

* Coding conventions.

* Type-safety standards.

* Naming and documentation conventions.

* Error-handling conventions.

* Development environment setup.

* Rules for introducing new components.

The objective is to establish one consistent engineering environment.

There should not be a situation where one agent uses a different Python version, another introduces a different package manager and another establishes its own architectural conventions.

All of that is decided here.

### Stage 02 — Universal Engineering Assurance and Quality Control

Combines original Stages 05–10

This is one of the most important stages in the entire project.

I would bring all quality enforcement systems together.

Components:

* Automated testing infrastructure.

* Unit testing.

* Integration testing.

* Contract testing.

* Regression testing.

* End-to-end testing.

* Property-based testing.

* Mutation testing.

* Fuzz testing.

* Static code analysis.

* Architectural dependency enforcement.

* Type checking.

* Formatting and linting.

* Security analysis.

* Dependency and supply-chain security.

* Software bill of materials.

* License verification.

* Continuous Integration.

* Quality gate enforcement.

* Universal hardcoding detection.

The hardcoding detector belongs here as a core subsystem.

I would give it its own internal architecture and acceptance criteria, but not another independent construction stage.

Its purpose must be to detect prohibited implementation patterns, including hidden fixed vocabulary, fixed classification decisions, disguised dictionaries, indirect mappings and hardcoded student interpretation.

It should use multiple detection strategies, not simply a manually maintained dictionary.

Its coverage must include the actual intelligence components, including CI, Teacher, knowledge and retrieval systems.

It must also distinguish prohibited hardcoding from legitimate fixed policies, configuration, technical constraints and system instructions.

One additional requirement: the detector itself must be tested against adversarial implementations, including implementations deliberately designed to evade detection.

This stage must protect every subsequent stage.

### PHASE 2 — Application infrastructure

### Stage 03 — Application Runtime and Operational Infrastructure

Combines original Stages 11–16

These are all parts of the application's operating foundation.

Components:

* Application configuration.

* Environment-specific configuration.

* Configuration validation.

* Secrets and credential management.

* Structured logging.

* Log redaction.

* Observability.

* Metrics and tracing.

* Error classification.

* Exception handling.

* Retry classification.

* Application startup.

* Initialization and readiness.

* Graceful shutdown.

* Resource cleanup.

* Application health monitoring.

Why combine them?

Because configuration, secrets, logging, errors, lifecycle and observability must be designed as one operational system.

For example, an application error must be traceable through its correlation ID, logged without exposing credentials and reported through the appropriate observability mechanism.

It makes little sense to finish logging independently and later discover that the error architecture does not provide the information logging needs.

### Stage 04 — Internal Communication, Contracts and Dependency Composition

Combines original Stages 17–18

Components:

* Internal communication contracts.

* Data-transfer objects.

* Message and event envelopes.

* Schema validation.

* Contract versioning.

* Compatibility management.

* Dependency injection.

* Composition roots.

* Component registration.

* Adapter selection.

* Dependency graph validation.

* Component lifecycle integration.

This stage establishes how the entire application fits together.

It is particularly important for multi-agent development.

An agent building retrieval must know how to expose its functionality through the agreed interface. An agent building CI must consume that interface rather than directly accessing another subsystem's private database tables.

### Stage 05 — Background Execution and Scheduling Infrastructure

Combines original Stages 19–20

Components:

* Background job infrastructure.

* Job registration.

* Worker execution.

* Job lifecycle.

* Job status management.

* Retry and failure handling.

* Worker concurrency.

* Job idempotency.

* Scheduling infrastructure.

* Recurring schedules.

* Time-triggered execution.

* Schedule persistence.

* Execution leases.

* Missed-execution recovery.

* Job-to-scheduler handoff.

These two systems are different, but they need to be built together because scheduling ultimately dispatches background jobs.

The distinction remains:

* Scheduler decides when something should happen.

* Background execution determines how the work runs.

They share a coherent execution architecture.

### PHASE 3 — Data and security foundation

### Stage 06 — Database, Persistence and Transaction Infrastructure

Combines original Stages 21–24

Components:

* Database technology selection.

* Database architecture.

* Schema design.

* Migration management.

* Migration versioning.

* Data access layer.

* Repository architecture.

* Transaction management.

* Data integrity.

* Concurrency control.

* Database connection management.

* Query performance.

* Database recovery mechanisms.

* Database integration testing.

This should be one integrated database construction project.

The database schema, repositories, migrations and transaction boundaries must be designed together.

An agent should not independently create a database schema and leave another agent to invent a separate repository architecture afterward.

### Stage 07 — Identity, Authentication, Authorization and Data Security

Combines original Stages 25–26

This is a very important combination.

Components:

* Student identity.

* Principal identity.

* Tenant architecture.

* Membership management.

* External identity resolution.

* Authentication.

* Authorization.

* Access-control policies.

* Security contexts.

* Row-level security.

* Tenant isolation.

* Data encryption.

* Credential verification.

* Privacy enforcement.

* Security boundaries between subsystems.

* Security testing.

The distinction between authentication and authorization must be maintained internally.

Authentication establishes who is making a request.

Authorization establishes what that authenticated identity may access.

Both need to work together.

### Stage 08 — Object Storage and Complete Data Lifecycle Management

Combines original Stages 27–28

Components:

* Object storage architecture.

* Storage-provider abstraction.

* File uploads.

* File downloads.

* Ownership verification.

* Storage integrity.

* Attachment management.

* Object metadata.

* Retention policies.

* Data expiration.

* Data correction.

* Data deletion.

* Archival.

* Recovery.

* Cross-system deletion propagation.

* Derived-data lifecycle management.

* Backup lifecycle.

I particularly want retention, correction and deletion designed alongside storage.

Why?

Because WaxPrep will eventually hold conversations, Notebook entries, knowledge claims, embeddings, documents and derived relationships.

The system needs to know what happens to all of them when the underlying student information changes or must be deleted.

This stage must establish the lifecycle contracts that later intelligence systems obey.

### PHASE 4 — AI and intelligence infrastructure

This is where I have made some important changes to the original roadmap.

### Stage 09 — Unified AI Model Infrastructure

Combines original Stages 29–32

Components:

* Model Gateway.

* Provider-independent model interface.

* Model provider adapters.

* Model registration.

* Model capability definitions.

* Model selection and routing.

* Provider configuration.

* Provider fallback policies.

* Token estimation.

* Context-window management.

* Token budgeting.

* Input and output allocation.

* Context overflow management.

* Provider usage tracking.

* Provider error handling.

* Model timeout and retry policies.

* Model capability testing.

This is where all model-provider decisions belong.

I would not build a model gateway in one stage, then discover later that adapters, routing and token management need a completely different architecture.

Research them together.

A crucial detail: if a standalone model catalogue is unnecessary, do not build one merely because it appeared in the original roadmap. But the system must still have an agreed way to select and configure the appropriate model.

### Stage 10 — Conversation History, Student Memory and Knowledge Infrastructure

Combines original Stages 33, 33B, 35 and 36

This is another major consolidation.

These systems are closely related because they deal with preserving and representing information about the student.

Components:

* Conversation history.

* Original message preservation.

* Conversation ownership.

* Chronological history.

* Student Notebook.

* Notebook revisions.

* Student memory.

* Evidence and provenance.

* Knowledge claims.

* Relationship representation.

* Relationship discovery research and, if approved, implementation.

* Entity identification.

* Entity matching.

* Contradiction management.

* Knowledge-state management.

* Evidence-linked relationships.

* Knowledge correction and revision.

* Integration with data lifecycle management.

There is one critical boundary inside this stage.

Conversation history preserves what happened.

Student memory maintains useful derived understanding.

Knowledge infrastructure represents claims and relationships with evidence.

Relationship discovery proposes connections that may need verification.

They must not become four independent databases with overlapping responsibilities.

Important: Stage 33B remains subject to your explicit approval. Consolidating it into this stage does not automatically authorize the implementation that was found in your old repository.

I would research and design all four systems together, settle ownership and interfaces, and then implement the approved architecture.

### Stage 11 — Unified Search, Retrieval, Embedding and Semantic Intelligence Infrastructure

Combines original Stages 37–38

Components:

* Exact retrieval.

* Phrase retrieval.

* Lexical search.

* Fuzzy search.

* Structured filtering.

* Temporal retrieval.

* Cross-source retrieval.

* Semantic embeddings.

* Embedding generation.

* Vector storage.

* Similarity search.

* Hybrid retrieval.

* Ranking and reranking.

* Retrieval provenance.

* Pagination and continuation.

* Retrieval authorization.

* Retrieval evaluation.

* Index lifecycle and synchronization.

* Integration with conversation history, memory and knowledge.

Why combine these?

Because search and embeddings are not independent user-facing capabilities. They are different retrieval mechanisms that need to produce coherent results.

You should not finish lexical search and later build a separate semantic system that does not understand the same source ownership, access-control rules or retrieval contracts.

The system should support multiple retrieval strategies through a common interface.

### 3. The most important redesign: the Learning Intelligence Core

This is the part I especially want you to get right.

Your original roadmap separates:

* Stage 34: Context Intelligence.

* Stage 39: Teacher.

* Stage 40: Quality Judge.

I would combine these into one major construction stage.

Not because they do the same thing.

Because they are three independent responsibilities that must be designed and integrated as one learning-intelligence system.

### Stage 12 — Unified Learning Intelligence Core

Combines original Stages 34, 39 and 40

![🏛️ DeepTutor's Framework | DeepTutor](https://images.openai.com/static-rsc-4/vlJa1PM09E-ioSdRLZ2PXJKNnq7HFl3wHcgKEj1jM2NarTvGZy_YhVRLVwVSfk0NdbXEgBRcaKW-7V_8KoHYeMJ3IkLfMNf341w-j3kiz5eGeseX3fneaB2RZssDpi1GToX9u5RFrYZWPtwI6mSM3FUjBhp4Ph6Q3_gl4gE6MLKQ2KhxnFlOcryscRNoxt5J?purpose=fullsize)

This stage has three major subsystems.

Subsystem A — Context Intelligence

Investigates

CI is responsible for understanding what information is needed and investigating the student's available information sources.

Responsibilities:

* Interpret investigation requirements.

* Determine relevant information.

* Plan investigations.

* Select permitted capabilities.

* Retrieve evidence.

* Discover relevant relationships.

* Verify source provenance.

* Handle incomplete evidence.

* Build structured context.

* Communicate uncertainty.

Subsystem B — Teacher

Teaches

The Teacher is responsible for actual educational interaction.

Responsibilities:

* Understand the student's question.

* Interpret the supplied context.

* Explain concepts.

* Adapt explanations.

* Identify confusion.

* Ask appropriate questions.

* Guide problem-solving.

* Explain mistakes.

* Maintain pedagogical consistency.

* Generate useful teaching responses.

Subsystem C — Quality Judge

Evaluates

The Judge independently evaluates the work performed by CI and the Teacher.

Responsibilities:

* Evaluate investigation quality.

* Evaluate evidence relevance.

* Evaluate evidence fidelity.

* Detect unsupported conclusions.

* Evaluate teaching correctness.

* Evaluate explanation quality.

* Detect hallucinations.

* Identify pedagogical weaknesses.

* Evaluate adherence to teaching policies.

* Produce structured evaluation findings.

* Support human review and improvement.

### How the three systems work together

```mermaid
flowchart TD
    A["Student question"] --> B["Context Intelligence"]
    B --> C["Evidence and context"]
    C --> D["Teacher"]
    D --> E["Teaching response"]
    B --> F["Quality Judge"]
    D --> F
    F --> G["Independent evaluation"]
    G --> H["Quality decision and findings"]
    H --> I["Feedback and review"]
    I -.-> B
    I -.-> D
```

There is an important architectural rule here.

The Judge must not become the Teacher.

It must not silently rewrite the Teacher's responsibilities or turn into another teaching model.

Likewise, CI must not start generating the final teaching response simply because its investigation capabilities have become sophisticated.

Each system has a distinct responsibility.

The Judge evaluates both systems independently.

The integration contract must define what happens when:

* CI cannot find sufficient evidence.

* CI finds contradictory information.

* The Teacher produces an unsupported explanation.

* The Judge detects a factual error.

* The Judge is uncertain.

* The model provider fails.

* Evaluation itself fails.

* A human review is required.

This is why I would not build CI, Teacher and Judge as three isolated stages.

They should have one research programme, one architectural design, shared evaluation scenarios and one integrated acceptance process.

Their implementations can still be developed in separate internal modules.

One stage does not mean one giant Python file or one giant model.

It means one coherent, independently accepted system.

### PHASE 5 — Learning intelligence

### Stage 13 — Student Learning Assessment, Learning State and Curriculum Intelligence

Combines original Stages 41–43

Components:

* Student understanding assessment.

* Knowledge-gap identification.

* Misconception detection.

* Learning progress measurement.

* Learning-state representation.

* Learning-state transitions.

* Historical learning progression.

* Subject infrastructure.

* Topic infrastructure.

* Curriculum representation.

* Educational knowledge structures.

* Curriculum-to-learning-state relationships.

* Integration with CI.

* Integration with Teacher.

* Integration with Quality Judge.

These three components belong together because assessment needs a learning-state model, and the learning-state model needs educational structures to give its information meaning.

The Teacher and Judge should consume these capabilities through agreed contracts.

### PHASE 6 — Messaging and communication

### Stage 14 — Unified Messaging, Turn Orchestration and Delivery Infrastructure

Combines original Stages 44–46 and 53–55

This is where I would make another substantial consolidation.

Components:

* Message orchestration.

* Turn management.

* Conversation-turn identity.

* Message sequencing.

* Burst handling.

* Message grouping.

* Continuation detection.

* Late-arrival handling.

* Channel-independent messaging contracts.

* Incoming message normalization.

* Outgoing message normalization.

* Delivery reliability.

* Delivery acknowledgements.

* Outbox infrastructure.

* Idempotency.

* Duplicate prevention.

* Retry handling.

* Delivery-state management.

* Cancellation and recovery.

* Integration with the Learning Intelligence Core.

This stage is responsible for making sure an incoming student message becomes a properly managed tutoring turn and that the resulting response is reliably delivered.

It is also where the partial-turn and duplicate-message problems identified in the previous audit should be addressed.

### Stage 15 — Multi-Channel Communication Integrations

Combines original Stages 47–48

![O que é a Plataforma do WhatsApp Business (API)? – Início](https://images.openai.com/static-rsc-4/-dX67wnkgR6MWA3UGcGAdZsWq8Wwf58puLMjGKUzYFbrYFnZgyqUlvDRHtyeoJNhvWVOIf9EiQ9oFbkxtx0aalsWLqBQ8UHh1JtyUPbyscwCApFXEw9AceqLEQw5E08fZd618IIdJMBMQz328BkZaccKJFxSW3YQcOugI1wCZ287Mwq_5bNer1H9etVCJxEG?purpose=fullsize)

![AI Editor, Mighty Polls, Live Photos, Bots Managed by Bots, and More](https://images.openai.com/static-rsc-4/SOLZtszINBgK3EvK4X1f2dUKjwpPMbzg-ssC5DbxCx1zy07_gPlHiZ3ybr1olNmdj0wfbPRl8mL5jT7dctOnFsZgUMp2C4egmxOosjMO6e2Aqi21BWs6-nQcc9ZinDuAEx4OipIjBu_j7Hr2vFDIt8oCQ3b4pqsg2ic34D-HD7RAE_b3vzbjV__JiwUK6X4H?purpose=fullsize)

![WhatsApp sharpens focus on business chats with new controls and broadcast tools - BusinessToday](https://images.openai.com/static-rsc-4/noiY4NMjAklEZfF6i7Gs7AB578hEOaDLGV08LEb0T3iWl_DZEDlqQ61W_TErx-1XwA7A8cC6QT8t7IMNyBNqvRKESGbxiTfKCUB1ONgs6N-GoLtFNQg6XsqtrTCSt9BIhWllZeOkmJTEpgzHt5Yu8VWjlf-HsyRc08YdyvncoFYyTRKec2w9Df0q-GQLC-N?purpose=fullsize)

![Themes, Multiple Accounts and More](https://images.openai.com/static-rsc-4/OuZrtszINBgK3EvK4X1f2dUKjwpPMbzg-ssC5DbxCx1zy07_gPlHiZ3ybr1olNmdj0wfbPRl8mL5jT7dctOnFsZgUMp2C4egmxOosjMO6e2Aqi21BWs6-nQcc9ZinDuAEx4OipIjBu_j7Hr2vFDIt8oCQ3b4pqsg2ic34D-HD7RAE_b3vzbjV__JiwUK6X4H?purpose=fullsize)

![Cara Menonaktifkan Pesan Otomatis di WA Bisnis - KapanLagi.com](https://images.openai.com/static-rsc-4/3VeY7zG8F8g71AYyzRC-8fzOiHciS2RyvMA4tCwwUJBGSqLit0zZfPH4SGy4cXz8ehpFM6zF9uIrkrqhiH1nrqfGODffYpiW-Q274ICj6DpGIpELTneK7E0yhycoBFH6Av40s32EwQK1junOJuLVgw3Ti542DI4yclTWErpq16174DiEr_YLC0dMnSVy_U44?purpose=fullsize)

![Themes, Multiple Accounts and More](https://images.openai.com/static-rsc-4/22qwIMoPlyxO4uBmbMopAuC1eBCzpHQDlKfSWVp2NlfjPRHLygHna_x6edeIzhDrsAe0I17J5S_8pWd6-pmOWq-pCnqNfVCHcXOqpavzkTUiuwFutIked_LkqP3ZlKzaqn5LdNtm4dbZDfgBOSG2e4F0xnd6bXPa-EBmvinCEtK9QlQhkggKvw8gHFr1eMU?purpose=fullsize)

![Affiliate Programs, AI-Powered Sticker Search, Collages, and More](https://images.openai.com/static-rsc-4/RNS9H4yzcVypXbYUYd9R9dAi4HOK_HvYC9TmREbLBTyeDVjsKI1-93wTKt6_k2f0Xqduf_ILCnJzKdPaH7nNCIJPBDUtQVslWWjPNwFbsL5BQy8fvQoPaPyasHwfkXtVbS1Z1ak1LtI1Q5FKVOeHEk6F3tiQC5mFbrNjWUk0mrAXZEN7EAZLi4oUFkzFJDFF?purpose=fullsize)

![WhatsApp adds new features for business users | Tech News (HT Tech)](https://images.openai.com/static-rsc-4/T-qRJ5vxrqb_5cmcBpGu3-aHunrHfBFyyM9YzDwdYiBJ2Rlew5CcmVhRuRJzZTc4E6zm9WdspYrExjAEPrsJEhFcX1mC2CxFMGt4Iq2C_b2gWOsKC8lC74ryoxlCY3ak4m-fiZJgYFdtHYoj7AvdOdSqLTnKl9reoTAJaVMlfAc-3NVAyQcRhrd_09AGHG1?purpose=fullsize)

I completely agree with your WhatsApp and Telegram example.

These should be one construction stage.

Shared components:

* Channel adapter architecture.

* Authentication and credential boundaries.

* Webhook management.

* Incoming event normalization.

* Outgoing message translation.

* Delivery acknowledgement contracts.

* Error mapping.

* Rate limiting.

* Retry policies.

* Message identity mapping.

* Channel-specific capability handling.

* Integration testing.

WhatsApp-specific implementation:

* WhatsApp Business Platform integration.

* Webhook verification.

* Incoming messages.

* Outgoing messages.

* Delivery status events.

* Media event handling.

* Provider-specific restrictions.

Telegram-specific implementation:

* Telegram Bot API integration.

* Update handling.

* Incoming messages.

* Outgoing messages.

* Delivery status and error handling.

* Telegram-specific restrictions.

The research should happen together, and the shared architecture should be agreed before the two adapters are implemented.

The result must be two independent adapters consuming the same messaging contracts.

Not two separate messaging systems.

### Stage 16 — Response Experience, Streaming and Interactive Presentation

Combines original Stages 49–52

Components:

* Response streaming.

* Incremental response generation.

* Partial response buffering.

* Completion detection.

* Cancellation.

* Streaming recovery.

* Formatting infrastructure.

* Paragraph and list rendering.

* Mathematical notation.

* Code presentation.

* Channel-specific rendering.

* Interactive buttons.

* Interaction state management.

* Pending interaction management.

* Accepted and expired interaction states.

* Interaction consumption.

* Presentation adaptation.

These components should be designed together because streaming, formatting and interactive controls all influence the actual response experience.

A button is not useful if its interaction state cannot be maintained.

Likewise, a streaming response is not useful if the channel adapter cannot render it correctly.

### PHASE 7 — Multimodal and student experience

### Stage 17 — Multimodal Input and Understanding Infrastructure

Combines original Stages 56–60 and 62

Components:

* Audio input.

* Audio preprocessing.

* Speech-to-text.

* Transcription quality handling.

* Text-to-speech.

* Image understanding.

* Document understanding.

* PDF processing.

* Document extraction.

* Diagram understanding.

* Visual learning-material interpretation.

* Multimodal model integration.

* Media provenance.

* Media access control.

* Multimodal evidence integration with CI.

* Multimodal evaluation through the Judge.

The goal is to let the student interact through more than plain text.

For example, a student should eventually be able to send an image of a mathematics problem, submit a PDF, or ask a question using speech.

Those are not separate intelligence systems. They are different input and output modalities that must connect to the same learning-intelligence architecture.

### Stage 18 — Student Workspace, Artifacts and Learning Calendar

Combines original Stages 61, 63–64

Components:

* Student artifact management.

* Learning-material generation and storage.

* Student workspace.

* Workspace organization.

* Student-created files.

* Learning documents.

* Artifact versioning.

* Artifact ownership.

* Artifact access control.

* Student calendar.

* Learning-related dates.

* Scheduled activities.

* Reminders.

* Integration with background scheduling.

* Integration with the Teacher and assessment systems.

This is where the student gets an organized environment for their learning activities and materials.

### PHASE 8 — Production readiness

### Stage 19 — Production Deployment, Security, Reliability and Operations

Combines original Stages 65–71

Components:

* Security monitoring.

* Suspicious-activity detection.

* Performance testing.

* Load testing.

* Concurrency testing.

* Scalability testing.

* Recovery and disaster management.

* Database backups.

* Restoration verification.

* Service recovery.

* Deployment infrastructure.

* Environment provisioning.

* Release management.

* Operational monitoring.

* Service health monitoring.

* Alerting.

* Resource monitoring.

* Production incident management.

* Capacity management.

* Operational acceptance.

I would make this one integrated production-readiness stage.

Security monitoring, performance, recovery, deployment and operations must work together before the system can be considered production-ready.

### 4. The complete new stage mapping

Here is the direct translation from the original roadmap.

| New stage | Consolidated original stages |
| --------- | ---------------------------- |
| 00        | New governance stage         |
| 01        | 01–04                        |
| 02        | 05–10                        |
| 03        | 11–16                        |
| 04        | 17–18                        |
| 05        | 19–20                        |
| 06        | 21–24                        |
| 07        | 25–26                        |
| 08        | 27–28                        |
| 09        | 29–32                        |
| 10        | 33, 33B, 35, 36              |
| 11        | 37–38                        |
| 12        | 34, 39, 40, 67, 68           |
| 13        | 41–43                        |
| 14        | 44–46, 53–55                 |
| 15        | 47–48                        |
| 16        | 49–52                        |
| 17        | 56–60, 62                    |
| 18        | 61, 63–64                    |
| 19        | 65–71                        |

Notice something important: original Stages 67 and 68, AI behaviour evaluation and context evaluation, have moved into Stage 12.

That is deliberate.

They belong inside the integrated intelligence quality architecture, where the Judge can evaluate the actual CI and Teacher behaviour.

Similarly, the original outbox, idempotency and delivery reliability components have moved into Stage 14, where they can be designed alongside message orchestration.

### 5. How we prevent the disconnected-system problem this time

This is just as important as the new stage structure.

I would establish five mandatory rules for every development agent.

Rule 1 — Inspect before implementing

An agent must inspect existing source code, contracts, database schemas, composition roots, tests and documentation before creating a new subsystem.

Rule 2 — No duplicate ownership

If a capability already belongs to another component, the agent must consume its interface rather than recreate the capability.

Rule 3 — Shared contracts before parallel implementation

WhatsApp and Telegram, for example, must agree on the shared message contract before their individual adapters are implemented.

Rule 4 — Integration is part of completion

A subsystem that passes its isolated unit tests but does not work with its intended neighbouring components is not a completed stage.

Rule 5 — No undocumented architectural changes

Any change to an approved boundary, dependency, provider choice or system responsibility must have an explicit decision record and project-owner approval.

I would also introduce a component ownership register.

For example:

| Capability                     | Owner                   |
| ------------------------------ | ----------------------- |
| Original conversation records  | Conversation history    |
| Student-derived understanding  | Student memory          |
| Candidate relationships        | Relationship discovery  |
| Accepted knowledge claims      | Knowledge system        |
| Evidence investigation         | CI                      |
| Educational explanations       | Teacher                 |
| Independent evaluation         | Quality Judge           |
| Message lifecycle              | Messaging orchestration |
| Channel-specific communication | Channel adapters        |
| Model execution                | Model Gateway           |

This prevents two agents from independently deciding they own the same responsibility.

### 6. One more important decision: do not make the stages unnecessarily enormous

I want to make one qualification.

Combining related systems does not mean putting everything into one enormous implementation.

For instance, Stage 12 has three major subsystems, but they still need their own:

* Internal specifications.

* Interfaces.

* Tests.

* Acceptance criteria.

* Failure handling.

* Documentation.

You can implement the internal subsystems in a controlled order.

But the overall Stage 12 cannot be accepted until CI, Teacher and Judge work together.

That is the distinction between a construction stage and an implementation task.

### 7. My recommended starting sequence

### The first five stages

The construction order I would protect most strongly.

* Stage 00 — Project governance

    Establish the rules that prevent another disconnected repository.

* Stage 01 — Core engineering foundation

    Establish the runtime, architecture and engineering standards.

* Stage 02 — Engineering assurance

    Build the testing, detector, static analysis, security and CI protection system.

* Stage 03 — Application infrastructure

    Establish configuration, secrets, logging, errors, observability and lifecycle.

* Stage 04 — Contracts and composition

    Establish the shared boundaries every later subsystem must follow.

I would not let an AI coding agent start Stage 06 database construction before it has the architectural contracts and engineering protections established.

And I would not let the team start Stage 12's Teacher implementation before the memory, retrieval and model infrastructure have been designed to support it.

### 8. My final recommendation

Bro, I think this is a much better direction than simply continuing with the old 71-stage roadmap.

The old roadmap was useful for identifying the systems WaxPrep needs. But it was too fragmented in places, and its numbered sequence encouraged the construction of isolated capabilities.

This new structure makes the construction boundaries more meaningful.

There are three decisions I particularly want you to preserve:

1. Stage 02 must be exceptionally strong. Your hardcoding detector and engineering assurance system must protect the entire repository, not just selected packages.

2. Stage 12 must be designed as one integrated Learning Intelligence Core. CI investigates, Teacher teaches and Judge evaluates. Three separate responsibilities, one coordinated system.

3. Stage 15 must build WhatsApp and Telegram as two adapters of one messaging architecture. Research together, share contracts, implement separately, integrate together.

And one final thing:

I would not carry the old repository's implementation forward just because it contains hundreds of files. Treat the old repository as research material. Reuse a component only after its design and implementation have passed review against the new architecture.

The new repository should not inherit the old repository's assumptions, duplicated responsibilities or unfinished abstractions.

The objective this time is not to finish 19 stages quickly.

It is to reach Stage 19 with 19 genuinely integrated, verified engineering systems — not 19 collections of files that happen to exist.

That's the construction philosophy I would use for WaxPrep.

<!-- ===== END VERBATIM — DOCUMENT 2 (PROPOSAL) ===== -->
