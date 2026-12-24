package memstore

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle/internal/lifecyclemodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle/internal/storetest"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// fixture is one test's store, clock and actors.
type fixture struct {
	store   *Store
	clock   time.Time
	service context.Context
	student context.Context
	foreign context.Context
}

// newFixture constructs the store, the service and student contexts in the
// platform tenant, and a foreign service context in another tenant.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	clock := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	store := New()
	serviceSec, err := identity.NewServiceContext(identity.NewPrincipalID(), identity.PlatformTenantID)
	if err != nil {
		t.Fatalf("service context: %v", err)
	}
	studentSec, err := identity.NewRehydratedContext(identity.NewPrincipalID(), identity.PlatformTenantID)
	if err != nil {
		t.Fatalf("student context: %v", err)
	}
	foreignSec, err := identity.NewServiceContext(identity.NewPrincipalID(), identity.TenantID{0x33})
	if err != nil {
		t.Fatalf("foreign context: %v", err)
	}
	return &fixture{
		store:   store,
		clock:   clock,
		service: identity.WithContext(context.Background(), serviceSec),
		student: identity.WithContext(context.Background(), studentSec),
		foreign: identity.WithContext(context.Background(), foreignSec),
	}
}

// isFault reports whether the error is the named fault of the named
// category, the suite's probe shape.
func isFault(err error, code string, category faults.Category) bool {
	var fault *faults.Fault
	if errors.As(err, &fault) {
		return fault.Code() == code && fault.Category() == category
	}
	return false
}

// buildPolicy builds one valid system-shaped policy version.
func (f *fixture) buildPolicy(version int) lifecyclemodel.PolicyRecord {
	return lifecyclemodel.PolicyRecord{
		PolicyID:      lifecyclemodel.NewPolicyID(),
		Version:       version,
		AppliesShape:  lifecyclemodel.AppliesSystem,
		Document:      []byte(`{"v":1,"policy":"fixture.standard"}`),
		EffectiveFrom: f.clock,
		State:         lifecyclemodel.PolicyActive,
		CreatedBy:     identity.NewPrincipalID(),
		CreatedAt:     f.clock,
	}
}

// buildRecord builds one valid policy-triggered transition record.
func (f *fixture) buildRecord(object objectstore.ObjectID, state objectstore.ObjectState, at time.Time) lifecyclemodel.LifecycleRecord {
	policy := lifecyclemodel.NewPolicyID()
	return lifecyclemodel.LifecycleRecord{
		ID:            lifecyclemodel.NewLifecycleRecordID(),
		Tenant:        identity.PlatformTenantID,
		Object:        object,
		State:         state,
		EnteredAt:     at,
		TriggerKind:   lifecyclemodel.TriggerPolicy,
		TriggerRef:    policy.String(),
		TriggerRule:   "age-timer",
		PolicyRef:     policy,
		PolicyVersion: 1,
	}
}

// buildEvent builds one valid per-object event.
func (f *fixture) buildEvent(object objectstore.ObjectID, seq int, eventType lifecyclemodel.EventType) lifecyclemodel.EventRecord {
	return lifecyclemodel.EventRecord{
		ID:             lifecyclemodel.NewEventID(),
		Tenant:         identity.PlatformTenantID,
		Object:         object,
		Seq:            seq,
		Type:           eventType,
		PayloadVersion: 1,
		Payload:        []byte(`{"v":1}`),
		OccurredAt:     f.clock,
		RecordedAt:     f.clock,
	}
}

// buildEdge builds one valid pinned lineage edge.
func (f *fixture) buildEdge(derived objectstore.ObjectID, input objectstore.ObjectID) lifecyclemodel.LineageRecord {
	return lifecyclemodel.LineageRecord{
		ID:            lifecyclemodel.NewLineageEdgeID(),
		Tenant:        identity.PlatformTenantID,
		DerivedObject: derived,
		InputObject:   input,
		InputVersion:  2,
		BindingMode:   lifecyclemodel.BindingPinned,
		TransformKind: "fixture.embed",
		TransformRun:  "run-fixture",
		ValidFrom:     f.clock,
	}
}

// buildRecovery builds one valid running drill record.
func (f *fixture) buildRecovery() lifecyclemodel.RecoveryRecord {
	return lifecyclemodel.RecoveryRecord{
		ID:           lifecyclemodel.NewRecoveryID(),
		ManifestKind: lifecyclemodel.ManifestDrill,
		Manifest:     []byte(`{"v":1,"sample":1}`),
		StartedAt:    f.clock,
		Outcome:      lifecyclemodel.OutcomeRunning,
	}
}

// TestNewConstructs proves the constructor's shape.
func TestNewConstructs(t *testing.T) {
	if New() == nil {
		t.Fatal("the memory store must construct")
	}
}

// TestNoContextIsAFaultOnEveryMethod proves the no-context wall on every
// read and write path, before any map is touched.
func TestNoContextIsAFaultOnEveryMethod(t *testing.T) {
	f := newFixture(t)
	plain := context.Background()
	policy := f.buildPolicy(1)
	object := objectstore.NewObjectID()
	edge := f.buildEdge(objectstore.NewObjectID(), objectstore.NewObjectID())
	recovery := f.buildRecovery()

	if _, err := f.store.Policy(plain, policy.PolicyID, 1); !isFault(err, codeNoContext, faults.CategoryValidation) {
		t.Fatalf("Policy without a context must be the no-context fault, got %v", err)
	}
	if _, err := f.store.ActivePolicies(plain, f.clock); !isFault(err, codeNoContext, faults.CategoryValidation) {
		t.Fatalf("ActivePolicies without a context must be the no-context fault, got %v", err)
	}
	if _, err := f.store.RecordsByObject(plain, identity.PlatformTenantID, object); !isFault(err, codeNoContext, faults.CategoryValidation) {
		t.Fatalf("RecordsByObject without a context must be the no-context fault, got %v", err)
	}
	if _, err := f.store.EventsByObject(plain, identity.PlatformTenantID, object, 0, 10); !isFault(err, codeNoContext, faults.CategoryValidation) {
		t.Fatalf("EventsByObject without a context must be the no-context fault, got %v", err)
	}
	if _, err := f.store.EventsByType(plain, identity.PlatformTenantID, lifecyclemodel.EventObjectCommitted, lifecyclemodel.EventID{}, 10); !isFault(err, codeNoContext, faults.CategoryValidation) {
		t.Fatalf("EventsByType without a context must be the no-context fault, got %v", err)
	}
	if _, err := f.store.LatestSeq(plain, identity.PlatformTenantID, object); !isFault(err, codeNoContext, faults.CategoryValidation) {
		t.Fatalf("LatestSeq without a context must be the no-context fault, got %v", err)
	}
	if _, err := f.store.LiveEdgesByInput(plain, identity.PlatformTenantID, object); !isFault(err, codeNoContext, faults.CategoryValidation) {
		t.Fatalf("LiveEdgesByInput without a context must be the no-context fault, got %v", err)
	}
	if _, err := f.store.EdgesByDerived(plain, identity.PlatformTenantID, object); !isFault(err, codeNoContext, faults.CategoryValidation) {
		t.Fatalf("EdgesByDerived without a context must be the no-context fault, got %v", err)
	}
	if _, err := f.store.RecoveryRecord(plain, recovery.ID); !isFault(err, codeNoContext, faults.CategoryValidation) {
		t.Fatalf("RecoveryRecord without a context must be the no-context fault, got %v", err)
	}
	if _, err := f.store.InsertPolicy(plain, nil, policy); !isFault(err, codeNoContext, faults.CategoryValidation) {
		t.Fatalf("InsertPolicy without a context must be the no-context fault, got %v", err)
	}
	if _, err := f.store.InsertLifecycleRecord(plain, nil, f.buildRecord(object, objectstore.ObjectActive, f.clock)); !isFault(err, codeNoContext, faults.CategoryValidation) {
		t.Fatalf("InsertLifecycleRecord without a context must be the no-context fault, got %v", err)
	}
	if err := f.store.AppendEvent(plain, nil, f.buildEvent(object, 1, lifecyclemodel.EventObjectCommitted)); !isFault(err, codeNoContext, faults.CategoryValidation) {
		t.Fatalf("AppendEvent without a context must be the no-context fault, got %v", err)
	}
	if _, err := f.store.InsertLineage(plain, nil, edge); !isFault(err, codeNoContext, faults.CategoryValidation) {
		t.Fatalf("InsertLineage without a context must be the no-context fault, got %v", err)
	}
	if _, err := f.store.InsertRecoveryRecord(plain, nil, recovery); !isFault(err, codeNoContext, faults.CategoryValidation) {
		t.Fatalf("InsertRecoveryRecord without a context must be the no-context fault, got %v", err)
	}
}

// TestEventSequenceUnderTheMutex proves the per-object sequence's fence
// under the store's own transaction: the monotonic appends, the stale
// presentation's conflict sentinel, and the tenant-level facts riding the
// single sequence value without advancing any object's.
func TestEventSequenceUnderTheMutex(t *testing.T) {
	f := newFixture(t)
	object := objectstore.NewObjectID()

	for seq := 1; seq <= 3; seq++ {
		if err := f.store.AppendEvent(f.service, nil, f.buildEvent(object, seq, lifecyclemodel.EventObjectStateChanged)); err != nil {
			t.Fatalf("append %d: %v", seq, err)
		}
	}
	last, err := f.store.LatestSeq(f.service, identity.PlatformTenantID, object)
	if err != nil || last != 3 {
		t.Fatalf("the sequence must be three: %v %d", err, last)
	}
	// The stale presentation loses; the mutex makes the race deterministic.
	if err := f.store.AppendEvent(f.service, nil, f.buildEvent(object, 2, lifecyclemodel.EventObjectArchived)); !errors.Is(err, lifecyclemodel.ErrSeqConflict) {
		t.Fatalf("a stale presentation must be the conflict sentinel, got %v", err)
	}
	// The tenant-level facts ride the single sequence value, repeatedly.
	for i := 0; i < 2; i++ {
		tenantEvent := f.buildEvent(objectstore.ObjectID{}, 1, lifecyclemodel.EventQuotaExceeded)
		if err := f.store.AppendEvent(f.service, nil, tenantEvent); err != nil {
			t.Fatalf("the tenant-level fact %d must land: %v", i, err)
		}
	}
	// The object's sequence never moved.
	last, err = f.store.LatestSeq(f.service, identity.PlatformTenantID, object)
	if err != nil || last != 3 {
		t.Fatalf("the tenant-level facts must not advance any object's sequence: %v %d", err, last)
	}
	// A reserved event type is refused: no shipped code path may emit one.
	reserved := f.buildEvent(object, 4, lifecyclemodel.EventObjectPurged)
	if err := f.store.AppendEvent(f.service, nil, reserved); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("a reserved event type must be the shape fault, got %v", err)
	}
}

// TestClaimIsScopedToTheCallerTenant proves the claim ignores another
// tenant's candidates: the mutex serializes, and the tenant predicate
// scopes.
func TestClaimIsScopedToTheCallerTenant(t *testing.T) {
	f := newFixture(t)
	object := objectstore.NewObjectID()
	if _, err := f.store.InsertLifecycleRecord(f.service, nil, f.buildRecord(object, objectstore.ObjectActive, f.clock)); err != nil {
		t.Fatalf("insert record: %v", err)
	}
	foreignSec, ok := identity.FromContext(f.foreign)
	if !ok {
		t.Fatal("the foreign context must carry its security context")
	}
	claimed, err := f.store.ClaimDueTransitions(f.foreign, nil, foreignSec.Tenant(), 10)
	if err != nil || len(claimed) != 0 {
		t.Fatalf("a foreign tenant's claim must carry nothing: %v %+v", err, claimed)
	}
}

// TestForeignTenantIsIndistinguishableFromMissing proves the tenant wall on
// the student tables: the foreign context's own reads answer the empty list
// and zero, and its writes claiming the platform tenant are the
// wrong-tenant fault — while the two global registries answer it, because
// service data is never tenant-scoped.
func TestForeignTenantIsIndistinguishableFromMissing(t *testing.T) {
	f := newFixture(t)
	foreignSec, ok := identity.FromContext(f.foreign)
	if !ok {
		t.Fatal("the foreign context must carry its security context")
	}
	foreignTenant := foreignSec.Tenant()
	object := objectstore.NewObjectID()
	policy := f.buildPolicy(1)
	edge := f.buildEdge(objectstore.NewObjectID(), object)
	recovery := f.buildRecovery()
	if _, err := f.store.InsertPolicy(f.service, nil, policy); err != nil {
		t.Fatalf("insert policy: %v", err)
	}
	if _, err := f.store.InsertLifecycleRecord(f.service, nil, f.buildRecord(object, objectstore.ObjectActive, f.clock)); err != nil {
		t.Fatalf("insert record: %v", err)
	}
	if err := f.store.AppendEvent(f.service, nil, f.buildEvent(object, 1, lifecyclemodel.EventObjectCommitted)); err != nil {
		t.Fatalf("append event: %v", err)
	}
	if _, err := f.store.InsertLineage(f.service, nil, edge); err != nil {
		t.Fatalf("insert edge: %v", err)
	}
	if _, err := f.store.InsertRecoveryRecord(f.service, nil, recovery); err != nil {
		t.Fatalf("insert recovery: %v", err)
	}

	// The wrong-tenant fault: a parameter claiming a tenant the context
	// does not hold.
	if _, err := f.store.RecordsByObject(f.foreign, identity.PlatformTenantID, object); !isFault(err, codeWrongTenant, faults.CategoryAuthorization) {
		t.Fatalf("a foreign claim on the platform tenant must be the wrong-tenant fault, got %v", err)
	}
	// The wall: the foreign context's own reads answer nothing.
	if listed, err := f.store.RecordsByObject(f.foreign, foreignTenant, object); err != nil || len(listed) != 0 {
		t.Fatalf("a foreign records read must be empty: %v %+v", err, listed)
	}
	if listed, err := f.store.EventsByObject(f.foreign, foreignTenant, object, 0, 10); err != nil || len(listed) != 0 {
		t.Fatalf("a foreign replay must be empty: %v %+v", err, listed)
	}
	if last, err := f.store.LatestSeq(f.foreign, foreignTenant, object); err != nil || last != 0 {
		t.Fatalf("a foreign sequence read must be zero: %v %d", err, last)
	}
	if listed, err := f.store.LiveEdgesByInput(f.foreign, foreignTenant, object); err != nil || len(listed) != 0 {
		t.Fatalf("a foreign live-edge read must be empty: %v %+v", err, listed)
	}
	// A write claiming the platform tenant is the wrong-tenant fault.
	foreignRecord := f.buildRecord(object, objectstore.ObjectDormant, f.clock)
	if _, err := f.store.InsertLifecycleRecord(f.foreign, nil, foreignRecord); !isFault(err, codeWrongTenant, faults.CategoryAuthorization) {
		t.Fatalf("a foreign write claiming the platform tenant must be the wrong-tenant fault, got %v", err)
	}
	// The global registries answer the foreign service context.
	if loaded, err := f.store.Policy(f.foreign, policy.PolicyID, 1); err != nil || loaded.PolicyID != policy.PolicyID {
		t.Fatalf("the policy registry must answer a foreign service context: %v %+v", err, loaded)
	}
	if loaded, err := f.store.RecoveryRecord(f.foreign, recovery.ID); err != nil || loaded.ID != recovery.ID {
		t.Fatalf("the recovery registry must answer a foreign service context: %v %+v", err, loaded)
	}
}

// TestStudentContextReadsNothingAndWritesNothing proves the actor-kind wall:
// a non-service context reads nothing anywhere — the student tables answer
// the clean empty and the global registries the not-found sentinel — and
// every write surface is the denied fault.
func TestStudentContextReadsNothingAndWritesNothing(t *testing.T) {
	f := newFixture(t)
	object := objectstore.NewObjectID()
	policy := f.buildPolicy(1)
	edge := f.buildEdge(objectstore.NewObjectID(), object)
	recovery := f.buildRecovery()
	if _, err := f.store.InsertPolicy(f.service, nil, policy); err != nil {
		t.Fatalf("insert policy: %v", err)
	}
	if _, err := f.store.InsertLifecycleRecord(f.service, nil, f.buildRecord(object, objectstore.ObjectActive, f.clock)); err != nil {
		t.Fatalf("insert record: %v", err)
	}
	if err := f.store.AppendEvent(f.service, nil, f.buildEvent(object, 1, lifecyclemodel.EventObjectCommitted)); err != nil {
		t.Fatalf("append event: %v", err)
	}
	if _, err := f.store.InsertLineage(f.service, nil, edge); err != nil {
		t.Fatalf("insert edge: %v", err)
	}
	if _, err := f.store.InsertRecoveryRecord(f.service, nil, recovery); err != nil {
		t.Fatalf("insert recovery: %v", err)
	}

	if _, err := f.store.Policy(f.student, policy.PolicyID, 1); !errors.Is(err, lifecyclemodel.ErrPolicyNotFound) {
		t.Fatalf("a subject context must not read the policy registry, got %v", err)
	}
	if active, err := f.store.ActivePolicies(f.student, f.clock); err != nil || len(active) != 0 {
		t.Fatalf("a subject context must resolve no policies: %v %+v", err, active)
	}
	if _, err := f.store.RecoveryRecord(f.student, recovery.ID); !errors.Is(err, lifecyclemodel.ErrRecoveryNotFound) {
		t.Fatalf("a subject context must not read the recovery registry, got %v", err)
	}
	if listed, err := f.store.RecordsByObject(f.student, identity.PlatformTenantID, object); err != nil || len(listed) != 0 {
		t.Fatalf("a subject records read must be empty: %v %+v", err, listed)
	}
	if listed, err := f.store.EventsByObject(f.student, identity.PlatformTenantID, object, 0, 10); err != nil || len(listed) != 0 {
		t.Fatalf("a subject replay must be empty: %v %+v", err, listed)
	}
	if last, err := f.store.LatestSeq(f.student, identity.PlatformTenantID, object); err != nil || last != 0 {
		t.Fatalf("a subject sequence read must be zero: %v %d", err, last)
	}
	if listed, err := f.store.LiveEdgesByInput(f.student, identity.PlatformTenantID, object); err != nil || len(listed) != 0 {
		t.Fatalf("a subject live-edge read must be empty: %v %+v", err, listed)
	}
	if _, err := f.store.InsertPolicy(f.student, nil, f.buildPolicy(1)); !isFault(err, codeDenied, faults.CategoryAuthorization) {
		t.Fatalf("InsertPolicy by a subject context must be the denied fault, got %v", err)
	}
	if _, err := f.store.InsertLifecycleRecord(f.student, nil, f.buildRecord(object, objectstore.ObjectDormant, f.clock)); !isFault(err, codeDenied, faults.CategoryAuthorization) {
		t.Fatalf("InsertLifecycleRecord by a subject context must be the denied fault, got %v", err)
	}
	if err := f.store.AppendEvent(f.student, nil, f.buildEvent(object, 2, lifecyclemodel.EventObjectStateChanged)); !isFault(err, codeDenied, faults.CategoryAuthorization) {
		t.Fatalf("AppendEvent by a subject context must be the denied fault, got %v", err)
	}
	if _, err := f.store.InsertLineage(f.student, nil, edge); !isFault(err, codeDenied, faults.CategoryAuthorization) {
		t.Fatalf("InsertLineage by a subject context must be the denied fault, got %v", err)
	}
	if err := f.store.CloseEdge(f.student, nil, identity.PlatformTenantID, edge.ID, f.clock); !isFault(err, codeDenied, faults.CategoryAuthorization) {
		t.Fatalf("CloseEdge by a subject context must be the denied fault, got %v", err)
	}
	if _, err := f.store.InsertRecoveryRecord(f.student, nil, f.buildRecovery()); !isFault(err, codeDenied, faults.CategoryAuthorization) {
		t.Fatalf("InsertRecoveryRecord by a subject context must be the denied fault, got %v", err)
	}
	if err := f.store.FinishRecoveryRecord(f.student, nil, recovery.ID, lifecyclemodel.OutcomeSucceeded, f.clock, "drill-log://fixture"); !isFault(err, codeDenied, faults.CategoryAuthorization) {
		t.Fatalf("FinishRecoveryRecord by a subject context must be the denied fault, got %v", err)
	}
	// The denials touched nothing.
	if last, err := f.store.LatestSeq(f.service, identity.PlatformTenantID, object); err != nil || last != 1 {
		t.Fatalf("the denied writes must touch nothing: %v %d", err, last)
	}
	if loaded, err := f.store.RecoveryRecord(f.service, recovery.ID); err != nil || loaded.Outcome != lifecyclemodel.OutcomeRunning {
		t.Fatalf("the denied finish must touch nothing: %v %+v", err, loaded)
	}
}

// TestConcurrentAccessIsRaceClean proves the mutex is the transaction:
// concurrent appends over many objects never lose a sequence and never
// duplicate a row.
func TestConcurrentAccessIsRaceClean(t *testing.T) {
	f := newFixture(t)
	objects := make([]objectstore.ObjectID, 8)
	for i := range objects {
		objects[i] = objectstore.NewObjectID()
	}
	var group sync.WaitGroup
	for worker := 0; worker < len(objects); worker++ {
		group.Add(1)
		go func(object objectstore.ObjectID) {
			defer group.Done()
			for seq := 1; seq <= 5; seq++ {
				if err := f.store.AppendEvent(f.service, nil, f.buildEvent(object, seq, lifecyclemodel.EventObjectStateChanged)); err != nil {
					t.Errorf("append %d: %v", seq, err)
					return
				}
			}
		}(objects[worker])
	}
	group.Wait()
	// Every object's sequence reached five: no append was lost.
	for _, object := range objects {
		last, err := f.store.LatestSeq(f.service, identity.PlatformTenantID, object)
		if err != nil || last != 5 {
			t.Fatalf("every object's sequence must reach five: %v %d", err, last)
		}
	}
}

// TestActivatePolicyAppendsVersions proves the versioning mechanism under
// the mutex: activation appends the next version, closes the predecessor's
// window, inherits the scope, and refuses a caller that moved late or named
// an unknown policy.
func TestActivatePolicyAppendsVersions(t *testing.T) {
	f := newFixture(t)
	policy := f.buildPolicy(1)
	if _, err := f.store.InsertPolicy(f.service, nil, policy); err != nil {
		t.Fatalf("insert policy: %v", err)
	}
	later := f.clock.Add(2 * time.Hour)
	document := []byte(`{"v":1,"policy":"fixture.standard","transitions":[]}`)
	activated, err := f.store.ActivatePolicy(f.service, nil, policy.PolicyID, 1, document, policy.CreatedBy, later)
	if err != nil {
		t.Fatalf("activate policy: %v", err)
	}
	if activated.Version != 2 || activated.State != lifecyclemodel.PolicyActive {
		t.Fatalf("the activation must append the second active version: %+v", activated)
	}
	if activated.AppliesShape != policy.AppliesShape || !bytes.Equal(activated.Document, document) {
		t.Fatalf("the activation must inherit the scope and carry the new document: %+v", activated)
	}
	predecessor, err := f.store.Policy(f.service, policy.PolicyID, 1)
	if err != nil || !predecessor.EffectiveTo.Equal(later) {
		t.Fatalf("the predecessor's window must close at the activation: %v %+v", err, predecessor)
	}
	// The caller that saw the closed version moved late.
	if _, err := f.store.ActivatePolicy(f.service, nil, policy.PolicyID, 1, document, policy.CreatedBy, later); !errors.Is(err, lifecyclemodel.ErrPolicyStale) {
		t.Fatalf("a stale activation must be the stale sentinel, got %v", err)
	}
	// An unknown policy is not-found.
	if _, err := f.store.ActivatePolicy(f.service, nil, lifecyclemodel.NewPolicyID(), 1, document, policy.CreatedBy, later); !errors.Is(err, lifecyclemodel.ErrPolicyNotFound) {
		t.Fatalf("an unknown activation must be not-found, got %v", err)
	}
	// The duplicate insert is the exists sentinel.
	fresh := f.buildPolicy(1)
	if _, err := f.store.InsertPolicy(f.service, nil, fresh); err != nil {
		t.Fatalf("insert fresh policy: %v", err)
	}
	if _, err := f.store.InsertPolicy(f.service, nil, fresh); err == nil || !errors.Is(err, lifecyclemodel.ErrPolicyExists) {
		t.Fatalf("the duplicate (id, version) pair must be the exists sentinel, got %v", err)
	}
}

// TestActivePoliciesResolvesTheWindow proves the in-force resolution: only
// the active versions whose effective window contains the moment answer,
// and the answer is deterministic by identifier then version.
func TestActivePoliciesResolvesTheWindow(t *testing.T) {
	f := newFixture(t)
	inForce := f.buildPolicy(1)
	future := f.buildPolicy(1)
	future.EffectiveFrom = f.clock.Add(time.Hour)
	deprecated := f.buildPolicy(1)
	deprecated.State = lifecyclemodel.PolicyDeprecated
	closed := f.buildPolicy(1)
	closed.EffectiveFrom = f.clock.Add(-2 * time.Hour)
	closed.EffectiveTo = f.clock.Add(-time.Hour)
	for _, policy := range []lifecyclemodel.PolicyRecord{inForce, future, deprecated, closed} {
		if _, err := f.store.InsertPolicy(f.service, nil, policy); err != nil {
			t.Fatalf("insert policy: %v", err)
		}
	}
	active, err := f.store.ActivePolicies(f.service, f.clock)
	if err != nil {
		t.Fatalf("active policies: %v", err)
	}
	if len(active) != 1 || active[0].PolicyID != inForce.PolicyID {
		t.Fatalf("only the in-force version may resolve: %+v", active)
	}
	// The future version resolves once its window opens.
	active, err = f.store.ActivePolicies(f.service, f.clock.Add(2*time.Hour))
	if err != nil || len(active) != 2 {
		t.Fatalf("the opened window must resolve too: %v %+v", err, active)
	}
	if active[0].Version != active[1].Version || bytes.Compare(active[0].PolicyID[:], active[1].PolicyID[:]) >= 0 {
		t.Fatalf("the resolution must be deterministic by identifier: %+v", active)
	}
}

// TestClaimOrdersCandidatesOldestFirst proves the claim's shape: only the
// active and dormant rows of the caller's tenant, oldest entry first,
// bounded by the limit, with a non-positive limit the empty claim.
func TestClaimOrdersCandidatesOldestFirst(t *testing.T) {
	f := newFixture(t)
	first := objectstore.NewObjectID()
	second := objectstore.NewObjectID()
	third := objectstore.NewObjectID()
	if _, err := f.store.InsertLifecycleRecord(f.service, nil, f.buildRecord(second, objectstore.ObjectDormant, f.clock.Add(2*time.Minute))); err != nil {
		t.Fatalf("insert second: %v", err)
	}
	if _, err := f.store.InsertLifecycleRecord(f.service, nil, f.buildRecord(first, objectstore.ObjectActive, f.clock.Add(time.Minute))); err != nil {
		t.Fatalf("insert first: %v", err)
	}
	if _, err := f.store.InsertLifecycleRecord(f.service, nil, f.buildRecord(third, objectstore.ObjectQuarantined, f.clock)); err != nil {
		t.Fatalf("insert quarantined: %v", err)
	}
	claimed, err := f.store.ClaimDueTransitions(f.service, nil, identity.PlatformTenantID, 1)
	if err != nil || len(claimed) != 1 || claimed[0].Object != first {
		t.Fatalf("the bounded claim must take the oldest candidate: %v %+v", err, claimed)
	}
	claimed, err = f.store.ClaimDueTransitions(f.service, nil, identity.PlatformTenantID, 10)
	if err != nil || len(claimed) != 2 || claimed[0].Object != first || claimed[1].Object != second {
		t.Fatalf("the claim must order oldest first and skip the quarantined row: %v %+v", err, claimed)
	}
	claimed, err = f.store.ClaimDueTransitions(f.service, nil, identity.PlatformTenantID, 0)
	if err != nil || len(claimed) != 0 {
		t.Fatalf("a non-positive limit must be the empty claim: %v %+v", err, claimed)
	}
	// The claim wrote nothing: the history is unchanged.
	history, err := f.store.RecordsByObject(f.service, identity.PlatformTenantID, first)
	if err != nil || len(history) != 1 {
		t.Fatalf("the claim must not edit history: %v %+v", err, history)
	}
}

// TestEventsByTypePollsByIdentifier proves the consumption poll's local
// shape: the pages ascend by identifier and a non-positive limit is the
// empty page.
func TestEventsByTypePollsByIdentifier(t *testing.T) {
	f := newFixture(t)
	first := objectstore.NewObjectID()
	second := objectstore.NewObjectID()
	for _, object := range []objectstore.ObjectID{first, second} {
		if err := f.store.AppendEvent(f.service, nil, f.buildEvent(object, 1, lifecyclemodel.EventObjectCommitted)); err != nil {
			t.Fatalf("append committed: %v", err)
		}
	}
	page, err := f.store.EventsByType(f.service, identity.PlatformTenantID, lifecyclemodel.EventObjectCommitted, lifecyclemodel.EventID{}, 10)
	if err != nil || len(page) != 2 {
		t.Fatalf("the poll must carry both committed events: %v %+v", err, page)
	}
	if bytes.Compare(page[0].ID[:], page[1].ID[:]) >= 0 {
		t.Fatalf("the poll must ascend by identifier: %+v", page)
	}
	rest, err := f.store.EventsByType(f.service, identity.PlatformTenantID, lifecyclemodel.EventObjectCommitted, page[0].ID, 10)
	if err != nil || len(rest) != 1 || rest[0].ID != page[1].ID {
		t.Fatalf("the cursor must page past the first: %v %+v", err, rest)
	}
	if listed, err := f.store.EventsByType(f.service, identity.PlatformTenantID, lifecyclemodel.EventObjectCommitted, lifecyclemodel.EventID{}, -1); err != nil || len(listed) != 0 {
		t.Fatalf("a negative limit must be the empty page: %v %+v", err, listed)
	}
}

// TestLineageLifecycleClosesAndKeepsHistory proves the edge lifecycle: the
// live walk sees the open edge, the close is once, the derived listing
// keeps the closed edge, and the latest binding is a valid insert too.
func TestLineageLifecycleClosesAndKeepsHistory(t *testing.T) {
	f := newFixture(t)
	derived := objectstore.NewObjectID()
	input := objectstore.NewObjectID()
	edge := f.buildEdge(derived, input)
	if _, err := f.store.InsertLineage(f.service, nil, edge); err != nil {
		t.Fatalf("insert edge: %v", err)
	}
	latest := lifecyclemodel.LineageRecord{
		ID:            lifecyclemodel.NewLineageEdgeID(),
		Tenant:        identity.PlatformTenantID,
		DerivedObject: derived,
		InputObject:   input,
		BindingMode:   lifecyclemodel.BindingLatest,
		TransformKind: "fixture.summarize",
		TransformRun:  "run-fixture-latest",
		ValidFrom:     f.clock,
	}
	if _, err := f.store.InsertLineage(f.service, nil, latest); err != nil {
		t.Fatalf("insert latest edge: %v", err)
	}
	live, err := f.store.LiveEdgesByInput(f.service, identity.PlatformTenantID, input)
	if err != nil || len(live) != 2 {
		t.Fatalf("both edges must be live: %v %+v", err, live)
	}
	closedAt := f.clock.Add(time.Minute)
	if err := f.store.CloseEdge(f.service, nil, identity.PlatformTenantID, edge.ID, closedAt); err != nil {
		t.Fatalf("close edge: %v", err)
	}
	if err := f.store.CloseEdge(f.service, nil, identity.PlatformTenantID, edge.ID, closedAt); !errors.Is(err, lifecyclemodel.ErrLineageNotFound) {
		t.Fatalf("a closed edge must be not-found on the second close, got %v", err)
	}
	if err := f.store.CloseEdge(f.service, nil, identity.PlatformTenantID, lifecyclemodel.NewLineageEdgeID(), closedAt); !errors.Is(err, lifecyclemodel.ErrLineageNotFound) {
		t.Fatalf("an absent edge must be not-found, got %v", err)
	}
	live, err = f.store.LiveEdgesByInput(f.service, identity.PlatformTenantID, input)
	if err != nil || len(live) != 1 || live[0].ID != latest.ID {
		t.Fatalf("only the latest edge must remain live: %v %+v", err, live)
	}
	history, err := f.store.EdgesByDerived(f.service, identity.PlatformTenantID, derived)
	if err != nil || len(history) != 2 {
		t.Fatalf("the derived listing must keep the closed edge: %v %+v", err, history)
	}
	for _, rec := range history {
		if rec.ID == edge.ID && !rec.ValidTo.Equal(closedAt) {
			t.Fatalf("the closed edge must carry its close time: %+v", rec)
		}
	}
	// The duplicate insert is the duplicate fault.
	if _, err := f.store.InsertLineage(f.service, nil, edge); err == nil || !isFault(err, codeDuplicateRecord, faults.CategoryInternal) {
		t.Fatalf("the duplicate edge must be the duplicate fault, got %v", err)
	}
}

// TestRecoveryLifecycleRunsToItsTerminalOutcome proves the recovery
// lifecycle's local shape: the running insert, the terminal refusals, the
// finish, the finished read, and the second finish's not-found.
func TestRecoveryLifecycleRunsToItsTerminalOutcome(t *testing.T) {
	f := newFixture(t)
	recovery := f.buildRecovery()
	if _, err := f.store.InsertRecoveryRecord(f.service, nil, recovery); err != nil {
		t.Fatalf("insert recovery: %v", err)
	}
	finishedAt := f.clock.Add(10 * time.Minute)
	if err := f.store.FinishRecoveryRecord(f.service, nil, recovery.ID, lifecyclemodel.OutcomeRunning, finishedAt, "drill-log://fixture"); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("a non-terminal outcome must be the shape fault, got %v", err)
	}
	if err := f.store.FinishRecoveryRecord(f.service, nil, recovery.ID, lifecyclemodel.OutcomeSucceeded, time.Time{}, "drill-log://fixture"); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("a finish without its time must be the shape fault, got %v", err)
	}
	if err := f.store.FinishRecoveryRecord(f.service, nil, recovery.ID, lifecyclemodel.OutcomeSucceeded, finishedAt, ""); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("a finish without its evidence must be the shape fault, got %v", err)
	}
	if err := f.store.FinishRecoveryRecord(f.service, nil, recovery.ID, lifecyclemodel.OutcomeFailed, finishedAt, "drill-log://fixture-failed"); err != nil {
		t.Fatalf("finish recovery: %v", err)
	}
	loaded, err := f.store.RecoveryRecord(f.service, recovery.ID)
	if err != nil || loaded.Outcome != lifecyclemodel.OutcomeFailed || !loaded.FinishedAt.Equal(finishedAt) || loaded.EvidenceRef != "drill-log://fixture-failed" {
		t.Fatalf("the finished record must carry its facts: %v %+v", err, loaded)
	}
	if err := f.store.FinishRecoveryRecord(f.service, nil, recovery.ID, lifecyclemodel.OutcomeSucceeded, finishedAt, "drill-log://fixture"); !errors.Is(err, lifecyclemodel.ErrRecoveryNotFound) {
		t.Fatalf("the second finish must be not-found, got %v", err)
	}
	// A terminal-shaped insert lands whole, and the duplicate is refused.
	whole := lifecyclemodel.RecoveryRecord{
		ID:           lifecyclemodel.NewRecoveryID(),
		ManifestKind: lifecyclemodel.ManifestBackup,
		Manifest:     []byte(`{"v":1,"sample":2}`),
		StartedAt:    f.clock,
		FinishedAt:   finishedAt,
		Outcome:      lifecyclemodel.OutcomeSucceeded,
		EvidenceRef:  "backup-log://fixture",
	}
	if _, err := f.store.InsertRecoveryRecord(f.service, nil, whole); err != nil {
		t.Fatalf("insert finished recovery: %v", err)
	}
	if _, err := f.store.InsertRecoveryRecord(f.service, nil, whole); !isFault(err, codeDuplicateRecord, faults.CategoryInternal) {
		t.Fatalf("the duplicate recovery must be the duplicate fault, got %v", err)
	}
	if _, err := f.store.RecoveryRecord(f.service, lifecyclemodel.NewRecoveryID()); !errors.Is(err, lifecyclemodel.ErrRecoveryNotFound) {
		t.Fatalf("an unknown recovery must be not-found, got %v", err)
	}
	// The duplicate history row is the duplicate fault too.
	record := f.buildRecord(objectstore.NewObjectID(), objectstore.ObjectActive, f.clock)
	if _, err := f.store.InsertLifecycleRecord(f.service, nil, record); err != nil {
		t.Fatalf("insert record: %v", err)
	}
	if _, err := f.store.InsertLifecycleRecord(f.service, nil, record); !isFault(err, codeDuplicateRecord, faults.CategoryInternal) {
		t.Fatalf("the duplicate history row must be the duplicate fault, got %v", err)
	}
}

// TestContractSuite runs the full shared contract suite, isolation probes
// included, against the in-memory store as its own peer: the memory model
// and the database are held to one contract on the one property where
// silent divergence would be a breach instead of a bug. The pair's
// transaction surface hands the writes a nil Runner — the memory store's
// transaction is its mutex, so the runner parameter is accepted and unused.
func TestContractSuite(t *testing.T) {
	storetest.RunContract(t, func(storetest.TB) storetest.StorePair {
		store := New()
		if store == nil {
			t.Fatal("the memory store must construct")
		}
		return storetest.StorePair{
			Primary: store,
			Peer:    store,
			InTx: func(ctx context.Context, fn func(ctx context.Context, r persistence.Runner) error) error {
				return fn(ctx, nil)
			},
		}
	}, func() time.Time { return time.Now().UTC() })
}
