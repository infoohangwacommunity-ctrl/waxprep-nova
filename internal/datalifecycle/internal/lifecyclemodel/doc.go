// Package lifecyclemodel holds the datalifecycle's internal contract: the
// identifiers, vocabularies, records and store for the data lifecycle — the
// time plane of the Stage 08 substrate.
//
// The datalifecycle owns WHAT HAPPENS to objects over time: the state
// machine's recorded transitions, the versioned policies that drive them,
// the append-only per-object event log later stages obey, the lineage edges
// propagation will walk, and the recovery drill records. Its law is the
// Stage 08 research Parts 7 through 14: no transition exists without a
// trigger record, no backward transition happens silently, reservation is a
// discipline, and the per-object event sequence never records a state that
// contradicts the record.
//
// It does not own: storage mechanics (internal/objectstore owns the byte
// plane, the metadata plane and the object-state vocabulary this package
// shares), deletion mechanics (deferred by the owner's direction — the
// reserved event types and states exist here as vocabulary with
// reserved-marker doc comments, emitted by no shipped code path and refused
// by the database CHECKs), content intelligence (Stages 10 through 12
// consume the log; none exists yet), or when background work runs (the jobs
// engine and the scheduler own that).
package lifecyclemodel
