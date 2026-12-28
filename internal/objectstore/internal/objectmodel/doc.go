// Package objectmodel holds the objectstore's internal contract: the
// identifiers, vocabularies, records and stores for the object substrate.
//
// The substrate is domain-blind by law: no table, type, column, vocabulary
// value or code path in this package may encode a domain concept — student,
// conversation, notebook, claim, embedding. Domains arrive as registered
// kinds (data) and attachments (data); the registry validates shape, never
// meaning, and the structural blank check is that the domain columns do not
// exist.
//
// It does not own: what objects mean over time (internal/datalifecycle owns
// that), who may act (internal/identity owns that), when background work
// runs (the jobs engine and scheduler own that), or any student-facing
// surface. It stores, retrieves, verifies and counts bytes — nothing else.
package objectmodel
