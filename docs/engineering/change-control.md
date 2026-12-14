> Status: draft · Owner: project owner · Version: 0.1 · Date: 2026-12-14

# Change Control

Every change is classified before work starts (PDF p. 6, drill D5).

| Class | What it covers | What it requires | Who approves |
|-------|----------------|------------------|--------------|
| **A** | Routine work inside a stage's charter and its owned modules | Ordinary review (owner or an independent AI review pass) | Project owner |
| **B** | Touches a shared contract or crosses a boundary | A **contract change proposal** + review by the owner of the affected system | Project owner |
| **C** | Changes architecture, the roadmap, the principles, or ownership | An **ADR** + explicit owner approval | Project owner |

## Rules
- Agents can **propose and implement** any class. Agents **never approve** and **never merge**
  their own work. Only the **project owner** approves and merges (solo-developer project).
- If unsure of the class, treat it as the higher class and ask.
- A Class C change that supersedes an accepted ADR creates a **new** ADR linking back; it never
  edits the old one.

## Five sample changes (for drill D5 — fill in classifications independently)
1. Fix a typo in a teaching message string inside the Teacher's owned module → **A**
2. Add a field to the conversation-history contract that another system consumes → **B**
3. Introduce a second data store for notes → **C** (new system: registry + ADR)
4. Rename a variable inside one function → **A**
5. Change the architecture style from modular monolith → **C** (supersedes ADR-0004)

> D5 is passed only when an **independent** runner classifies a fresh set of five correctly.
> The samples above are illustrative, not the drill's official set.
