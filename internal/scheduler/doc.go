// Package scheduler owns schedules: the firing loop that turns due
// occurrences into dispatches, the missed-run and overlap policies, the
// self-service schedule operations and the serialized handoff payload. It
// implements the responsibility line "Scheduling: owns schedules, the
// composable time grammar, occurrence records and recovery of missed runs"
// (docs/ARCHITECTURE.md, internal/scheduler).
//
// It does not own: job execution (internal/jobs owns the engine; this
// package hands each occurrence over through the Dispatcher contract and
// never imports the job engine), the storage mechanics (the two scheduler
// stores own those; this package consumes the schedmodel.Store contract),
// or the meaning of a turn's instruction (the model path owns that; the
// instruction travels opaque and is revealed only inside the PostgreSQL
// store behind the governed access).
package scheduler
