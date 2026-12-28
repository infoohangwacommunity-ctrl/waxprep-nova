// Package objectstore implements the Stage 08 object-storage substrate:
// the domain-blind container future stages store bytes and meaning in. It
// owns the provider-agnostic byte plane (the SPI and its drivers), the
// metadata plane (kinds registered at runtime as data, objects and their
// immutable version chains, attachments, transfer sessions, blob reference
// counts and the integrity-check trail), and the PostgreSQL schema that
// carries them — every table tenant-walled, born under ENABLE and FORCE
// row-level security, with CHECK constraints that accept only the shipped
// vocabulary so the reserved states of the deferred deletion stage cannot
// arrive through data.
//
// It does not own: what stored things mean (meaning is versioned metadata
// validated against a registered kind's optional schema; the substrate
// refuses to decide what students are — the blank check), the lifecycle
// state machine (internal/datalifecycle owns policies, events and sweeps),
// deletion mechanics (deferred by the owner's direction; the store contract
// carries no delete operation for object content — reference counts
// reaching zero produce the orphan class, a classification, never a
// deletion), or any other owner's tables.
//
// This batch wires the substrate's schema steps into the composition root's
// approved migration list; the package's full consumer surface — the
// re-exported vocabularies, records and constructors — arrives with the
// service batches.
package objectstore
