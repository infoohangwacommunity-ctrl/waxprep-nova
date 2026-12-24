package datalifecycle

import (
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle/internal/lifecyclemodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// The re-export wall: consumers code against the datalifecycle package,
// never the internal tree (the identity re-export discipline). The
// reserved vocabulary values deliberately stay inside the model: the
// re-exported surface carries only the values shipped code paths may set,
// so a consumer cannot even name a reserved word through the public API —
// reservation is a discipline, not decoration.

// Identifier re-exports.
type (
	// EventID identifies one lifecycle event row (UUIDv7, time-ordered).
	EventID = lifecyclemodel.EventID
	// PolicyID identifies one lifecycle policy family.
	PolicyID = lifecyclemodel.PolicyID
	// LineageEdgeID identifies one lineage edge.
	LineageEdgeID = lifecyclemodel.LineageEdgeID
	// RecoveryID identifies one recovery record.
	RecoveryID = lifecyclemodel.RecoveryID
	// LifecycleRecordID identifies one transition history row.
	LifecycleRecordID = lifecyclemodel.LifecycleRecordID
)

// Vocabulary re-exports.
type (
	// EventType names one lifecycle event: the log's fact type.
	EventType = lifecyclemodel.EventType
	// TriggerKind names what caused one transition.
	TriggerKind = lifecyclemodel.TriggerKind
	// BindingMode names how one lineage edge binds its input.
	BindingMode = lifecyclemodel.BindingMode
	// ManifestKind names one recovery record's manifest class.
	ManifestKind = lifecyclemodel.ManifestKind
	// PolicyState names one policy version's governance state.
	PolicyState = lifecyclemodel.PolicyState
	// PolicyAppliesShape names what one policy applies to.
	PolicyAppliesShape = lifecyclemodel.PolicyAppliesShape
	// RecoveryOutcome names one recovery run's outcome.
	RecoveryOutcome = lifecyclemodel.RecoveryOutcome
)

// Record re-exports.
type (
	// PolicyRecord is one version row of one lifecycle policy.
	PolicyRecord = lifecyclemodel.PolicyRecord
	// LifecycleRecord is one row of the append-only transition history.
	LifecycleRecord = lifecyclemodel.LifecycleRecord
	// EventRecord is one append-only row of the per-object event log.
	EventRecord = lifecyclemodel.EventRecord
	// LineageRecord is one declared derivation edge.
	LineageRecord = lifecyclemodel.LineageRecord
	// RecoveryRecord is one recovery run's record.
	RecoveryRecord = lifecyclemodel.RecoveryRecord
)

// Vocabulary value re-exports: exactly the shipped sets.
const (
	EventObjectCommitted       = lifecyclemodel.EventObjectCommitted
	EventObjectVersionAdded    = lifecyclemodel.EventObjectVersionAdded
	EventObjectStateChanged    = lifecyclemodel.EventObjectStateChanged
	EventObjectExpired         = lifecyclemodel.EventObjectExpired
	EventObjectArchived        = lifecyclemodel.EventObjectArchived
	EventObjectRestored        = lifecyclemodel.EventObjectRestored
	EventObjectQuarantined     = lifecyclemodel.EventObjectQuarantined
	EventObjectRepaired        = lifecyclemodel.EventObjectRepaired
	EventAttachmentBound       = lifecyclemodel.EventAttachmentBound
	EventAttachmentUnbound     = lifecyclemodel.EventAttachmentUnbound
	EventLineageRecorded       = lifecyclemodel.EventLineageRecorded
	EventDerivationInvalidated = lifecyclemodel.EventDerivationInvalidated
	EventIntegrityVerified     = lifecyclemodel.EventIntegrityVerified
	EventIntegrityFailed       = lifecyclemodel.EventIntegrityFailed
	EventPolicyActivated       = lifecyclemodel.EventPolicyActivated
	EventObjectPresignIssued   = lifecyclemodel.EventObjectPresignIssued
	EventQuotaExceeded         = lifecyclemodel.EventQuotaExceeded

	TriggerPolicy    = lifecyclemodel.TriggerPolicy
	TriggerOperator  = lifecyclemodel.TriggerOperator
	TriggerIntegrity = lifecyclemodel.TriggerIntegrity

	BindingPinned = lifecyclemodel.BindingPinned
	BindingLatest = lifecyclemodel.BindingLatest

	ManifestBackup  = lifecyclemodel.ManifestBackup
	ManifestRestore = lifecyclemodel.ManifestRestore
	ManifestDrill   = lifecyclemodel.ManifestDrill

	PolicyDraft      = lifecyclemodel.PolicyDraft
	PolicyActive     = lifecyclemodel.PolicyActive
	PolicyDeprecated = lifecyclemodel.PolicyDeprecated

	AppliesSystem     = lifecyclemodel.AppliesSystem
	AppliesTenant     = lifecyclemodel.AppliesTenant
	AppliesKind       = lifecyclemodel.AppliesKind
	AppliesAnchorRole = lifecyclemodel.AppliesAnchorRole
	AppliesObject     = lifecyclemodel.AppliesObject

	OutcomeRunning   = lifecyclemodel.OutcomeRunning
	OutcomeSucceeded = lifecyclemodel.OutcomeSucceeded
	OutcomeFailed    = lifecyclemodel.OutcomeFailed
)

// Sentinel re-exports.
var (
	ErrPolicyNotFound   = lifecyclemodel.ErrPolicyNotFound
	ErrPolicyExists     = lifecyclemodel.ErrPolicyExists
	ErrPolicyStale      = lifecyclemodel.ErrPolicyStale
	ErrSeqConflict      = lifecyclemodel.ErrSeqConflict
	ErrLineageNotFound  = lifecyclemodel.ErrLineageNotFound
	ErrRecoveryNotFound = lifecyclemodel.ErrRecoveryNotFound
)

// Constructor and helper re-exports.
var (
	NewEventID             = lifecyclemodel.NewEventID
	NewPolicyID            = lifecyclemodel.NewPolicyID
	NewLineageEdgeID       = lifecyclemodel.NewLineageEdgeID
	NewRecoveryID          = lifecyclemodel.NewRecoveryID
	NewLifecycleRecordID   = lifecyclemodel.NewLifecycleRecordID
	ParseEventID           = lifecyclemodel.ParseEventID
	ParsePolicyID          = lifecyclemodel.ParsePolicyID
	ParseLineageEdgeID     = lifecyclemodel.ParseLineageEdgeID
	ParseRecoveryID        = lifecyclemodel.ParseRecoveryID
	ParseLifecycleRecordID = lifecyclemodel.ParseLifecycleRecordID
)

// ShippedEventTypes re-exports the freeze proof surface: exactly the
// seventeen event types shipped code paths may emit, in the vocabulary's
// declared order.
var ShippedEventTypes = lifecyclemodel.ShippedEventTypes

// Store is the datalifecycle's data contract, re-exported so the
// composition root and the shared suite never import the internal tree.
type Store = lifecyclemodel.Store

// NewPostgresStore re-exports the lifecycle store constructor the
// composition root connects to the engine service.
func NewPostgresStore(pool *persistence.Pool) (lifecyclemodel.Store, error) {
	return postgresStore(pool)
}
