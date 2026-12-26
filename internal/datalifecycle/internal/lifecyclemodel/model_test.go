package lifecyclemodel

import (
	"strings"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
)

// TestIdentifierRoundTrip proves the identifier surface: minting, the
// canonical string form, the parses and the refusals.
func TestIdentifierRoundTrip(t *testing.T) {
	event := NewEventID()
	if parsed, err := ParseEventID(event.String()); err != nil || parsed != event {
		t.Fatalf("event identifier round trip failed: %v %v", parsed, err)
	}
	policy := NewPolicyID()
	if parsed, err := ParsePolicyID(policy.String()); err != nil || parsed != policy {
		t.Fatalf("policy identifier round trip failed: %v %v", parsed, err)
	}
	edge := NewLineageEdgeID()
	if parsed, err := ParseLineageEdgeID(edge.String()); err != nil || parsed != edge {
		t.Fatalf("lineage edge identifier round trip failed: %v %v", parsed, err)
	}
	recovery := NewRecoveryID()
	if parsed, err := ParseRecoveryID(recovery.String()); err != nil || parsed != recovery {
		t.Fatalf("recovery identifier round trip failed: %v %v", parsed, err)
	}
	record := NewLifecycleRecordID()
	if parsed, err := ParseLifecycleRecordID(record.String()); err != nil || parsed != record {
		t.Fatalf("lifecycle record identifier round trip failed: %v %v", parsed, err)
	}
	if seed, err := ParsePolicyID("0193d2c6-0000-7000-8000-000000000007"); err != nil || seed.IsZero() {
		t.Fatalf("the fixed seed policy identifier must parse: %v %v", seed, err)
	}
	for _, malformed := range []string{"not-a-uuid", "", "0193d2c6-0000-7000-8000-00000000000"} {
		if _, err := ParseEventID(malformed); err == nil {
			t.Fatalf("a malformed identifier must be refused, not guessed: %q", malformed)
		}
	}
	var zeroEvent EventID
	var zeroPolicy PolicyID
	var zeroEdge LineageEdgeID
	var zeroRecovery RecoveryID
	var zeroRecord LifecycleRecordID
	if !zeroEvent.IsZero() || !zeroPolicy.IsZero() || !zeroEdge.IsZero() ||
		!zeroRecovery.IsZero() || !zeroRecord.IsZero() {
		t.Fatal("the zero identifiers must report zero")
	}
}

// TestEventVocabularyFreeze proves the event vocabulary's law: all
// twenty-five members are valid, only the seventeen shipped ones are
// shippable, and the freeze proof surface carries exactly the shipped set
// in its declared order.
func TestEventVocabularyFreeze(t *testing.T) {
	shipped := ShippedEventTypes()
	if len(shipped) != 17 {
		t.Fatalf("the freeze proof surface must carry seventeen types, got %d", len(shipped))
	}
	want := []EventType{
		EventObjectCommitted, EventObjectVersionAdded, EventObjectStateChanged,
		EventObjectExpired, EventObjectArchived, EventObjectRestored,
		EventObjectQuarantined, EventObjectRepaired, EventAttachmentBound,
		EventAttachmentUnbound, EventLineageRecorded, EventDerivationInvalidated,
		EventIntegrityVerified, EventIntegrityFailed, EventPolicyActivated,
		EventObjectPresignIssued, EventQuotaExceeded,
	}
	for i, eventType := range shipped {
		if eventType != want[i] {
			t.Fatalf("the freeze proof surface must keep its declared order: %s at %d", eventType, i)
		}
		if !eventType.Valid() || !eventType.Shipped() {
			t.Fatalf("a shipped type must be a shippable member: %s", eventType)
		}
	}
	reserved := []EventType{
		EventObjectPurgeRequested, EventObjectPurged, EventSubjectErasureRequested,
		EventErasurePropagationCompleted, EventErasurePropagationFailed,
		EventDerivationRecomputed, EventLegalHoldApplied, EventLegalHoldReleased,
	}
	for _, eventType := range reserved {
		if !eventType.Valid() {
			t.Fatalf("a reserved type is a vocabulary member: %s", eventType)
		}
		if eventType.Shipped() {
			t.Fatalf("a reserved type must not be shippable: %s", eventType)
		}
	}
	if EventType("object.deleted").Valid() {
		t.Fatal("an invented type must not be a vocabulary member")
	}
}

// TestVocabulariesAcceptMembersAndRefuseOthers proves the closed
// vocabularies' membership.
func TestVocabulariesAcceptMembersAndRefuseOthers(t *testing.T) {
	if !(TriggerPolicy.Valid() && TriggerOperator.Valid() && TriggerIntegrity.Valid()) {
		t.Fatal("the trigger kinds must be members")
	}
	if !(BindingPinned.Valid() && BindingLatest.Valid()) {
		t.Fatal("the binding modes must be members")
	}
	if !(ManifestBackup.Valid() && ManifestRestore.Valid() && ManifestDrill.Valid()) {
		t.Fatal("the manifest kinds must be members")
	}
	if !(PolicyDraft.Valid() && PolicyActive.Valid() && PolicyDeprecated.Valid()) {
		t.Fatal("the policy states must be members")
	}
	if !(AppliesSystem.Valid() && AppliesTenant.Valid() && AppliesKind.Valid() &&
		AppliesAnchorRole.Valid() && AppliesObject.Valid()) {
		t.Fatal("the applies shapes must be members")
	}
	if !(OutcomeRunning.Valid() && OutcomeSucceeded.Valid() && OutcomeFailed.Valid()) {
		t.Fatal("the recovery outcomes must be members")
	}
	if OutcomeRunning.Terminal() || !OutcomeSucceeded.Terminal() || !OutcomeFailed.Terminal() {
		t.Fatal("only the terminal outcomes are terminal")
	}
	for _, invented := range []string{"cleanup", "snap", "system-wide"} {
		if TriggerKind(invented).Valid() || BindingMode(invented).Valid() ||
			ManifestKind(invented).Valid() || PolicyState(invented).Valid() ||
			PolicyAppliesShape(invented).Valid() || RecoveryOutcome(invented).Valid() {
			t.Fatalf("an invented value must not be a member: %q", invented)
		}
	}
}

// validPolicy builds one complete, valid policy version for the shape
// probes.
func validPolicy() PolicyRecord {
	return PolicyRecord{
		PolicyID:      NewPolicyID(),
		Version:       1,
		AppliesShape:  AppliesSystem,
		Document:      []byte(`{"v":1}`),
		EffectiveFrom: time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC),
		State:         PolicyActive,
		CreatedBy:     identity.NewPrincipalID(),
		CreatedAt:     time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC),
	}
}

// TestPolicyRecordValidate proves the policy record's shape rules: the
// scope coupling per shape, the document's well-formedness, the window's
// order and the identity's presence.
func TestPolicyRecordValidate(t *testing.T) {
	if err := validPolicy().Validate(); err != nil {
		t.Fatalf("a complete policy record must validate: %v", err)
	}
	tenant := validPolicy()
	tenant.AppliesShape = AppliesTenant
	tenant.AppliesTenant = identity.PlatformTenantID
	if err := tenant.Validate(); err != nil {
		t.Fatalf("the tenant shape must validate with its tenant: %v", err)
	}
	scoped := validPolicy()
	scoped.AppliesShape = AppliesKind
	scoped.AppliesValue = "fixture.note"
	if err := scoped.Validate(); err != nil {
		t.Fatalf("the kind shape must validate with its value: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(rec *PolicyRecord)
	}{
		{"missing identity", func(rec *PolicyRecord) { rec.PolicyID = PolicyID{} }},
		{"zero version", func(rec *PolicyRecord) { rec.Version = 0 }},
		{"unknown shape", func(rec *PolicyRecord) { rec.AppliesShape = PolicyAppliesShape("global") }},
		{"system carrying a tenant", func(rec *PolicyRecord) { rec.AppliesTenant = identity.PlatformTenantID }},
		{"tenant shape without its tenant", func(rec *PolicyRecord) {
			rec.AppliesShape = AppliesTenant
		}},
		{"kind shape without its value", func(rec *PolicyRecord) { rec.AppliesShape = AppliesKind }},
		{"kind shape carrying a tenant", func(rec *PolicyRecord) {
			rec.AppliesShape = AppliesKind
			rec.AppliesValue = "fixture.note"
			rec.AppliesTenant = identity.PlatformTenantID
		}},
		{"empty document", func(rec *PolicyRecord) { rec.Document = nil }},
		{"malformed document", func(rec *PolicyRecord) { rec.Document = []byte(`{"v"`) }},
		{"missing window start", func(rec *PolicyRecord) { rec.EffectiveFrom = time.Time{} }},
		{"window closing before it opens", func(rec *PolicyRecord) {
			rec.EffectiveTo = rec.EffectiveFrom.Add(-time.Minute)
		}},
		{"unknown state", func(rec *PolicyRecord) { rec.State = PolicyState("retired") }},
		{"missing creator", func(rec *PolicyRecord) { rec.CreatedBy = identity.PrincipalID{} }},
	}
	for _, tc := range cases {
		rec := validPolicy()
		tc.mutate(&rec)
		if err := rec.Validate(); err == nil {
			t.Fatalf("%s: the malformed record must be refused", tc.name)
		} else if !strings.Contains(err.Error(), "lifecyclemodel") {
			t.Fatalf("%s: the refusal must be the model's own: %v", tc.name, err)
		}
	}
}

// validRecord builds one complete, valid policy-triggered transition
// record for the shape probes.
func validRecord() LifecycleRecord {
	policy := NewPolicyID()
	return LifecycleRecord{
		ID:            NewLifecycleRecordID(),
		Tenant:        identity.PlatformTenantID,
		Object:        objectstore.NewObjectID(),
		State:         objectstore.ObjectActive,
		EnteredAt:     time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC),
		TriggerKind:   TriggerPolicy,
		TriggerRef:    policy.String(),
		TriggerRule:   "inactivity-timer",
		PolicyRef:     policy,
		PolicyVersion: 1,
	}
}

// TestLifecycleRecordValidate proves the transition record's shape rules,
// with the trigger coupling both ways and the reserved states' refusal.
func TestLifecycleRecordValidate(t *testing.T) {
	if err := validRecord().Validate(); err != nil {
		t.Fatalf("a complete record must validate: %v", err)
	}
	operator := validRecord()
	operator.TriggerKind = TriggerOperator
	operator.TriggerRef = identity.NewPrincipalID().String()
	operator.TriggerRule = ""
	operator.PolicyRef = PolicyID{}
	operator.PolicyVersion = 0
	if err := operator.Validate(); err != nil {
		t.Fatalf("an operator trigger must validate without its policy facts: %v", err)
	}
	integrity := validRecord()
	integrity.TriggerKind = TriggerIntegrity
	integrity.TriggerRef = "check-1"
	integrity.TriggerRule = ""
	integrity.PolicyRef = PolicyID{}
	integrity.PolicyVersion = 0
	if err := integrity.Validate(); err != nil {
		t.Fatalf("an integrity trigger must validate without its policy facts: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(rec *LifecycleRecord)
	}{
		{"missing identity", func(rec *LifecycleRecord) { rec.ID = LifecycleRecordID{} }},
		{"missing tenant", func(rec *LifecycleRecord) { rec.Tenant = identity.TenantID{} }},
		{"missing object", func(rec *LifecycleRecord) { rec.Object = objectstore.ObjectID{} }},
		{"reserved state", func(rec *LifecycleRecord) { rec.State = objectstore.ObjectState("purge_pending") }},
		{"invented state", func(rec *LifecycleRecord) { rec.State = objectstore.ObjectState("frozen") }},
		{"missing entry time", func(rec *LifecycleRecord) { rec.EnteredAt = time.Time{} }},
		{"unknown trigger", func(rec *LifecycleRecord) { rec.TriggerKind = TriggerKind("scheduler") }},
		{"missing trigger source", func(rec *LifecycleRecord) { rec.TriggerRef = "" }},
		{"policy trigger without its rule", func(rec *LifecycleRecord) { rec.TriggerRule = "" }},
		{"policy trigger without its policy", func(rec *LifecycleRecord) { rec.PolicyRef = PolicyID{} }},
		{"policy trigger without its version", func(rec *LifecycleRecord) { rec.PolicyVersion = 0 }},
		{"operator trigger carrying a rule", func(rec *LifecycleRecord) {
			rec.TriggerKind = TriggerOperator
			rec.TriggerRule = ""
			rec.PolicyRef = PolicyID{}
			rec.PolicyVersion = 0
			rec.TriggerRule = "inactivity-timer"
		}},
		{"operator trigger carrying a policy", func(rec *LifecycleRecord) {
			rec.TriggerKind = TriggerOperator
			rec.TriggerRule = ""
			rec.PolicyVersion = 0
		}},
	}
	for _, tc := range cases {
		rec := validRecord()
		tc.mutate(&rec)
		if err := rec.Validate(); err == nil {
			t.Fatalf("%s: the malformed record must be refused", tc.name)
		}
	}
}

// validEvent builds one complete, valid event record for the shape probes.
func validEvent() EventRecord {
	return EventRecord{
		ID:             NewEventID(),
		Tenant:         identity.PlatformTenantID,
		Object:         objectstore.NewObjectID(),
		Seq:            1,
		Type:           EventObjectCommitted,
		PayloadVersion: 1,
		Payload:        []byte(`{"v":1}`),
		OccurredAt:     time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC),
		RecordedAt:     time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC),
	}
}

// TestEventRecordValidate proves the event record's shape rules, with the
// emit guard front and centre: a reserved type fails validation, so no
// shipped code path can emit one.
func TestEventRecordValidate(t *testing.T) {
	if err := validEvent().Validate(); err != nil {
		t.Fatalf("a complete event must validate: %v", err)
	}
	tenantLevel := validEvent()
	tenantLevel.Object = objectstore.ObjectID{}
	if err := tenantLevel.Validate(); err != nil {
		t.Fatalf("a tenant-level event must validate on the single sequence value: %v", err)
	}
	// The assignment presentation: the zero sequence is the caller asking
	// the store to assign the next number inside the append's own
	// transaction — a well-formed shape, not a malformed one.
	assignment := validEvent()
	assignment.Seq = 0
	if err := assignment.Validate(); err != nil {
		t.Fatalf("the zero sequence is the store-assigns presentation and must validate: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(rec *EventRecord)
	}{
		{"missing identity", func(rec *EventRecord) { rec.ID = EventID{} }},
		{"missing tenant", func(rec *EventRecord) { rec.Tenant = identity.TenantID{} }},
		{"reserved type", func(rec *EventRecord) { rec.Type = EventObjectPurged }},
		{"reserved erasure type", func(rec *EventRecord) { rec.Type = EventSubjectErasureRequested }},
		{"reserved recompute type", func(rec *EventRecord) { rec.Type = EventDerivationRecomputed }},
		{"invented type", func(rec *EventRecord) { rec.Type = EventType("object.deleted") }},
		{"negative sequence", func(rec *EventRecord) { rec.Seq = -1 }},
		{"missing payload version", func(rec *EventRecord) { rec.PayloadVersion = 0 }},
		{"empty payload", func(rec *EventRecord) { rec.Payload = nil }},
		{"malformed payload", func(rec *EventRecord) { rec.Payload = []byte(`{"v`) }},
		{"missing occurred time", func(rec *EventRecord) { rec.OccurredAt = time.Time{} }},
		{"missing recorded time", func(rec *EventRecord) { rec.RecordedAt = time.Time{} }},
	}
	for _, tc := range cases {
		rec := validEvent()
		tc.mutate(&rec)
		if err := rec.Validate(); err == nil {
			t.Fatalf("%s: the malformed event must be refused", tc.name)
		}
	}
}

// validEdge builds one complete, valid pinned lineage edge for the shape
// probes.
func validEdge() LineageRecord {
	return LineageRecord{
		ID:            NewLineageEdgeID(),
		Tenant:        identity.PlatformTenantID,
		DerivedObject: objectstore.NewObjectID(),
		InputObject:   objectstore.NewObjectID(),
		InputVersion:  2,
		BindingMode:   BindingPinned,
		TransformKind: "fixture.embed",
		TransformRun:  "run-1",
		ValidFrom:     time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC),
	}
}

// TestLineageRecordValidate proves the lineage record's shape rules, with
// the binding coupling both ways.
func TestLineageRecordValidate(t *testing.T) {
	if err := validEdge().Validate(); err != nil {
		t.Fatalf("a complete pinned edge must validate: %v", err)
	}
	latest := validEdge()
	latest.BindingMode = BindingLatest
	latest.InputVersion = 0
	if err := latest.Validate(); err != nil {
		t.Fatalf("a latest edge must validate without its input version: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(rec *LineageRecord)
	}{
		{"missing identity", func(rec *LineageRecord) { rec.ID = LineageEdgeID{} }},
		{"missing tenant", func(rec *LineageRecord) { rec.Tenant = identity.TenantID{} }},
		{"missing derived object", func(rec *LineageRecord) { rec.DerivedObject = objectstore.ObjectID{} }},
		{"negative derived version", func(rec *LineageRecord) { rec.DerivedVersion = -1 }},
		{"missing input object", func(rec *LineageRecord) { rec.InputObject = objectstore.ObjectID{} }},
		{"unknown binding mode", func(rec *LineageRecord) { rec.BindingMode = BindingMode("floating") }},
		{"pinned without its input version", func(rec *LineageRecord) { rec.InputVersion = 0 }},
		{"latest with an input version", func(rec *LineageRecord) {
			rec.BindingMode = BindingLatest
			rec.InputVersion = 0
			rec.InputVersion = 2
		}},
		{"missing transform kind", func(rec *LineageRecord) { rec.TransformKind = "" }},
		{"missing transform run", func(rec *LineageRecord) { rec.TransformRun = "" }},
		{"missing validity start", func(rec *LineageRecord) { rec.ValidFrom = time.Time{} }},
		{"closing before it opens", func(rec *LineageRecord) {
			rec.ValidTo = rec.ValidFrom.Add(-time.Minute)
		}},
	}
	for _, tc := range cases {
		rec := validEdge()
		tc.mutate(&rec)
		if err := rec.Validate(); err == nil {
			t.Fatalf("%s: the malformed edge must be refused", tc.name)
		}
	}
}

// validRecovery builds one complete, valid running recovery record for the
// shape probes.
func validRecovery() RecoveryRecord {
	return RecoveryRecord{
		ID:           NewRecoveryID(),
		ManifestKind: ManifestDrill,
		Manifest:     []byte(`{"v":1,"sample":3}`),
		StartedAt:    time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC),
		Outcome:      OutcomeRunning,
	}
}

// TestRecoveryRecordValidate proves the recovery record's shape rules, with
// the outcome coupling both ways.
func TestRecoveryRecordValidate(t *testing.T) {
	if err := validRecovery().Validate(); err != nil {
		t.Fatalf("a complete running record must validate: %v", err)
	}
	finished := validRecovery()
	finished.Outcome = OutcomeFailed
	finished.FinishedAt = finished.StartedAt.Add(time.Hour)
	finished.EvidenceRef = "drill-log://run-1"
	if err := finished.Validate(); err != nil {
		t.Fatalf("a finished record must validate with its evidence: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(rec *RecoveryRecord)
	}{
		{"missing identity", func(rec *RecoveryRecord) { rec.ID = RecoveryID{} }},
		{"unknown manifest kind", func(rec *RecoveryRecord) { rec.ManifestKind = ManifestKind("archive") }},
		{"empty manifest", func(rec *RecoveryRecord) { rec.Manifest = nil }},
		{"malformed manifest", func(rec *RecoveryRecord) { rec.Manifest = []byte(`{"v`) }},
		{"missing start", func(rec *RecoveryRecord) { rec.StartedAt = time.Time{} }},
		{"unknown outcome", func(rec *RecoveryRecord) { rec.Outcome = RecoveryOutcome("cancelled") }},
		{"running with a finish", func(rec *RecoveryRecord) {
			rec.FinishedAt = rec.StartedAt.Add(time.Minute)
		}},
		{"running with evidence", func(rec *RecoveryRecord) { rec.EvidenceRef = "drill-log://early" }},
		{"terminal without a finish", func(rec *RecoveryRecord) { rec.Outcome = OutcomeSucceeded }},
		{"terminal without evidence", func(rec *RecoveryRecord) {
			rec.Outcome = OutcomeSucceeded
			rec.FinishedAt = rec.StartedAt.Add(time.Minute)
		}},
	}
	for _, tc := range cases {
		rec := validRecovery()
		tc.mutate(&rec)
		if err := rec.Validate(); err == nil {
			t.Fatalf("%s: the malformed recovery record must be refused", tc.name)
		}
	}
}
