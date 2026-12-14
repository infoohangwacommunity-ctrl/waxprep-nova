> Status: draft · Owner: developer · Version: 0.2 · Date: 2026-12-14

# Integration Map

Which systems depend on which (PDF pp. 5, 14). **This map is generated from the registries**
(`docs/registries/contracts.json` producers/consumers, cross-checked against
`docs/registries/components.json` `contractsConsumed`). If you change an edge here, change the
registry — this file must never introduce an edge the registry does not have.

Every edge means: the consumer depends on the contract, which the producer provides.

> Dependency map, not a build order. Stage ownership is **UNASSIGNED** because the authoritative
> roadmap assigns no stage to these systems yet (owners `UNASSIGNED` until each stage begins; see
> `docs/roadmap/ROADMAP-STATUS.md`). This is a dependency map, not a stage order.

## System dependency graph

```mermaid
graph TD
  lifecycle[C-message-lifecycle] -->|CT-messaging-boundary| channel[C-channel-layer]
  context[C-context-understanding] -->|CT-conversation-history| history[C-conversation-history]
  teacher[C-teacher] -->|CT-conversation-history| history
  memory[C-memory] -->|CT-conversation-history| history
  teacher -->|CT-context| context
  notebook[C-student-notebook] -->|CT-context| context
  knowledge[C-knowledge-relationships] -->|CT-context| context
  judge[C-quality-judge] -->|CT-teaching| teacher
  discovery[C-relationship-discovery] -->|CT-knowledge| knowledge
  assurance[C-assurance-system] -.->|takes over governance pipeline| channel
```

`C-channel-layer`, `C-conversation-history` and `C-assurance-system` consume nothing (they are
roots/providers). `C-quality-judge`, `C-student-notebook`, `C-memory`, `C-knowledge-relationships`
and `C-relationship-discovery` provide contracts that currently have no consumers.

## Remaining dependencies (open by design at end of Stage 00)

| Consumer | Needs contract | Status |
|----------|----------------|--------|
| `C-message-lifecycle` | `CT-messaging-boundary` | **open** (reserved, undefined) |
| `C-context-understanding`, `C-teacher`, `C-memory` | `CT-conversation-history` | **open** (reserved, undefined) |
| `C-teacher`, `C-student-notebook`, `C-knowledge-relationships` | `CT-context` | **open** (reserved, undefined) |
| `C-quality-judge` | `CT-teaching` | **open** (reserved, undefined) |
| `C-relationship-discovery` | `CT-knowledge` | **open** (reserved, undefined) |
| every system | A stage assignment from the authoritative roadmap | **open** (roadmap authoritative via ADR-0009; owners `UNASSIGNED` until each stage begins) |
| assurance | The Stage 00 governance check to hand over | **open** (by design) |

## Text fallback (if the diagram renderer is unavailable)

lifecycle →(CT-messaging-boundary) channel; context →(CT-conversation-history) history;
teacher →(CT-conversation-history) history; memory →(CT-conversation-history) history;
teacher →(CT-context) context; notebook →(CT-context) context; knowledge →(CT-context) context;
judge →(CT-teaching) teacher; discovery →(CT-knowledge) knowledge;
assurance ⤳ governs the pipeline above.
