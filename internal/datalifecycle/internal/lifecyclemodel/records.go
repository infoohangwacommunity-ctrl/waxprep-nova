package lifecyclemodel

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
)

// PolicyRecord is one version row of one lifecycle policy: the scope it
// applies to, the additive-only serialized document that drives states,
// transitions, retention and verification behavior (decision D8), and the
// effective window with its governance stamps. A policy is a family of
// version rows under one identifier: activation appends a new version and
// never edits an old one, so a consumer that recorded a decision can always
// find the exact document that produced it — deterministic and replayable.
type PolicyRecord struct {
	PolicyID      PolicyID
	Version       int
	AppliesShape  PolicyAppliesShape
	AppliesTenant identity.TenantID
	AppliesValue  string
	Document      []byte
	EffectiveFrom time.Time
	// EffectiveTo closes the version's window; the zero value means open.
	EffectiveTo time.Time
	State       PolicyState
	CreatedBy   identity.PrincipalID
	CreatedAt   time.Time
}

// Validate proves the record's technical shape, including the scope
// coupling the database CHECK enforces for the same row: the system shape
// carries no tenant and no value, the tenant shape carries the tenant and
// no value, and the kind, anchor-role and object shapes carry their value
// and no tenant — the resolution ladder's data shape, never its meaning.
func (r PolicyRecord) Validate() error {
	if r.PolicyID.IsZero() || r.Version < 1 {
		return fmt.Errorf("lifecyclemodel: policy record is missing its identity")
	}
	if !r.AppliesShape.Valid() || !r.State.Valid() {
		return fmt.Errorf("lifecyclemodel: policy record carries an unknown shape or state")
	}
	switch r.AppliesShape {
	case AppliesSystem:
		if !r.AppliesTenant.IsZero() || r.AppliesValue != "" {
			return fmt.Errorf("lifecyclemodel: the system shape carries no tenant and no value")
		}
	case AppliesTenant:
		if r.AppliesTenant.IsZero() || r.AppliesValue != "" {
			return fmt.Errorf("lifecyclemodel: the tenant shape carries its tenant and no value")
		}
	case AppliesKind, AppliesAnchorRole, AppliesObject:
		if !r.AppliesTenant.IsZero() || r.AppliesValue == "" {
			return fmt.Errorf("lifecyclemodel: the kind, anchor-role and object shapes carry their value and no tenant")
		}
	}
	if len(r.Document) == 0 || !json.Valid(r.Document) {
		return fmt.Errorf("lifecyclemodel: policy record carries no well-formed document")
	}
	if r.EffectiveFrom.IsZero() {
		return fmt.Errorf("lifecyclemodel: policy record is missing its effective window's start")
	}
	if !r.EffectiveTo.IsZero() && !r.EffectiveTo.After(r.EffectiveFrom) {
		return fmt.Errorf("lifecyclemodel: policy record's effective window closes before it opens")
	}
	if r.CreatedBy.IsZero() {
		return fmt.Errorf("lifecyclemodel: policy record is missing its creator")
	}
	return nil
}

// LifecycleRecord is one row of the append-only transition history: one row
// per state entry, so a new state is a new row and history is never edited.
// No transition exists without a trigger record — this row is the
// transition — and the trigger facts couple by kind: a policy trigger names
// the rule and the policy version that fired, an operator trigger names the
// acting principal, an integrity trigger names the check, and only the
// policy trigger carries the rule and policy reference.
type LifecycleRecord struct {
	ID          LifecycleRecordID
	Tenant      identity.TenantID
	Object      objectstore.ObjectID
	State       objectstore.ObjectState
	EnteredAt   time.Time
	TriggerKind TriggerKind
	// TriggerRef names the trigger's source: the policy identifier for a
	// policy trigger, the acting principal for an operator trigger, the
	// check identifier for an integrity trigger.
	TriggerRef string
	// TriggerRule names the rule within the policy document that fired;
	// only a policy trigger carries it.
	TriggerRule string
	PolicyRef   PolicyID
	// PolicyVersion is the policy version that fired; only a policy
	// trigger carries it.
	PolicyVersion int
}

// Validate proves the record's technical shape, including the trigger
// coupling the database CHECK enforces for the same row: policy triggers
// carry the rule and the policy reference, others carry neither.
func (r LifecycleRecord) Validate() error {
	if r.ID.IsZero() || r.Tenant.IsZero() || r.Object.IsZero() {
		return fmt.Errorf("lifecyclemodel: lifecycle record is missing its identity")
	}
	if !r.State.Shipped() {
		return fmt.Errorf("lifecyclemodel: lifecycle record carries a state no shipped code path may set")
	}
	if r.EnteredAt.IsZero() {
		return fmt.Errorf("lifecyclemodel: lifecycle record is missing its entry time")
	}
	if !r.TriggerKind.Valid() || r.TriggerRef == "" {
		return fmt.Errorf("lifecyclemodel: lifecycle record carries an unknown trigger or names no trigger source")
	}
	if r.TriggerKind == TriggerPolicy {
		if r.TriggerRule == "" || r.PolicyRef.IsZero() || r.PolicyVersion < 1 {
			return fmt.Errorf("lifecyclemodel: a policy trigger names its rule and the policy version that fired")
		}
		return nil
	}
	if r.TriggerRule != "" || !r.PolicyRef.IsZero() || r.PolicyVersion != 0 {
		return fmt.Errorf("lifecyclemodel: only a policy trigger names a rule and a policy version")
	}
	return nil
}

// EventRecord is one append-only row of the per-object event log: the fact
// type, the additive-only serialized payload with its version, the times it
// happened and was recorded, and the correlation token the caller's
// operation carried. The per-object sequence is the scheduler-revisions
// trick applied to events — consumers replay one object's history in order,
// always. An event with no object is a tenant-level audit fact (a policy
// activation, a quota refusal); it rides the single sequence value and
// belongs to no object's replay.
type EventRecord struct {
	ID     EventID
	Tenant identity.TenantID
	// Object is the event's subject; the zero value marks a tenant-level
	// audit fact.
	Object         objectstore.ObjectID
	Seq            int
	Type           EventType
	PayloadVersion int
	Payload        []byte
	OccurredAt     time.Time
	RecordedAt     time.Time
	Correlation    string
}

// Validate proves the record's technical shape. The type must be a shipped
// member — the emit guard: a reserved type fails validation here, so no
// shipped code path can emit one, and the database CHECK refuses the row as
// the second wall.
func (r EventRecord) Validate() error {
	if r.ID.IsZero() || r.Tenant.IsZero() {
		return fmt.Errorf("lifecyclemodel: event record is missing its identity")
	}
	// The per-object sequence is the log's own assigned, concurrency-
	// controlled concern: callers present the zero value and the store fills
	// it inside the append's transaction, so validation judges everything
	// except the number the store owns.
	if r.Seq < 0 {
		return fmt.Errorf("lifecyclemodel: an event sequence cannot be negative")
	}
	if !r.Type.Shipped() {
		return fmt.Errorf("lifecyclemodel: event record carries a type no shipped code path may emit")
	}
	if r.PayloadVersion < 1 {
		return fmt.Errorf("lifecyclemodel: event record is missing its payload version")
	}
	if len(r.Payload) == 0 || !json.Valid(r.Payload) {
		return fmt.Errorf("lifecyclemodel: event record carries no well-formed payload")
	}
	if r.OccurredAt.IsZero() || r.RecordedAt.IsZero() {
		return fmt.Errorf("lifecyclemodel: event record is missing its times")
	}
	return nil
}

// LineageRecord is one declared derivation edge: the derived object (and
// optionally a specific version), the input object with its binding mode —
// pinned to a version, or following the latest truth — the transform's
// technical kind and run identifier, and the validity window that closes
// edges on supersession while the history stays. Recording is the
// producer's duty; invalidation is the substrate's (research Part 13).
type LineageRecord struct {
	ID            LineageEdgeID
	Tenant        identity.TenantID
	DerivedObject objectstore.ObjectID
	// DerivedVersion optionally pins the edge to one version of the derived
	// artifact; zero means the artifact as a whole.
	DerivedVersion int
	InputObject    objectstore.ObjectID
	// InputVersion carries the pinned input version; zero under the latest
	// binding mode.
	InputVersion int
	BindingMode  BindingMode
	// TransformKind is the transform's technical vocabulary value; the shape
	// is checked here, the meaning belongs to the stage that registered it.
	TransformKind string
	TransformRun  string
	ValidFrom     time.Time
	// ValidTo closes the edge; the zero value means live.
	ValidTo time.Time
}

// Validate proves the record's technical shape, including the binding
// coupling the database CHECK enforces for the same row: a pinned edge
// names its input version, a latest edge forbids one.
func (r LineageRecord) Validate() error {
	if r.ID.IsZero() || r.Tenant.IsZero() || r.DerivedObject.IsZero() || r.InputObject.IsZero() {
		return fmt.Errorf("lifecyclemodel: lineage record is missing its identity")
	}
	if r.DerivedVersion < 0 {
		return fmt.Errorf("lifecyclemodel: lineage record carries an impossible derived version")
	}
	if !r.BindingMode.Valid() {
		return fmt.Errorf("lifecyclemodel: lineage record carries an unknown binding mode")
	}
	if r.BindingMode == BindingPinned && r.InputVersion < 1 {
		return fmt.Errorf("lifecyclemodel: a pinned edge names its input version")
	}
	if r.BindingMode == BindingLatest && r.InputVersion != 0 {
		return fmt.Errorf("lifecyclemodel: a latest edge forbids an input version")
	}
	if r.TransformKind == "" || r.TransformRun == "" {
		return fmt.Errorf("lifecyclemodel: lineage record names no transform kind or run")
	}
	if r.ValidFrom.IsZero() {
		return fmt.Errorf("lifecyclemodel: lineage record is missing its validity window's start")
	}
	if !r.ValidTo.IsZero() && r.ValidTo.Before(r.ValidFrom) {
		return fmt.Errorf("lifecyclemodel: lineage record closes before it opens")
	}
	return nil
}

// RecoveryRecord is one recovery run's record: the manifest class with its
// evidence document, the start, and — once the run ends — the finish and
// the outcome with its evidence reference. A running record has no finish;
// the terminal outcomes do. Every drill is recorded, because a backup that
// has never been restored is only a hope (research Part 12).
type RecoveryRecord struct {
	ID           RecoveryID
	ManifestKind ManifestKind
	Manifest     []byte
	StartedAt    time.Time
	// FinishedAt is set when the run ends; the zero value means running.
	FinishedAt  time.Time
	Outcome     RecoveryOutcome
	EvidenceRef string
}

// Validate proves the record's technical shape, including the outcome
// coupling the database CHECK enforces for the same row: a running record
// has no finish and no evidence, a terminal one carries both.
func (r RecoveryRecord) Validate() error {
	if r.ID.IsZero() {
		return fmt.Errorf("lifecyclemodel: recovery record is missing its identifier")
	}
	if !r.ManifestKind.Valid() {
		return fmt.Errorf("lifecyclemodel: recovery record carries an unknown manifest kind")
	}
	if len(r.Manifest) == 0 || !json.Valid(r.Manifest) {
		return fmt.Errorf("lifecyclemodel: recovery record carries no well-formed manifest")
	}
	if r.StartedAt.IsZero() {
		return fmt.Errorf("lifecyclemodel: recovery record is missing its start")
	}
	if !r.Outcome.Valid() {
		return fmt.Errorf("lifecyclemodel: recovery record carries an unknown outcome")
	}
	if r.Outcome == OutcomeRunning {
		if !r.FinishedAt.IsZero() || r.EvidenceRef != "" {
			return fmt.Errorf("lifecyclemodel: a running recovery record has no finish and no evidence")
		}
		return nil
	}
	if r.FinishedAt.IsZero() || r.EvidenceRef == "" {
		return fmt.Errorf("lifecyclemodel: a finished recovery record carries its finish and its evidence")
	}
	return nil
}
