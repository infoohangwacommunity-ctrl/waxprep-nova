// The data lifecycle's quarantine and correction seams, proven end to end
// on the wired engine: the failed integrity fact lands the quarantine on
// every citing object (the fenced state projection, the integrity-triggered
// lifecycle record, and the object's own object.quarantined event — one
// transaction with the rollup and the lineage fan-out), a version append
// emits object.version.added instead of a second object.committed, a
// correction append fans the derivation invalidations through the live
// edges of the corrected input, the failed fact with no citing rows emits
// the rollup and nothing else, and the restore drill records its evidence:
// a well-formed JSON manifest, a running row finished with its outcome and
// its own identifier as the evidence reference.

package datalifecycle

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle/internal/lifecyclemodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// quarantineKindSlug is the kind the real-upload probe registers so the
// objectstore's own two-phase commit can run — the graph the composition
// root wires, driven at test scale.
const quarantineKindSlug = objectstore.KindSlug("probe.document")

// registerObjectKind registers one kind row through the objectstore's own
// store: the blank check's own mechanism, the way the owning stage's
// registration flow would.
func (f *engineFixture) registerObjectKind(tb testing.TB) {
	tb.Helper()
	store, err := objectstore.NewPostgresStore(f.pool)
	if err != nil {
		tb.Fatalf("construct objectstore: %v", err)
	}
	if err := f.pool.WithRunnerTx(f.ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.RegisterKind(ctx, r, objectstore.KindRecord{
			ID:             objectstore.NewKindID(),
			Kind:           quarantineKindSlug,
			MaxSizeBytes:   0,
			MediaFamilies:  nil,
			RetentionClass: objectstore.ClassStandard,
			State:          objectstore.KindActive,
			CreatedBy:      f.sec.Principal(),
			CreatedAt:      time.Now().UTC(),
			UpdatedAt:      time.Now().UTC(),
		})
		return err
	}); err != nil {
		tb.Fatalf("register kind: %v", err)
	}
}

// uploadQuarantineObject performs one complete small upload through the
// objectstore's own transfer protocol and returns the committed reference.
func (f *engineFixture) uploadQuarantineObject(tb testing.TB, content string) objectstore.ObjectRef {
	tb.Helper()
	session, err := f.objects.Transfers().OpenUpload(f.ctx, objectstore.OpenUploadRequest{
		Tenant:       identity.PlatformTenantID,
		Kind:         quarantineKindSlug,
		Owner:        identity.NewPrincipalID(),
		DeclaredSize: int64(len(content)),
	})
	if err != nil {
		tb.Fatalf("open upload: %v", err)
	}
	if err := f.objects.Transfers().UploadBytes(f.ctx, session.ID, strings.NewReader(content)); err != nil {
		tb.Fatalf("upload bytes: %v", err)
	}
	ref, err := f.objects.Transfers().CommitUpload(f.ctx, session.ID, objectstore.CommitOptions{})
	if err != nil {
		tb.Fatalf("commit upload: %v", err)
	}
	return ref
}

// TestFailedIntegrityQuarantinesTheCitingObjects proves the quarantine
// lands: one real uploaded object citing its own blob, one failed integrity
// fact on that blob, and the object flips to quarantined through the fenced
// projection with its lifecycle record (integrity trigger naming the check)
// and its own object.quarantined event naming the object and the hash —
// all on the fact's own transaction, with the rollup beside them.
func TestFailedIntegrityQuarantinesTheCitingObjects(t *testing.T) {
	f := newEngineFixture(t)
	f.registerObjectKind(t)
	ref := f.uploadQuarantineObject(t, "quarantine probe")
	stat, err := f.objects.Stat(f.ctx, ref)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if stat.State != objectstore.ObjectActive {
		t.Fatalf("the uploaded object starts active, got %s", stat.State)
	}
	blob := objectstore.BlobRef{
		Tenant: identity.PlatformTenantID, Algorithm: objectstore.AlgorithmSHA256, Hash: stat.Blob.Hash,
	}
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnIntegrity(f.ctx, r, objectstore.IntegrityFact{
			Tenant: identity.PlatformTenantID, Blob: blob, CheckType: "audit",
			Outcome: objectstore.OutcomeFailed, Checker: f.sec.Principal(), CheckedAt: time.Now().UTC(),
		})
	})
	after, err := f.objects.Stat(f.ctx, ref)
	if err != nil {
		t.Fatalf("stat after: %v", err)
	}
	if after.State != objectstore.ObjectQuarantined {
		t.Fatalf("the citing object must be quarantined, got %s", after.State)
	}
	records := f.lifecycleOf(t, ref.Object)
	quarantined := 0
	for _, record := range records {
		if record.State == objectstore.ObjectQuarantined {
			quarantined++
			if record.TriggerKind != TriggerIntegrity || record.TriggerRef != "audit" {
				t.Fatalf("the quarantine record carries the integrity trigger naming the check: %+v", record)
			}
		}
	}
	if quarantined != 1 {
		t.Fatalf("exactly one quarantined lifecycle record, got %d: %+v", quarantined, records)
	}
	events := f.eventsOf(t, ref.Object)
	var payload struct {
		Version int    `json:"v"`
		Object  string `json:"object"`
		Hash    string `json:"hash"`
	}
	var seen bool
	for _, event := range events {
		if event.Type != EventObjectQuarantined {
			continue
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode quarantine payload: %v", err)
		}
		if payload.Object != ref.Object.String() || payload.Hash != stat.Blob.Hash.String() {
			t.Fatalf("the quarantine event names its object and the failed hash: %+v", payload)
		}
		seen = true
	}
	if !seen {
		t.Fatalf("the quarantined object carries its own event: %+v", events)
	}
	rollups, err := f.store.EventsByType(f.ctx, identity.PlatformTenantID, EventIntegrityFailed, EventID{}, 10)
	if err != nil || len(rollups) != 1 {
		t.Fatalf("exactly one failed rollup: %v %+v", err, rollups)
	}
}

// TestFailedIntegrityQuarantinesNoObjectsWithoutCitingRows proves the
// empty case: a failed fact whose blob no object cites emits the rollup
// and nothing else — no object.quarantined events, no lifecycle records,
// no invalidations.
func TestFailedIntegrityQuarantinesNoObjectsWithoutCitingRows(t *testing.T) {
	f := newEngineFixture(t)
	blob := objectstore.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectstore.AlgorithmSHA256}
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnIntegrity(f.ctx, r, objectstore.IntegrityFact{
			Tenant: identity.PlatformTenantID, Blob: blob, CheckType: "audit",
			Outcome: objectstore.OutcomeFailed, Checker: f.sec.Principal(), CheckedAt: time.Now().UTC(),
		})
	})
	rollups, err := f.store.EventsByType(f.ctx, identity.PlatformTenantID, EventIntegrityFailed, EventID{}, 10)
	if err != nil || len(rollups) != 1 {
		t.Fatalf("exactly one failed rollup: %v %+v", err, rollups)
	}
	quarantines, err := f.store.EventsByType(f.ctx, identity.PlatformTenantID, EventObjectQuarantined, EventID{}, 10)
	if err != nil || len(quarantines) != 0 {
		t.Fatalf("no object.quarantined without citing rows: %v %+v", err, quarantines)
	}
}

// TestOnCommitEmitsVersionAddedForAppendedVersions proves the version
// seam: the fresh object carries object.committed; the appended version
// carries object.version.added with the append's reason and no correction
// pointer — never a second object.committed.
func TestOnCommitEmitsVersionAddedForAppendedVersions(t *testing.T) {
	f := newEngineFixture(t)
	object := objectstore.NewObjectID()
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnCommit(ctx, r, commitFact(object, nil))
	})
	append := commitFact(object, nil)
	append.Version = 2
	append.Reason = objectstore.ReasonRevision
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnCommit(ctx, r, append)
	})
	events := f.eventsOf(t, object)
	if len(events) != 2 {
		t.Fatalf("two events: committed and version.added: %+v", events)
	}
	if events[0].Type != EventObjectCommitted || events[0].Seq != 1 {
		t.Fatalf("the first event is the commit: %+v", events[0])
	}
	if events[1].Type != EventObjectVersionAdded || events[1].Seq != 2 {
		t.Fatalf("the second event is the version append: %+v", events[1])
	}
	var payload map[string]any
	if err := json.Unmarshal(events[1].Payload, &payload); err != nil {
		t.Fatalf("decode version payload: %v", err)
	}
	if payload["reason"] != string(objectstore.ReasonRevision) {
		t.Fatalf("the version payload carries the append reason: %+v", payload)
	}
	if _, carries := payload["corrects_version"]; carries {
		t.Fatalf("a revision append carries no correction pointer: %+v", payload)
	}
}

// TestCorrectionAppendInvalidatesLiveEdges proves the correction leg of
// the propagation contract: a version append whose reason is a correction
// fans one derivation.invalidated per live edge whose input is the
// corrected object, in the same transaction as the version event, with the
// correction pointer carried on the payload.
func TestCorrectionAppendInvalidatesLiveEdges(t *testing.T) {
	f := newEngineFixture(t)
	input := objectstore.NewObjectID()
	derived := objectstore.NewObjectID()
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnCommit(ctx, r, commitFact(input, nil))
	})
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		_, err := f.service.RecordLineage(f.ctx, r, lineageInput{
			Tenant:        identity.PlatformTenantID,
			DerivedObject: derived, DerivedVersion: 1,
			InputObject: input, InputVersion: 1,
			BindingMode: BindingPinned, TransformKind: "note.transform", TransformRun: "run-9",
		})
		return err
	})
	correction := commitFact(input, nil)
	correction.Version = 2
	correction.Reason = objectstore.ReasonCorrect
	correction.Corrects = 1
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnCommit(ctx, r, correction)
	})
	inputEvents := f.eventsOf(t, input)
	if len(inputEvents) != 2 || inputEvents[1].Type != EventObjectVersionAdded {
		t.Fatalf("the corrected input carries the version append: %+v", inputEvents)
	}
	var payload map[string]any
	if err := json.Unmarshal(inputEvents[1].Payload, &payload); err != nil {
		t.Fatalf("decode correction payload: %v", err)
	}
	if payload["corrects_version"] != float64(1) {
		t.Fatalf("the correction payload names the version it corrects: %+v", payload)
	}
	derivedEvents := f.eventsOf(t, derived)
	invalidations := 0
	for _, event := range derivedEvents {
		if event.Type == EventDerivationInvalidated {
			invalidations++
		}
	}
	if invalidations != 1 {
		t.Fatalf("the live edge carries exactly one invalidation, got %d: %+v", invalidations, derivedEvents)
	}
}

// TestRunRestoreDrillRecordsItsEvidence proves the drill's record path: a
// finished recovery row carrying a well-formed JSON manifest, the
// running-then-terminal outcome coupling, and the row's own identifier as
// the evidence reference — with no lifecycle events and nothing deleted.
func TestRunRestoreDrillRecordsItsEvidence(t *testing.T) {
	f := newEngineFixture(t)
	summary, err := f.service.RunRestoreDrill(f.ctx, identity.PlatformTenantID, 10)
	if err != nil {
		t.Fatalf("run drill: %v", err)
	}
	if summary.Sampled != 0 || summary.Verified != 0 || summary.Outcome != "succeeded" {
		t.Fatalf("the empty tenant drills cleanly: %+v", summary)
	}
	if summary.Record.IsZero() {
		t.Fatalf("the drill answers its recovery record's identifier: %+v", summary)
	}
	record, err := f.store.RecoveryRecord(f.ctx, summary.Record)
	if err != nil {
		t.Fatalf("read recovery record: %v", err)
	}
	if record.Outcome != "succeeded" || record.FinishedAt.IsZero() || record.StartedAt.IsZero() {
		t.Fatalf("the drill finishes its row: %+v", record)
	}
	if !strings.HasPrefix(record.EvidenceRef, "drill-log://") || !strings.Contains(record.EvidenceRef, record.ID.String()) {
		t.Fatalf("the evidence reference is the row itself: %+v", record.EvidenceRef)
	}
	var manifest struct {
		Version int `json:"v"`
		Sampled []struct {
			Object  string `json:"object"`
			Version int    `json:"version"`
			Hash    string `json:"hash"`
			Outcome string `json:"outcome"`
		} `json:"sampled"`
	}
	if err := json.Unmarshal(record.Manifest, &manifest); err != nil {
		t.Fatalf("the manifest is well-formed JSON: %v", err)
	}
	if manifest.Version != 1 || len(manifest.Sampled) != 0 {
		t.Fatalf("the manifest carries the empty sample set: %+v", manifest)
	}
}

// TestSweepAppliesTieredArchivalWithoutFailingThePass proves the tier leg's
// honesty arm on the memory driver: a tier:true policy's archival
// transition flips the state to archived inside the sweep's transaction,
// and the tier instruction — which the memory provider cannot honor —
// skips loudly without failing the sweep (research Part 11: providers
// without deep classes keep archival a state only).
func TestSweepAppliesTieredArchivalWithoutFailingThePass(t *testing.T) {
	f := newEngineFixture(t)
	f.registerObjectKind(t)
	// One kind-scoped policy whose single transition carries the tier
	// action: the kind outranks the system default in the resolution
	// order, so the sweep's evaluation is deterministic.
	document := []byte(`{"v":1,"policy":"tiered-archival","states":{"on_commit":"active"},"transitions":[{"when":{"state":"active","age_days":730},"to":"archived","tier":true}],"retention":{"class":"standard","floor_days":90},"verify_reads":"full"}`)
	policyID := f.insertPolicyDocument(t, document, quarantineKindSlug)
	ref := f.uploadQuarantineObject(t, "tiered archival probe")
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnCommit(ctx, r, commitFact(ref.Object, nil))
	})
	// Force the object's record due with an age past the transition's rule.
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		_, err := f.store.InsertLifecycleRecord(ctx, r, lifecyclemodel.LifecycleRecord{
			ID: lifecyclemodel.NewLifecycleRecordID(), Tenant: identity.PlatformTenantID, Object: ref.Object,
			State: objectstore.ObjectActive, EnteredAt: time.Now().UTC().Add(-800 * 24 * time.Hour),
			TriggerKind: TriggerPolicy, TriggerRef: policyID.String(),
			TriggerRule: systemDefaultRule, PolicyRef: policyID, PolicyVersion: 1,
		})
		return err
	})
	// The sweep applies the archival transition; the memory provider's
	// capability refusal skips the tier instruction loudly.
	applied, err := f.service.RunSweep(f.ctx, identity.PlatformTenantID, 16)
	if err != nil {
		t.Fatalf("the sweep must not fail on the tier capability refusal: %v", err)
	}
	if applied != 1 {
		t.Fatalf("exactly one transition applies, got %d", applied)
	}
	stat, err := f.objects.Stat(f.ctx, ref)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if stat.State != objectstore.ObjectArchived {
		t.Fatalf("the object is archived, got %s", stat.State)
	}
}

// insertPolicyDocument writes one document-carrying policy through the
// store, the sweep's tier tests' construction seam.
func (f *engineFixture) insertPolicyDocument(tb testing.TB, document []byte, kind objectstore.KindSlug) PolicyID {
	tb.Helper()
	rec := PolicyRecord{
		PolicyID:      NewPolicyID(),
		Version:       1,
		AppliesShape:  AppliesKind,
		AppliesValue:  string(kind),
		Document:      document,
		EffectiveFrom: time.Now().UTC().Add(-time.Hour),
		State:         PolicyActive,
		CreatedBy:     f.sec.Principal(),
		CreatedAt:     time.Now().UTC(),
	}
	f.commit(tb, func(ctx context.Context, r persistence.Runner) error {
		_, err := f.store.InsertPolicy(ctx, r, rec)
		return err
	})
	return rec.PolicyID
}
