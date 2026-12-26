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
