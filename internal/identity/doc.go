// Package identity implements the responsibility line "Identity and
// security: own student identity and access decisions" from
// docs/ARCHITECTURE.md. Stage 07 builds it: typed principals and tenants,
// the security context and its construction monopoly, external identity
// resolution, server-side revocable sessions, the authorization decision
// engine, row-level security stamping through the persistence Runner, the
// credential verification primitives the future channel edges will consume,
// and the security-event audit record.
//
// It does not own: channel adapters or webhook transport (Stage 15), message
// orchestration (Stage 14), content storage (Stage 10), deletion mechanics
// (Stage 08 — and, by the founder's direction of 2026-12-24, deferred until
// after the final stage), guardian or parental features, consent collection,
// age or terms-and-conditions concepts, multi-channel linking, or any
// student-facing registration surface. Identity here is a boundary, not a
// profile: the records hold keys and relations only, and no descriptive fact
// about any student can be stored, because no column for one exists.
//
// The authentication half (who is making this request) and the authorization
// half (what may that identity access) are separate modules with separate
// fault categories and separate test suites; they meet exactly once, in the
// security context that authentication constructs and authorization consumes.
package identity
