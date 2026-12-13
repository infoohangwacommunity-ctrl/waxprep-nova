# Stage 00 — Project Definition, Architecture Governance and Development Control

## Gate status: bootstrap only; Stage 00 is not yet complete

### Evidence and boundaries

The owner selected `waxprep_redesigned_construction_roadmap.md` as authority. The project teammate's report of the actual uploaded file says 1,370 lines, 20 stages (00–19), consolidation of the former 71 components, with “one stage = one complete engineering system.” It reports each stage should pass research, architecture, contract definition, testing, implementation, integration and independent verification. That source was not available in the empty GitHub checkout during bootstrap, so the index records its provenance and needs source reconciliation before a formal gate.

Confirmed product shape from the project handoff: student-facing conversational learning; CI investigates, Teacher teaches, Judge evaluates. These are intended architecture/product goals, not implemented features. Production deployment belongs to Stage 19. Unsettled: stack, hosting, database, broker, AI provider, object storage and topology.

### Controls established

- Keep stage boundaries and roadmap order explicit; record decisions as ADRs with status, evidence, consequences and owner.
- Distinguish accepted decisions, provisional choices, recommendations and missing evidence.
- Each stage needs source-based scope/dependencies/contracts, implementation, normal/adversarial/failure tests, integrated verification, evidence/artifacts, risks and explicit acceptance sign-off before completion.
- Do not make credentials, student data, or secrets part of source, fixtures, logs, or commits. No actual user/student data is present in this bootstrap.
- This checker validates only the index/decision record shape; it cannot certify architectural correctness, security, stage completion, or conformance to the missing full roadmap.

### Remaining Stage 00 exit work

1. Obtain/commit the actual authoritative roadmap and any current architecture/product specifications, verify exact content and resolve conflicts.
2. Audit available historical project artifacts/decisions and deleted-repository recovery options without recreating deleted repositories.
3. Agree traceable stage gate and ownership/approval convention; identify supported development environments and policy constraints.
4. Independently review the governance artifacts and validate every stage summary/source reference; record sign-off.
