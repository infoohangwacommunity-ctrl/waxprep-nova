package identity

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
)

// fakeStore is the decision engine's stand-in data source: a store whose
// grants and memberships the tests set directly. Nothing else is
// implemented, because the engine reads exactly two things — the active
// grants and the principal's memberships — and every other operation is
// another component's business.
type fakeStore struct {
	grants      []identitymodel.AccessGrant
	memberships []identitymodel.Membership
	grantsErr   error
	membersErr  error
}

// Grants returns the configured grant set.
func (f *fakeStore) Grants(ctx context.Context, tenant identitymodel.TenantID) ([]identitymodel.AccessGrant, error) {
	if f.grantsErr != nil {
		return nil, f.grantsErr
	}
	return f.grants, nil
}

// Memberships returns the configured membership set.
func (f *fakeStore) Memberships(ctx context.Context, principal identitymodel.PrincipalID, scope identitymodel.ScopeKind) ([]identitymodel.Membership, error) {
	if f.membersErr != nil {
		return nil, f.membersErr
	}
	return f.memberships, nil
}

// The remaining Store operations are intentionally unimplemented: the
// engine never calls them, and a call would be a defect worth a panic, not
// a silent zero value.
func (f *fakeStore) Tenant(ctx context.Context, id identitymodel.TenantID) (identitymodel.Tenant, error) {
	panic("the engine never reads tenants")
}

func (f *fakeStore) CreatePrincipal(ctx context.Context, rec identitymodel.Principal) (identitymodel.Principal, error) {
	panic("the engine never writes principals")
}

func (f *fakeStore) Principal(ctx context.Context, id identitymodel.PrincipalID) (identitymodel.Principal, error) {
	panic("the engine never reads principals")
}

func (f *fakeStore) RegisterPrincipal(ctx context.Context, principal identitymodel.Principal, external identitymodel.ExternalIdentity) (identitymodel.Principal, error) {
	panic("the engine never registers principals")
}

func (f *fakeStore) RegisterExternalIdentity(ctx context.Context, rec identitymodel.ExternalIdentity) (identitymodel.ExternalIdentity, error) {
	panic("the engine never writes external identities")
}

func (f *fakeStore) ResolveExternalIndex(ctx context.Context, authority identitymodel.ExternalAuthority, index identitymodel.BlindIndex) (identitymodel.ExternalIdentity, error) {
	panic("the engine never resolves external identities")
}

func (f *fakeStore) SetExternalIdentityState(ctx context.Context, id identitymodel.ExternalID, state identitymodel.ExternalIdentityState, identityHash []byte, at time.Time) error {
	panic("the engine never changes external identity state")
}

func (f *fakeStore) TouchExternalIdentity(ctx context.Context, id identitymodel.ExternalID, at time.Time) error {
	panic("the engine never touches external identities")
}

func (f *fakeStore) StartSession(ctx context.Context, rec identitymodel.Session) (identitymodel.Session, error) {
	panic("the engine never starts sessions")
}

func (f *fakeStore) Session(ctx context.Context, id identitymodel.SessionID) (identitymodel.Session, error) {
	panic("the engine never reads sessions")
}

func (f *fakeStore) RevokeSession(ctx context.Context, id identitymodel.SessionID, at time.Time) error {
	panic("the engine never revokes sessions")
}

func (f *fakeStore) GrantMembership(ctx context.Context, rec identitymodel.Membership) (identitymodel.Membership, error) {
	panic("the engine never writes memberships")
}

func (f *fakeStore) RevokeMembership(ctx context.Context, id identitymodel.MembershipID, at time.Time, by identitymodel.PrincipalID) error {
	panic("the engine never revokes memberships")
}

func (f *fakeStore) AppendGrant(ctx context.Context, rec identitymodel.AccessGrant) (identitymodel.AccessGrant, error) {
	panic("the engine never writes grants")
}

func (f *fakeStore) RevokeGrant(ctx context.Context, id identitymodel.GrantID, at time.Time) error {
	panic("the engine never revokes grants")
}

func (f *fakeStore) AppendSecurityEvent(ctx context.Context, rec identitymodel.SecurityEvent) error {
	panic("the engine never writes security events")
}

func (f *fakeStore) PruneSecurityEvents(ctx context.Context, before time.Time) (int64, error) {
	panic("the engine never prunes security events")
}

// fixedNow is the matrices' clock.
func fixedNow() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) }

// engineFixture builds the engine and one authenticated context of the
// given kind.
func engineFixture(t *testing.T, store identitymodel.Store, kind identitymodel.PrincipalKind) (*Engine, context.Context, identitymodel.PrincipalID) {
	t.Helper()
	engine, err := NewEngine(store, fixedNow)
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	principal := identitymodel.NewPrincipalID()
	sec, err := identitymodel.NewSecurityContext(principal, kind, identitymodel.PlatformTenantID,
		identitymodel.SessionID{}, identitymodel.TrustService, identitymodel.BasisVaultCredential)
	if err != nil {
		t.Fatalf("context: %v", err)
	}
	return engine, identitymodel.WithContext(context.Background(), sec), principal
}

// serviceGrant builds one service-kind tenant grant for an action.
func serviceGrant(action identitymodel.Action) identitymodel.AccessGrant {
	return identitymodel.AccessGrant{
		ID:                   identitymodel.NewGrantID(),
		SubjectShape:         identitymodel.SubjectPrincipalKind,
		SubjectPrincipalKind: identitymodel.KindService,
		Action:               action,
		ResourceShape:        identitymodel.ResourceTenant,
		ResourceTenant:       identitymodel.PlatformTenantID,
		Compatibility:        identitymodel.CompatibilityAdditive,
		GrantedAt:            fixedNow().Add(-time.Hour),
		Version:              1,
	}
}

// ownerResource builds one owner-class resource for a principal.
func ownerResource(owner identitymodel.PrincipalID) Resource {
	return Resource{Shape: identitymodel.ResourceOwnerClass, Tenant: identitymodel.PlatformTenantID, Owner: owner, Value: "session"}
}

// tenantResource builds one tenant resource.
func tenantResource() Resource {
	return Resource{Shape: identitymodel.ResourceTenant, Tenant: identitymodel.PlatformTenantID}
}

// TestEmptyGrantTableDeniesEverything is fail-closed applied to data: with
// no grant rows at all, every request denies with the no-grant reason.
func TestEmptyGrantTableDeniesEverything(t *testing.T) {
	engine, ctx, principal := engineFixture(t, &fakeStore{}, identitymodel.KindService)
	for _, action := range []identitymodel.Action{
		identitymodel.ActionScheduleManage, identitymodel.ActionJobManage,
		identitymodel.ActionMaintenanceRun, identitymodel.ActionIdentityManage,
	} {
		decision, err := engine.Decide(ctx, Request{
			Principal: principal, Kind: identitymodel.KindService,
			Tenant: identitymodel.PlatformTenantID, Action: action, Resource: tenantResource(),
		})
		if err != nil {
			t.Fatalf("decide: %v", err)
		}
		if decision.Allow || decision.Reason != identitymodel.ReasonNoGrant {
			t.Fatalf("an empty grant table must deny %s with no-grant, got %+v", action, decision)
		}
	}
}

// TestDecisionMatrix runs the subject × action × resource matrix: every
// combination must decide exactly what the table says, so a policy
// regression fails a named test instead of a pen test.
func TestDecisionMatrix(t *testing.T) {
	store := &fakeStore{grants: []identitymodel.AccessGrant{
		serviceGrant(identitymodel.ActionScheduleManage),
	}}
	engine, serviceCtx, servicePrincipal := engineFixture(t, store, identitymodel.KindService)
	_, studentCtx, studentPrincipal := engineFixture(t, store, identitymodel.KindStudent)

	matrix := []struct {
		name      string
		ctx       context.Context
		principal identitymodel.PrincipalID
		kind      identitymodel.PrincipalKind
		action    identitymodel.Action
		resource  Resource
		allow     bool
		reason    identitymodel.ReasonCode
	}{
		{
			name: "service-granted-schedule-management", ctx: serviceCtx, principal: servicePrincipal,
			kind: identitymodel.KindService, action: identitymodel.ActionScheduleManage,
			resource: tenantResource(), allow: true, reason: identitymodel.ReasonServiceGrant,
		},
		{
			name: "service-unganted-job-management", ctx: serviceCtx, principal: servicePrincipal,
			kind: identitymodel.KindService, action: identitymodel.ActionJobManage,
			resource: tenantResource(), allow: false, reason: identitymodel.ReasonNoGrant,
		},
		{
			name: "student-owner-rule-own-records", ctx: studentCtx, principal: studentPrincipal,
			kind: identitymodel.KindStudent, action: identitymodel.ActionOwnerRead,
			resource: ownerResource(studentPrincipal), allow: true, reason: identitymodel.ReasonOwnerRule,
		},
		{
			name: "student-no-grant-for-tenant-scope", ctx: studentCtx, principal: studentPrincipal,
			kind: identitymodel.KindStudent, action: identitymodel.ActionScheduleManage,
			resource: tenantResource(), allow: false, reason: identitymodel.ReasonNoGrant,
		},
		{
			name: "student-other-owners-records-not-owner-rule", ctx: studentCtx, principal: studentPrincipal,
			kind: identitymodel.KindStudent, action: identitymodel.ActionOwnerRead,
			resource: ownerResource(identitymodel.NewPrincipalID()), allow: false, reason: identitymodel.ReasonNoGrant,
		},
		{
			name: "tenant-mismatch-denies", ctx: studentCtx, principal: studentPrincipal,
			kind: identitymodel.KindStudent, action: identitymodel.ActionOwnerRead,
			resource: Resource{Shape: identitymodel.ResourceOwnerClass, Tenant: identitymodel.TenantID{0x33}, Owner: studentPrincipal, Value: "session"},
			allow:    false, reason: identitymodel.ReasonTenantMismatch,
		},
	}
	for _, row := range matrix {
		decision, err := engine.Decide(row.ctx, Request{
			Principal: row.principal, Kind: row.kind, Tenant: identitymodel.PlatformTenantID,
			Action: row.action, Resource: row.resource,
		})
		if err != nil {
			t.Fatalf("%s: decide: %v", row.name, err)
		}
		if decision.Allow != row.allow || decision.Reason != row.reason {
			t.Fatalf("%s: expected allow=%t reason=%s, got %+v", row.name, row.allow, row.reason, decision)
		}
	}
}

// TestRequestMustMatchTheAuthenticatedContext proves the principal is never
// asserted by the caller: a request claiming a different principal, kind or
// tenant than the context authenticated is malformed and denied.
func TestRequestMustMatchTheAuthenticatedContext(t *testing.T) {
	engine, ctx, principal := engineFixture(t, &fakeStore{}, identitymodel.KindService)
	mismatched := []Request{
		{Principal: identitymodel.NewPrincipalID(), Kind: identitymodel.KindService, Tenant: identitymodel.PlatformTenantID, Action: identitymodel.ActionJobManage, Resource: tenantResource()},
		{Principal: principal, Kind: identitymodel.KindStudent, Tenant: identitymodel.PlatformTenantID, Action: identitymodel.ActionJobManage, Resource: tenantResource()},
		{Principal: principal, Kind: identitymodel.KindService, Tenant: identitymodel.TenantID{0x44}, Action: identitymodel.ActionJobManage, Resource: tenantResource()},
		{Principal: principal, Kind: identitymodel.KindService, Tenant: identitymodel.PlatformTenantID, Action: identitymodel.Action("make-coffee"), Resource: tenantResource()},
		{Principal: principal, Kind: identitymodel.KindService, Tenant: identitymodel.PlatformTenantID, Action: identitymodel.ActionJobManage, Resource: Resource{Shape: identitymodel.ResourceShape("everywhere")}},
	}
	for i, req := range mismatched {
		decision, err := engine.Decide(ctx, req)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if decision.Allow || decision.Reason != identitymodel.ReasonMalformedRequest {
			t.Fatalf("request %d: a mismatched request must deny as malformed, got %+v", i, decision)
		}
	}
}

// TestUnauthenticatedIsDenied proves a context without a security context
// denies — never defaults to full access.
func TestUnauthenticatedIsDenied(t *testing.T) {
	engine, _, _ := engineFixture(t, &fakeStore{}, identitymodel.KindService)
	decision, err := engine.Decide(context.Background(), Request{
		Principal: identitymodel.NewPrincipalID(), Kind: identitymodel.KindService,
		Tenant: identitymodel.PlatformTenantID, Action: identitymodel.ActionJobManage,
		Resource: tenantResource(),
	})
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if decision.Allow || decision.Reason != identitymodel.ReasonMalformedRequest {
		t.Fatalf("an unauthenticated request must deny as malformed, got %+v", decision)
	}
}

// TestRevokedGrantDeniesOnTheVeryNextCall proves decisions are per-request:
// with no cache, revoking the grant changes the next decision's answer.
func TestRevokedGrantDeniesOnTheVeryNextCall(t *testing.T) {
	grant := serviceGrant(identitymodel.ActionScheduleManage)
	store := &fakeStore{grants: []identitymodel.AccessGrant{grant}}
	engine, ctx, principal := engineFixture(t, store, identitymodel.KindService)
	req := Request{
		Principal: principal, Kind: identitymodel.KindService, Tenant: identitymodel.PlatformTenantID,
		Action: identitymodel.ActionScheduleManage, Resource: tenantResource(),
	}
	first, err := engine.Decide(ctx, req)
	if err != nil || !first.Allow {
		t.Fatalf("the granted request must allow: %v %+v", err, first)
	}
	// Mutate the stored copy: the store returns its rows by value, so the
	// revocation must land in the store's own slice.
	store.grants[0].RevokedAt = fixedNow().Add(-time.Minute)
	second, err := engine.Decide(ctx, req)
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if second.Allow || second.Reason != identitymodel.ReasonNoGrant {
		t.Fatalf("a revoked grant must deny on the very next call, got %+v", second)
	}
}

// TestMembershipSubjectGrantDecidesThroughRelations proves the
// scope-relation subject shape: a principal holding the matching active
// membership is allowed with the membership-relation reason, and a revoked
// membership denies.
func TestMembershipSubjectGrantDecidesThroughRelations(t *testing.T) {
	principal := identitymodel.NewPrincipalID()
	grant := identitymodel.AccessGrant{
		ID:               identitymodel.NewGrantID(),
		SubjectShape:     identitymodel.SubjectScopeRelation,
		SubjectRelation:  identitymodel.RelationInhabitant,
		SubjectScopeKind: identitymodel.ScopeTenant,
		Action:           identitymodel.ActionMaintenanceRun,
		ResourceShape:    identitymodel.ResourceTenant,
		ResourceTenant:   identitymodel.PlatformTenantID,
		Compatibility:    identitymodel.CompatibilityAdditive,
		GrantedAt:        fixedNow().Add(-time.Hour),
		Version:          1,
	}
	membership := identitymodel.Membership{
		ID:        identitymodel.NewMembershipID(),
		Principal: principal,
		Tenant:    identitymodel.PlatformTenantID,
		ScopeKind: identitymodel.ScopeTenant,
		ScopeID:   identitymodel.PlatformTenantID,
		Relation:  identitymodel.RelationInhabitant,
		State:     identitymodel.MembershipActive,
		GrantedAt: fixedNow().Add(-2 * time.Hour),
		Version:   1,
	}
	store := &fakeStore{grants: []identitymodel.AccessGrant{grant}, memberships: []identitymodel.Membership{membership}}
	engine, err := NewEngine(store, fixedNow)
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	sec, err := identitymodel.NewSecurityContext(principal, identitymodel.KindStudent,
		identitymodel.PlatformTenantID, identitymodel.SessionID{}, identitymodel.TrustResolved,
		identitymodel.BasisWebhookVerified)
	if err != nil {
		t.Fatalf("context: %v", err)
	}
	ctx := identitymodel.WithContext(context.Background(), sec)
	decision, err := engine.Decide(ctx, Request{
		Principal: principal, Kind: identitymodel.KindStudent, Tenant: identitymodel.PlatformTenantID,
		Action: identitymodel.ActionMaintenanceRun, Resource: tenantResource(),
	})
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if !decision.Allow || decision.Reason != identitymodel.ReasonMembershipRelation {
		t.Fatalf("the matching membership must allow with the membership-relation reason, got %+v", decision)
	}
	store.memberships[0].State = identitymodel.MembershipRevoked
	store.memberships[0].RevokedAt = fixedNow().Add(-time.Minute)
	revoked, err := engine.Decide(ctx, Request{
		Principal: principal, Kind: identitymodel.KindStudent, Tenant: identitymodel.PlatformTenantID,
		Action: identitymodel.ActionMaintenanceRun, Resource: tenantResource(),
	})
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if revoked.Allow {
		t.Fatalf("a revoked membership must deny on the very next call, got %+v", revoked)
	}
}

// TestStoreFailuresSurfaceAsErrors proves a failing store surfaces as an
// error, not as a deny: "no" is an answer, a broken pipe is not.
func TestStoreFailuresSurfaceAsErrors(t *testing.T) {
	store := &fakeStore{grantsErr: errors.New("store unavailable")}
	engine, ctx, principal := engineFixture(t, store, identitymodel.KindService)
	_, err := engine.Decide(ctx, Request{
		Principal: principal, Kind: identitymodel.KindService, Tenant: identitymodel.PlatformTenantID,
		Action: identitymodel.ActionScheduleManage, Resource: tenantResource(),
	})
	if err == nil {
		t.Fatal("a store failure must surface as an error")
	}
	principal2 := identitymodel.NewPrincipalID()
	scopeRelationGrant := identitymodel.AccessGrant{
		ID:               identitymodel.NewGrantID(),
		SubjectShape:     identitymodel.SubjectScopeRelation,
		SubjectRelation:  identitymodel.RelationInhabitant,
		SubjectScopeKind: identitymodel.ScopeTenant,
		Action:           identitymodel.ActionScheduleManage,
		ResourceShape:    identitymodel.ResourceTenant,
		ResourceTenant:   identitymodel.PlatformTenantID,
		Compatibility:    identitymodel.CompatibilityAdditive,
		GrantedAt:        fixedNow().Add(-time.Hour),
		Version:          1,
	}
	engine2, err := NewEngine(&fakeStore{grants: []identitymodel.AccessGrant{scopeRelationGrant}, membersErr: errors.New("store unavailable")}, fixedNow)
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	sec2, err := identitymodel.NewSecurityContext(principal2, identitymodel.KindStudent,
		identitymodel.PlatformTenantID, identitymodel.SessionID{}, identitymodel.TrustResolved,
		identitymodel.BasisWebhookVerified)
	if err != nil {
		t.Fatalf("context: %v", err)
	}
	_, err = engine2.Decide(identitymodel.WithContext(context.Background(), sec2), Request{
		Principal: principal2, Kind: identitymodel.KindStudent, Tenant: identitymodel.PlatformTenantID,
		Action: identitymodel.ActionScheduleManage, Resource: tenantResource(),
	})
	if err == nil {
		t.Fatal("a membership store failure must surface as an error")
	}
}

// TestNewEngineConstructionGates proves nil store and nil clock are
// construction faults.
func TestNewEngineConstructionGates(t *testing.T) {
	if _, err := NewEngine(nil, fixedNow); err == nil {
		t.Error("a nil store must be rejected")
	}
	if _, err := NewEngine(&fakeStore{}, nil); err == nil {
		t.Error("a nil clock must be rejected")
	}
}
