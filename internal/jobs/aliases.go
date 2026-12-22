package jobs

import (
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/pgstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// The aliases below re-export every jobmodel name the public API uses, as
// type aliases, so composition and later stages build against the engine's
// vocabulary and never need to import the shared record contract directly.
// The sentinels are re-exported as read-only values: callers can compare them
// with errors.Is without depending on the internal package.
type (
	// Store is the consumer-owned contract between the engine and its
	// persistence; see jobmodel.Store for the concurrency rules.
	Store = jobmodel.Store
	// Job is one unit of background work; see jobmodel.Job.
	Job = jobmodel.Job
	// JobID identifies one job record; a time-ordered UUID version 7.
	JobID = jobmodel.JobID
	// Kind names the handler contract a job belongs to.
	Kind = jobmodel.Kind
	// Queue is the fixed technical name of a worker pool.
	Queue = jobmodel.Queue
	// Priority orders claims within a queue.
	Priority = jobmodel.Priority
	// WorkerID names the engine instance that holds a lease.
	WorkerID = jobmodel.WorkerID
	// State is the fixed technical lifecycle state of a job record.
	State = jobmodel.State
	// EffectSafety declares what a repeated run of a job means.
	EffectSafety = jobmodel.EffectSafety
	// CancelCause records why the engine, not the handler, stopped a run.
	CancelCause = jobmodel.CancelCause
	// AttemptOutcome is the fixed technical result of one attempt.
	AttemptOutcome = jobmodel.AttemptOutcome
	// Attempt records one execution attempt for diagnosis.
	Attempt = jobmodel.Attempt
	// ClaimRequest is one worker's ask for work.
	ClaimRequest = jobmodel.ClaimRequest
	// Completion is the engine's verdict for one claimed run.
	Completion = jobmodel.Completion
	// RecoverRequest asks the reaper to recover lapsed leases.
	RecoverRequest = jobmodel.RecoverRequest
	// DepthRequest asks for queue-depth accounting used by telemetry.
	DepthRequest = jobmodel.DepthRequest
	// PruneRequest describes the housekeeping deletion of finished records.
	PruneRequest = jobmodel.PruneRequest
)

// Job lifecycle states, effect-safety declarations, cancellation causes and
// attempt outcomes, re-exported so the engine's callers never branch on
// plain strings.
const (
	// StatePending means the job waits to be claimed when due.
	StatePending = jobmodel.StatePending
	// StateRunning means a worker holds the lease.
	StateRunning = jobmodel.StateRunning
	// StateSucceeded means the handler reported Done.
	StateSucceeded = jobmodel.StateSucceeded
	// StateFailed means a permanent fault or an exhausted retry budget.
	StateFailed = jobmodel.StateFailed
	// StateCancelled means the owner requested cancellation.
	StateCancelled = jobmodel.StateCancelled
	// StateExpired means the job passed its deadline.
	StateExpired = jobmodel.StateExpired
	// StateUncertain means a once-only effect may have started.
	StateUncertain = jobmodel.StateUncertain

	// EffectRepeatable means a repeated run is harmless.
	EffectRepeatable = jobmodel.EffectRepeatable
	// EffectKeyed means a repeated run converges through a stable
	// downstream key.
	EffectKeyed = jobmodel.EffectKeyed
	// EffectOnceOnly means an irreversible effect may begin; the engine
	// records it before the handler acts.
	EffectOnceOnly = jobmodel.EffectOnceOnly

	// CancelTimeout means the kind's run timeout expired.
	CancelTimeout = jobmodel.CancelTimeout
	// CancelShutdown means the component is draining.
	CancelShutdown = jobmodel.CancelShutdown
	// CancelLostLease means the lease could not be renewed.
	CancelLostLease = jobmodel.CancelLostLease
	// CancelRequested means the owner asked for cancellation.
	CancelRequested = jobmodel.CancelRequested

	// AttemptSucceeded means the handler reported Done.
	AttemptSucceeded = jobmodel.AttemptSucceeded
	// AttemptRetried means the attempt faulted and the job returns to
	// pending.
	AttemptRetried = jobmodel.AttemptRetried
	// AttemptFailed means the attempt faulted permanently.
	AttemptFailed = jobmodel.AttemptFailed
	// AttemptSnoozed means the handler asked to run again later, refunded.
	AttemptSnoozed = jobmodel.AttemptSnoozed
	// AttemptCancelled means the run stopped for a cancellation or an
	// expired deadline.
	AttemptCancelled = jobmodel.AttemptCancelled
	// AttemptTimedOut means the kind's timeout expired.
	AttemptTimedOut = jobmodel.AttemptTimedOut
	// AttemptLostLease means the run was abandoned after the lease lapsed.
	AttemptLostLease = jobmodel.AttemptLostLease
	// AttemptShutdown means the run stopped for a drain, refunded.
	AttemptShutdown = jobmodel.AttemptShutdown
)

// Sentinel errors re-exported as read-only values, so callers test outcomes
// with errors.Is against the engine's own names.
var (
	// ErrNotFound means no record exists for the requested identifier.
	ErrNotFound = jobmodel.ErrNotFound
	// ErrIdempotencyConflict means an idempotency key was reused with a
	// different payload.
	ErrIdempotencyConflict = jobmodel.ErrIdempotencyConflict
	// ErrFenceConflict means the caller's fence is stale.
	ErrFenceConflict = jobmodel.ErrFenceConflict
	// ErrAlreadyFinal means the job is already in a terminal state the
	// requested transition does not allow.
	ErrAlreadyFinal = jobmodel.ErrAlreadyFinal
)

// NewPostgresStore re-exports the PostgreSQL store's constructor for the
// composition root: the engine consumes the Store contract, composition
// decides which approved concrete store fulfils it, and no stage outside
// the jobs tree imports the store package.
func NewPostgresStore(pool *persistence.Pool) (Store, error) {
	return pgstore.New(pool)
}

// Migrations re-exports the PostgreSQL store's schema steps for the
// composition root's approved migration list, exactly the way the pool's
// migration runner consumes them.
func Migrations() []persistence.Migration {
	return pgstore.Migrations()
}
