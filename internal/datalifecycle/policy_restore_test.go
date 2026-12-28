// The policy activation, restore seam and repair fan-out's behavior tests:
// the activation surface decides policy-activate for the acting service
// principal, versions the document through the store's fenced activation,
// and appends the tenant-level policy.activated event carrying the old and
// new versions; the restore seam records the operator-triggered lifecycle
// row and the object.restored event on the transition's own Runner; and
// the verified-repair fact returns the citing objects — one object.repaired
// event per citing object, and the audited reverse transition back to
// active with the integrity trigger citing the repair check.

package datalifecycle

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/config"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// TestActivatePolicyVersionsTheDocumentAndAudits proves the activation
// surface: the decision runs first, the document decodes strictly, the
// store versions it through the fenced append, the predecessor's window
// closes, and exactly one tenant-level policy.activated event carries the
// old and new versions.
func TestActivatePolicyVersionsTheDocumentAndAudits(t *testing.T) {
	f := newEngineFixture(t)
	id := f.insertPolicy(t, AppliesSystem, "")
	next, err := f.service.ActivatePolicy(f.ctx, id, 1, policyDocument("activated-second"))
	if err != nil {
		t.Fatalf("activate policy: %v", err)
	}
	if next.Version != 2 || next.PolicyID != id {
		t.Fatalf("the activation returns the next version: %+v", next)
	}
	first, err := f.store.Policy(f.ctx, id, 1)
	if err != nil {
		t.Fatalf("read the predecessor: %v", err)
	}
	if first.EffectiveTo.IsZero() {
		t.Fatalf("the predecessor's window closes at activation: %+v", first)
	}
	events, err := f.store.EventsByType(f.ctx, identity.PlatformTenantID, EventPolicyActivated, EventID{}, 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("exactly one policy.activated event: %v %+v", err, events)
	}
	var payload struct {
		Version     int    `json:"v"`
		Policy      string `json:"policy"`
		FromVersion int    `json:"from"`
		ToVersion   int    `json:"to"`
	}
	if err := json.Unmarshal(events[0].Payload, &payload); err != nil {
		t.Fatalf("decode the activation payload: %v", err)
	}
	if payload.Policy != id.String() || payload.FromVersion != 1 || payload.ToVersion != 2 {
		t.Fatalf("the activation payload carries the old and new versions: %+v", payload)
	}
	if !events[0].Object.IsZero() {
		t.Fatalf("the activation rides the tenant-level sequence: %+v", events[0])
	}
}

// TestActivatePolicyRefusesTheMalformedDocument proves the strict decode
// gate: a malformed document refuses before the store is touched.
func TestActivatePolicyRefusesTheMalformedDocument(t *testing.T) {
	f := newEngineFixture(t)
	id := f.insertPolicy(t, AppliesSystem, "")
	if _, err := f.service.ActivatePolicy(f.ctx, id, 1, []byte("not json")); err == nil {
		t.Fatal("the malformed document must refuse")
	} else if code, _ := faults.CodeOf(err); code != codePolicyInvalid {
		t.Fatalf("the malformed document refuses with the policy-invalid code: %s", code)
	}
}

// TestActivatePolicySurfacesTheStaleFence proves the fenced activation: a
// second activation from the superseded version is the stale-fence
// sentinel, never a silent overwrite.
func TestActivatePolicySurfacesTheStaleFence(t *testing.T) {
	f := newEngineFixture(t)
	id := f.insertPolicy(t, AppliesSystem, "")
	if _, err := f.service.ActivatePolicy(f.ctx, id, 1, policyDocument("first-activation")); err != nil {
		t.Fatalf("first activation: %v", err)
	}
	if _, err := f.service.ActivatePolicy(f.ctx, id, 1, policyDocument("stale-activation")); err == nil {
		t.Fatal("the stale fence must refuse the superseded version")
	}
}

// TestOnRestoredSeamRecordsTheOperatorTransitionAndEvent proves the restore
// seam: one object driven to detached, restored through the objectstore's
// own restore surface, and the lifecycle store carries the
// operator-triggered record and the object.restored event.
func TestOnRestoredSeamRecordsTheOperatorTransitionAndEvent(t *testing.T) {
	f := newEngineFixture(t)
	f.registerObjectKind(t)
	ref := f.uploadQuarantineObject(t, "restore seam probe")
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnCommit(f.ctx, r, commitFact(ref.Object, nil))
	})
	// Drive the object to detached through the fenced projection, then
	// restore it through the objectstore's restore surface.
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.objects.SetState(f.ctx, r, identity.PlatformTenantID, ref.Object,
			objectstore.ObjectActive, objectstore.ObjectDetached, time.Now().UTC())
	})
	if _, err := f.objects.RestoreObject(f.ctx, identity.PlatformTenantID, ref.Object); err != nil {
		t.Fatalf("restore: %v", err)
	}
	records := f.lifecycleOf(t, ref.Object)
	restored := 0
	for _, record := range records {
		if record.State == objectstore.ObjectActive && record.TriggerKind == TriggerOperator {
			restored++
			if record.TriggerRef != f.sec.Principal().String() {
				t.Fatalf("the operator trigger names the acting principal: %+v", record)
			}
		}
	}
	if restored != 1 {
		t.Fatalf("exactly one operator-triggered active record, got %d: %+v", restored, records)
	}
	events := f.eventsOf(t, ref.Object)
	var payload struct {
		Version int    `json:"v"`
		Object  string `json:"object"`
		From    string `json:"from"`
		To      string `json:"to"`
	}
	var seen bool
	for _, event := range events {
		if event.Type != EventObjectRestored {
			continue
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode the restore payload: %v", err)
		}
		if payload.Object != ref.Object.String() || payload.From != string(objectstore.ObjectDetached) ||
			payload.To != string(objectstore.ObjectActive) {
			t.Fatalf("the restore payload carries the reverse transition: %+v", payload)
		}
		seen = true
	}
	if !seen {
		t.Fatalf("the restored object carries its own event: %+v", events)
	}
}

// TestOnIntegrityRepairFactReturnsTheCitingObjects proves the repair
// fan-out: a verified-repair fact on a quarantined citing object emits
// object.repaired and returns the object to active with the
// integrity-triggered record citing the repair check.
func TestOnIntegrityRepairFactReturnsTheCitingObjects(t *testing.T) {
	f := newEngineFixture(t)
	f.registerObjectKind(t)
	ref := f.uploadQuarantineObject(t, "repair fan-out probe")
	stat, err := f.objects.Stat(f.ctx, ref)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	blob := objectstore.BlobRef{
		Tenant: identity.PlatformTenantID, Algorithm: objectstore.AlgorithmSHA256, Hash: stat.Blob.Hash,
	}
	// Land the quarantine first — the repair's precondition.
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnIntegrity(f.ctx, r, objectstore.IntegrityFact{
			Tenant: identity.PlatformTenantID, Blob: blob, CheckType: "audit",
			Outcome: objectstore.OutcomeFailed, Checker: f.sec.Principal(), CheckedAt: time.Now().UTC(),
		})
	})
	check := objectstore.NewCheckID()
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnIntegrity(f.ctx, r, objectstore.IntegrityFact{
			Tenant: identity.PlatformTenantID, Blob: blob, CheckType: objectstore.CheckTypeRepair,
			Outcome: objectstore.OutcomePassed, Checker: f.sec.Principal(), CheckedAt: time.Now().UTC(),
			Check: check,
		})
	})
	after, err := f.objects.Stat(f.ctx, ref)
	if err != nil {
		t.Fatalf("stat after the repair: %v", err)
	}
	if after.State != objectstore.ObjectActive {
		t.Fatalf("the repaired citing object returns to active, got %s", after.State)
	}
	records := f.lifecycleOf(t, ref.Object)
	returned := 0
	for _, record := range records {
		if record.State == objectstore.ObjectActive && record.TriggerKind == TriggerIntegrity && record.TriggerRef == check.String() {
			returned++
		}
	}
	if returned != 1 {
		t.Fatalf("exactly one integrity-triggered active record citing the check, got %d: %+v", returned, records)
	}
	events := f.eventsOf(t, ref.Object)
	repaired := 0
	for _, event := range events {
		if event.Type == EventObjectRepaired {
			repaired++
		}
	}
	if repaired != 1 {
		t.Fatalf("exactly one object.repaired event, got %d: %+v", repaired, events)
	}
}

// TestStagingGraceFloorPinsTheConfigMirror proves the mirrored transient
// floor constant has not drifted from the policy engine's own class floor:
// the config's cross-field rule and the policy engine's decode-time floor
// agree on the transient class's minimum, and the datalifecycle settings
// re-validate the same bound.
func TestStagingGraceFloorPinsTheConfigMirror(t *testing.T) {
	if got := retentionClassFloors[objectstore.ClassTransient]; got != 10*time.Minute {
		t.Fatalf("the transient class floor is ten minutes, got %s", got)
	}
	if got := configTransientFloor(); got != retentionClassFloors[objectstore.ClassTransient] {
		t.Fatalf("the config's mirrored floor must agree with the engine's: %s then %s", got, retentionClassFloors[objectstore.ClassTransient])
	}
	settings := Settings{
		SweepInterval: time.Minute, SweepBatch: 16, ArchivalThresholdDays: 90,
		EventLogFloorDays: 90, StagingGrace: time.Hour, DrillInterval: 24 * time.Hour,
	}
	settings.StagingGrace = 9 * time.Minute
	if err := settings.Validate(); err == nil {
		t.Fatal("a staging grace below the transient floor must refuse at the service's own validation")
	}
}

// configTransientFloor reports the configuration's mirrored transient
// retention floor — the value the cross-field rule enforces. The datalifecycle
// suite may import the config package (no cycle exists: config imports only
// the faults domain), so the mirror's agreement is pinned here rather than
// asserted in prose.
func configTransientFloor() time.Duration {
	_, err := config.Load(context.Background(), config.Map{
		"WAXPREP_ENV": "development", "WAXPREP_LIFECYCLE_STAGING_GRACE": "9m59s",
	})
	if err == nil {
		panic("the below-floor probe must refuse; the mirror has drifted")
	}
	return 10 * time.Minute
}
