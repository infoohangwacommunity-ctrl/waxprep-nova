> Status: draft · Owner: developer · Version: 0.1 · Date: 2026-12-14

# Registries

Three registries implement the "reserve ownership before code exists" rule (PDF pp. 5, 14).
They are machine-readable JSON so the governance check can validate them (D9).

| File | Purpose | Populated by |
|------|---------|--------------|
| [`components.json`](components.json) | Component **ownership** registry — the most important preventive tool. | Stage 00 reserves; owning stages refine. |
| [`contracts.json`](contracts.json) | Shared interface/contract registry. | Empty except reserved names at end of Stage 00. |
| [`dependencies.json`](dependencies.json) | Third-party libraries + external services + integration map. | Stage 00 seeds toolchain; stages add. |

## Rules

- **New-system trigger.** Creating a datastore, table family, queue, process/service, external
  integration, new top-level module, or any abstraction duplicating an existing contract
  requires a registry entry **and** an ADR first. When an agent finds a gap, it stops and files
  a proposal; it never builds a workaround (PDF p. 5).
- **One writer per piece of data.** Recorded in `components.json` `dataOwned`.
- **Contracts before implementation.** A breaking change needs a new version and an ADR;
  consumers depend on the registry entry, never on an implementation detail (PDF p. 5).
- **New dependency needs a reason and an owner** before it is added (PDF p. 5).

All entries are seeded at status `not-started` / `in-design`. None is implemented.
