package lifecyclemodel

// The vocabularies below follow the house pattern: closed named types with
// a fixed constant set and a Valid() switch. Values are added by owner
// decision with a migration and a review, never assembled from strings, and
// reserved values exist with reserved-marker doc comments so the deferred
// stages compose the contract instead of inventing a synonym — reservation
// is a discipline, not decoration (research Part 14). The review round
// proves that no shipped code path emits a reserved value: the event
// vocabulary's Valid() accepts all members while Shipped() accepts only the
// seventeen, the records refuse a non-shipped type at validation, and the
// database CHECK refuses it again at the row.

// EventType names one lifecycle event: the append-only log's fact type. The
// shipped set is exactly the seventeen types Stage 08 emits; the reserved
// set belongs to the deferred deletion stage, the legal-hold decision and
// Stage 11's re-embedding pipeline — documented now, emitted by nobody in
// Stage 08, so no consumer stage improvises a synonym (Law 8).
type EventType string

// The shipped event types.
const (
	// EventObjectCommitted records one object's commit: its first version
	// and its initial lifecycle state.
	EventObjectCommitted EventType = "object.committed"
	// EventObjectVersionAdded records one appended version; corrections
	// carry the version they correct.
	EventObjectVersionAdded EventType = "object.version.added"
	// EventObjectStateChanged records one state transition with its
	// from/to/trigger facts.
	EventObjectStateChanged EventType = "object.state.changed"
	// EventObjectExpired records the expiration transition: a state change,
	// never a byte removal.
	EventObjectExpired EventType = "object.expired"
	// EventObjectArchived records the archival transition and its tier
	// action.
	EventObjectArchived EventType = "object.archived"
	// EventObjectRestored records the audited reverse transition.
	EventObjectRestored EventType = "object.restored"
	// EventObjectQuarantined records the integrity-failure or operator-hold
	// quarantine.
	EventObjectQuarantined EventType = "object.quarantined"
	// EventObjectRepaired records a verified repair's return to service.
	EventObjectRepaired EventType = "object.repaired"
	// EventAttachmentBound records one binding between an object and an
	// anchor.
	EventAttachmentBound EventType = "attachment.bound"
	// EventAttachmentUnbound records one closed binding.
	EventAttachmentUnbound EventType = "attachment.unbound"
	// EventLineageRecorded records one declared derivation edge.
	EventLineageRecorded EventType = "lineage.recorded"
	// EventDerivationInvalidated is the one propagation event Stage 08
	// emits but does not consume: one per live edge whose input changed
	// truth or availability, carrying the edge's binding mode.
	EventDerivationInvalidated EventType = "derivation.invalidated"
	// EventIntegrityVerified records one audit rollup outcome.
	EventIntegrityVerified EventType = "integrity.verified"
	// EventIntegrityFailed records one failed verification.
	EventIntegrityFailed EventType = "integrity.failed"
	// EventPolicyActivated records one policy activation, carrying the old
	// and new versions.
	EventPolicyActivated EventType = "policy.activated"
	// EventObjectPresignIssued records one presign issuance for the audit
	// trail.
	EventObjectPresignIssued EventType = "object.presign.issued"
	// EventQuotaExceeded records one quota refusal for the audit trail.
	EventQuotaExceeded EventType = "quota.exceeded"
)

// The reserved event types. Reserved: the deferred deletion stage's
// vocabulary, the legal-hold decision's vocabulary and Stage 11's
// re-embedding signal — emitted by no shipped code path, accepted by the
// database CHECK for none, and proved absent by the review round.
const (
	// EventObjectPurgeRequested is reserved: the deletion stage's request
	// signal.
	EventObjectPurgeRequested EventType = "object.purge.requested"
	// EventObjectPurged is reserved: the deletion stage's completion signal;
	// the propagation walker's trigger.
	EventObjectPurged EventType = "object.purged"
	// EventSubjectErasureRequested is reserved: the deletion stage's
	// subject-scoped erasure request.
	EventSubjectErasureRequested EventType = "subject.erasure.requested"
	// EventErasurePropagationCompleted is reserved: the deletion stage's
	// per-consumer propagation completion.
	EventErasurePropagationCompleted EventType = "erasure.propagation.completed"
	// EventErasurePropagationFailed is reserved: the deletion stage's
	// per-consumer propagation failure.
	EventErasurePropagationFailed EventType = "erasure.propagation.failed"
	// EventDerivationRecomputed is reserved: Stage 11's re-embedding
	// completion signal, emitted when a derived artifact was recomputed
	// against the corrected truth.
	EventDerivationRecomputed EventType = "derivation.recomputed"
	// EventLegalHoldApplied is reserved: the legal-hold decision's
	// application signal.
	EventLegalHoldApplied EventType = "legal.hold.applied"
	// EventLegalHoldReleased is reserved: the legal-hold decision's release
	// signal.
	EventLegalHoldReleased EventType = "legal.hold.released"
)

// Valid reports whether the value belongs to the vocabulary: all
// twenty-five members, shipped and reserved alike — a reserved value is a
// vocabulary member that no shipped code path may emit.
func (t EventType) Valid() bool {
	switch t {
	case EventObjectCommitted, EventObjectVersionAdded, EventObjectStateChanged,
		EventObjectExpired, EventObjectArchived, EventObjectRestored,
		EventObjectQuarantined, EventObjectRepaired, EventAttachmentBound,
		EventAttachmentUnbound, EventLineageRecorded, EventDerivationInvalidated,
		EventIntegrityVerified, EventIntegrityFailed, EventPolicyActivated,
		EventObjectPresignIssued, EventQuotaExceeded,
		EventObjectPurgeRequested, EventObjectPurged, EventSubjectErasureRequested,
		EventErasurePropagationCompleted, EventErasurePropagationFailed,
		EventDerivationRecomputed, EventLegalHoldApplied, EventLegalHoldReleased:
		return true
	}
	return false
}

// Shipped reports whether the value is one the shipped code paths may emit.
// Reserved values are vocabulary members but never emitted: an event record
// carrying one fails validation, and the database CHECK refuses the row.
func (t EventType) Shipped() bool {
	switch t {
	case EventObjectCommitted, EventObjectVersionAdded, EventObjectStateChanged,
		EventObjectExpired, EventObjectArchived, EventObjectRestored,
		EventObjectQuarantined, EventObjectRepaired, EventAttachmentBound,
		EventAttachmentUnbound, EventLineageRecorded, EventDerivationInvalidated,
		EventIntegrityVerified, EventIntegrityFailed, EventPolicyActivated,
		EventObjectPresignIssued, EventQuotaExceeded:
		return true
	}
	return false
}

// ShippedEventTypes returns exactly the seventeen shipped event types, in
// the vocabulary's declared order: the freeze proof surface. The shared
// contract suite and the review round hold the emitted set to this list, so
// a code path that grows the set or a rename that breaks a consumer both
// fail a named probe instead of a silent divergence.
func ShippedEventTypes() []EventType {
	return []EventType{
		EventObjectCommitted,
		EventObjectVersionAdded,
		EventObjectStateChanged,
		EventObjectExpired,
		EventObjectArchived,
		EventObjectRestored,
		EventObjectQuarantined,
		EventObjectRepaired,
		EventAttachmentBound,
		EventAttachmentUnbound,
		EventLineageRecorded,
		EventDerivationInvalidated,
		EventIntegrityVerified,
		EventIntegrityFailed,
		EventPolicyActivated,
		EventObjectPresignIssued,
		EventQuotaExceeded,
	}
}

// TriggerKind names what caused one lifecycle transition: no transition
// exists without a trigger record, and the kind decides which trigger facts
// the record must carry.
type TriggerKind string

// The trigger kinds.
const (
	// TriggerPolicy means a lifecycle policy's rule fired: the record names
	// the rule and the policy version that fired it.
	TriggerPolicy TriggerKind = "policy"
	// TriggerOperator means an operator principal acted through an audited
	// service operation.
	TriggerOperator TriggerKind = "operator"
	// TriggerIntegrity means an integrity check's outcome forced the
	// transition.
	TriggerIntegrity TriggerKind = "integrity"
)

// Valid reports whether the value belongs to the vocabulary.
func (k TriggerKind) Valid() bool {
	switch k {
	case TriggerPolicy, TriggerOperator, TriggerIntegrity:
		return true
	}
	return false
}

// BindingMode names how one lineage edge binds its input: pinned to one
// specific version, or following the latest truth. The derived artifact's
// author chooses, and the choice is recorded — a pinned edge to the old
// version is stale after a correction; a latest edge is stale against the
// new truth.
type BindingMode string

// The binding modes.
const (
	// BindingPinned binds the edge to one specific input version: the record
	// must carry it.
	BindingPinned BindingMode = "pinned"
	// BindingLatest binds the edge to the input's latest truth: the record
	// must not carry a version.
	BindingLatest BindingMode = "latest"
)

// Valid reports whether the value belongs to the vocabulary.
func (m BindingMode) Valid() bool {
	switch m {
	case BindingPinned, BindingLatest:
		return true
	}
	return false
}

// ManifestKind names one recovery record's manifest class: the backup
// lifecycle's three recorded facts. The scheduled drill is the Stage 06
// rule kept — a backup that has never been restored is only a hope.
type ManifestKind string

// The manifest kinds.
const (
	// ManifestBackup records one backup run's evidence.
	ManifestBackup ManifestKind = "backup"
	// ManifestRestore records one restore run's evidence, drills included.
	ManifestRestore ManifestKind = "restore"
	// ManifestDrill records one scheduled restore drill's outcome.
	ManifestDrill ManifestKind = "drill"
)

// Valid reports whether the value belongs to the vocabulary.
func (k ManifestKind) Valid() bool {
	switch k {
	case ManifestBackup, ManifestRestore, ManifestDrill:
		return true
	}
	return false
}

// PolicyState names one policy version's governance state. A draft version
// exists but resolves for no object; an active version resolves inside its
// effective window; a deprecated version is refused for new activations and
// leaves existing objects untouched.
type PolicyState string

// The policy states.
const (
	// PolicyDraft is recorded but not yet in force.
	PolicyDraft PolicyState = "draft"
	// PolicyActive is in force inside its effective window.
	PolicyActive PolicyState = "active"
	// PolicyDeprecated refuses new activations and leaves existing objects
	// untouched.
	PolicyDeprecated PolicyState = "deprecated"
)

// Valid reports whether the value belongs to the vocabulary.
func (s PolicyState) Valid() bool {
	switch s {
	case PolicyDraft, PolicyActive, PolicyDeprecated:
		return true
	}
	return false
}

// PolicyAppliesShape names what one policy applies to: the same resolution
// ladder the identity grant shapes use — an object, an anchor role, a kind,
// a tenant, or the system default last.
type PolicyAppliesShape string

// The applies shapes.
const (
	// AppliesSystem is the system-default policy: no tenant, no value.
	AppliesSystem PolicyAppliesShape = "system"
	// AppliesTenant is one tenant's policy: the tenant column carries the
	// scope.
	AppliesTenant PolicyAppliesShape = "tenant"
	// AppliesKind is one registered kind's policy: the value carries the
	// kind slug.
	AppliesKind PolicyAppliesShape = "kind"
	// AppliesAnchorRole is one anchor role's policy: the value carries the
	// role.
	AppliesAnchorRole PolicyAppliesShape = "anchor-role"
	// AppliesObject is one object's policy: the value carries the object
	// identifier's canonical form.
	AppliesObject PolicyAppliesShape = "object"
)

// Valid reports whether the value belongs to the vocabulary.
func (s PolicyAppliesShape) Valid() bool {
	switch s {
	case AppliesSystem, AppliesTenant, AppliesKind, AppliesAnchorRole, AppliesObject:
		return true
	}
	return false
}

// RecoveryOutcome names one recovery record's outcome. A running record has
// no finish; the terminal outcomes do — the coupling is a database rule and
// a model rule at once.
type RecoveryOutcome string

// The recovery outcomes.
const (
	// OutcomeRunning means the run has not finished: no finish time, no
	// evidence.
	OutcomeRunning RecoveryOutcome = "running"
	// OutcomeSucceeded means the run finished cleanly.
	OutcomeSucceeded RecoveryOutcome = "succeeded"
	// OutcomeFailed means the run finished badly.
	OutcomeFailed RecoveryOutcome = "failed"
)

// Valid reports whether the value belongs to the vocabulary.
func (o RecoveryOutcome) Valid() bool {
	switch o {
	case OutcomeRunning, OutcomeSucceeded, OutcomeFailed:
		return true
	}
	return false
}

// Terminal reports whether the outcome is one a finished record carries.
func (o RecoveryOutcome) Terminal() bool {
	switch o {
	case OutcomeSucceeded, OutcomeFailed:
		return true
	}
	return false
}
