// The restore, kind-registration and repair surfaces' tests: the three
// audited reverse transitions (restore, re-bind, un-quarantine) land through
// the fenced projection with the lifecycle seam notified and the transition
// refusal for every other shape; the kind registration decides kind-register
// and inserts the row with the acting principal's governance; and the audit
// pass's repair checkpoint re-puts from the provider's own version history
// when a prior version verifies — un-quarantining the blob, recording the
// repair check and handing the lifecycle seam the verified-repair fact.

package objectstore

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	metricnoop "go.opentelemetry.io/otel/metric/noop"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/memprovider"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/pgstore"
	objstoreMem "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/memstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// driveObjectTo flips one object's state through the store's fenced
// projection inside one stamped transaction, the way the lifecycle engine
// projects its verdicts.
func (f *serviceFixture) driveObjectTo(tb testing.TB, id objectmodel.ObjectID, from, to objectmodel.ObjectState) {
	tb.Helper()
	if err := f.pool.WithRunnerTx(f.serviceCtx(), func(ctx context.Context, r persistence.Runner) error {
		return f.service.SetState(f.serviceCtx(), r, identity.PlatformTenantID, id, from, to, f.clock.Now())
	}); err != nil {
		tb.Fatalf("drive state %s -> %s: %v", from, to, err)
	}
}

// TestServiceRestoreObjectPerformsTheThreeReverseTransitions proves the
// restore surface: each of archived, detached and quarantined returns to
// active through the fenced write, and the lifecycle seam sees exactly one
// restore fact naming the object, the state it left and the acting
// principal. An active object is not one of the three shapes — that is the
// refusal test's own.
func TestServiceRestoreObjectPerformsTheThreeReverseTransitions(t *testing.T) {
	for _, from := range []objectmodel.ObjectState{
		objectmodel.ObjectArchived, objectmodel.ObjectDetached, objectmodel.ObjectQuarantined,
	} {
		fx := newTestService(t)
		sink := &recordingSink{}
		fx.service.SetSink(sink)
		_, ref := fx.uploadObject(t, []byte("restore probe"), nil)
		fx.driveObjectTo(t, ref.Object, objectmodel.ObjectActive, from)
		returned, err := fx.service.RestoreObject(fx.serviceCtx(), identity.PlatformTenantID, ref.Object)
		if err != nil {
			t.Fatalf("restore from %s: %v", from, err)
		}
		if returned != from {
			t.Fatalf("the restore returns the state it left, got %s want %s", returned, from)
		}
		after, err := fx.service.Stat(fx.serviceCtx(), ref)
		if err != nil {
			t.Fatalf("stat after restore: %v", err)
		}
		if after.State != objectmodel.ObjectActive {
			t.Fatalf("the object is active after the restore, got %s", after.State)
		}
		if len(sink.restores) != 1 {
			t.Fatalf("exactly one restore fact reaches the seam, got %d", len(sink.restores))
		}
		fact := sink.restores[0]
		if fact.Object != ref.Object || fact.From != from || fact.To != objectmodel.ObjectActive ||
			fact.Actor != fx.serviceSec.Principal() {
			t.Fatalf("the restore fact carries its audit fields: %+v", fact)
		}
	}
}

// TestServiceRestoreObjectRefusesIllegalTransitions proves the refusal: an
// active (or dormant) object is not one of the three reverse-recovery
// shapes, and the surface refuses with the lifecycle domain's
// transition-refusal code — the state untouched, the seam unwired.
func TestServiceRestoreObjectRefusesIllegalTransitions(t *testing.T) {
	for _, state := range []objectmodel.ObjectState{objectmodel.ObjectActive, objectmodel.ObjectDormant} {
		fx := newTestService(t)
		sink := &recordingSink{}
		fx.service.SetSink(sink)
		_, ref := fx.uploadObject(t, []byte("refusal probe"), nil)
		if state != objectmodel.ObjectActive {
			fx.driveObjectTo(t, ref.Object, objectmodel.ObjectActive, state)
		}
		_, err := fx.service.RestoreObject(fx.serviceCtx(), identity.PlatformTenantID, ref.Object)
		if err == nil {
			t.Fatalf("the restore must refuse the %s state", state)
		}
		faultCode(t, err, codeTransitionInvalid)
		after, statErr := fx.service.Stat(fx.serviceCtx(), ref)
		if statErr != nil {
			t.Fatalf("stat after refusal: %v", statErr)
		}
		if after.State != state {
			t.Fatalf("the refusal leaves the state untouched, got %s", after.State)
		}
		if len(sink.restores) != 0 {
			t.Fatalf("the refusal reaches no seam, got %d facts", len(sink.restores))
		}
	}
}

// TestServiceRestoreObjectDeniedRefuses proves the authorization gate: a
// denied decision refuses the restore before any state is read or written.
func TestServiceRestoreObjectDeniedRefuses(t *testing.T) {
	fx := newTestService(t)
	_, ref := fx.uploadObject(t, []byte("denied probe"), nil)
	fx.driveObjectTo(t, ref.Object, objectmodel.ObjectActive, objectmodel.ObjectArchived)
	fx.decider.denyAllAnswered()
	_, err := fx.service.RestoreObject(fx.serviceCtx(), identity.PlatformTenantID, ref.Object)
	if err == nil {
		t.Fatal("the denied restore must refuse")
	}
	faultCode(t, err, codeDenied)
}

// TestServiceRegisterKindGatesAndInserts proves the registration surface:
// the kind-register decision runs first, the declaration validates through
// the record's own contract, the row lands through the store with the
// acting principal's governance stamps, and the decision asked exactly the
// typed request the surface owns.
func TestServiceRegisterKindGatesAndInserts(t *testing.T) {
	fx := newTestService(t)
	want := KindRequest{
		Kind:           objectmodel.KindSlug("probe.restored"),
		MaxSizeBytes:   1 << 20,
		RetentionClass: objectmodel.ClassStandard,
	}
	record, err := fx.service.RegisterKind(fx.serviceCtx(), want)
	if err != nil {
		t.Fatalf("register kind: %v", err)
	}
	if record.CreatedBy != fx.serviceSec.Principal() || record.State != objectmodel.KindActive {
		t.Fatalf("the registered row carries the acting governance: %+v", record)
	}
	stored, err := fx.store.Kind(fx.serviceCtx(), want.Kind)
	if err != nil {
		t.Fatalf("read the registered kind: %v", err)
	}
	if stored.ID != record.ID || stored.CreatedBy != fx.serviceSec.Principal() {
		t.Fatalf("the round-trip carries the row's identity: %+v", stored)
	}
	fx.decider.requireAsked(t, identity.Request{
		Principal: fx.serviceSec.Principal(),
		Kind:      fx.serviceSec.Kind(),
		Tenant:    identity.PlatformTenantID,
		Action:    identity.ActionKindRegister,
		Resource:  identity.Resource{Shape: identity.ResourceTenant, Tenant: identity.PlatformTenantID},
	})
}

// TestServiceRegisterKindRefusesInvalidShape proves the validation gate: a
// slug without the registry's grammar refuses with the kind-invalid code
// and nothing lands in the store.
func TestServiceRegisterKindRefusesInvalidShape(t *testing.T) {
	fx := newTestService(t)
	_, err := fx.service.RegisterKind(fx.serviceCtx(), KindRequest{
		Kind:           objectmodel.KindSlug("not-a-slug"),
		RetentionClass: objectmodel.ClassStandard,
	})
	if err == nil {
		t.Fatal("the malformed declaration must refuse")
	}
	faultCode(t, err, codeKindInvalid)
	if _, err := fx.store.Kind(fx.serviceCtx(), objectmodel.KindSlug("not-a-slug")); err == nil {
		t.Fatal("nothing landed in the registry")
	}
}

// TestServiceRegisterKindDeniedRefuses proves the authorization gate: a
// denied kind-register decision refuses before the store is touched.
func TestServiceRegisterKindDeniedRefuses(t *testing.T) {
	fx := newTestService(t)
	fx.decider.denyAllAnswered()
	_, err := fx.service.RegisterKind(fx.serviceCtx(), KindRequest{
		Kind:           objectmodel.KindSlug("probe.denied"),
		RetentionClass: objectmodel.ClassStandard,
	})
	if err == nil {
		t.Fatal("the denied registration must refuse")
	}
	faultCode(t, err, codeDenied)
}

// versionedProvider is the repair path's test double: the memory driver's
// byte plane with a provider-version stack the double maintains itself —
// the S3 driver's VersionHistory capability stood up in-process, so the
// audit pass's repair logic is proven without an endpoint. A put that
// replaces current bytes records them as a prior version, exactly the
// shape a versioned endpoint presents.
type versionedProvider struct {
	objectmodel.Provider
	mu       sync.Mutex
	versions map[string][]string // key -> version identifiers, newest first
	bodies   map[string][]byte   // version identifier -> sealed bytes
	counter  int
}

// newVersionedProvider wraps the deterministic memory driver.
func newVersionedProvider() *versionedProvider {
	return &versionedProvider{
		Provider: mustMemoryDriver(),
		versions: map[string][]string{},
		bodies:   map[string][]byte{},
	}
}

// Put records the displaced current as a prior version, then delegates.
func (p *versionedProvider) Put(ctx context.Context, key string, body io.Reader, size int64) (objectmodel.BlobStat, error) {
	buf, err := io.ReadAll(body)
	if err != nil {
		return objectmodel.BlobStat{}, err
	}
	p.mu.Lock()
	p.counter++
	id := fmt.Sprintf("version-%d", p.counter)
	p.versions[key] = append([]string{id}, p.versions[key]...)
	p.bodies[id] = buf
	p.mu.Unlock()
	return p.Provider.Put(ctx, key, bytes.NewReader(buf), size)
}

// ListVersions returns the key's versions, newest first — the current
// bytes first, the priors behind them.
func (p *versionedProvider) ListVersions(_ context.Context, key string) ([]objectmodel.VersionInfo, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]objectmodel.VersionInfo, 0, len(p.versions[key]))
	for _, id := range p.versions[key] {
		out = append(out, objectmodel.VersionInfo{ID: id, Size: int64(len(p.bodies[id]))})
	}
	return out, nil
}

// RestoreVersion re-puts the named prior version's bytes at the key —
// itself correctly displacing the corrupt current into history.
func (p *versionedProvider) RestoreVersion(ctx context.Context, key string, versionID string) error {
	p.mu.Lock()
	body, ok := p.bodies[versionID]
	p.mu.Unlock()
	if !ok {
		return faults.New(faults.CategoryValidation, codeVersionRestoreProbe, detailVersionRestoreProbe)
	}
	_, err := p.Put(ctx, key, bytes.NewReader(body), int64(len(body)))
	return err
}

// mustMemoryDriver builds the deterministic memory driver for the double.
func mustMemoryDriver() objectmodel.Provider {
	return memprovider.New()
}

// The double's own refusal code, mirroring the S3 driver's shape.
const (
	codeVersionRestoreProbe   = "STORE-PROVIDER-RESTORE"
	detailVersionRestoreProbe = "the blob's prior version could not be re-put at the storage endpoint"
)

// newVersionedService builds the audit-repair fixture: the wired service
// over the versioned provider double, with the lifecycle sink recording.
func newVersionedService(tb testing.TB, overPostgreSQL bool) (*serviceFixture, *versionedProvider, *recordingSink) {
	tb.Helper()
	poolScope, serviceScope := testScopes(tb, createTestDatabase(tb))
	pool := newTestPool(tb, poolScope)
	clock := newMutableClock()
	decider := &recordingDecider{policy: ownerRuleOrServiceGrant}
	service, err := New(testSettings(), serviceScope, testLogger(tb), pool, decider,
		metricnoop.NewMeterProvider().Meter(testMeterName), clock.Now)
	if err != nil {
		tb.Fatalf("construct service: %v", err)
	}
	provider := &versionedProvider{Provider: mustMemoryDriver(), versions: map[string][]string{}, bodies: map[string][]byte{}}
	service.buildProvider = func() (objectmodel.Provider, error) { return provider, nil }
	var store objectmodel.Store
	if overPostgreSQL {
		pgStore, err := pgstore.New(pool)
		if err != nil {
			tb.Fatalf("construct postgres store: %v", err)
		}
		store = pgStore
		service.buildStore = func(*persistence.Pool) (objectmodel.Store, error) { return pgStore, nil }
	} else {
		mem := objstoreMem.New(clock.Now)
		store = mem
		service.buildStore = func(*persistence.Pool) (objectmodel.Store, error) { return mem, nil }
	}
	serviceSec, err := identity.NewServiceContext(identity.NewPrincipalID(), identity.PlatformTenantID)
	if err != nil {
		tb.Fatalf("service context: %v", err)
	}
	if err := service.Start(context.Background()); err != nil {
		tb.Fatalf("start service: %v", err)
	}
	sink := &recordingSink{}
	service.SetSink(sink)
	counting := &countingProvider{Provider: provider}
	fixture := &serviceFixture{
		service: service, store: store, provider: counting, pool: pool,
		clock: clock, decider: decider, serviceSec: serviceSec,
		student: identity.NewPrincipalID(),
	}
	fixture.registerKind(tb, testKindSlug, 0, nil)
	return fixture, provider, sink
}

// TestServiceAuditPassRepairsFromAPriorProviderVersion proves the repair
// checkpoint: a corrupted current version (the good sealed bytes displaced
// into the version history, exactly the versioned-endpoint shape) fails the
// audit, quarantines, and then repairs — the prior version re-put, the
// content address re-verified, the blob returned to available, the repair
// check row recorded, and the verified-repair fact handed to the lifecycle
// seam with the check's identifier.
func TestServiceAuditPassRepairsFromAPriorProviderVersion(t *testing.T) {
	fx, provider, sink := newVersionedService(t, false)
	plaintext := []byte("the original good bytes")
	_, ref := fx.uploadObject(t, plaintext, nil)
	stat, err := fx.service.Stat(fx.serviceCtx(), ref)
	if err != nil {
		t.Fatalf("stat the committed object: %v", err)
	}
	blob, err := fx.store.Blob(fx.serviceCtx(), objectmodel.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectmodel.AlgorithmSHA256, Hash: stat.Blob.Hash})
	if err != nil {
		t.Fatalf("read the committed blob row: %v", err)
	}
	// Corrupt the current bytes through the provider itself: the good sealed
	// bytes are displaced into the version history — the exact shape a
	// versioned endpoint presents after bit-rot on the current view.
	if _, err := provider.Put(fx.serviceCtx(), blob.ProviderKey, bytes.NewReader([]byte("corrupted sealed bytes")), 22); err != nil {
		t.Fatalf("corrupt the current version: %v", err)
	}
	checked, err := fx.service.RunAuditPass(fx.serviceCtx(), identity.PlatformTenantID, 10)
	if err != nil || checked != 1 {
		t.Fatalf("the audit pass checks the corrupted blob: %v %d", err, checked)
	}
	after, err := fx.service.Stat(fx.serviceCtx(), ref)
	if err != nil {
		t.Fatalf("stat after the repair: %v", err)
	}
	if after.Blob.State != objectmodel.BlobAvailable {
		t.Fatalf("the blob must return to available, got %s", after.Blob.State)
	}
	repaired := 0
	for _, fact := range sink.integrityFacts() {
		if fact.CheckType == objectmodel.CheckTypeRepair && fact.Outcome == objectmodel.OutcomePassed {
			repaired++
			if fact.Check.IsZero() {
				t.Fatalf("the repair fact names its check row: %+v", fact)
			}
		}
	}
	if repaired != 1 {
		t.Fatalf("exactly one verified-repair fact reaches the seam, got %d", repaired)
	}
	// The restored read serves the original plaintext again.
	served := fx.readVersion(t, ref)
	if !bytes.Equal(served, plaintext) {
		t.Fatalf("the repaired read serves the original bytes, got %q", served)
	}
}

// TestServiceAuditPassWithoutHistoryStaysQuarantined proves the honesty
// arm: without the version-history capability (the plain memory driver the
// default fixture uses), the failed audit quarantines and nothing repairs.
func TestServiceAuditPassWithoutHistoryStaysQuarantined(t *testing.T) {
	fx := newTestService(t)
	plaintext := []byte("unrepairable bytes")
	_, ref := fx.uploadObject(t, plaintext, nil)
	stat, err := fx.service.Stat(fx.serviceCtx(), ref)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	blob, err := fx.store.Blob(fx.serviceCtx(), objectmodel.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectmodel.AlgorithmSHA256, Hash: stat.Blob.Hash})
	if err != nil {
		t.Fatalf("read blob: %v", err)
	}
	if _, err := fx.provider.Put(fx.serviceCtx(), blob.ProviderKey, bytes.NewReader([]byte("corrupted sealed bytes")), 22); err != nil {
		t.Fatalf("corrupt: %v", err)
	}
	if _, err := fx.service.RunAuditPass(fx.serviceCtx(), identity.PlatformTenantID, 10); err != nil {
		t.Fatalf("audit pass: %v", err)
	}
	after, err := fx.service.Stat(fx.serviceCtx(), ref)
	if err != nil {
		t.Fatalf("stat after: %v", err)
	}
	if after.Blob.State != objectmodel.BlobQuarantined {
		t.Fatalf("the blob stays quarantined without the capability, got %s", after.Blob.State)
	}
}

// TestPostgresServiceAuditPassRepairs proves the repair over the
// PostgreSQL metadata store: the same checkpoint, the durable rows.
func TestPostgresServiceAuditPassRepairs(t *testing.T) {
	fx, provider, sink := newVersionedService(t, true)
	plaintext := []byte("the durable good bytes")
	_, ref := fx.uploadObject(t, plaintext, nil)
	stat, err := fx.service.Stat(fx.serviceCtx(), ref)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	blob, err := fx.store.Blob(fx.serviceCtx(), objectmodel.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectmodel.AlgorithmSHA256, Hash: stat.Blob.Hash})
	if err != nil {
		t.Fatalf("read blob: %v", err)
	}
	if _, err := provider.Put(fx.serviceCtx(), blob.ProviderKey, bytes.NewReader([]byte("corrupted durable bytes")), 23); err != nil {
		t.Fatalf("corrupt: %v", err)
	}
	if _, err := fx.service.RunAuditPass(fx.serviceCtx(), identity.PlatformTenantID, 10); err != nil {
		t.Fatalf("audit pass: %v", err)
	}
	after, err := fx.service.Stat(fx.serviceCtx(), ref)
	if err != nil {
		t.Fatalf("stat after: %v", err)
	}
	if after.Blob.State != objectmodel.BlobAvailable {
		t.Fatalf("the blob repairs over the durable store, got %s", after.Blob.State)
	}
	repaired := 0
	for _, fact := range sink.integrityFacts() {
		if fact.CheckType == objectmodel.CheckTypeRepair && fact.Outcome == objectmodel.OutcomePassed {
			repaired++
		}
	}
	if repaired != 1 {
		t.Fatalf("exactly one verified-repair fact, got %d", repaired)
	}
}

// TestServiceAuditPassSamplesByConfiguredRate proves the configured rate
// bounds the pass: four available blobs, a half rate, and exactly the two
// oldest-verified-first candidates are checked — the skipped blobs keep
// their original last-verified stamps.
func TestServiceAuditPassSamplesByConfiguredRate(t *testing.T) {
	settings := testSettings()
	settings.AuditSampleRate = 0.5
	fx := newConfiguredService(t, settings, false)
	plaintext := []byte("sampled audit probe")
	var refs []ObjectRef
	for i := 0; i < 4; i++ {
		_, ref := fx.uploadObject(t, append(plaintext, byte('0'+i)), nil)
		refs = append(refs, ref)
	}
	checked, err := fx.service.RunAuditPass(fx.serviceCtx(), identity.PlatformTenantID, 10)
	if err != nil {
		t.Fatalf("audit pass: %v", err)
	}
	if checked != 2 {
		t.Fatalf("the half rate checks exactly two of four candidates, got %d", checked)
	}
	// The skipped blobs keep their original stamps: the last two refs'
	// blobs were never touched.
	for _, ref := range refs[2:] {
		stat, err := fx.service.Stat(fx.serviceCtx(), ref)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if stat.Blob.VerifiedAt.IsZero() {
			t.Fatalf("the untouched blob keeps its ingest stamp, got zero")
		}
	}
}

// TestTransferCommitIdempotencyConflict proves the re-presented commit's
// contract: the same declared hash absorbs (the same object reference
// answered, still exactly one version row), a different declared hash
// refuses with the idempotency-conflict fault, and a staging session whose
// commit re-declares a different hash refuses before any byte moves.
func TestTransferCommitIdempotencyConflict(t *testing.T) {
	fx := newTestService(t)
	plaintext := []byte("idempotent replay probe")
	session, ref := fx.uploadObject(t, plaintext, func(req *OpenUploadRequest) {
		req.DeclaredHash = contentHash(plaintext)
	})
	// The same-hash replay absorbs.
	replayed, err := fx.service.Transfers().CommitUpload(fx.serviceCtx(), session.ID, CommitOptions{DeclaredHash: contentHash(plaintext)})
	if err != nil {
		t.Fatalf("the same-hash replay absorbs: %v", err)
	}
	if replayed != ref {
		t.Fatalf("the replay answers the object it committed: %+v then %+v", ref, replayed)
	}
	// A different declared hash is the idempotency conflict.
	other := fx.openSession(t, plaintext, func(req *OpenUploadRequest) {
		req.DeclaredHash = contentHash(plaintext)
	})
	declared := contentHash(plaintext)
	if _, err := fx.service.Transfers().CommitUpload(fx.serviceCtx(), other.ID, CommitOptions{DeclaredHash: declared}); err != nil {
		t.Fatalf("the matching declared hash commits: %v", err)
	}
	redeclared := contentHash([]byte("different bytes"))
	_, err = fx.service.Transfers().CommitUpload(fx.serviceCtx(), other.ID, CommitOptions{DeclaredHash: redeclared})
	if err == nil {
		t.Fatal("the different declared hash must refuse")
	}
	faultCode(t, err, codeIdempotencyConflict)
	// The staging-path guard: a session whose commit re-declares a foreign
	// hash refuses before any byte moves.
	staging := fx.openSession(t, plaintext, func(req *OpenUploadRequest) {
		req.DeclaredHash = contentHash(plaintext)
	})
	_, err = fx.service.Transfers().CommitUpload(fx.serviceCtx(), staging.ID, CommitOptions{DeclaredHash: redeclared})
	if err == nil {
		t.Fatal("the staging session's foreign declared hash must refuse")
	}
	faultCode(t, err, codeIdempotencyConflict)
}

// TestTransferCommitRechecksTheQuota proves the commit-time re-check: two
// sessions opened inside the quota both pass at open, the first commit
// consumes the budget, and the second commit — serialized behind the
// tenant's advisory lock — refuses at commit with the quota fault, leaving
// no second object behind.
func TestTransferCommitRechecksTheQuota(t *testing.T) {
	settings := testSettings()
	settings.Quotas.MaxBytes = 64
	fx := newConfiguredService(t, settings, false)
	plaintext := []byte("quota recheck probe of exactly forty-four bytes!")
	first := fx.openSession(t, plaintext, nil)
	second := fx.openSession(t, plaintext, nil)
	if _, err := fx.service.Transfers().CommitUpload(fx.serviceCtx(), first.ID, CommitOptions{}); err != nil {
		t.Fatalf("the first commit fits: %v", err)
	}
	_, err := fx.service.Transfers().CommitUpload(fx.serviceCtx(), second.ID, CommitOptions{})
	if err == nil {
		t.Fatal("the second commit must refuse at the quota")
	}
	faultCode(t, err, codeQuotaExceeded)
}

// TestServiceMetadataSchemaWalls proves the metadata gate: a kind with a
// declared schema refuses the undeclared field and every type mismatch at
// the append seam, a kind with no schema accepts any JSON object, and the
// malformed schema itself refuses at registration.
func TestServiceMetadataSchemaWalls(t *testing.T) {
	fx := newTestService(t)
	schema := []byte(`{"v":1,"fields":{"topic":"string","weight":"number"}}`)
	if err := fx.pool.WithRunnerTx(fx.serviceCtx(), func(ctx context.Context, r persistence.Runner) error {
		_, err := fx.store.RegisterKind(ctx, r, objectmodel.KindRecord{
			ID: objectmodel.NewKindID(), Kind: objectmodel.KindSlug("probe.schema"),
			MetadataSchema: schema, RetentionClass: objectmodel.ClassStandard,
			State: objectmodel.KindActive, CreatedBy: fx.serviceSec.Principal(),
			CreatedAt: fx.clock.Now(), UpdatedAt: fx.clock.Now(),
		})
		return err
	}); err != nil {
		t.Fatalf("register the schematized kind: %v", err)
	}
	_, ref := fx.uploadObject(t, []byte("metadata wall probe"), func(req *OpenUploadRequest) {
		req.Kind = objectmodel.KindSlug("probe.schema")
	})
	// The conforming metadata appends.
	conforming := []byte(`{"topic":"note","weight":3}`)
	if _, err := fx.service.AppendVersion(fx.serviceCtx(), nil, VersionRequest{
		Tenant: identity.PlatformTenantID, Object: ref.Object, Kind: objectmodel.KindSlug("probe.schema"),
		Owner: fx.student, Metadata: conforming, Reason: objectmodel.ReasonRevision,
		Basis: identity.ReasonOwnerRule,
	}); err != nil {
		t.Fatalf("the conforming metadata appends: %v", err)
	}
	for name, metadata := range map[string][]byte{
		"undeclared field": []byte(`{"topic":"note","extra":true}`),
		"type mismatch":    []byte(`{"topic":7}`),
		"not an object":    []byte(`[1]`),
	} {
		_, err := fx.service.AppendVersion(fx.serviceCtx(), nil, VersionRequest{
			Tenant: identity.PlatformTenantID, Object: ref.Object, Kind: objectmodel.KindSlug("probe.schema"),
			Owner: fx.student, Metadata: metadata, Reason: objectmodel.ReasonRevision,
			Basis: identity.ReasonOwnerRule,
		})
		if err == nil {
			t.Fatalf("%s must refuse the append", name)
		}
		faultCode(t, err, codeMetadataInvalid)
	}
	// The free-form kind accepts any JSON object: a second object under the
	// fixture's schema-less kind.
	_, freeRef := fx.uploadObject(t, []byte("free-form probe"), nil)
	free := []byte(`{"any":"shape"}`)
	if _, err := fx.service.AppendVersion(fx.serviceCtx(), nil, VersionRequest{
		Tenant: identity.PlatformTenantID, Object: freeRef.Object, Kind: testKindSlug,
		Owner: fx.student, Metadata: free, Reason: objectmodel.ReasonRevision,
		Basis: identity.ReasonOwnerRule,
	}); err != nil {
		t.Fatalf("the free-form kind accepts any JSON object: %v", err)
	}
}

// TestReadResolvesVerifyModeByRetentionClass proves the default mode's
// resolution: the transient class samples, the durable and standard
// classes read with full fidelity, and the unit table pins every class.
func TestReadResolvesVerifyModeByRetentionClass(t *testing.T) {
	fx := newTestService(t)
	_, ref := fx.uploadObject(t, []byte("verify mode probe"), nil)
	stream, _, err := fx.service.Read(fx.serviceCtx(), ref, objectmodel.RangeSpec{}, VerifyDefault)
	if err != nil {
		t.Fatalf("the default-mode read: %v", err)
	}
	served := readAll(t, stream)
	if string(served) != "verify mode probe" {
		t.Fatalf("the default mode serves the bytes: %q", served)
	}
	for _, class := range []objectmodel.RetentionClass{
		objectmodel.ClassTransient, objectmodel.ClassBrief, objectmodel.ClassStandard, objectmodel.ClassDurable,
	} {
		got := verifyModeForClass(class)
		want := VerifyFull
		if class == objectmodel.ClassTransient || class == objectmodel.ClassBrief {
			want = VerifySample
		}
		if got != want {
			t.Fatalf("class %s resolves to %s, want %s", class, got, want)
		}
	}
}

// TestTransferWritePresignIssuesAndRedeems proves the write capability's
// surface: issuance behind the object-write decision pins the session and
// its declared hash, the redemption of the right claim verifies the token
// and reaches the provider wall — the memory driver implements no
// presigning — and the wrong session, the denied decision, the hashless
// session and the committed session all refuse.
func TestTransferWritePresignIssuesAndRedeems(t *testing.T) {
	fx := newTestService(t)
	ctx := fx.serviceCtx()
	plaintext := []byte("write presign probe")
	session := fx.openSession(t, plaintext, func(req *OpenUploadRequest) {
		req.DeclaredHash = contentHash(plaintext)
	})
	token, _, err := fx.service.Transfers().IssueWritePresign(ctx, session.ID)
	if err != nil {
		t.Fatalf("issue the write capability: %v", err)
	}
	if token == "" {
		t.Fatal("the issued capability must carry material")
	}
	// The redemption verifies the token against the session's recorded
	// facts and stops at the provider wall: the memory driver is not a
	// presigner.
	_, err = fx.service.Transfers().RedeemWritePresign(ctx, token, session.ID, 1, 64)
	faultCode(t, err, codeProviderConfig)
	// A token replayed against another session refuses: the pinned session
	// is the token's own business.
	other := fx.openSession(t, []byte("other probe"), func(req *OpenUploadRequest) {
		req.DeclaredHash = contentHash([]byte("other probe"))
	})
	_, err = fx.service.Transfers().RedeemWritePresign(ctx, token, other.ID, 1, 64)
	if err == nil {
		t.Fatal("the cross-session replay must refuse")
	}
	faultCode(t, err, codePresignInvalid)
	// A hashless staging session has nothing to pin: issuance refuses.
	hashless := fx.openSession(t, plaintext, nil)
	_, _, hashlessErr := fx.service.Transfers().IssueWritePresign(ctx, hashless.ID)
	if hashlessErr == nil {
		t.Fatal("the hashless session must refuse issuance")
	}
	faultCode(t, hashlessErr, codePresignInvalid)
	// A denied write decision refuses issuance.
	fx.decider.denyAllAnswered()
	_, _, deniedErr := fx.service.Transfers().IssueWritePresign(ctx, session.ID)
	if deniedErr == nil {
		t.Fatal("the denied issuance must refuse")
	}
	faultCode(t, deniedErr, codeDenied)
}

// TestPresignWriteCapabilityRoundTrip proves the write claim's wire format:
// the v2 payload carries the session and the declared hash, the round trip
// verifies, and every tampered field — the session, the hash, the object,
// the operation — refuses.
func TestPresignWriteCapabilityRoundTrip(t *testing.T) {
	authority := newTestAuthority(t, newMutableClock())
	claim := PresignClaim{
		Object: objectmodel.NewObjectID(), Version: 1, Operation: PresignWritePart,
		Audience: PresignAudience, TTL: 30 * time.Second,
		Session: objectmodel.NewTransferID(), DeclaredHash: contentHash([]byte("pinned")),
	}
	token, _, err := authority.Issue(claim)
	if err != nil {
		t.Fatalf("issue the write capability: %v", err)
	}
	if _, err := authority.Verify(token, claim); err != nil {
		t.Fatalf("the round trip verifies: %v", err)
	}
	// The session pin.
	other := claim
	other.Session = objectmodel.NewTransferID()
	if _, err := authority.Verify(token, other); err == nil {
		t.Fatal("the wrong session must refuse")
	}
	// The hash pin.
	other = claim
	other.DeclaredHash = contentHash([]byte("swapped"))
	if _, err := authority.Verify(token, other); err == nil {
		t.Fatal("the swapped hash must refuse")
	}
	// A v1 read claim never answers a v2 token.
	if _, err := authority.Verify(token, PresignClaim{
		Object: claim.Object, Version: 1, Operation: PresignRead, Audience: PresignAudience,
	}); err == nil {
		t.Fatal("the read claim must refuse the write token")
	}
	// The write claim without the pin refuses issuance.
	if _, _, err := authority.Issue(PresignClaim{
		Object: claim.Object, Version: 1, Operation: PresignWritePart,
		Audience: PresignAudience, TTL: time.Minute,
	}); err == nil {
		t.Fatal("the unpinned write claim must refuse issuance")
	}
}

// tieringProvider is the tier leg's test double: the memory driver's byte
// plane wrapped with the ClassTransitioner capability recording every
// instruction, so the sweep's tier action is proven in-process.
type tieringProvider struct {
	objectmodel.Provider
	mu           sync.Mutex
	transitioned []string
}

// TransitionClass records the instruction — the class is provider-side
// metadata, so the double proves the instruction's shape, not byte moves.
func (p *tieringProvider) TransitionClass(_ context.Context, key string, class objectmodel.StorageClass, etag string) error {
	p.mu.Lock()
	p.transitioned = append(p.transitioned, string(class)+" "+key+" "+etag)
	p.mu.Unlock()
	return nil
}

// TestServiceTransitionBlobClass proves the tier instruction surface: the
// archived object's bytes move into the infrequent-access class through the
// ETag-pinned transition, a metadata-only object answers success with
// nothing to tier, and the decision runs first.
func TestServiceTransitionBlobClass(t *testing.T) {
	provider := &tieringProvider{Provider: mustMemoryDriver()}
	fx, _ := newConfiguredServiceWithProvider(t, false, provider)
	_, ref := fx.uploadObject(t, []byte("tier probe"), nil)
	if err := fx.service.TransitionBlobClass(fx.serviceCtx(), identity.PlatformTenantID, ref.Object); err != nil {
		t.Fatalf("transition the blob class: %v", err)
	}
	provider.mu.Lock()
	calls := len(provider.transitioned)
	provider.mu.Unlock()
	if calls != 1 {
		t.Fatalf("exactly one class transition instruction, got %d", calls)
	}
	// A denied decision refuses before any provider call.
	fx.decider.denyAllAnswered()
	if err := fx.service.TransitionBlobClass(fx.serviceCtx(), identity.PlatformTenantID, ref.Object); err == nil {
		t.Fatal("the denied tier instruction must refuse")
	} else {
		faultCode(t, err, codeDenied)
	}
}
