// Package jobmodel holds the job record types and the store contract shared by
// the job engine and its stores. It implements part of the responsibility
// line "Background execution: owns the job engine — registration, queues,
// claiming, leases, retries and safe repeats of at-least-once background work"
// from docs/ARCHITECTURE.md, for internal/jobs and its store packages.
//
// It exists as a separate leaf package so the engine, the in-memory store,
// the PostgreSQL store and their shared contract suite can reference one set
// of types without an import cycle: the stores never import the engine's
// package. It owns no execution logic, no SQL and no policy; the engine owns
// policy and the stores own persistence.
//
// Every payload carried by these records is technical: identifiers, counts,
// timestamps and encoded job data. Nothing in this package may hold or classify
// student-derived content.
package jobmodel

import (
	"context"
	"errors"
	"time"
)

// Sentinel errors every store implementation must return verbatim, so the
// engine and the contract suite can distinguish outcomes without matching
// message text. They are read-only; stores never wrap them with new meanings.
var (
	// ErrNotFound means no record exists for the requested identifier.
	ErrNotFound = errors.New("jobmodel: record not found")
	// ErrIdempotencyConflict means the idempotency key is already used by a
	// job of the same kind with a different payload.
	ErrIdempotencyConflict = errors.New("jobmodel: idempotency key reused with a different payload")
	// ErrFenceConflict means the caller's fence is stale: the record was
	// claimed or recovered by another owner after the caller saw it.
	ErrFenceConflict = errors.New("jobmodel: stale fence")
	// ErrAlreadyFinal means the job is already in a terminal state the
	// requested transition does not allow.
	ErrAlreadyFinal = errors.New("jobmodel: job already reached a final state")
)

// JobID identifies one job record. It is a time-ordered UUID (version 7) so
// identifier order matches creation order.
type JobID [16]byte

// IsZero reports whether the identifier is the zero value.
func (id JobID) IsZero() bool { return id == JobID{} }

// Kind names the handler contract a job belongs to. Values are fixed
// technical tokens declared by the stage that registers the kind.
type Kind string

// Priority orders claims within a queue: a higher value is claimed first.
type Priority int

// Queue is the fixed technical name of a worker pool a job runs in.
type Queue string

// WorkerID names the engine instance that holds a lease.
type WorkerID string

// State is the fixed technical lifecycle state of a job record. The states and
// the transitions between them are the engine's contract, not a vocabulary for
// describing students or their work.
type State string

// Job lifecycle states.
const (
	// StatePending means the job is waiting to be claimed when due.
	StatePending State = "pending"
	// StateRunning means a worker holds the lease and the handler is in
	// progress.
	StateRunning State = "running"
	// StateSucceeded means the handler reported Done.
	StateSucceeded State = "succeeded"
	// StateFailed means the handler reported a permanent fault or the retry
	// budget was exhausted.
	StateFailed State = "failed"
	// StateCancelled means the owner requested cancellation and the handler
	// observed it, or the job was cancelled before running.
	StateCancelled State = "cancelled"
	// StateExpired means the job passed its deadline before completing.
	StateExpired State = "expired"
	// StateUncertain means a once-only effect may already have started and
	// cannot be safely repeated; only a deliberate requeue leaves this state.
	StateUncertain State = "uncertain"
)

// EffectSafety declares what may happen if a handler runs more than once.
type EffectSafety string

// Effect-safety declarations.
const (
	// EffectRepeatable means a repeated run is harmless and the job returns
	// to pending after a lapsed lease.
	EffectRepeatable EffectSafety = "repeatable"
	// EffectKeyed means the handler acts through a stable downstream key
	// (the job's idempotency key), so a repeated run converges.
	EffectKeyed EffectSafety = "keyed"
	// EffectOnceOnly means an irreversible effect may begin; the engine
	// records that it started before the handler acts, and a lapsed lease
	// after the effect started leaves the job uncertain.
	EffectOnceOnly EffectSafety = "once-only"
)

// CancelCause records why the engine, not the handler, stopped a run. Each
// cause leads to a different outcome, so none of them is a guess.
type CancelCause string

// Engine-driven cancellation causes.
const (
	// CancelTimeout means the kind's run timeout expired.
	CancelTimeout CancelCause = "timeout"
	// CancelShutdown means the component is draining: the attempt is
	// refunded and the job returns to pending for the next start.
	CancelShutdown CancelCause = "shutdown"
	// CancelLostLease means the lease could not be renewed or was recovered
	// elsewhere; the run is abandoned and never completes as if it owned the
	// job.
	CancelLostLease CancelCause = "lost-lease"
	// CancelRequested means the owner asked for cancellation and the handler
	// observed the cancelled context.
	CancelRequested CancelCause = "requested"
)

// AttemptOutcome is the fixed technical result recorded for one attempt.
type AttemptOutcome string

// Attempt outcomes.
const (
	// AttemptSucceeded means the handler reported Done.
	AttemptSucceeded AttemptOutcome = "succeeded"
	// AttemptRetried means the attempt faulted and the job goes back to
	// pending for another try.
	AttemptRetried AttemptOutcome = "retried"
	// AttemptFailed means the attempt faulted permanently.
	AttemptFailed AttemptOutcome = "failed"
	// AttemptSnoozed means the handler asked to run again later; the attempt
	// is refunded.
	AttemptSnoozed AttemptOutcome = "snoozed"
	// AttemptCancelled means the run stopped for a user cancellation or an
	// expired deadline.
	AttemptCancelled AttemptOutcome = "cancelled"
	// AttemptTimedOut means the run stopped because the kind's timeout
	// expired.
	AttemptTimedOut AttemptOutcome = "timed-out"
	// AttemptLostLease means the run was abandoned after the lease lapsed;
	// the reaper, not the worker, decides the next state.
	AttemptLostLease AttemptOutcome = "lost-lease"
	// AttemptShutdown means the run stopped for a drain; the attempt is
	// refunded and the job returns to pending.
	AttemptShutdown AttemptOutcome = "shutdown"
)

// Job is one unit of background work. Every field is technical: identifiers,
// counts, timestamps and the encoded payload. The payload never carries
// student-derived content; the engine's registration rejects such payloads.
type Job struct {
	// ID is the job's time-ordered identifier.
	ID JobID
	// Kind selects the registered handler contract.
	Kind Kind
	// PayloadVersion selects the decoder for Payload.
	PayloadVersion int
	// Payload is the encoded, versioned job payload.
	Payload []byte
	// Queue names the worker pool that may claim the job.
	Queue Queue
	// Priority orders claims within the queue.
	Priority Priority
	// State is the fixed lifecycle state.
	State State
	// RunAt is the earliest time the job may be claimed.
	RunAt time.Time
	// Deadline is the latest time a run may still be useful; the zero value
	// means no deadline.
	Deadline time.Time
	// MaxAttempts is the retry budget for the job.
	MaxAttempts int
	// Attempts counts spent claim attempts.
	Attempts int
	// Snoozes counts consecutive snoozes that did not spend an attempt.
	Snoozes int
	// Refunds counts attempts returned to the budget by engine-driven
	// releases (snooze and drain), so the effective spent attempts are
	// Attempts minus Refunds.
	Refunds int
	// Fence increases on every claim and every recovery, and never goes back.
	Fence uint64
	// LeaseOwner names the worker holding the current lease.
	LeaseOwner WorkerID
	// LeaseExpiresAt is when the lease may be recovered; the store's clock
	// decides.
	LeaseExpiresAt time.Time
	// IdempotencyKey is unique per kind: reusing it with a different payload
	// is an error, reusing it with the same payload is a no-op.
	IdempotencyKey string
	// ConcurrencyKey groups jobs that may not run at the same time; it is
	// usually derived from the owner. Empty means unconstrained.
	ConcurrencyKey string
	// EffectSafety declares, from the kind's policy, what a repeated run
	// would mean; the reaper reads it to decide between pending and
	// uncertain.
	EffectSafety EffectSafety
	// EffectStarted records that an irreversible effect may have begun; the
	// engine sets it before the handler acts for once-only kinds.
	EffectStarted bool
	// CancelRequested is the cooperative stop flag.
	CancelRequested bool
	// FaultCode is the stable code of the last fault, empty when none.
	FaultCode string
	// TraceParent is the W3C trace-context parent captured at enqueue, empty
	// when no span is active.
	TraceParent string
	// CreatedAt and UpdatedAt are record timestamps in UTC.
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Attempt records one execution attempt for diagnosis. Attempts survive the
// job they belong to until pruning removes both.
type Attempt struct {
	// JobID identifies the attempted job.
	JobID JobID
	// Attempt is the one-based attempt number.
	Attempt int
	// LeaseOwner names the worker that ran the attempt.
	LeaseOwner WorkerID
	// StartedAt and EndedAt bound the attempt in UTC.
	StartedAt time.Time
	EndedAt   time.Time
	// Outcome is the fixed technical result of the attempt.
	Outcome AttemptOutcome
	// FaultCode is the stable fault code when the attempt faulted.
	FaultCode string
}

// ClaimRequest is one worker's ask for work. The store picks the highest
// priority due job of a kind and queue the worker serves, in one short
// transaction, skipping concurrency keys already running, and returns it in
// the running state with the lease set, the fence raised and the attempt
// counted.
type ClaimRequest struct {
	// Worker identifies the claiming engine instance.
	Worker WorkerID
	// Queues lists the queues the worker serves.
	Queues []Queue
	// Kinds lists the kinds the worker can execute; empty means every
	// registered kind.
	Kinds []Kind
	// LeaseDuration is how long the claim's lease lasts; the store's clock
	// decides the expiry instant.
	LeaseDuration time.Duration
}

// Completion is the engine's verdict for one claimed run, written in one
// transaction together with the attempt record. The store rejects it when the
// fence is stale, so a worker that lost its lease can never complete a job it
// no longer owns.
type Completion struct {
	// JobID and Fence must match the stored record.
	JobID JobID
	Fence uint64
	// Outcome is the next state the engine decided for the job.
	Outcome State
	// NextRunAt is the new RunAt for pending outcomes; ignored otherwise.
	NextRunAt time.Time
	// RefundAttempt restores the spent attempt, used for snooze and drain
	// releases so the retry budget is not consumed by engine-driven pauses.
	RefundAttempt bool
	// ResetSnoozes clears the consecutive-snooze counter on non-snooze
	// outcomes.
	ResetSnoozes bool
	// SnoozeFor is the snooze delay; used when Outcome is pending and the
	// attempt was refunded.
	SnoozeFor time.Duration
	// EffectStarted records that the handler's irreversible effect began.
	EffectStarted bool
	// FaultCode is the stable fault code of the attempt, empty when none.
	FaultCode string
	// Attempt is the one-based number of the attempt being recorded.
	Attempt int
	// AttemptStartedAt, AttemptEndedAt, AttemptOutcome and AttemptWorker
	// describe the attempt record written with the completion.
	AttemptStartedAt time.Time
	AttemptEndedAt   time.Time
	AttemptOutcome   AttemptOutcome
	AttemptWorker    WorkerID
}

// RecoverRequest asks the reaper to recover running jobs whose leases lapsed.
// Any number of servers may run it safely: each recovery raises the fence, so
// a worker that returns finds its completion rejected.
type RecoverRequest struct {
	// Now is the recovery instant; the store compares it against its own
	// clock on the lease expiry column.
	Now time.Time
	// Limit bounds how many records one pass recovers.
	Limit int
}

// DepthRequest asks for queue-depth accounting used by telemetry.
type DepthRequest struct {
	// Queues lists the queues to measure; empty means every queue.
	Queues []Queue
}

// PruneRequest describes the housekeeping deletion of finished records.
type PruneRequest struct {
	// FinishedBefore is the cutoff: succeeded, cancelled, expired and
	// failed records last updated before it are deleted with their attempts.
	FinishedBefore time.Time
	// Limit bounds one pruning pass.
	Limit int
}

// Store is the consumer-owned contract between the job engine and its
// persistence. The engine consumes it; the in-memory and PostgreSQL stores
// implement it, and the shared contract suite proves they behave the same.
//
// Concurrency rules every implementation must uphold:
//   - Enqueue is idempotent per (kind, idempotency key) with an identical
//     payload, and rejects the same key with a different payload.
//   - Claim is atomic: two concurrent claimers never receive the same job,
//     and a concurrency key held by a running job blocks claims of other jobs
//     carrying the same key, enforced beyond the transaction by a partial
//     unique constraint.
//   - Every state change matches the caller's fence; a stale fence is a
//     conflict, never a silent overwrite.
//   - Lease expiry is judged by the store's own clock.
type Store interface {
	// Enqueue stores a pending job. Re-enqueueing the same (kind,
	// idempotency key) with the identical payload is a no-op; with a
	// different payload it returns ErrIdempotencyConflict.
	Enqueue(ctx context.Context, job Job) error
	// Claim atomically transitions one due pending job to running with a
	// raised fence, counted attempt and set lease, and returns it. It
	// returns false when no eligible job exists.
	Claim(ctx context.Context, req ClaimRequest) (Job, bool, error)
	// Renew extends the lease of the job matching the id and fence.
	Renew(ctx context.Context, id JobID, fence uint64, leaseDuration time.Duration) error
	// MarkEffectStarted records that an irreversible effect began for the
	// running job matching the id and fence, before the handler acts; it is
	// idempotent and a stale fence is a conflict.
	MarkEffectStarted(ctx context.Context, id JobID, fence uint64) error
	// Complete writes the engine's verdict and the attempt record in one
	// transaction; a stale fence returns ErrFenceConflict.
	Complete(ctx context.Context, completion Completion) error
	// Get returns the current record.
	Get(ctx context.Context, id JobID) (Job, error)
	// RequestCancel sets the cooperative stop flag; it is idempotent and
	// succeeds on any state.
	RequestCancel(ctx context.Context, id JobID) error
	// Requeue deliberately moves a failed or uncertain job back to pending
	// with a raised fence, without spending an attempt.
	Requeue(ctx context.Context, id JobID, faultCode string) error
	// RecoverLapsed returns running jobs whose leases lapsed to pending
	// when their effect safety allows a repeat, and to uncertain when it
	// does not, raising the fence either way. It returns the number of
	// records recovered per class.
	RecoverLapsed(ctx context.Context, req RecoverRequest) (repeated int, uncertain int, err error)
	// Depth returns the number of pending jobs per queue.
	Depth(ctx context.Context, req DepthRequest) (map[Queue]int, error)
	// HasActiveConcurrency reports whether any pending or running job
	// carries the concurrency key. The scheduler's overlap policy consults it
	// through the dispatcher adapter before queueing a new turn behind an
	// active one.
	HasActiveConcurrency(ctx context.Context, key string) (bool, error)
	// OldestWait returns the earliest RunAt among pending jobs of the given
	// queues and whether any exists.
	OldestWait(ctx context.Context, req DepthRequest) (time.Time, bool, error)
	// CountByState returns the number of records per state.
	CountByState(ctx context.Context) (map[State]int, error)
	// Prune deletes finished records older than the cutoff with their
	// attempts and returns how many jobs were deleted.
	Prune(ctx context.Context, req PruneRequest) (int64, error)
	// DeleteAll removes every job and attempt record; the Stage 08 data
	// lifecycle calls it through the owner's operations.
	DeleteAll(ctx context.Context) (int64, error)
}
