// Package jobs owns the background-execution engine: registration of job
// kinds, the claimer and its workers, leases and heartbeats, the retry
// state machine, safe repeats and the maintenance loop. It implements the
// responsibility line "Background execution: owns the job engine —
// registration, queues, claiming, leases, retries and safe repeats of
// at-least-once background work" (docs/ARCHITECTURE.md, internal/jobs).
//
// It does not own: when work runs (internal/scheduler owns scheduling and
// hands each occurrence over through an idempotent dispatch), what the work
// means (the intelligence stages own that), the storage mechanics
// (internal/persistence and the two job stores own those; this package
// consumes the jobmodel.Store contract), or the composition of handlers
// (internal/composition registers kinds before start, and registration
// freezes at construction).
//
// Execution is at-least-once with fenced leases: a worker that cannot renew
// its lease stops before completing, a reaper recovers lapsed leases into
// the state each job's effect safety allows, and a once-only job that began
// its irreversible effect before a crash is left uncertain for a deliberate
// requeue, never silently repeated. The engine's loops run on their own
// internal context, never the startup one; a failed store withdraws
// readiness, never liveness; Stop stops claiming at once, drains within its
// budget and abandons handlers that will not yield, whose leases recover
// them.
//
// Student-content boundary: job payloads are technical records only. The
// registry's registration check rejects any payload type that carries
// student content — a provenance-typed field or a content-shaped plain-string
// field — before the engine ever runs it, and no engine path logs, hashes or
// branches on payload bytes.
package jobs
