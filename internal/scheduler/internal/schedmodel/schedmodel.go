// Package schedmodel holds the schedule, revision and occurrence types and
// the store and dispatcher contracts shared by the scheduler service and its
// stores. It implements part of the responsibility line "Scheduling: owns
// schedules, the composable time grammar, occurrence records and recovery of
// missed runs" from docs/ARCHITECTURE.md, for internal/scheduler and its
// store packages.
//
// It exists as a separate leaf package so the service, the in-memory store,
// the PostgreSQL store and the shared contract suite can reference one set of
// types without an import cycle: the stores never import the service's
// package, and the service never imports the job engine. The dispatcher
// interface below is the only connection to background execution, and
// composition supplies its adapter.
//
// The instruction carried by a revision is opaque model-derived content
// (internal/assurance/provenance). It is stored, loaded and passed on, never
// interpreted, branched on or logged by this package.
package schedmodel

import (
	"context"
	"errors"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/recurrence"
)

// Sentinel errors every store implementation must return verbatim, so the
// service and the contract suite can distinguish outcomes without matching
// message text.
var (
	// ErrNotFound means no record exists for the requested identifier.
	ErrNotFound = errors.New("schedmodel: record not found")
	// ErrFenceConflict means the schedule changed after the caller saw it:
	// another server already fired the due time.
	ErrFenceConflict = errors.New("schedmodel: schedule moved on")
	// ErrDuplicateDue means an occurrence already exists for the schedule
	// and due time, so the handoff already happened.
	ErrDuplicateDue = errors.New("schedmodel: occurrence already recorded")
	// ErrDuplicateRevision means the revision number already exists.
	ErrDuplicateRevision = errors.New("schedmodel: revision already exists")
)

// ScheduleID identifies one schedule record. It is a time-ordered UUID
// (version 7).
type ScheduleID [16]byte

// IsZero reports whether the identifier is the zero value.
func (id ScheduleID) IsZero() bool { return id == ScheduleID{} }

// OwnerID identifies the owner of a schedule. Real student identity arrives
// with Stage 07; ownership checks are built in from the start so the later
// stages only replace how an owner is authenticated, not what an owner may do.
type OwnerID string

// IsZero reports whether the owner is the zero value.
func (o OwnerID) IsZero() bool { return o == "" }

// OccurrenceID identifies one occurrence record. It is a time-ordered UUID
// (version 7).
type OccurrenceID [16]byte

// IsZero reports whether the identifier is the zero value.
func (id OccurrenceID) IsZero() bool { return id == OccurrenceID{} }

// ConcurrencyKey is the technical key under which one owner's turns may not
// run at the same time.
type ConcurrencyKey string

// OwnerConcurrencyKey derives the stable concurrency key for an owner's
// scheduled turns.
func OwnerConcurrencyKey(owner OwnerID) ConcurrencyKey {
	return ConcurrencyKey("owner-" + string(owner))
}

// ScheduleState is the fixed technical state of a schedule.
type ScheduleState string

// Schedule states.
const (
	// ScheduleActive means the firing loop dispatches the schedule's turns.
	ScheduleActive ScheduleState = "active"
	// SchedulePaused means the schedule is retained but not fired.
	SchedulePaused ScheduleState = "paused"
	// ScheduleCompleted means the rules ran out of future occurrences.
	ScheduleCompleted ScheduleState = "completed"
	// ScheduleCancelled means the owner ended the schedule; its occurrences
	// stay for pruning.
	ScheduleCancelled ScheduleState = "cancelled"
)

// OccurrenceState is the fixed technical state of one occurrence record.
type OccurrenceState string

// Occurrence states.
const (
	// OccurrenceRecorded means the firing transaction wrote the occurrence
	// and advanced the schedule, but the handoff has not been confirmed.
	OccurrenceRecorded OccurrenceState = "recorded"
	// OccurrenceDispatched means the turn was handed to background execution.
	OccurrenceDispatched OccurrenceState = "dispatched"
	// OccurrenceSkipped means the occurrence will not run, each with a
	// technical reason.
	OccurrenceSkipped OccurrenceState = "skipped"
)

// SkipReason is the fixed technical reason an occurrence was skipped. It is
// operational vocabulary about the machinery, never about a student.
type SkipReason string

// Skip reasons.
const (
	// SkipUsefulness means the due time fell outside the usefulness window
	// before the turn could run.
	SkipUsefulness SkipReason = "usefulness-window"
	// SkipDowntime means the missed-run policy chose not to run a turn that
	// fell due during downtime.
	SkipDowntime SkipReason = "downtime-policy"
	// SkipOverlap means the previous turn for the same owner was still
	// active and the overlap policy chose to skip.
	SkipOverlap SkipReason = "overlap-policy"
	// SkipCompleted means the schedule completed or was cancelled before the
	// occurrence ran.
	SkipCompleted SkipReason = "schedule-ended"
)

// MissedPolicy decides what happens to occurrences that fell due while the
// application was not running to fire them.
type MissedPolicy string

// Missed-run policies.
const (
	// MissedRunOnceLate fires the most recent missed occurrence once, late;
	// the rest are skipped. It is the default.
	MissedRunOnceLate MissedPolicy = "run-once-late"
	// MissedSkip skips every missed occurrence.
	MissedSkip MissedPolicy = "skip"
	// MissedRunAll fires every missed occurrence, up to the recovery batch
	// cap.
	MissedRunAll MissedPolicy = "run-all"
)

// OverlapPolicy decides what happens when the previous turn for the same
// owner is still active as a new turn falls due.
type OverlapPolicy string

// Overlap policies.
const (
	// OverlapSkip skips the new occurrence. It is the default.
	OverlapSkip OverlapPolicy = "skip"
	// OverlapQueueOne dispatches the new occurrence; the concurrency key
	// holds it until the previous turn finishes, and it then runs once.
	OverlapQueueOne OverlapPolicy = "queue-one"
	// OverlapAllow dispatches the new occurrence without the concurrency
	// key, so it may run alongside the previous turn.
	OverlapAllow OverlapPolicy = "allow"
)

// Schedule is one recurring intent owned by one owner. The current revision
// number selects the active grammar; revisions are immutable, so a change is
// always a new revision.
type Schedule struct {
	// ID is the schedule's time-ordered identifier.
	ID ScheduleID
	// Owner is the owning identity; every operation checks it.
	Owner OwnerID
	// State is the fixed lifecycle state.
	State ScheduleState
	// RevisionNumber is the current revision's number.
	RevisionNumber int
	// NextDue is the next instant the firing loop will act on; the zero
	// value means nothing is due.
	NextDue time.Time
	// FiredCount counts dispatched occurrences.
	FiredCount int
	// SkippedCount counts skipped occurrences.
	SkippedCount int
	// CreatedAt and UpdatedAt are record timestamps in UTC.
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Revision is one immutable version of a schedule: its time grammar, the
// opaque instruction the intelligence supplied, and the run policies.
// Revisions are never edited in place; a change writes a new revision.
type Revision struct {
	// ScheduleID is the owning schedule.
	ScheduleID ScheduleID
	// Number is the one-based revision number, unique per schedule.
	Number int
	// Rules is the complete time grammar in one named zone.
	Rules recurrence.RuleSet
	// Instruction is the opaque model-derived content the intelligence
	// supplied for the turns this revision schedules. It is stored and
	// passed on, never interpreted by the machinery.
	Instruction provenance.ModelInterpretation
	// MissedPolicy decides what happens to occurrences missed during
	// downtime.
	MissedPolicy MissedPolicy
	// OverlapPolicy decides what happens when the previous turn is still
	// active.
	OverlapPolicy OverlapPolicy
	// UsefulnessWindow is how late a turn may still be worth running;
	// occurrences later than this are skipped. Zero means no limit.
	UsefulnessWindow time.Duration
}

// Occurrence is one planned or executed run of a schedule's revision.
type Occurrence struct {
	// ID is the occurrence's time-ordered identifier.
	ID OccurrenceID
	// ScheduleID and RevisionNumber identify the revision whose instruction
	// the turn carries.
	ScheduleID     ScheduleID
	RevisionNumber int
	// Due is the instant the occurrence was planned to run.
	Due time.Time
	// State is the fixed occurrence state.
	State OccurrenceState
	// SkipReason is set when the state is skipped; the zero value otherwise.
	SkipReason SkipReason
	// CreatedAt is when the firing loop recorded the occurrence.
	CreatedAt time.Time
	// DispatchedAt is when the handoff was confirmed; the zero value before.
	DispatchedAt time.Time
}

// Turn is the scheduler's handoff to background execution: exactly the
// identifiers a scheduled tutoring turn needs. It carries no instruction and
// no student content; the payload format built from it is a serialized
// contract owned by the scheduler package.
type Turn struct {
	// ScheduleID and RevisionNumber identify the schedule and the revision
	// whose instruction the turn carries.
	ScheduleID     ScheduleID
	RevisionNumber int
	// OccurrenceID makes the dispatch idempotent: the same occurrence
	// handed off twice becomes one job.
	OccurrenceID OccurrenceID
	// Owner names whose turn it is.
	Owner OwnerID
	// Due is the planned run instant.
	Due time.Time
	// ConcurrencyKey is the key the overlap policy decided on: the owner's
	// key to queue the turn behind an active one, or empty to run alongside
	// one. The dispatcher adapter copies it to the job verbatim.
	ConcurrencyKey ConcurrencyKey
}

// Dispatcher is the consumer-owned capability the scheduler needs from
// background execution. The composition root supplies the adapter; the
// scheduler package never imports the job engine.
type Dispatcher interface {
	// DispatchTurn hands one scheduled turn to background execution. It is
	// idempotent on the occurrence: a repeated dispatch of the same turn is
	// not an error and must not create a second job.
	DispatchTurn(ctx context.Context, turn Turn) error
	// ActiveTurn reports whether a turn carrying the concurrency key is
	// still pending or running in background execution. The scheduler's
	// overlap policy consults it; an unavailable answer is an error, never a
	// silent no.
	ActiveTurn(ctx context.Context, key ConcurrencyKey) (bool, error)
}

// CreateRequest is one proposed schedule: the grammar, the opaque instruction
// and the policies, all owned by the same owner.
type CreateRequest struct {
	// Owner is the identity the schedule belongs to.
	Owner OwnerID
	// Rules is the complete time grammar.
	Rules recurrence.RuleSet
	// Instruction is the opaque model-derived content for the turns.
	Instruction provenance.ModelInterpretation
	// MissedPolicy, OverlapPolicy and UsefulnessWindow are the run
	// policies; zero values select the defaults (run once late, skip,
	// no limit).
	MissedPolicy     MissedPolicy
	OverlapPolicy    OverlapPolicy
	UsefulnessWindow time.Duration
}

// FireRequest is the firing loop's atomic claim on one due schedule: the
// occurrence to record and the next due instant to advance to. The store
// applies both in one transaction or neither.
type FireRequest struct {
	// ScheduleID identifies the schedule to fire.
	ScheduleID ScheduleID
	// ExpectedNextDue must match the stored NextDue; a mismatch means
	// another server already fired it and returns false without writing.
	ExpectedNextDue time.Time
	// Occurrence is the record to insert.
	Occurrence Occurrence
	// NewNextDue is the next instant to store; the zero time completes the
	// schedule when the rules ran out.
	NewNextDue time.Time
}

// RecoveryQuery finds recorded occurrences whose handoff never completed.
type RecoveryQuery struct {
	// Now is the recovery instant; only occurrences recorded at least
	// GraceBefore earlier are considered, so an in-flight handoff is never
	// raced.
	Now time.Time
	// GraceBefore is the minimum age of the occurrence record.
	GraceBefore time.Duration
	// Limit bounds one recovery batch.
	Limit int
}

// OwnerQuery lists an owner's schedules.
type OwnerQuery struct {
	// Owner selects the schedules.
	Owner OwnerID
	// Limit bounds the result.
	Limit int
}

// Store is the consumer-owned contract between the scheduler service and its
// persistence. The service consumes it; the in-memory and PostgreSQL stores
// implement it, and the shared contract suite proves they behave the same.
//
// Rules every implementation must uphold:
//   - Fire is atomic: the occurrence insert and the next-due update commit
//     together, guarded by the expected next-due match, and schedule plus
//     due time is unique.
//   - Revisions are immutable and append-only by number.
//   - Every operation is filtered by the owner the caller supplies, so an
//     ownership mismatch is indistinguishable from a missing record.
type Store interface {
	// Create stores a new active schedule and its first revision in one
	// transaction.
	Create(ctx context.Context, schedule Schedule, revision Revision) error
	// Get returns the current schedule record.
	Get(ctx context.Context, id ScheduleID) (Schedule, error)
	// GetOwned returns the schedule only when it belongs to the owner.
	GetOwned(ctx context.Context, id ScheduleID, owner OwnerID) (Schedule, error)
	// GetRevision returns one revision by number.
	GetRevision(ctx context.Context, id ScheduleID, number int) (Revision, error)
	// ListByOwner returns the owner's schedules, newest first.
	ListByOwner(ctx context.Context, query OwnerQuery) ([]Schedule, error)
	// CountActiveByOwner returns how many active schedules the owner holds.
	CountActiveByOwner(ctx context.Context, owner OwnerID) (int, error)
	// CountRevisionsSince counts the owner's revisions created after the
	// instant, for the self-service change cap.
	CountRevisionsSince(ctx context.Context, owner OwnerID, since time.Time) (int, error)
	// AppendRevision stores a new immutable revision and updates the
	// schedule's current number, next due and updated timestamp in one
	// transaction.
	AppendRevision(ctx context.Context, id ScheduleID, revision Revision, newNextDue time.Time) error
	// Pause sets the state to paused; Resume returns it to active with a
	// recalculated next due; Cancel ends the schedule. Every transition
	// carries the owner and refuses a wrong one.
	Pause(ctx context.Context, id ScheduleID, owner OwnerID) error
	Resume(ctx context.Context, id ScheduleID, owner OwnerID, newNextDue time.Time) error
	Cancel(ctx context.Context, id ScheduleID, owner OwnerID) error
	// Complete marks a schedule completed and skips its pending recorded
	// occurrences.
	Complete(ctx context.Context, id ScheduleID) error
	// Fire performs the atomic firing transaction described by FireRequest.
	// It returns false when the expected next due no longer matches.
	Fire(ctx context.Context, req FireRequest) (bool, error)
	// FindDue returns active schedules with next-due instants at or before
	// the given instant, oldest first, bounded by the limit.
	FindDue(ctx context.Context, dueBy time.Time, limit int) ([]Schedule, error)
	// MarkDispatched confirms the handoff for one occurrence.
	MarkDispatched(ctx context.Context, occurrenceID ScheduleID, at time.Time) error
	// MarkSkipped skips one occurrence with a technical reason.
	MarkSkipped(ctx context.Context, occurrenceID ScheduleID, reason SkipReason, at time.Time) error
	// FindRecoverable returns recorded occurrences at least as old as the
	// query's grace, oldest first.
	FindRecoverable(ctx context.Context, query RecoveryQuery) ([]Occurrence, error)
	// CountActiveOccurrenceState counts the occurrences of one schedule by
	// state, for overlap and completion decisions.
	OccurrenceStates(ctx context.Context, id ScheduleID) (map[OccurrenceState]int, error)
	// RecalculateDue replaces the stored next-due of active schedules from
	// the supplied derived instants, when the derivation changed. It returns
	// how many schedules moved. This is the timezone-data-change recovery:
	// local intent is authoritative, derived instants are not.
	RecalculateDue(ctx context.Context, nextDue map[ScheduleID]time.Time) (int, error)
	// PruneBefore deletes occurrence records older than the cutoff and
	// returns how many were removed.
	PruneOccurrences(ctx context.Context, before time.Time, limit int) (int64, error)
	// PruneEnded deletes schedules that ended before the cutoff, with their
	// revisions and occurrences, and returns how many were removed.
	PruneEnded(ctx context.Context, before time.Time, limit int) (int64, error)
	// DeleteAllByOwner removes every schedule, revision and occurrence of
	// the owner; the Stage 08 data lifecycle calls it through the owner's
	// operations.
	DeleteAllByOwner(ctx context.Context, owner OwnerID) (int64, error)
}
