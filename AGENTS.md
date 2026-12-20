# Instructions for coding agents

Read this file before acting. Read `docs/STATUS.md` first, then the current stage in `docs/ROADMAP.md`, then `docs/ARCHITECTURE.md`, `docs/ENGINEERING.md` and `docs/PRODUCT.md`. Inspect the actual repository before making changes.

Work only within the active stage named in `docs/STATUS.md`. If a request belongs to a later stage, stop and explain why rather than starting it early.

## Rules

1. **Inspect before implementing.** Check existing files, code, interfaces, data structures, tests and documents. Do not assume a capability is missing because it was not immediately obvious.
2. **Keep one owner for each responsibility.** Use the existing owner's agreed interface; do not create a competing store or system for convenience.
3. **Agree shared interfaces before parallel implementation.** Parts that need to work together must use the same agreed interface.
4. **Integration is part of completion.** Passing an isolated check is not enough if the work does not work with its neighbours.
5. **Do not make silent architecture changes.** Get the owner's approval for a change to responsibilities, boundaries, dependencies or provider choices, then record it as a dated, one-line decision in `docs/ARCHITECTURE.md`.

## Product rules

Students are individuals, not fixed categories. Do not decide what a student means, intends, knows or needs by matching fixed word, phrase or pattern lists. Do not invent facts about a student or present uncertainty as certainty. These rules apply from the first line of code; automated enforcement is planned for Stage 02.

The intelligence roles are Context Intelligence (CI), Main Tutor (MT) and Quality Judge (QJ). Use these names consistently. CI investigates relevant information and supplies context; MT teaches from the supplied question and context; QJ independently evaluates the work of CI and MT. Keep these responsibilities distinct and coordinated around one student experience.

## Scope and technology

Go is the only application language; the rules are in `docs/ENGINEERING.md`. Python and TypeScript are excluded by the owner everywhere, including scripts. Do not choose a framework, database, model provider or any other technology before the relevant stage records that choice, and do not add a third-party dependency without the owner's approval. Write application code only in the stage that owns it.

## Documents and handover

The project guide consists of exactly eight files: `README.md`, this file, and `docs/PRODUCT.md`, `docs/ROADMAP.md`, `docs/ARCHITECTURE.md`, `docs/ENGINEERING.md`, `docs/SECURITY-TOOLS.md` and `docs/STATUS.md`. Update those files rather than creating extra plans, reports or registries. Ask the owner before expanding the set.

When finishing, update `docs/STATUS.md` with what changed, what was checked and how, what could not be checked, and what remains open. Never claim a check passed without evidence.
