package scheduler

import "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/schedmodel"

// The scheduler's public API speaks in its own names so the composition
// root never imports the schedmodel contract package directly. Every
// contract type the public operations expose is re-exported here.
type (
	// Store is the schedule persistence contract.
	Store = schedmodel.Store
	// Schedule is one schedule record.
	Schedule = schedmodel.Schedule
	// Revision is one immutable schedule revision.
	Revision = schedmodel.Revision
	// Occurrence is one recorded run of a schedule.
	Occurrence = schedmodel.Occurrence
	// ScheduleID identifies a schedule.
	ScheduleID = schedmodel.ScheduleID
	// OccurrenceID identifies an occurrence.
	OccurrenceID = schedmodel.OccurrenceID
	// OwnerID identifies the schedule's owner.
	OwnerID = schedmodel.OwnerID
	// ConcurrencyKey is the technical key under which one owner's turns
	// may not run at the same time.
	ConcurrencyKey = schedmodel.ConcurrencyKey
	// ScheduleState is a schedule's lifecycle state.
	ScheduleState = schedmodel.ScheduleState
	// OccurrenceState is an occurrence's lifecycle state.
	OccurrenceState = schedmodel.OccurrenceState
	// SkipReason is the technical reason an occurrence was skipped.
	SkipReason = schedmodel.SkipReason
	// MissedPolicy decides what happens to runs missed while the process
	// was down.
	MissedPolicy = schedmodel.MissedPolicy
	// OverlapPolicy decides what happens when the previous turn is still
	// active.
	OverlapPolicy = schedmodel.OverlapPolicy
	// Turn is one scheduled handoff to background execution.
	Turn = schedmodel.Turn
	// Dispatcher is the consumer-owned dispatch capability.
	Dispatcher = schedmodel.Dispatcher
	// CreateRequest is one proposed schedule.
	CreateRequest = schedmodel.CreateRequest
	// FireRequest is the firing loop's atomic claim on one due schedule.
	FireRequest = schedmodel.FireRequest
	// RecoveryQuery finds recorded occurrences whose handoff never
	// completed.
	RecoveryQuery = schedmodel.RecoveryQuery
	// OwnerQuery lists one owner's schedules.
	OwnerQuery = schedmodel.OwnerQuery
)

// The schedule states, occurrence states, skip reasons and policies the
// public API answers with.
const (
	ScheduleActive    = schedmodel.ScheduleActive
	SchedulePaused    = schedmodel.SchedulePaused
	ScheduleCompleted = schedmodel.ScheduleCompleted
	ScheduleCancelled = schedmodel.ScheduleCancelled

	OccurrenceRecorded   = schedmodel.OccurrenceRecorded
	OccurrenceDispatched = schedmodel.OccurrenceDispatched
	OccurrenceSkipped    = schedmodel.OccurrenceSkipped

	SkipUsefulness = schedmodel.SkipUsefulness
	SkipDowntime   = schedmodel.SkipDowntime
	SkipOverlap    = schedmodel.SkipOverlap
	SkipCompleted  = schedmodel.SkipCompleted

	MissedRunOnceLate = schedmodel.MissedRunOnceLate
	MissedSkip        = schedmodel.MissedSkip
	MissedRunAll      = schedmodel.MissedRunAll

	OverlapSkip     = schedmodel.OverlapSkip
	OverlapQueueOne = schedmodel.OverlapQueueOne
	OverlapAllow    = schedmodel.OverlapAllow
)

// The store's sentinel errors, re-exported so callers test against the
// public names.
var (
	ErrNotFound          = schedmodel.ErrNotFound
	ErrFenceConflict     = schedmodel.ErrFenceConflict
	ErrDuplicateDue      = schedmodel.ErrDuplicateDue
	ErrDuplicateRevision = schedmodel.ErrDuplicateRevision
)

// OwnerConcurrencyKey derives the stable concurrency key for an owner's
// turns.
func OwnerConcurrencyKey(owner OwnerID) ConcurrencyKey {
	return schedmodel.OwnerConcurrencyKey(owner)
}
