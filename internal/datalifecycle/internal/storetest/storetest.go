// Package storetest holds the datalifecycle's shared store contract suite:
// one suite, run against the in-memory store and the PostgreSQL store
// alike, so the two stores are held to the same contract — including the
// isolation probes, the one property that is a breach when wrong rather
// than a bug. The suite is a plain production package with no testing
// import, exactly the pattern the identity, jobs, scheduler and objectstore
// store suites established: it declares its own TB interface, satisfied
// structurally by *testing.T.
//
// It does not own: store implementations, the lifecycle engine's policy
// math, or the fault taxonomy. It probes the lifecyclemodel.Store
// contract: no context is a fault before any state is touched, a foreign
// tenant's questions answer exactly as missing rows would, a non-service
// actor reads nothing and writes nothing at all while the two global
// registries answer service actors of every tenant, the event sequence is
// fenced on the last-plus-one with the retryable conflict sentinel, the
// emit guard refuses a reserved event type in both stores, and every
// coupling — the policy scope, the trigger facts, the lineage binding, the
// recovery finish — refuses the same shape both stores refuse.
//
// The contract's writes receive the caller's persistence.Runner, so the
// pair carries the transaction surface the suite's writes run through: the
// PostgreSQL factory hands the pair the pool's own Runner transaction, and
// the memory factory hands it the nil-Runner shape the memory store accepts
// and ignores, its transaction being the mutex.
package storetest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle/internal/lifecyclemodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// TB is the suite's view of a test driver: the structural subset of
// *testing.T the suite needs, so the suite stays a production package.
type TB interface {
	Helper()
	Fatalf(format string, args ...any)
	Errorf(format string, args ...any)
	Fatal(args ...any)
	Cleanup(f func())
}

// StorePair carries the two store instances one contract run probes plus
// the transaction surface the contract's Runner-parameterized writes run
// through. The memory factory returns the store as its own peer
// (single-instance semantics) and a transaction that hands the write a nil
// Runner — the memory store's transaction is its mutex, so the runner is
// accepted and unused; the PostgreSQL factory returns two stores over one
// pool (cross-instance guarantees) and the pool's own WithRunnerTx as the
// transaction surface, the one agreed way a business operation spans the
// store's statements.
type StorePair struct {
	Primary lifecyclemodel.Store
	Peer    lifecyclemodel.Store
	// InTx runs one write callback inside the pair's transaction, handing it
	// the Runner the contract's writes require, and commits when the callback
	// succeeds — the suite's stand-in for the engine's own commit path.
	InTx func(ctx context.Context, fn func(ctx context.Context, r persistence.Runner) error) error
}

// Factory builds one fresh pair for one suite section: the state a section
// sees is born with it, so no section can inherit another's rows.
type Factory func(tb TB) StorePair

// RunContract runs the full datalifecycle store contract suite as
// sequential sections, each against a fresh pair from the factory: the
// versioned policies, the transition history, the per-object event log,
// the lineage edges, the recovery records, the sweeper claim, the
// isolation probes, and the cross-instance guarantees. The now function
// supplies the suite's reference clock; the factory decides how the stores
// judge their own time.
func RunContract(tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	ctx := context.Background()
	contractPolicies(ctx, section(tb, "policies"), factory, now)
	contractRecords(ctx, section(tb, "records"), factory, now)
	contractEvents(ctx, section(tb, "events"), factory, now)
	contractLineage(ctx, section(tb, "lineage"), factory, now)
	contractRecovery(ctx, section(tb, "recovery"), factory, now)
	contractClaim(ctx, section(tb, "claim"), factory, now)
	contractIsolationProbes(ctx, section(tb, "isolation-probes"), factory, now)
	contractCrossInstance(ctx, section(tb, "cross-instance"), factory, now)
}

// The store fault codes the suite probes: fixed technical identifiers both
// stores declare locally with the same names and values, so the suite holds
// them to the same strings — the crypt package precedent.
const (
	codeNoContext   = "LIFECYCLE-NO-CONTEXT"
	codeDenied      = "LIFECYCLE-DENIED"
	codeWrongTenant = "LIFECYCLE-WRONG-TENANT"
	codeRecordShape = "LIFECYCLE-RECORD-SHAPE"
)

// The suite's fixed documents: the policy document's seed-shaped form and
// its activated successor, additive-only serialized contracts compared
// semantically because jsonb renders canonically.
const (
	contractPolicyDocument    = `{"v":1,"policy":"contract.standard","states":{"on_commit":"active"},"transitions":[],"retention":{"class":"standard","floor_days":90},"verify_reads":"full"}`
	contractPolicyDocumentTwo = `{"v":1,"policy":"contract.standard","states":{"on_commit":"active"},"transitions":[{"when":{"state":"active","last_read_before_days":180},"to":"dormant"}],"retention":{"class":"standard","floor_days":90},"verify_reads":"full"}`
	contractEventPayload      = `{"v":1,"facts":{"shape":"contract"}}`
	contractRecoveryManifest  = `{"v":1,"sample":3}`
)

// serviceContext builds the platform tenant's service security context: the
// suite's service operations run as a fresh service principal per suite
// run.
func serviceContext(tb TB) identity.SecurityContext {
	tb.Helper()
	sec, err := identity.NewServiceContext(identity.NewPrincipalID(), identity.PlatformTenantID)
	if err != nil {
		tb.Fatalf("constructing the service context failed: %v", err)
	}
	return sec
}

// subjectContext builds one student principal's security context in the
// platform tenant: the non-service actor whose every question the walls
// answer with nothing.
func subjectContext(tb TB, principal identity.PrincipalID) identity.SecurityContext {
	tb.Helper()
	sec, err := identity.NewRehydratedContext(principal, identity.PlatformTenantID)
	if err != nil {
		tb.Fatalf("constructing the subject context failed: %v", err)
	}
	return sec
}

// foreignContext builds a service security context in a tenant that owns
// nothing: the wrong-tenant probes' actor.
func foreignContext(tb TB) identity.SecurityContext {
	tb.Helper()
	sec, err := identity.NewServiceContext(identity.NewPrincipalID(), identity.TenantID{0x11})
	if err != nil {
		tb.Fatalf("constructing the foreign service context failed: %v", err)
	}
	return sec
}

// foreignSubjectContext builds a student principal's security context in
// the foreign tenant: the actor-kind wall's probe on the global registries.
func foreignSubjectContext(tb TB) identity.SecurityContext {
	tb.Helper()
	sec, err := identity.NewRehydratedContext(identity.NewPrincipalID(), identity.TenantID{0x11})
	if err != nil {
		tb.Fatalf("constructing the foreign subject context failed: %v", err)
	}
	return sec
}

// withActor returns a context carrying the actor's security context and, with
// it, the row-level security stamp the persistence Runner writes into every
// transaction the context opens: one attach, both halves.
func withActor(ctx context.Context, sec identity.SecurityContext) context.Context {
	return identity.WithContext(ctx, sec)
}

// write runs one write callback inside the pair's transaction and fails the
// section when it errors: the suite's stand-in for the engine's commit path.
func write(ctx context.Context, tb TB, pair StorePair, fn func(ctx context.Context, r persistence.Runner) error) {
	tb.Helper()
	if pair.InTx == nil {
		tb.Fatalf("the contract pair carries no transaction surface")
	}
	if err := pair.InTx(ctx, fn); err != nil {
		tb.Fatalf("the caller's transaction failed: %v", err)
	}
}

// attempt runs one write callback inside the pair's transaction and returns
// the error the store answered: the refused-write probes read it, and the
// transaction's rollback keeps every refusal state-free.
func attempt(ctx context.Context, pair StorePair, fn func(ctx context.Context, r persistence.Runner) error) error {
	return pair.InTx(ctx, fn)
}

// The suite's record builders. Times arrive explicitly so the orderings the
// sections assert are built, never sampled.

// newSystemPolicy builds one complete system-default-shaped policy version.
func newSystemPolicy(tb TB, at time.Time) lifecyclemodel.PolicyRecord {
	tb.Helper()
	stamp := stored(at)
	return lifecyclemodel.PolicyRecord{
		PolicyID:      lifecyclemodel.NewPolicyID(),
		Version:       1,
		AppliesShape:  lifecyclemodel.AppliesSystem,
		Document:      []byte(contractPolicyDocument),
		EffectiveFrom: stamp,
		State:         lifecyclemodel.PolicyActive,
		CreatedBy:     identity.NewPrincipalID(),
		CreatedAt:     stamp,
	}
}

// newTenantPolicy builds one complete tenant-shaped policy version.
func newTenantPolicy(tb TB, at time.Time) lifecyclemodel.PolicyRecord {
	tb.Helper()
	rec := newSystemPolicy(tb, at)
	rec.AppliesShape = lifecyclemodel.AppliesTenant
	rec.AppliesTenant = identity.PlatformTenantID
	return rec
}

// newPolicyTriggeredRecord builds one transition history row whose trigger
// is a policy rule, with its own fresh policy reference.
func newPolicyTriggeredRecord(tb TB, object objectstore.ObjectID, state objectstore.ObjectState, at time.Time) lifecyclemodel.LifecycleRecord {
	tb.Helper()
	policy := lifecyclemodel.NewPolicyID()
	return lifecyclemodel.LifecycleRecord{
		ID:            lifecyclemodel.NewLifecycleRecordID(),
		Tenant:        identity.PlatformTenantID,
		Object:        object,
		State:         state,
		EnteredAt:     stored(at),
		TriggerKind:   lifecyclemodel.TriggerPolicy,
		TriggerRef:    policy.String(),
		TriggerRule:   "inactivity-timer",
		PolicyRef:     policy,
		PolicyVersion: 1,
	}
}

// newOperatorRecord builds one transition history row whose trigger is an
// operator principal.
func newOperatorRecord(tb TB, object objectstore.ObjectID, state objectstore.ObjectState, at time.Time) lifecyclemodel.LifecycleRecord {
	tb.Helper()
	return lifecyclemodel.LifecycleRecord{
		ID:          lifecyclemodel.NewLifecycleRecordID(),
		Tenant:      identity.PlatformTenantID,
		Object:      object,
		State:       state,
		EnteredAt:   stored(at),
		TriggerKind: lifecyclemodel.TriggerOperator,
		TriggerRef:  identity.NewPrincipalID().String(),
	}
}

// newObjectEvent builds one complete per-object event.
func newObjectEvent(tb TB, object objectstore.ObjectID, seq int, eventType lifecyclemodel.EventType, at time.Time) lifecyclemodel.EventRecord {
	tb.Helper()
	return lifecyclemodel.EventRecord{
		ID:             lifecyclemodel.NewEventID(),
		Tenant:         identity.PlatformTenantID,
		Object:         object,
		Seq:            seq,
		Type:           eventType,
		PayloadVersion: 1,
		Payload:        []byte(contractEventPayload),
		OccurredAt:     stored(at),
		RecordedAt:     stored(at),
		Correlation:    fmt.Sprintf("contract-%d", seq),
	}
}

// newTenantEvent builds one complete tenant-level audit event: no object,
// the single sequence value.
func newTenantEvent(tb TB, eventType lifecyclemodel.EventType, at time.Time) lifecyclemodel.EventRecord {
	tb.Helper()
	return lifecyclemodel.EventRecord{
		ID:             lifecyclemodel.NewEventID(),
		Tenant:         identity.PlatformTenantID,
		Seq:            1,
		Type:           eventType,
		PayloadVersion: 1,
		Payload:        []byte(contractEventPayload),
		OccurredAt:     stored(at),
		RecordedAt:     stored(at),
		Correlation:    "contract-tenant",
	}
}

// newPinnedEdge builds one complete lineage edge pinned to an input
// version.
func newPinnedEdge(tb TB, derived objectstore.ObjectID, input objectstore.ObjectID, at time.Time) lifecyclemodel.LineageRecord {
	tb.Helper()
	return lifecyclemodel.LineageRecord{
		ID:            lifecyclemodel.NewLineageEdgeID(),
		Tenant:        identity.PlatformTenantID,
		DerivedObject: derived,
		InputObject:   input,
		InputVersion:  3,
		BindingMode:   lifecyclemodel.BindingPinned,
		TransformKind: "contract.embed",
		TransformRun:  "run-contract-1",
		ValidFrom:     stored(at),
	}
}

// newLatestEdge builds one complete lineage edge following the input's
// latest truth.
func newLatestEdge(tb TB, derived objectstore.ObjectID, input objectstore.ObjectID, at time.Time) lifecyclemodel.LineageRecord {
	tb.Helper()
	return lifecyclemodel.LineageRecord{
		ID:            lifecyclemodel.NewLineageEdgeID(),
		Tenant:        identity.PlatformTenantID,
		DerivedObject: derived,
		InputObject:   input,
		BindingMode:   lifecyclemodel.BindingLatest,
		TransformKind: "contract.embed",
		TransformRun:  "run-contract-2",
		ValidFrom:     stored(at),
	}
}

// newRecovery builds one complete running drill record.
func newRecovery(tb TB, at time.Time) lifecyclemodel.RecoveryRecord {
	tb.Helper()
	return lifecyclemodel.RecoveryRecord{
		ID:           lifecyclemodel.NewRecoveryID(),
		ManifestKind: lifecyclemodel.ManifestDrill,
		Manifest:     []byte(contractRecoveryManifest),
		StartedAt:    stored(at),
		Outcome:      lifecyclemodel.OutcomeRunning,
	}
}

// activeVersionsOf collects one policy's active version numbers from the
// resolved rows: the assertion helper that stays correct beside the
// migration-seeded system default the PostgreSQL registry carries.
func activeVersionsOf(tb TB, records []lifecyclemodel.PolicyRecord, id lifecyclemodel.PolicyID) []int {
	tb.Helper()
	var versions []int
	for _, rec := range records {
		if rec.PolicyID == id {
			versions = append(versions, rec.Version)
		}
	}
	return versions
}

// contractPolicies proves the versioned policy registry: the insert
// round-trip, the exists sentinel, the load's not-found sentinel, the
// activation's append-never-edit shape — the predecessor's window closes,
// the next version resolves, the stale fence refuses — and the
// active-window resolution that excludes closed windows, future windows
// and drafts. The scope coupling refuses the shapes the database CHECK
// refuses.
func contractPolicies(ctx context.Context, tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withActor(ctx, serviceContext(tb))
	platform := identity.PlatformTenantID

	rec := newSystemPolicy(tb, now())
	var storedRec lifecyclemodel.PolicyRecord
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		var err error
		storedRec, err = pair.Primary.InsertPolicy(ctx, r, rec)
		return err
	})
	if storedRec.PolicyID != rec.PolicyID || storedRec.Version != 1 || storedRec.State != lifecyclemodel.PolicyActive {
		tb.Fatalf("the inserted policy did not round-trip: %+v vs %+v", storedRec, rec)
	}
	loaded, err := pair.Primary.Policy(service, rec.PolicyID, 1)
	if err != nil {
		tb.Fatalf("loading the policy version failed: %v", err)
	}
	if loaded.AppliesShape != lifecyclemodel.AppliesSystem || loaded.AppliesValue != "" || !loaded.AppliesTenant.IsZero() {
		tb.Fatalf("the loaded scope drifted: %+v", loaded)
	}
	if !sameJSON(tb, loaded.Document, rec.Document) {
		tb.Fatalf("the policy document did not round-trip semantically: %s vs %s", loaded.Document, rec.Document)
	}
	if !loaded.EffectiveFrom.Equal(rec.EffectiveFrom) || !loaded.EffectiveTo.IsZero() {
		tb.Fatalf("the loaded window drifted: %+v", loaded)
	}

	// The (id, version) pair is the row: re-inserting it is the exists
	// sentinel, whatever document it carries.
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertPolicy(ctx, r, rec)
		return err
	})
	if !errors.Is(err, lifecyclemodel.ErrPolicyExists) {
		tb.Fatalf("re-inserting the policy version must be the exists sentinel, got %v", err)
	}
	if _, err := pair.Primary.Policy(service, lifecyclemodel.NewPolicyID(), 1); !errors.Is(err, lifecyclemodel.ErrPolicyNotFound) {
		tb.Fatalf("an unknown policy version must be the not-found sentinel, got %v", err)
	}

	// Activation appends the next version and closes the predecessor's
	// window: the old row keeps its document, the new row resolves, and the
	// registry holds one in-force version of the policy.
	activatedAt := now().Add(time.Minute)
	activatedBy := identity.NewPrincipalID()
	var next lifecyclemodel.PolicyRecord
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		var err error
		next, err = pair.Primary.ActivatePolicy(ctx, r, rec.PolicyID, 1, []byte(contractPolicyDocumentTwo), activatedBy, stored(activatedAt))
		return err
	})
	if next.Version != 2 || next.State != lifecyclemodel.PolicyActive || !next.EffectiveFrom.Equal(stored(activatedAt)) {
		tb.Fatalf("the activation must append the second version: %+v", next)
	}
	if next.AppliesShape != rec.AppliesShape || next.AppliesValue != rec.AppliesValue {
		tb.Fatalf("the activation must inherit the policy's scope: %+v", next)
	}
	predecessor, err := pair.Primary.Policy(service, rec.PolicyID, 1)
	if err != nil {
		tb.Fatalf("reloading the predecessor failed: %v", err)
	}
	if predecessor.EffectiveTo.IsZero() || !predecessor.EffectiveTo.Equal(stored(activatedAt)) {
		tb.Fatalf("the activation must close the predecessor's window: %+v", predecessor)
	}
	if !sameJSON(tb, predecessor.Document, rec.Document) {
		tb.Fatalf("the activation must never edit the predecessor's document: %s", predecessor.Document)
	}
	loadedTwo, err := pair.Primary.Policy(service, rec.PolicyID, 2)
	if err != nil || !sameJSON(tb, loadedTwo.Document, []byte(contractPolicyDocumentTwo)) {
		tb.Fatalf("the second version must carry the new document: %v %s", err, loadedTwo.Document)
	}
	active, err := pair.Primary.ActivePolicies(service, activatedAt)
	if err != nil {
		tb.Fatalf("resolving the active policies failed: %v", err)
	}
	if versions := activeVersionsOf(tb, active, rec.PolicyID); len(versions) != 1 || versions[0] != 2 {
		tb.Fatalf("exactly the second version may be in force at the activation time, got %v", versions)
	}

	// The fromVersion fence: activating the closed predecessor again is
	// stale, and activating an unknown policy is not-found.
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.ActivatePolicy(ctx, r, rec.PolicyID, 1, []byte(contractPolicyDocumentTwo), activatedBy, now())
		return err
	})
	if !errors.Is(err, lifecyclemodel.ErrPolicyStale) {
		tb.Fatalf("activating a superseded version must be the stale sentinel, got %v", err)
	}
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.ActivatePolicy(ctx, r, lifecyclemodel.NewPolicyID(), 1, []byte(contractPolicyDocumentTwo), activatedBy, now())
		return err
	})
	if !errors.Is(err, lifecyclemodel.ErrPolicyNotFound) {
		tb.Fatalf("activating an unknown policy must be the not-found sentinel, got %v", err)
	}

	// The active-window resolution: a closed window, a future window and a
	// draft all stay out of the in-force set, and the tenant scope
	// round-trips beside the system scope.
	past := newSystemPolicy(tb, now())
	past.EffectiveFrom = stored(now().Add(-2 * time.Hour))
	past.EffectiveTo = stored(now().Add(-1 * time.Hour))
	future := newSystemPolicy(tb, now())
	future.EffectiveFrom = stored(now().Add(time.Hour))
	draft := newSystemPolicy(tb, now())
	draft.State = lifecyclemodel.PolicyDraft
	tenantScoped := newTenantPolicy(tb, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		for _, rec := range []lifecyclemodel.PolicyRecord{past, future, draft, tenantScoped} {
			if _, err := pair.Primary.InsertPolicy(ctx, r, rec); err != nil {
				return err
			}
		}
		return nil
	})
	active, err = pair.Primary.ActivePolicies(service, now())
	if err != nil {
		tb.Fatalf("resolving the active policies again failed: %v", err)
	}
	if versions := activeVersionsOf(tb, active, past.PolicyID); len(versions) != 0 {
		tb.Fatalf("a closed window must stay out of the in-force set, got %v", versions)
	}
	if versions := activeVersionsOf(tb, active, future.PolicyID); len(versions) != 0 {
		tb.Fatalf("a future window must stay out of the in-force set, got %v", versions)
	}
	if versions := activeVersionsOf(tb, active, draft.PolicyID); len(versions) != 0 {
		tb.Fatalf("a draft must stay out of the in-force set, got %v", versions)
	}
	loadedTenant, err := pair.Primary.Policy(service, tenantScoped.PolicyID, 1)
	if err != nil || loadedTenant.AppliesShape != lifecyclemodel.AppliesTenant || loadedTenant.AppliesTenant != platform {
		tb.Fatalf("the tenant scope must round-trip: %v %+v", err, loadedTenant)
	}

	// The scope coupling: the shapes the database CHECK refuses are refused
	// identically here, above the row.
	misshapen := newSystemPolicy(tb, now())
	misshapen.AppliesShape = lifecyclemodel.AppliesSystem
	misshapen.AppliesTenant = platform
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertPolicy(ctx, r, misshapen)
		return err
	})
	if !isShapeFault(err) {
		tb.Fatalf("a system shape carrying a tenant must be the shape fault, got %v", err)
	}
	bare := newTenantPolicy(tb, now())
	bare.AppliesTenant = identity.TenantID{}
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertPolicy(ctx, r, bare)
		return err
	})
	if !isShapeFault(err) {
		tb.Fatalf("a tenant shape without its tenant must be the shape fault, got %v", err)
	}
}

// contractRecords proves the append-only transition history: the
// newest-first object listing, the trigger facts' round-trip, and the
// couplings — a policy trigger names its rule and its policy version,
// nothing else does, and a reserved state never lands.
func contractRecords(ctx context.Context, tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withActor(ctx, serviceContext(tb))
	platform := identity.PlatformTenantID
	object := objectstore.NewObjectID()

	// One object's two state entries: active by policy, then dormant by
	// policy, the newest first.
	first := newPolicyTriggeredRecord(tb, object, objectstore.ObjectActive, now().Add(-2*time.Hour))
	second := newPolicyTriggeredRecord(tb, object, objectstore.ObjectDormant, now().Add(-1*time.Hour))
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		for _, rec := range []lifecyclemodel.LifecycleRecord{first, second} {
			if _, err := pair.Primary.InsertLifecycleRecord(ctx, r, rec); err != nil {
				return err
			}
		}
		return nil
	})
	history, err := pair.Primary.RecordsByObject(service, platform, object)
	if err != nil {
		tb.Fatalf("listing the object's history failed: %v", err)
	}
	if len(history) != 2 || history[0].ID != second.ID || history[1].ID != first.ID {
		tb.Fatalf("the history must list the newest state entry first, got %+v", history)
	}
	if history[0].State != objectstore.ObjectDormant || history[0].TriggerKind != lifecyclemodel.TriggerPolicy {
		tb.Fatalf("the newest entry must carry its state and trigger: %+v", history[0])
	}
	if history[0].TriggerRule != first.TriggerRule || history[0].PolicyRef != second.PolicyRef || history[0].PolicyVersion != 1 {
		tb.Fatalf("a policy trigger carries its rule and its policy version: %+v", history[0])
	}
	if _, err := pair.Primary.RecordsByObject(service, platform, objectstore.NewObjectID()); err != nil {
		tb.Fatalf("listing an unseen object's history must answer cleanly, got %v", err)
	} else if listed, _ := pair.Primary.RecordsByObject(service, platform, objectstore.NewObjectID()); len(listed) != 0 {
		tb.Fatalf("an unseen object's history must be empty, got %+v", listed)
	}

	// The non-policy triggers round-trip: an operator's quarantine and an
	// integrity check's quarantine carry their source and nothing else.
	operatorObject := objectstore.NewObjectID()
	operatorRecord := newOperatorRecord(tb, operatorObject, objectstore.ObjectQuarantined, now())
	integrityObject := objectstore.NewObjectID()
	integrityRecord := newPolicyTriggeredRecord(tb, integrityObject, objectstore.ObjectArchived, now())
	integrityRecord.ID = lifecyclemodel.NewLifecycleRecordID()
	integrityRecord.TriggerKind = lifecyclemodel.TriggerIntegrity
	integrityRecord.TriggerRef = objectstore.NewCheckID().String()
	integrityRecord.TriggerRule = ""
	integrityRecord.PolicyRef = lifecyclemodel.PolicyID{}
	integrityRecord.PolicyVersion = 0
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		if _, err := pair.Primary.InsertLifecycleRecord(ctx, r, operatorRecord); err != nil {
			return err
		}
		_, err := pair.Primary.InsertLifecycleRecord(ctx, r, integrityRecord)
		return err
	})
	operatorHistory, err := pair.Primary.RecordsByObject(service, platform, operatorObject)
	if err != nil || len(operatorHistory) != 1 || operatorHistory[0].TriggerKind != lifecyclemodel.TriggerOperator {
		tb.Fatalf("the operator trigger must round-trip: %v %+v", err, operatorHistory)
	}
	integrityHistory, err := pair.Primary.RecordsByObject(service, platform, integrityObject)
	if err != nil || len(integrityHistory) != 1 || integrityHistory[0].TriggerKind != lifecyclemodel.TriggerIntegrity {
		tb.Fatalf("the integrity trigger must round-trip: %v %+v", err, integrityHistory)
	}

	// The trigger coupling: a policy trigger without its rule, and a
	// non-policy trigger carrying a policy reference, are both refused.
	bare := newPolicyTriggeredRecord(tb, objectstore.NewObjectID(), objectstore.ObjectActive, now())
	bare.TriggerRule = ""
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertLifecycleRecord(ctx, r, bare)
		return err
	})
	if !isShapeFault(err) {
		tb.Fatalf("a policy trigger without its rule must be the shape fault, got %v", err)
	}
	carrying := newOperatorRecord(tb, objectstore.NewObjectID(), objectstore.ObjectDetached, now())
	carrying.PolicyRef = lifecyclemodel.NewPolicyID()
	carrying.PolicyVersion = 1
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertLifecycleRecord(ctx, r, carrying)
		return err
	})
	if !isShapeFault(err) {
		tb.Fatalf("an operator trigger carrying a policy reference must be the shape fault, got %v", err)
	}
	// A reserved state is refused: no shipped code path may set one, and the
	// database CHECK carries only the five shipped states.
	reserved := newOperatorRecord(tb, objectstore.NewObjectID(), objectstore.ObjectActive, now())
	reserved.State = objectstore.ObjectState("purge_pending")
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertLifecycleRecord(ctx, r, reserved)
		return err
	})
	if !isShapeFault(err) {
		tb.Fatalf("a reserved state must be the shape fault, got %v", err)
	}
}

// contractEvents proves the per-object event log: the sequence fence
// monotonicity, the replay read with its cursor, the per-type consumption
// poll with its identifier cursor, the tenant-level audit facts riding the
// single sequence value, and the retryable conflict sentinel for a
// sequence that moved first — the deterministic collision a caller
// produces by presenting an already-used number.
func contractEvents(ctx context.Context, tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withActor(ctx, serviceContext(tb))
	platform := identity.PlatformTenantID
	object := objectstore.NewObjectID()

	committed := newObjectEvent(tb, object, 1, lifecyclemodel.EventObjectCommitted, now())
	changedOne := newObjectEvent(tb, object, 2, lifecyclemodel.EventObjectStateChanged, now())
	changedTwo := newObjectEvent(tb, object, 3, lifecyclemodel.EventObjectStateChanged, now())
	changedThree := newObjectEvent(tb, object, 4, lifecyclemodel.EventObjectStateChanged, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		for _, rec := range []lifecyclemodel.EventRecord{committed, changedOne, changedTwo, changedThree} {
			if err := pair.Primary.AppendEvent(ctx, r, rec); err != nil {
				return err
			}
		}
		return nil
	})
	last, err := pair.Primary.LatestSeq(service, platform, object)
	if err != nil || last != 4 {
		tb.Fatalf("the last sequence must be four: %v %d", err, last)
	}
	replay, err := pair.Primary.EventsByObject(service, platform, object, 0, 10)
	if err != nil {
		tb.Fatalf("the replay read failed: %v", err)
	}
	if len(replay) != 4 || replay[0].Seq != 1 || replay[3].Seq != 4 {
		tb.Fatalf("the replay must list the sequences in order, got %+v", replay)
	}
	if replay[0].Type != lifecyclemodel.EventObjectCommitted || replay[1].Type != lifecyclemodel.EventObjectStateChanged {
		tb.Fatalf("the replay must carry the recorded types: %+v", replay)
	}
	if !sameJSON(tb, replay[0].Payload, committed.Payload) {
		tb.Fatalf("the payload did not round-trip semantically: %s", replay[0].Payload)
	}
	// The cursor pages: after the second sequence, the next page starts at
	// the third.
	paged, err := pair.Primary.EventsByObject(service, platform, object, 2, 1)
	if err != nil || len(paged) != 1 || paged[0].Seq != 3 {
		tb.Fatalf("the replay cursor must page: %v %+v", err, paged)
	}
	// A non-positive limit is the empty page on every bounded read, the
	// same answer in both stores.
	if listed, err := pair.Primary.EventsByObject(service, platform, object, 0, 0); err != nil || len(listed) != 0 {
		tb.Fatalf("a non-positive replay limit must answer the empty page: %v %+v", err, listed)
	}
	if listed, err := pair.Primary.EventsByObject(service, platform, object, 0, -1); err != nil || len(listed) != 0 {
		tb.Fatalf("a negative replay limit must answer the empty page: %v %+v", err, listed)
	}
	if listed, err := pair.Primary.EventsByType(service, platform, lifecyclemodel.EventObjectStateChanged, lifecyclemodel.EventID{}, 0); err != nil || len(listed) != 0 {
		tb.Fatalf("a non-positive poll limit must answer the empty page: %v %+v", err, listed)
	}
	if listed, err := pair.Primary.EventsByType(service, platform, lifecyclemodel.EventObjectStateChanged, lifecyclemodel.EventID{}, -1); err != nil || len(listed) != 0 {
		tb.Fatalf("a negative poll limit must answer the empty page: %v %+v", err, listed)
	}

	// The fence: presenting an already-used sequence and skipping one are
	// both the retryable conflict sentinel, and neither records anything.
	collision := newObjectEvent(tb, object, 2, lifecyclemodel.EventObjectArchived, now())
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.AppendEvent(ctx, r, collision)
	})
	if !errors.Is(err, lifecyclemodel.ErrSeqConflict) {
		tb.Fatalf("presenting a used sequence must be the conflict sentinel, got %v", err)
	}
	gap := newObjectEvent(tb, object, 9, lifecyclemodel.EventObjectArchived, now())
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.AppendEvent(ctx, r, gap)
	})
	if !errors.Is(err, lifecyclemodel.ErrSeqConflict) {
		tb.Fatalf("skipping a sequence must be the conflict sentinel, got %v", err)
	}
	// The retry lands on the next number.
	retry := newObjectEvent(tb, object, 5, lifecyclemodel.EventObjectExpired, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.AppendEvent(ctx, r, retry)
	})
	last, err = pair.Primary.LatestSeq(service, platform, object)
	if err != nil || last != 5 {
		tb.Fatalf("the retry must land on the next sequence: %v %d", err, last)
	}

	// The assignment seam the shipped callers ride: presenting the zero
	// sequence asks the store for the next number, and the store resolves
	// it inside the append's own transaction — so two zero-presenting
	// events for the same object inside one transaction continue the
	// count, in both stores, with no outside read shaping the number.
	assigned := newObjectEvent(tb, object, 0, lifecyclemodel.EventObjectArchived, now())
	assignedNext := newObjectEvent(tb, object, 0, lifecyclemodel.EventObjectRepaired, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		if err := pair.Primary.AppendEvent(ctx, r, assigned); err != nil {
			return err
		}
		return pair.Primary.AppendEvent(ctx, r, assignedNext)
	})
	last, err = pair.Primary.LatestSeq(service, platform, object)
	if err != nil || last != 7 {
		tb.Fatalf("two zero-presenting appends in one transaction must continue the count to seven: %v %d", err, last)
	}
	assignedReplay, err := pair.Primary.EventsByObject(service, platform, object, 5, 2)
	if err != nil || len(assignedReplay) != 2 {
		tb.Fatalf("the assigned pair must replay after the fifth sequence: %v %+v", err, assignedReplay)
	}
	if assignedReplay[0].Seq != 6 || assignedReplay[0].ID != assigned.ID || assignedReplay[1].Seq != 7 || assignedReplay[1].ID != assignedNext.ID {
		tb.Fatalf("the store must have assigned six then seven in transaction order: %+v", assignedReplay)
	}

	// The per-type poll: the three state-change events page by the
	// identifier cursor, ascending, covering the set exactly once.
	firstPage, err := pair.Primary.EventsByType(service, platform, lifecyclemodel.EventObjectStateChanged, lifecyclemodel.EventID{}, 2)
	if err != nil {
		tb.Fatalf("the per-type poll failed: %v", err)
	}
	if len(firstPage) != 2 {
		tb.Fatalf("the first page must carry two events, got %d", len(firstPage))
	}
	if !idAscending(firstPage) {
		tb.Fatalf("the first page must ascend by identifier: %+v", firstPage)
	}
	secondPage, err := pair.Primary.EventsByType(service, platform, lifecyclemodel.EventObjectStateChanged, firstPage[1].ID, 2)
	if err != nil {
		tb.Fatalf("the per-type poll's second page failed: %v", err)
	}
	if len(secondPage) != 1 || !idAscending(secondPage) {
		tb.Fatalf("the second page must carry the remainder, ascending: %+v", secondPage)
	}
	seen := map[lifecyclemodel.EventID]bool{}
	for _, rec := range append(firstPage, secondPage...) {
		seen[rec.ID] = true
	}
	if len(seen) != 3 || !seen[changedOne.ID] || !seen[changedTwo.ID] || !seen[changedThree.ID] {
		tb.Fatalf("the pages must cover the type's events exactly once, got %v", seen)
	}
	if listed, err := pair.Primary.EventsByType(service, platform, lifecyclemodel.EventObjectRestored, lifecyclemodel.EventID{}, 10); err != nil || len(listed) != 0 {
		tb.Fatalf("an unrecorded type must answer the empty list, got %+v err=%v", listed, err)
	}

	// The tenant-level audit facts: no object, the single sequence value,
	// repeated rows allowed because the unique pair does not bind them, and
	// visible through the per-type poll only.
	quotaOne := newTenantEvent(tb, lifecyclemodel.EventQuotaExceeded, now())
	quotaTwo := newTenantEvent(tb, lifecyclemodel.EventQuotaExceeded, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		if err := pair.Primary.AppendEvent(ctx, r, quotaOne); err != nil {
			return err
		}
		return pair.Primary.AppendEvent(ctx, r, quotaTwo)
	})
	quotas, err := pair.Primary.EventsByType(service, platform, lifecyclemodel.EventQuotaExceeded, lifecyclemodel.EventID{}, 10)
	if err != nil || len(quotas) != 2 {
		tb.Fatalf("the tenant-level facts must both land: %v %+v", err, quotas)
	}
	for _, rec := range quotas {
		if !rec.Object.IsZero() || rec.Seq != 1 {
			tb.Fatalf("a tenant-level fact carries no object and the single sequence value: %+v", rec)
		}
	}
	// A tenant-level fact presenting a number off the single sequence is
	// the store's sequence fence to refuse, in both stores — the shape
	// validation admits the number; the log's own ground truth rejects it.
	offSequence := newTenantEvent(tb, lifecyclemodel.EventQuotaExceeded, now())
	offSequence.Seq = 2
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.AppendEvent(ctx, r, offSequence)
	})
	if !errors.Is(err, lifecyclemodel.ErrSeqConflict) {
		tb.Fatalf("a tenant-level fact off the single sequence must be the conflict sentinel, got %v", err)
	}
	// A tenant-level fact presenting zero asks for the single sequence
	// value, the assignment seam's tenant-level answer.
	assignedTenant := newTenantEvent(tb, lifecyclemodel.EventQuotaExceeded, now())
	assignedTenant.Seq = 0
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.AppendEvent(ctx, r, assignedTenant)
	})
	assignedQuotas, err := pair.Primary.EventsByType(service, platform, lifecyclemodel.EventQuotaExceeded, lifecyclemodel.EventID{}, 10)
	if err != nil || len(assignedQuotas) != 3 {
		tb.Fatalf("the zero-presenting tenant-level fact must land: %v %+v", err, assignedQuotas)
	}
	assignedSeen := false
	for _, rec := range assignedQuotas {
		if rec.ID == assignedTenant.ID {
			assignedSeen = true
			if rec.Seq != 1 {
				tb.Fatalf("the assigned tenant-level fact must ride the single sequence value: %+v", rec)
			}
		}
	}
	if !assignedSeen {
		tb.Fatalf("the assigned tenant-level fact must be replayable: %+v", assignedQuotas)
	}
}

// contractLineage proves the lineage edges: the pinned and latest bindings,
// the coupling each way, the live-edge walk the invalidation fan-out uses,
// the derived listing with its history, and the close that keeps the
// history.
func contractLineage(ctx context.Context, tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withActor(ctx, serviceContext(tb))
	platform := identity.PlatformTenantID
	input := objectstore.NewObjectID()
	derivedOne := objectstore.NewObjectID()
	derivedTwo := objectstore.NewObjectID()

	pinned := newPinnedEdge(tb, derivedOne, input, now())
	latest := newLatestEdge(tb, derivedTwo, input, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		for _, rec := range []lifecyclemodel.LineageRecord{pinned, latest} {
			if _, err := pair.Primary.InsertLineage(ctx, r, rec); err != nil {
				return err
			}
		}
		return nil
	})
	live, err := pair.Primary.LiveEdgesByInput(service, platform, input)
	if err != nil {
		tb.Fatalf("the live-edge walk failed: %v", err)
	}
	if len(live) != 2 {
		tb.Fatalf("both edges must be live, got %+v", live)
	}
	byDerived := map[objectstore.ObjectID]lifecyclemodel.LineageRecord{}
	for _, edge := range live {
		byDerived[edge.DerivedObject] = edge
	}
	if byDerived[derivedOne].BindingMode != lifecyclemodel.BindingPinned || byDerived[derivedOne].InputVersion != 3 {
		tb.Fatalf("the pinned edge must carry its input version: %+v", byDerived[derivedOne])
	}
	if byDerived[derivedTwo].BindingMode != lifecyclemodel.BindingLatest || byDerived[derivedTwo].InputVersion != 0 {
		tb.Fatalf("the latest edge must forbid an input version: %+v", byDerived[derivedTwo])
	}
	if edges, err := pair.Primary.EdgesByDerived(service, platform, derivedOne); err != nil || len(edges) != 1 || edges[0].ID != pinned.ID {
		tb.Fatalf("the derived listing must carry its edge: %v %+v", err, edges)
	}

	// The binding coupling: a pinned edge without its input version and a
	// latest edge with one are both refused.
	barePinned := newPinnedEdge(tb, objectstore.NewObjectID(), input, now())
	barePinned.InputVersion = 0
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertLineage(ctx, r, barePinned)
		return err
	})
	if !isShapeFault(err) {
		tb.Fatalf("a pinned edge without its input version must be the shape fault, got %v", err)
	}
	versionedLatest := newLatestEdge(tb, objectstore.NewObjectID(), input, now())
	versionedLatest.InputVersion = 2
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertLineage(ctx, r, versionedLatest)
		return err
	})
	if !isShapeFault(err) {
		tb.Fatalf("a latest edge with an input version must be the shape fault, got %v", err)
	}

	// The close: the edge leaves the live walk, keeps its place in the
	// derived listing with its closed window, and closes exactly once.
	closedAt := stored(now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.CloseEdge(ctx, r, platform, pinned.ID, closedAt)
	})
	live, err = pair.Primary.LiveEdgesByInput(service, platform, input)
	if err != nil || len(live) != 1 || live[0].ID != latest.ID {
		tb.Fatalf("the closed edge must leave the live walk: %v %+v", err, live)
	}
	history, err := pair.Primary.EdgesByDerived(service, platform, derivedOne)
	if err != nil || len(history) != 1 {
		tb.Fatalf("the closed edge must keep its history: %v %+v", err, history)
	}
	if history[0].ValidTo.IsZero() || !history[0].ValidTo.Equal(closedAt) {
		tb.Fatalf("the closed edge must carry its close time: %+v", history[0])
	}
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.CloseEdge(ctx, r, platform, pinned.ID, now())
	})
	if !errors.Is(err, lifecyclemodel.ErrLineageNotFound) {
		tb.Fatalf("closing a closed edge must be the not-found sentinel, got %v", err)
	}
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.CloseEdge(ctx, r, platform, lifecyclemodel.NewLineageEdgeID(), now())
	})
	if !errors.Is(err, lifecyclemodel.ErrLineageNotFound) {
		tb.Fatalf("closing an unknown edge must be the not-found sentinel, got %v", err)
	}
}

// contractRecovery proves the recovery records: the running insert, the
// load, the finish with its terminal outcome and evidence, and the
// not-found sentinel for the unknown and the already-finished.
func contractRecovery(ctx context.Context, tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withActor(ctx, serviceContext(tb))

	rec := newRecovery(tb, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertRecoveryRecord(ctx, r, rec)
		return err
	})
	loaded, err := pair.Primary.RecoveryRecord(service, rec.ID)
	if err != nil {
		tb.Fatalf("loading the running recovery record failed: %v", err)
	}
	if loaded.Outcome != lifecyclemodel.OutcomeRunning || !loaded.FinishedAt.IsZero() || loaded.EvidenceRef != "" {
		tb.Fatalf("the running record must carry no finish and no evidence: %+v", loaded)
	}
	if !sameJSON(tb, loaded.Manifest, rec.Manifest) {
		tb.Fatalf("the manifest did not round-trip semantically: %s", loaded.Manifest)
	}

	// The finish: a terminal outcome with its time and its evidence.
	finishedAt := stored(now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.FinishRecoveryRecord(ctx, r, rec.ID, lifecyclemodel.OutcomeSucceeded, finishedAt, "drill-log://contract")
	})
	finished, err := pair.Primary.RecoveryRecord(service, rec.ID)
	if err != nil {
		tb.Fatalf("loading the finished recovery record failed: %v", err)
	}
	if finished.Outcome != lifecyclemodel.OutcomeSucceeded || !finished.FinishedAt.Equal(finishedAt) || finished.EvidenceRef != "drill-log://contract" {
		tb.Fatalf("the finished record must carry its outcome, finish and evidence: %+v", finished)
	}
	// A finished record cannot finish again, and an unknown one is
	// not-found — absence and refusal are the same answer.
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.FinishRecoveryRecord(ctx, r, rec.ID, lifecyclemodel.OutcomeFailed, now(), "drill-log://contract-2")
	})
	if !errors.Is(err, lifecyclemodel.ErrRecoveryNotFound) {
		tb.Fatalf("finishing a finished record must be the not-found sentinel, got %v", err)
	}
	if _, err := pair.Primary.RecoveryRecord(service, lifecyclemodel.NewRecoveryID()); !errors.Is(err, lifecyclemodel.ErrRecoveryNotFound) {
		tb.Fatalf("an unknown recovery record must be the not-found sentinel, got %v", err)
	}
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.FinishRecoveryRecord(ctx, r, lifecyclemodel.NewRecoveryID(), lifecyclemodel.OutcomeSucceeded, now(), "drill-log://contract-3")
	})
	if !errors.Is(err, lifecyclemodel.ErrRecoveryNotFound) {
		tb.Fatalf("finishing an unknown record must be the not-found sentinel, got %v", err)
	}
	// Only a terminal outcome finishes a record.
	running := newRecovery(tb, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertRecoveryRecord(ctx, r, running)
		return err
	})
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.FinishRecoveryRecord(ctx, r, running.ID, lifecyclemodel.OutcomeRunning, now(), "")
	})
	if !isShapeFault(err) {
		tb.Fatalf("finishing with a running outcome must be the shape fault, got %v", err)
	}
}

// contractClaim proves the sweeper's candidate claim: the active and
// dormant states only, oldest entry first, bounded by the limit — the
// shape both stores answer while the engine owns the policy math. The
// claim runs inside the pair's transaction because it is a write-shaped
// read: the lock is the claim.
func contractClaim(ctx context.Context, tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withActor(ctx, serviceContext(tb))
	platform := identity.PlatformTenantID

	activeObject := objectstore.NewObjectID()
	dormantObject := objectstore.NewObjectID()
	archivedObject := objectstore.NewObjectID()
	quarantinedObject := objectstore.NewObjectID()
	detachedObject := objectstore.NewObjectID()
	records := []lifecyclemodel.LifecycleRecord{
		newPolicyTriggeredRecord(tb, activeObject, objectstore.ObjectActive, now().Add(-3*time.Hour)),
		newPolicyTriggeredRecord(tb, dormantObject, objectstore.ObjectDormant, now().Add(-2*time.Hour)),
		newPolicyTriggeredRecord(tb, archivedObject, objectstore.ObjectArchived, now().Add(-1*time.Hour)),
		newPolicyTriggeredRecord(tb, quarantinedObject, objectstore.ObjectQuarantined, now().Add(-1*time.Hour)),
		newOperatorRecord(tb, detachedObject, objectstore.ObjectDetached, now().Add(-1*time.Hour)),
	}
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		for _, rec := range records {
			if _, err := pair.Primary.InsertLifecycleRecord(ctx, r, rec); err != nil {
				return err
			}
		}
		return nil
	})
	var claimed []lifecyclemodel.LifecycleRecord
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		var err error
		claimed, err = pair.Primary.ClaimDueTransitions(ctx, r, platform, 10)
		return err
	})
	if len(claimed) != 2 || claimed[0].Object != activeObject || claimed[1].Object != dormantObject {
		tb.Fatalf("the claim must carry the active and dormant candidates oldest first, got %+v", claimed)
	}
	var one []lifecyclemodel.LifecycleRecord
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		var err error
		one, err = pair.Primary.ClaimDueTransitions(ctx, r, platform, 1)
		return err
	})
	if len(one) != 1 || one[0].Object != activeObject {
		tb.Fatalf("the bounded claim must carry the oldest candidate only: %+v", one)
	}
	var none []lifecyclemodel.LifecycleRecord
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		var err error
		none, err = pair.Primary.ClaimDueTransitions(ctx, r, platform, 0)
		return err
	})
	if len(none) != 0 {
		tb.Fatalf("a non-positive limit must claim nothing, got %+v", none)
	}
}

// contractIsolationProbes proves the walls on every path: no context is a
// fault before any state is touched, a tenant the context does not hold is
// the wrong-tenant fault, a foreign tenant's own questions answer the
// empty list and the not-found sentinel while the two global registries
// answer service actors of every tenant, a non-service actor reads nothing
// and writes nothing at all, and the emit guard refuses a reserved event
// type through both stores — the freeze proof surface included.
func contractIsolationProbes(ctx context.Context, tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	serviceSec := serviceContext(tb)
	service := withActor(ctx, serviceSec)
	platform := identity.PlatformTenantID
	subject := withActor(ctx, subjectContext(tb, identity.NewPrincipalID()))
	foreignSec := foreignContext(tb)
	foreign := withActor(ctx, foreignSec)
	foreignTenant := foreignSec.Tenant()
	foreignSubject := withActor(ctx, foreignSubjectContext(tb))
	plain := ctx

	// The world the service context creates: one policy, one transition
	// record, one event, one live edge and one running recovery record.
	policy := newSystemPolicy(tb, now())
	object := objectstore.NewObjectID()
	record := newPolicyTriggeredRecord(tb, object, objectstore.ObjectActive, now())
	event := newObjectEvent(tb, object, 1, lifecyclemodel.EventObjectCommitted, now())
	input := objectstore.NewObjectID()
	edge := newPinnedEdge(tb, objectstore.NewObjectID(), input, now())
	recovery := newRecovery(tb, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		if _, err := pair.Primary.InsertPolicy(ctx, r, policy); err != nil {
			return err
		}
		if _, err := pair.Primary.InsertLifecycleRecord(ctx, r, record); err != nil {
			return err
		}
		if err := pair.Primary.AppendEvent(ctx, r, event); err != nil {
			return err
		}
		if _, err := pair.Primary.InsertLineage(ctx, r, edge); err != nil {
			return err
		}
		_, err := pair.Primary.InsertRecoveryRecord(ctx, r, recovery)
		return err
	})

	// No context is a fault on every read path, before any state is
	// touched.
	if _, err := pair.Primary.Policy(plain, policy.PolicyID, 1); !isNoContextFault(err) {
		tb.Fatalf("Policy without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.ActivePolicies(plain, now()); !isNoContextFault(err) {
		tb.Fatalf("ActivePolicies without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.RecordsByObject(plain, platform, object); !isNoContextFault(err) {
		tb.Fatalf("RecordsByObject without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.EventsByObject(plain, platform, object, 0, 10); !isNoContextFault(err) {
		tb.Fatalf("EventsByObject without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.EventsByType(plain, platform, lifecyclemodel.EventObjectCommitted, lifecyclemodel.EventID{}, 10); !isNoContextFault(err) {
		tb.Fatalf("EventsByType without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.LatestSeq(plain, platform, object); !isNoContextFault(err) {
		tb.Fatalf("LatestSeq without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.LiveEdgesByInput(plain, platform, input); !isNoContextFault(err) {
		tb.Fatalf("LiveEdgesByInput without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.EdgesByDerived(plain, platform, object); !isNoContextFault(err) {
		tb.Fatalf("EdgesByDerived without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.RecoveryRecord(plain, recovery.ID); !isNoContextFault(err) {
		tb.Fatalf("RecoveryRecord without a security context must be the no-context fault, got %v", err)
	}
	// The contextless writes are the same fault, and they touch nothing:
	// the object's sequence still ends at one.
	if err := attempt(plain, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertPolicy(ctx, r, newSystemPolicy(tb, now()))
		return err
	}); !isNoContextFault(err) {
		tb.Fatalf("a contextless policy insert must be the no-context fault, got %v", err)
	}
	if err := attempt(plain, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertLifecycleRecord(ctx, r, newOperatorRecord(tb, object, objectstore.ObjectDormant, now()))
		return err
	}); !isNoContextFault(err) {
		tb.Fatalf("a contextless record insert must be the no-context fault, got %v", err)
	}
	if err := attempt(plain, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.AppendEvent(ctx, r, newObjectEvent(tb, object, 2, lifecyclemodel.EventObjectStateChanged, now()))
	}); !isNoContextFault(err) {
		tb.Fatalf("a contextless event append must be the no-context fault, got %v", err)
	}
	if last, err := pair.Primary.LatestSeq(service, platform, object); err != nil || last != 1 {
		tb.Fatalf("the contextless writes must touch nothing: %v %d", err, last)
	}

	// A foreign tenant's service context asking by the platform tenant is
	// the wrong-tenant fault on every tenant-scoped path: the tenant is
	// resolved by the system, never claimed by the caller.
	if _, err := pair.Primary.RecordsByObject(foreign, platform, object); !isWrongTenantFault(err) {
		tb.Fatalf("a foreign claim on the platform tenant's records must be the wrong-tenant fault, got %v", err)
	}
	if _, err := pair.Primary.EventsByObject(foreign, platform, object, 0, 10); !isWrongTenantFault(err) {
		tb.Fatalf("a foreign claim on the platform tenant's events must be the wrong-tenant fault, got %v", err)
	}
	if _, err := pair.Primary.EventsByType(foreign, platform, lifecyclemodel.EventObjectCommitted, lifecyclemodel.EventID{}, 10); !isWrongTenantFault(err) {
		tb.Fatalf("a foreign claim on the platform tenant's event types must be the wrong-tenant fault, got %v", err)
	}
	if _, err := pair.Primary.LatestSeq(foreign, platform, object); !isWrongTenantFault(err) {
		tb.Fatalf("a foreign claim on the platform tenant's sequence must be the wrong-tenant fault, got %v", err)
	}
	if _, err := pair.Primary.LiveEdgesByInput(foreign, platform, input); !isWrongTenantFault(err) {
		tb.Fatalf("a foreign claim on the platform tenant's edges must be the wrong-tenant fault, got %v", err)
	}
	if _, err := pair.Primary.EdgesByDerived(foreign, platform, object); !isWrongTenantFault(err) {
		tb.Fatalf("a foreign claim on the platform tenant's derived edges must be the wrong-tenant fault, got %v", err)
	}
	if err := attempt(foreign, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertLifecycleRecord(ctx, r, newOperatorRecord(tb, object, objectstore.ObjectDormant, now()))
		return err
	}); !isWrongTenantFault(err) {
		tb.Fatalf("a write claiming the platform tenant from a foreign context must be the wrong-tenant fault, got %v", err)
	}

	// The wall itself: the foreign context asks by its own tenant and every
	// tenant-scoped read answers the empty list or zero — the platform
	// tenant's rows are indistinguishable from missing ones.
	if listed, err := pair.Primary.RecordsByObject(foreign, foreignTenant, object); err != nil || len(listed) != 0 {
		tb.Fatalf("a foreign tenant's records read must be empty, got %+v err=%v", listed, err)
	}
	if listed, err := pair.Primary.EventsByObject(foreign, foreignTenant, object, 0, 10); err != nil || len(listed) != 0 {
		tb.Fatalf("a foreign tenant's replay must be empty, got %+v err=%v", listed, err)
	}
	if listed, err := pair.Primary.EventsByType(foreign, foreignTenant, lifecyclemodel.EventObjectCommitted, lifecyclemodel.EventID{}, 10); err != nil || len(listed) != 0 {
		tb.Fatalf("a foreign tenant's event types must be empty, got %+v err=%v", listed, err)
	}
	if last, err := pair.Primary.LatestSeq(foreign, foreignTenant, object); err != nil || last != 0 {
		tb.Fatalf("a foreign tenant's sequence must be zero, got %d err=%v", last, err)
	}
	if listed, err := pair.Primary.LiveEdgesByInput(foreign, foreignTenant, input); err != nil || len(listed) != 0 {
		tb.Fatalf("a foreign tenant's live edges must be empty, got %+v err=%v", listed, err)
	}
	if listed, err := pair.Primary.EdgesByDerived(foreign, foreignTenant, object); err != nil || len(listed) != 0 {
		tb.Fatalf("a foreign tenant's derived edges must be empty, got %+v err=%v", listed, err)
	}
	// The global registries are the deliberate exception: a foreign
	// tenant's service context reads the same policy rows and the same
	// recovery rows, because service data is never tenant-scoped.
	if loaded, err := pair.Primary.Policy(foreign, policy.PolicyID, 1); err != nil || loaded.PolicyID != policy.PolicyID {
		tb.Fatalf("the policy registry must be readable by a foreign tenant's service context: %v %+v", err, loaded)
	}
	if active, err := pair.Primary.ActivePolicies(foreign, now()); err != nil || len(activeVersionsOf(tb, active, policy.PolicyID)) != 1 {
		tb.Fatalf("the foreign service context must resolve the active policy: %v %+v", err, active)
	}
	if loaded, err := pair.Primary.RecoveryRecord(foreign, recovery.ID); err != nil || loaded.ID != recovery.ID {
		tb.Fatalf("the recovery registry must be readable by a foreign tenant's service context: %v %+v", err, loaded)
	}

	// A subject context — and a foreign subject context — reads nothing at
	// all: the student tables carry no subject-facing read surface, and the
	// global registries answer the service actor kind only.
	if _, err := pair.Primary.Policy(subject, policy.PolicyID, 1); !errors.Is(err, lifecyclemodel.ErrPolicyNotFound) {
		tb.Fatalf("a subject context must not read the policy registry, got %v", err)
	}
	if active, err := pair.Primary.ActivePolicies(subject, now()); err != nil || len(active) != 0 {
		tb.Fatalf("a subject context must resolve no policies, got %+v err=%v", active, err)
	}
	if _, err := pair.Primary.RecoveryRecord(subject, recovery.ID); !errors.Is(err, lifecyclemodel.ErrRecoveryNotFound) {
		tb.Fatalf("a subject context must not read the recovery registry, got %v", err)
	}
	if _, err := pair.Primary.Policy(foreignSubject, policy.PolicyID, 1); !errors.Is(err, lifecyclemodel.ErrPolicyNotFound) {
		tb.Fatalf("a foreign subject context must not read the policy registry, got %v", err)
	}
	if listed, err := pair.Primary.RecordsByObject(subject, platform, object); err != nil || len(listed) != 0 {
		tb.Fatalf("a subject context's records read must be empty, got %+v err=%v", listed, err)
	}
	if listed, err := pair.Primary.EventsByObject(subject, platform, object, 0, 10); err != nil || len(listed) != 0 {
		tb.Fatalf("a subject context's replay must be empty, got %+v err=%v", listed, err)
	}
	if listed, err := pair.Primary.EventsByType(subject, platform, lifecyclemodel.EventObjectCommitted, lifecyclemodel.EventID{}, 10); err != nil || len(listed) != 0 {
		tb.Fatalf("a subject context's event types must be empty, got %+v err=%v", listed, err)
	}
	if last, err := pair.Primary.LatestSeq(subject, platform, object); err != nil || last != 0 {
		tb.Fatalf("a subject context's sequence must be zero, got %d err=%v", last, err)
	}
	if listed, err := pair.Primary.LiveEdgesByInput(subject, platform, input); err != nil || len(listed) != 0 {
		tb.Fatalf("a subject context's live edges must be empty, got %+v err=%v", listed, err)
	}
	if listed, err := pair.Primary.EdgesByDerived(subject, platform, object); err != nil || len(listed) != 0 {
		tb.Fatalf("a subject context's derived edges must be empty, got %+v err=%v", listed, err)
	}
	// Every write surface is denied for a subject context, before any
	// state is touched — and the denials change nothing.
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertPolicy(ctx, r, newSystemPolicy(tb, now()))
		return err
	}); !isDeniedFault(err) {
		tb.Fatalf("InsertPolicy by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertLifecycleRecord(ctx, r, newOperatorRecord(tb, object, objectstore.ObjectDormant, now()))
		return err
	}); !isDeniedFault(err) {
		tb.Fatalf("InsertLifecycleRecord by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		var claimed []lifecyclemodel.LifecycleRecord
		var err error
		claimed, err = pair.Primary.ClaimDueTransitions(ctx, r, platform, 10)
		if err == nil && len(claimed) != 0 {
			return errClaimNotEmpty
		}
		return err
	}); !isDeniedFault(err) {
		tb.Fatalf("ClaimDueTransitions by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.AppendEvent(ctx, r, newObjectEvent(tb, object, 2, lifecyclemodel.EventObjectStateChanged, now()))
	}); !isDeniedFault(err) {
		tb.Fatalf("AppendEvent by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertLineage(ctx, r, newLatestEdge(tb, object, input, now()))
		return err
	}); !isDeniedFault(err) {
		tb.Fatalf("InsertLineage by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.CloseEdge(ctx, r, platform, edge.ID, now())
	}); !isDeniedFault(err) {
		tb.Fatalf("CloseEdge by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertRecoveryRecord(ctx, r, newRecovery(tb, now()))
		return err
	}); !isDeniedFault(err) {
		tb.Fatalf("InsertRecoveryRecord by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.FinishRecoveryRecord(ctx, r, recovery.ID, lifecyclemodel.OutcomeSucceeded, now(), "drill-log://denied")
	}); !isDeniedFault(err) {
		tb.Fatalf("FinishRecoveryRecord by a subject context must be the denied fault, got %v", err)
	}
	if last, err := pair.Primary.LatestSeq(service, platform, object); err != nil || last != 1 {
		tb.Fatalf("the denied writes must touch nothing: %v %d", err, last)
	}
	if live, err := pair.Primary.LiveEdgesByInput(service, platform, input); err != nil || len(live) != 1 || live[0].ID != edge.ID {
		tb.Fatalf("the denied close must touch nothing: %v %+v", err, live)
	}
	if loaded, err := pair.Primary.RecoveryRecord(service, recovery.ID); err != nil || loaded.Outcome != lifecyclemodel.OutcomeRunning {
		tb.Fatalf("the denied finish must touch nothing: %v %+v", err, loaded)
	}

	// The emit guard, through both stores: a reserved event type is refused
	// with the shape fault and nothing is recorded. The freeze proof
	// surface pins the emitted set to exactly the seventeen shipped types,
	// with the eight reserved values valid vocabulary members that no
	// shipped code path may emit.
	reserved := newObjectEvent(tb, object, 2, lifecyclemodel.EventObjectPurged, now())
	if err := attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.AppendEvent(ctx, r, reserved)
	}); !isShapeFault(err) {
		tb.Fatalf("a reserved event type must be the shape fault, got %v", err)
	}
	if last, err := pair.Primary.LatestSeq(service, platform, object); err != nil || last != 1 {
		tb.Fatalf("a refused event must not record: %v %d", err, last)
	}
	shipped := lifecyclemodel.ShippedEventTypes()
	if len(shipped) != 17 {
		tb.Fatalf("the freeze proof surface must carry exactly seventeen shipped types, got %d", len(shipped))
	}
	for _, eventType := range shipped {
		if !eventType.Valid() || !eventType.Shipped() {
			tb.Fatalf("a shipped event type must be a shipped vocabulary member: %s", eventType)
		}
	}
	for _, eventType := range []lifecyclemodel.EventType{
		lifecyclemodel.EventObjectPurgeRequested,
		lifecyclemodel.EventObjectPurged,
		lifecyclemodel.EventSubjectErasureRequested,
		lifecyclemodel.EventErasurePropagationCompleted,
		lifecyclemodel.EventErasurePropagationFailed,
		lifecyclemodel.EventDerivationRecomputed,
		lifecyclemodel.EventLegalHoldApplied,
		lifecyclemodel.EventLegalHoldReleased,
	} {
		if !eventType.Valid() || eventType.Shipped() {
			tb.Fatalf("a reserved event type must be a vocabulary member no shipped code path may emit: %s", eventType)
		}
	}
}

// errClaimNotEmpty is the subject-context claim probe's sentinel: a claim
// that answered rows would already be the breach, and the sentinel keeps
// the probe's finding readable.
var errClaimNotEmpty = errors.New("storetest: a denied claim answered candidates")

// contractCrossInstance proves the pair's cross-instance guarantees: a
// write through the primary is visible through the peer, and the event
// sequence fence is the store's truth, never the instance's — the peer's
// stale presentation is the same conflict sentinel.
func contractCrossInstance(ctx context.Context, tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	if pair.Primary == nil || pair.Peer == nil {
		tb.Fatal("the contract pair must carry both stores")
	}
	service := withActor(ctx, serviceContext(tb))
	platform := identity.PlatformTenantID

	// The policy written through the primary is readable through the peer.
	policy := newSystemPolicy(tb, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertPolicy(ctx, r, policy)
		return err
	})
	if loaded, err := pair.Peer.Policy(service, policy.PolicyID, 1); err != nil || loaded.PolicyID != policy.PolicyID {
		tb.Fatalf("the peer must read the primary's policy: %v %+v", err, loaded)
	}

	// The event appended through the primary is visible through the peer,
	// and the peer's own append continues the same sequence.
	object := objectstore.NewObjectID()
	first := newObjectEvent(tb, object, 1, lifecyclemodel.EventObjectCommitted, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.AppendEvent(ctx, r, first)
	})
	if last, err := pair.Peer.LatestSeq(service, platform, object); err != nil || last != 1 {
		tb.Fatalf("the peer must see the primary's sequence: %v %d", err, last)
	}
	if listed, err := pair.Peer.EventsByObject(service, platform, object, 0, 10); err != nil || len(listed) != 1 || listed[0].ID != first.ID {
		tb.Fatalf("the peer must replay the primary's event: %v %+v", err, listed)
	}
	second := newObjectEvent(tb, object, 2, lifecyclemodel.EventObjectStateChanged, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Peer.AppendEvent(ctx, r, second)
	})
	// The stale presentation through the primary is the conflict sentinel:
	// the fence is the store's truth, never the instance's.
	err := attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.AppendEvent(ctx, r, newObjectEvent(tb, object, 2, lifecyclemodel.EventObjectArchived, now()))
	})
	if !errors.Is(err, lifecyclemodel.ErrSeqConflict) {
		tb.Fatalf("the primary's stale presentation must be the conflict sentinel, got %v", err)
	}
	// The honest continuation through the primary lands on the next number.
	third := newObjectEvent(tb, object, 3, lifecyclemodel.EventObjectArchived, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.AppendEvent(ctx, r, third)
	})
	if last, err := pair.Peer.LatestSeq(service, platform, object); err != nil || last != 3 {
		tb.Fatalf("the peer must resolve the moved sequence: %v %d", err, last)
	}
}

// idAscending reports whether the page ascends by identifier.
func idAscending(page []lifecyclemodel.EventRecord) bool {
	for i := 1; i < len(page); i++ {
		if bytes.Compare(page[i-1].ID[:], page[i].ID[:]) >= 0 {
			return false
		}
	}
	return true
}

// stored truncates a suite clock reading to the database's microsecond
// precision, so records built by the suite round-trip through timestamptz
// exactly — the same discipline the identity, jobs and objectstore store
// suites apply.
func stored(now time.Time) time.Time {
	return now.Truncate(time.Microsecond)
}

// sameJSON proves two documents are the same JSON document: the database
// stores documents as jsonb, which renders in its canonical form, so the
// honest comparison is semantic, not byte-wise.
func sameJSON(tb TB, have, want []byte) bool {
	tb.Helper()
	var parsedHave, parsedWant any
	if err := json.Unmarshal(have, &parsedHave); err != nil {
		tb.Fatalf("the stored document is not JSON: %v", err)
	}
	if err := json.Unmarshal(want, &parsedWant); err != nil {
		tb.Fatalf("the expected document is not JSON: %v", err)
	}
	return reflect.DeepEqual(parsedHave, parsedWant)
}

// isNoContextFault reports whether the error is the no-context fault.
func isNoContextFault(err error) bool {
	var fault *faults.Fault
	if errors.As(err, &fault) {
		return fault.Code() == codeNoContext && fault.Category() == faults.CategoryValidation
	}
	return false
}

// isDeniedFault reports whether the error is the write surface's denial.
func isDeniedFault(err error) bool {
	var fault *faults.Fault
	if errors.As(err, &fault) {
		return fault.Code() == codeDenied && fault.Category() == faults.CategoryAuthorization
	}
	return false
}

// isWrongTenantFault reports whether the error is the wrong-tenant fault.
func isWrongTenantFault(err error) bool {
	var fault *faults.Fault
	if errors.As(err, &fault) {
		return fault.Code() == codeWrongTenant && fault.Category() == faults.CategoryAuthorization
	}
	return false
}

// isShapeFault reports whether the error is the record-shape refusal: the
// model's Validate proof, identical in both stores, above the database's
// own constraints.
func isShapeFault(err error) bool {
	var fault *faults.Fault
	if errors.As(err, &fault) {
		return fault.Code() == codeRecordShape && fault.Category() == faults.CategoryValidation
	}
	return false
}

// section returns the TB view that prefixes failures with the section name.
func section(tb TB, name string) TB {
	return sectionTB{tb: tb, name: name}
}

// sectionTB prefixes every failure with the contract section's name.
type sectionTB struct {
	tb   TB
	name string
}

// Helper forwards to the wrapped driver.
func (s sectionTB) Helper() { s.tb.Helper() }

// Fatalf fails with the section prefix.
func (s sectionTB) Fatalf(format string, args ...any) {
	s.tb.Fatalf(fmt.Sprintf("%s: %s", s.name, format), args...)
}

// Errorf reports with the section prefix.
func (s sectionTB) Errorf(format string, args ...any) {
	s.tb.Errorf(fmt.Sprintf("%s: %s", s.name, format), args...)
}

// Fatal fails with the section prefix.
func (s sectionTB) Fatal(args ...any) {
	s.tb.Fatal(append([]any{s.name + ":"}, args...)...)
}

// Cleanup registers cleanup with the wrapped driver.
func (s sectionTB) Cleanup(f func()) { s.tb.Cleanup(f) }
