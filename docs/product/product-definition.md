> Status: draft · Owner: project owner · Version: 0.2 · Date: 2026-12-14

# Product Definition — Context Intelligence

> **Source status.** The canonical product identity is now supplied verbatim at
> [`docs/product/product-identity.md`](product-identity.md) (owner-supplied, preserved word for
> word). This definition is the curated orientation that points at it; the verbatim identity
> document is authoritative for wording, and this file must not paraphrase it where the words
> matter. Non-goals below are now taken directly from the identity document §8, not inferred.

## Founder decisions that override the brief's defaults

| Decision | Brief default | Founder instruction | Recorded in |
|----------|---------------|---------------------|-------------|
| Product name | (none given) | **Context Intelligence** (working repo name WaxPrep Nova). | ADR-0008 context, glossary |
| Channels | WhatsApp-only launch | **Both WhatsApp and Telegram** | ADR-0008 |
| Language | TypeScript strict on Node 26 LTS | TypeScript strict, Node LTS (verified) | ADR-0002, ADR-0003 |

> The supplied identity document (Document 1) names the product **WAXPREP** and describes
> conversations on WhatsApp. The founder instruction that the product name is **Context
> Intelligence** for this repository and that **both WhatsApp and Telegram** are in scope
> supersedes the identity document's channel scope and naming for the repository. The identity
> text itself is preserved unchanged; the override is recorded here and in ADR-0008.

## What this product is (sourced — identity document, verbatim §1–§4)

An AI-powered **personal tutoring platform** ("The Tutor That Actually Knows You" — TTKY) that
helps students learn through natural conversations. It is explicitly *not* a chatbot that just
answers academic questions: it is meant to understand the individual student and give
meaningful, personalised educational assistance. Its mission is to make personalised education
accessible and to help students move from memorising answers to understanding. See
[`product-identity.md`](product-identity.md) for the owner's exact wording.

## Core concepts (sourced — identity document §5)

- **ECI — Context Understanding and Investigation.** The intelligence responsible for
  understanding what WaxPrep needs to know about a student and their request; it investigates
  and supplies context. It is **not** the tutor (authoritative definition in
  [`glossary.md`](glossary.md)).
- **CMT — The Central Student–Tutor Experience.** The central, continuous student–tutor
  relationship; the "main story" of the product (authoritative definition in
  [`glossary.md`](glossary.md)).
- **Student Notebook**, **The Teacher** — also defined in the identity document and glossary.

## Non-goals (SOURCED — identity document §8, "What WaxPrep Must Never Become")

Preserved from the identity document (see `product-identity.md` §8 for exact wording):

- Never a generic chatbot with an educational label.
- Never an answer machine that prioritises completing questions over developing understanding.
- Never a system that treats every student as identical.
- Never a rigid platform that expects students to communicate in predetermined ways.
- Never a collection of disconnected features with no coherent student experience.
- Never a tutor that pretends to understand students without meaningful information.
- Never a platform that prioritises technical sophistication over actual educational value.

Engineering-level non-goals recorded elsewhere (architecture, not product philosophy): no
duplicate ownership of a responsibility, and no docs/code drift — see
`docs/architecture/principles.md` and ADR-0002.

## The six acceptance questions (verbatim intent, PDF pp. 1–2, 10–11)

1. What is this product, and what must it never become?
2. What already exists, and who owns each responsibility?
3. Which stage are we in, and what is the next one?
4. What am I forbidden to create?
5. How does a change get approved?
6. How is a stage accepted?

## Audience, jurisdiction, age range — OPEN

The brief and the identity document do not fix the audience jurisdiction or age range
(PDF p. 3, p. 12). Conservative default recorded: assume minors may be present; strict data
minimisation; decide jurisdiction-specific obligations before handling any student data. This
is a default, not a decision. See `docs/architecture/security-privacy-baseline.md` and risk R-07.
