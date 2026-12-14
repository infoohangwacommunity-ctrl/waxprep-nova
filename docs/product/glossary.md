> Status: draft · Owner: project owner · Version: 0.2 · Date: 2026-12-14

# Glossary — Context Intelligence

One definition per term, in one place (PDF p. 4, p. 6). Every other document links here.

## Product / identity terms

| Term | Definition | Note |
|------|------------|------|
| **Context Intelligence** | The product name for this repository (working repo name WaxPrep Nova), per founder instruction. | Founder override. |
| **WaxPrep** | The product name used in the owner-supplied identity document ("WAXPREP"). | See `docs/product/product-identity.md`. |
| **TTKY** | "The Tutor That Actually Knows You" — the product motto/identity (identity document §4). | Sourced. |
| **ECI** | **Context Understanding and Investigation.** The intelligence responsible for understanding what WaxPrep needs to know about a student and their request, investigating relevant information and supplying context. It is **not** the tutor; teaching belongs to the Teacher. | **Now sourced** from identity document §5. Not an expansion of the product name. |
| **CMT** | **The Central Student–Tutor Experience.** The central, continuous student–tutor relationship around which WaxPrep exists; the "main story" of the product. | **Now sourced** from identity document §5. |
| **Student Notebook** | The student's useful, evolving learning identity and personal educational context (identity document §5). | Sourced. |
| **The Teacher** | The educational intelligence responsible for teaching: turning a question plus context into explanations, guidance, examples and learning interactions (identity document §5). | Sourced. |
| **SCI Philosophy** | Secure, Comfortable, Interactive — the relationship qualities the product should create (identity document §6). | Sourced. |

## Governance vocabulary (PDF p. 4, p. 5, p. 6)

| Term | Definition |
|------|------------|
| **Stage** | A bounded unit of work with its own charter; accepted before the next begins. IDs `S00`–`S19`. |
| **System** | A named responsibility owner with a registry entry, data it solely writes, and contracts it provides/consumes. |
| **Component** | A part within a system's boundary. |
| **Contract** | A typed interface a system provides to others, recorded in the contract registry before implementation. |
| **Owner** | The human (or stage) accountable for a responsibility. Agents are never owners with approval authority. |
| **Adapter** | A boundary implementation that isolates an external provider so the core can change provider without change. |
| **Composition root** | The single place where wiring/construction happens. |
| **Discovery report** | The short pre-work report: what exists, what I reuse, what is missing, what I propose (PDF p. 5, p. 13). |
| **Acceptance evidence** | Linked, checkable proof that a status claim is true ("implemented = merged, integrated, verified"). |
| **Legacy** | Anything referring to the retired 71-component numbering or the old WaxPrep build. Must carry the word "legacy" (PDF p. 4, p. 13). |
| **Stage 00** | *Project Definition, Architecture Governance and Development Control.* Builds no product feature; builds the control system (PDF p. 1). |

## Ambiguities

- **A-01 — RESOLVED (sourced).** ECI is *Context Understanding and Investigation* (identity
  document §5). It is a system acronym, not an expansion of the product name. The founder
  product name remains **Context Intelligence**.
- **A-02 — RESOLVED (sourced).** CMT is *The Central Student–Tutor Experience* (identity
  document §5).
- **A-03 — RESOLVED (sourced).** The "must never become" list is supplied verbatim in the
  identity document §8; see `docs/product/product-definition.md` Non-goals.
- **A-04** Student age range and jurisdiction — still open (owner decision).
- **A-05** Repository visibility is **public** (verified); the **licence** is still an open
  owner decision.
