// Package datalifecycle implements the Stage 08 data lifecycle: the time
// plane of the object substrate. It owns retention, correction, archival,
// lineage and the propagation contract — the versioned policies that
// decide what happens to stored objects over time, the append-only
// transition history those decisions produce, the per-object-ordered event
// log every later stage must obey, the lineage edges the invalidation
// fan-out walks and the deferred deletion stage will one day walk, and the
// recovery drill records that keep the backup lifecycle honest. Its tables
// are tenant-walled where their rows are student-related facts and
// actor-kind-walled where they are global system data, born under ENABLE
// and FORCE row-level security, with CHECK constraints that accept only
// the shipped vocabularies so the reserved words of the deferred deletion
// stage cannot arrive through data.
//
// It does not own: storage mechanics (internal/objectstore owns the byte
// plane and the metadata plane; the two planes share the object-state
// vocabulary), deletion mechanics (deferred by the owner's direction — the
// reserved event types exist as vocabulary with reserved-marker doc
// comments, emitted by no shipped code path, refused by the database
// CHECKs, and no table or code path deletes student data), content
// intelligence (Stages 10 through 12 consume the log; none exists yet), or
// when background work runs (the jobs engine and the scheduler own that).
//
// This batch ships the data layer: the model, the schema steps, both
// stores and the shared contract suite. The behavior layer — the
// lifecycle engine service that applies the policy math, drives the
// sweeps and emits the events through these stores — arrives with the
// service batches.
package datalifecycle
