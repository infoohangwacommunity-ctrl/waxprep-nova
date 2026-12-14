> Status: draft · Owner: developer · Version: 0.1 · Date: 2026-12-14

# Integration Map

Which systems depend on which (PDF pp. 5, 14). Arrows mean "depends on / consumes a contract
from". Stage ownership is **UNASSIGNED** because the authoritative roadmap was not supplied —
do not read these as a stage order (see `docs/roadmap/ROADMAP-STATUS.md`).

> This is a **dependency** map, not a build order. Each stage's acceptance record must update
> its "remaining dependencies" here.

## System dependency graph

```mermaid
graph TD
  channel[C-channel-layer] -->|CT-messaging-boundary| lifecycle[C-message-lifecycle]
  lifecycle -->|CT-conversation-history| history[C-conversation-history]
  lifecycle -->|CT-context| context[C-context-understanding]
  context -->|CT-conversation-history| history
  teacher[C-teacher] -->|CT-context| context
  teacher -->|CT-conversation-history| history
  judge[C-quality-judge] -->|CT-teaching| teacher
  notebook[C-student-notebook] -->|CT-context| context
  memory[C-memory] -->|CT-conversation-history| history
  knowledge[C-knowledge-relationships] -->|CT-context| context
  discovery[C-relationship-discovery] -->|CT-knowledge| knowledge
  assurance[C-assurance-system] -.->|takes over governance pipeline| channel
```

## Remaining dependencies (open by design at end of Stage 00)

| From | Needs | Status |
|------|-------|--------|
| lifecycle, context, teacher, memory | A defined `CT-conversation-history` contract | **open** (reserved, undefined) |
| teacher | A defined `CT-context` contract | **open** (reserved, undefined) |
| every system | A stage assignment from the authoritative roadmap | **blocked** (roadmap missing) |
| assurance | The Stage 00 governance check to hand over | **open** (by design) |

## Text fallback (if the diagram renderer is unavailable)

channel → lifecycle → {history, context}; context → history; teacher → {context, history};
judge → teacher; notebook → context; memory → history; knowledge → context → discovery;
assurance ⤳ governs the pipeline above.
