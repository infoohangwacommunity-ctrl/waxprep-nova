> Status: draft · Owner: project owner · Version: 0.1 · Date: 2026-12-14

# Architecture Principles

The rules every system must follow (PDF pp. 5, 14). These are enforced by review and (later)
the assurance stage; Stage 00 states them, it does not build the enforcement pipeline.

1. **Depend on contracts, never on another system's internals.** Systems import the contract
   registry entry, never a sibling's implementation.
2. **One writer per piece of data.** Conversation history in particular has exactly one owner
   and one writer.
3. **Adapters at every external boundary** so a provider can change without touching the core
   (channels, model providers, storage).
4. **One composition root** where all wiring/construction happens. No scattered instantiation.
5. **Validate all outside data at the boundary** (webhooks, model outputs) against a schema
   before it enters the domain. TypeScript types do not exist at runtime.
6. **Logic lives in code and tests, never hidden in prompts alone.** OWASP guidance treats
   leaked prompts as something to assume will happen; behaviour must not depend on secret
   prompt text.
7. **Channel-agnostic core.** WhatsApp and Telegram are adapters; tutoring systems never import
   a channel SDK (ADR-0008).
8. **Least privilege** for anything with tools or data access (PDF p. 3, p. 12).
9. **No `any`.** Explicit `any` fails the linter; `unknown` + narrowing is the default at
   boundaries (ADR-0003).

## How a new system is born
A datastore, table family, queue, process/service, external integration, new top-level module,
or any abstraction duplicating an existing contract is **a new system**: it needs a component
registry entry **and** an ADR first (ADR-0002, PDF p. 5).
