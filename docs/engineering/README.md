> Status: draft · Owner: developer · Version: 0.1 · Date: 2026-12-14

# Engineering Handbook — index

The rules that govern how work happens in this repository. All are Stage 00 governance; the
assurance stage later takes over the pipeline (see `ADR-0003`, S00 charter §1).

| Document | Purpose |
|----------|---------|
| [`workflow.md`](workflow.md) | Branches, commits, PRs, secrets rule, unmerged-work rule. |
| [`change-control.md`](change-control.md) | Class A / B / C changes and who approves. |
| [`agent-handbook.md`](agent-handbook.md) | AGENTS.md rules, task brief, handover, standing rules. |
| [`discovery-protocol.md`](discovery-protocol.md) | The pre-work "existing-system discovery" procedure. |
| [`acceptance-drills.md`](acceptance-drills.md) | The ten Stage 00 drills (defined before docs). |
| [`acceptance-record.md`](acceptance-record.md) | Results, evidence, limitations, inherited deps. |
| [`traceability.md`](traceability.md) | Every Stage 00 requirement → file + evidence status. |
| [`status/`](status/README.md) | Stage status index and per-stage status files. |
| [`templates/`](templates/) | Task brief, discovery report, handover note templates. |

## Authority (documentation hierarchy — ADR-0005)

Highest first:

1. **Product principles** — `docs/product/principles.md`
2. **Roadmap and stage charters** — `docs/roadmap/`, `docs/architecture/charters/`
3. **ADRs** — `docs/architecture/adr/`
4. **Registries** — `docs/registries/`
5. **Stage design documents**
6. **Status files and handovers** — lowest; evidence, not authority

Code is the truth about **behaviour**; documentation is the truth about **intent**. When they
conflict, resolve with an ADR or a fix — never by quietly editing one to match the other.

## Status values (PDF p. 6)

`not-started` · `in-research` · `in-design` · `tests-designed` · `in-implementation` ·
`in-integration` · `in-verification` · `accepted` · `accepted-with-limitations`

A status advances **only with linked evidence**. "Implemented" = merged, integrated and
verified — never merely "code exists".
