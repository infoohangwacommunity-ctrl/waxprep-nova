> Status: draft · Owner: project owner · Version: 0.1 · Date: 2026-12-14

# Security, Privacy and Data-Handling Baseline (policy level)

Not a security design (PDF p. 7). The rules every stage inherits.

1. **No real student data** in the repository, test fixtures, or logs. Test data is synthetic.
2. **Secrets are never committed.** `.env*` ignored; `.env.example` names only.
3. **Repository access is limited and reviewed** (repository visibility is **public**, verified;
   the licence is still an open owner decision — ADR-0008).
4. **Least privilege** for anything with tools or data access.
5. **Student identity is not a phone number.** WhatsApp usernames/BSUIDs mean a student may
   arrive without a phone number, and a changed number can look like a new student (PDF p. 3,
   risk R-05). The student-record stage designs for this from the start.
6. **Prompt/tool safety is OWASP-informed.** Prompt injection and excessive agency are treated
   as first-order. OWASP LLM Top 10 and the OWASP Agentic Applications Top 10 are required
   reading for the stages that build the Teacher, context investigation, and the Quality Judge
   (PDF p. 3, p. 12).
7. **Minors may be in scope (undecided).** Apply strict data minimisation and decide
   jurisdiction-specific obligations before any student data is handled (PDF p. 3, risk R-07).

## Out of scope for Stage 00
Encryption design, auth, retention schedules, DPA/consent flows — owned by the stages that
build those systems, after their research. This baseline only fixes the invariants.
