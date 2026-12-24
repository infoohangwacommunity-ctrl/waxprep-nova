package memstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
)

// memFixture builds the store, its service context and a helper clock.
func memFixture(t *testing.T) (*Store, context.Context, func() time.Time) {
	t.Helper()
	clock := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	store, err := New(func() time.Time { return clock })
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	sec, err := identitymodel.NewSecurityContext(
		identitymodel.NewPrincipalID(), identitymodel.KindService,
		identitymodel.PlatformTenantID, identitymodel.SessionID{},
		identitymodel.TrustService, identitymodel.BasisVaultCredential)
	if err != nil {
		t.Fatalf("service context: %v", err)
	}
	return store, identitymodel.WithContext(context.Background(), sec), func() time.Time { return clock }
}

// foreignScope builds a context in a tenant that is not the platform's.
func foreignScope(t *testing.T) context.Context {
	t.Helper()
	sec, err := identitymodel.NewSecurityContext(
		identitymodel.NewPrincipalID(), identitymodel.KindService,
		identitymodel.TenantID{0x33}, identitymodel.SessionID{},
		identitymodel.TrustService, identitymodel.BasisConstruction)
	if err != nil {
		t.Fatalf("foreign context: %v", err)
	}
	return identitymodel.WithContext(context.Background(), sec)
}

// TestTenantRefusesUnknownAndForeignTenants proves the tenant read refuses
// what it must, indistinguishably for foreign tenants.
func TestTenantRefusesUnknownAndForeignTenants(t *testing.T) {
	store, ctx, _ := memFixture(t)
	if _, err := store.Tenant(ctx, identitymodel.TenantID{0x99}); !errors.Is(err, identitymodel.ErrTenantNotFound) {
		t.Fatalf("an unknown tenant must be not-found, got %v", err)
	}
	if _, err := store.Tenant(foreignScope(t), identitymodel.PlatformTenantID); !errors.Is(err, identitymodel.ErrTenantNotFound) {
		t.Fatalf("the platform tenant must be not-found for a foreign tenant's context, got %v", err)
	}
}

// TestPrincipalRefusesForeignTenants proves a principal outside the context's
// tenant is not-found.
func TestPrincipalRefusesForeignTenants(t *testing.T) {
	store, ctx, _ := memFixture(t)
	rec := identitymodel.Principal{
		ID: identitymodel.NewPrincipalID(), Kind: identitymodel.KindStudent,
		Tenant: identitymodel.PlatformTenantID, CreatedAt: now(), UpdatedAt: now(), Version: 1,
	}
	if _, err := store.CreatePrincipal(ctx, rec); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := store.Principal(foreignScope(t), rec.ID); !errors.Is(err, identitymodel.ErrPrincipalNotFound) {
		t.Fatalf("a foreign-tenant principal read must be not-found, got %v", err)
	}
}

// TestRegisterExternalIdentityRefusesDuplicateIndexes proves a second record
// for the same (authority, blind index) is the exists refusal, never a merge.
func TestRegisterExternalIdentityRefusesDuplicateIndexes(t *testing.T) {
	store, ctx, _ := memFixture(t)
	base := identitymodel.ExternalIdentity{
		ID: identitymodel.NewExternalID(), Authority: identitymodel.AuthorityWhatsApp,
		Principal: identitymodel.NewPrincipalID(), Tenant: identitymodel.PlatformTenantID,
		State: identitymodel.StateActive, KeyCiphertext: []byte("sealed"),
		KeyVersion: 1, KeyIndex: identitymodel.BlindIndex{1},
		FirstSeenAt: now(), LastSeenAt: now(), Version: 1,
	}
	if _, err := store.RegisterExternalIdentity(ctx, base); err != nil {
		t.Fatalf("register: %v", err)
	}
	duplicate := base
	duplicate.ID = identitymodel.NewExternalID()
	if _, err := store.RegisterExternalIdentity(ctx, duplicate); !errors.Is(err, identitymodel.ErrExternalIdentityExists) {
		t.Fatalf("a duplicate (authority, index) must be the exists sentinel, got %v", err)
	}
	if _, err := store.RegisterExternalIdentity(foreignScope(t), base); !isWrongTenant(t, err) {
		t.Fatalf("registering into a foreign tenant must be the wrong-tenant fault, got %v", err)
	}
}

// TestExternalStateAndTouchRefuseUnknownRecords proves the update paths'
// not-found refusals.
func TestExternalStateAndTouchRefuseUnknownRecords(t *testing.T) {
	store, ctx, clock := memFixture(t)
	if err := store.SetExternalIdentityState(ctx, identitymodel.NewExternalID(), identitymodel.StateSuspended, nil, clock()); !errors.Is(err, identitymodel.ErrExternalIdentityNotFound) {
		t.Fatalf("an unknown record's state change must be not-found, got %v", err)
	}
	if err := store.TouchExternalIdentity(ctx, identitymodel.NewExternalID(), clock()); !errors.Is(err, identitymodel.ErrExternalIdentityNotFound) {
		t.Fatalf("an unknown record's touch must be not-found, got %v", err)
	}
	if err := store.RevokeGrant(ctx, identitymodel.NewGrantID(), clock()); !errors.Is(err, identitymodel.ErrGrantNotFound) {
		t.Fatalf("an unknown grant's revocation must be not-found, got %v", err)
	}
	if err := store.RevokeMembership(ctx, identitymodel.NewMembershipID(), clock(), identitymodel.PrincipalID{}); !errors.Is(err, identitymodel.ErrMembershipNotFound) {
		t.Fatalf("an unknown membership's revocation must be not-found, got %v", err)
	}
}

// TestGrantsCarryPlatformLevelResources proves a grant whose resource is
// platform-level — no tenant — is visible in every tenant's active list, and
// a tenant-scoped grant only in its own.
func TestGrantsCarryPlatformLevelResources(t *testing.T) {
	store, ctx, clock := memFixture(t)
	platformGrant := identitymodel.AccessGrant{
		ID: identitymodel.NewGrantID(), SubjectShape: identitymodel.SubjectPrincipalKind,
		SubjectPrincipalKind: identitymodel.KindService, Action: identitymodel.ActionMaintenanceRun,
		ResourceShape: identitymodel.ResourceCapability, ResourceValue: "platform-capability",
		Compatibility: identitymodel.CompatibilityAdditive, GrantedAt: clock(), Version: 1,
	}
	if _, err := store.AppendGrant(ctx, platformGrant); err != nil {
		t.Fatalf("append: %v", err)
	}
	tenantGrant := platformGrant
	tenantGrant.ID = identitymodel.NewGrantID()
	tenantGrant.ResourceShape = identitymodel.ResourceTenant
	tenantGrant.ResourceTenant = identitymodel.PlatformTenantID
	if _, err := store.AppendGrant(ctx, tenantGrant); err != nil {
		t.Fatalf("append: %v", err)
	}
	all, err := store.Grants(ctx, identitymodel.PlatformTenantID)
	if err != nil {
		t.Fatalf("grants: %v", err)
	}
	if len(all) != len(identitymodel.DayOneGrantRecords())+2 {
		t.Fatalf("the platform tenant sees its scoped grant and the platform-level grant, got %d", len(all))
	}
	// A foreign tenant's grant list is refused outright: the store-level
	// tenant guard the review round asked for, mirrored on both stores.
	if _, err := store.Grants(ctx, identitymodel.TenantID{0x44}); !isWrongTenant(t, err) {
		t.Fatalf("a foreign tenant's grant read must be the wrong-tenant fault, got %v", err)
	}
	// A subject context sees the empty list: the access-grants policy's
	// clean deny, mirrored.
	subject, err := identitymodel.NewSecurityContext(
		identitymodel.NewPrincipalID(), identitymodel.KindStudent,
		identitymodel.PlatformTenantID, identitymodel.SessionID{},
		identitymodel.TrustResolved, identitymodel.BasisWebhookVerified)
	if err != nil {
		t.Fatalf("subject context: %v", err)
	}
	subjectList, err := store.Grants(identitymodel.WithContext(context.Background(), subject), identitymodel.PlatformTenantID)
	if err != nil {
		t.Fatalf("subject grants: %v", err)
	}
	if len(subjectList) != 0 {
		t.Fatalf("a subject context must see no grants, got %d", len(subjectList))
	}
}

// TestSecurityEventsRefuseSubjectsAndForeignTenants proves the audit trail's
// readers are the platform's own.
func TestSecurityEventsRefuseSubjectsAndForeignTenants(t *testing.T) {
	store, ctx, clock := memFixture(t)
	if err := store.AppendSecurityEvent(ctx, identitymodel.SecurityEvent{
		ID: identitymodel.NewEventID(), OccurredAt: clock(), Kind: identitymodel.EventDenied,
		Tenant: identitymodel.PlatformTenantID, Reason: identitymodel.ReasonNoGrant,
	}); err != nil {
		t.Fatalf("append event: %v", err)
	}
	if _, err := store.SecurityEvents(foreignScope(t), identitymodel.PlatformTenantID); !isWrongTenant(t, err) {
		t.Fatalf("a foreign tenant's audit read must be the wrong-tenant fault, got %v", err)
	}
	subject, err := identitymodel.NewSecurityContext(
		identitymodel.NewPrincipalID(), identitymodel.KindStudent,
		identitymodel.PlatformTenantID, identitymodel.SessionID{},
		identitymodel.TrustResolved, identitymodel.BasisWebhookVerified)
	if err != nil {
		t.Fatalf("subject context: %v", err)
	}
	if _, err := store.SecurityEvents(identitymodel.WithContext(context.Background(), subject), identitymodel.PlatformTenantID); err == nil {
		t.Fatal("a subject context must not read the audit trail")
	}
	if err := store.AppendSecurityEvent(foreignScope(t), identitymodel.SecurityEvent{
		ID: identitymodel.NewEventID(), OccurredAt: clock(), Kind: identitymodel.EventDenied,
		Tenant: identitymodel.PlatformTenantID,
	}); !isWrongTenant(t, err) {
		t.Fatalf("a foreign tenant's event append must be the wrong-tenant fault, got %v", err)
	}
}

// TestPruneSecurityEventsMirrorsEveryWall proves the memory store's retention
// prune mirrors every PostgreSQL wall: service contexts only, each tenant's
// sweep confined to its own events, and the strict pre-cutoff comparison.
// The memory model can hold a second tenant's events directly, so the
// per-tenant visibility is probed on both sides of the wall.
func TestPruneSecurityEventsMirrorsEveryWall(t *testing.T) {
	store, ctx, clock := memFixture(t)
	early := clock().Add(-2 * time.Hour)
	platformEvent := identitymodel.SecurityEvent{
		ID: identitymodel.NewEventID(), OccurredAt: early, Kind: identitymodel.EventDenied,
		Tenant: identitymodel.PlatformTenantID, Reason: identitymodel.ReasonNoGrant,
	}
	foreignEvent := identitymodel.SecurityEvent{
		ID: identitymodel.NewEventID(), OccurredAt: early, Kind: identitymodel.EventDenied,
		Tenant: identitymodel.TenantID{0x33}, Reason: identitymodel.ReasonNoGrant,
	}
	if err := store.AppendSecurityEvent(ctx, platformEvent); err != nil {
		t.Fatalf("append platform event: %v", err)
	}
	foreignCtx := foreignScope(t)
	if err := store.AppendSecurityEvent(foreignCtx, foreignEvent); err != nil {
		t.Fatalf("append foreign event: %v", err)
	}
	// A subject context is denied, and a contextless call is the
	// no-context fault, before any event is touched.
	subject, err := identitymodel.NewSecurityContext(
		identitymodel.NewPrincipalID(), identitymodel.KindStudent,
		identitymodel.PlatformTenantID, identitymodel.SessionID{},
		identitymodel.TrustResolved, identitymodel.BasisWebhookVerified)
	if err != nil {
		t.Fatalf("subject context: %v", err)
	}
	if _, err := store.PruneSecurityEvents(identitymodel.WithContext(context.Background(), subject), clock()); !isDenied(t, err) {
		t.Fatalf("a subject context must not prune the audit trail, got %v", err)
	}
	if _, err := store.PruneSecurityEvents(context.Background(), clock()); !isNoContext(t, err) {
		t.Fatalf("a contextless prune must be the no-context fault, got %v", err)
	}
	// The platform's sweep removes only the platform tenant's pre-cutoff
	// event: the foreign tenant's equally old event stays, because the
	// memory mirror scopes the delete to the asking tenant the way the
	// row-level security policy does.
	removed, err := store.PruneSecurityEvents(ctx, clock().Add(-time.Hour))
	if err != nil {
		t.Fatalf("platform prune: %v", err)
	}
	if removed != 1 {
		t.Fatalf("the platform prune removed %d events, want exactly its own pre-cutoff one", removed)
	}
	foreignLeft, err := store.SecurityEvents(foreignCtx, identitymodel.TenantID{0x33})
	if err != nil {
		t.Fatalf("foreign events: %v", err)
	}
	if len(foreignLeft) != 1 || foreignLeft[0].ID != foreignEvent.ID {
		t.Fatalf("the foreign tenant's event must survive the platform sweep: %+v", foreignLeft)
	}
	// The foreign tenant's own sweep removes its event — and nothing of a
	// platform tenant that no longer has one to lose.
	swept, err := store.PruneSecurityEvents(foreignCtx, clock())
	if err != nil {
		t.Fatalf("foreign prune: %v", err)
	}
	if swept != 1 {
		t.Fatalf("the foreign prune removed %d events, want exactly its own pre-cutoff one", swept)
	}
	platformLeft, err := store.SecurityEvents(ctx, identitymodel.PlatformTenantID)
	if err != nil {
		t.Fatalf("platform events: %v", err)
	}
	if len(platformLeft) != 0 {
		t.Fatalf("the platform tenant's audit trail must be empty after its own sweep, got %+v", platformLeft)
	}
}

// isDenied reports whether the error is the access-denied fault.
func isDenied(t *testing.T, err error) bool {
	t.Helper()
	var fault *faults.Fault
	return errors.As(err, &fault) && fault.Code() == codeDenied
}

// isNoContext reports whether the error is the no-context fault.
func isNoContext(t *testing.T, err error) bool {
	t.Helper()
	var fault *faults.Fault
	return errors.As(err, &fault) && fault.Code() == codeNoContext
}

// TestSessionRefusesForeignTenants proves a session outside the context's
// tenant is not-found for both the read and the revocation.
func TestSessionRefusesForeignTenants(t *testing.T) {
	store, ctx, clock := memFixture(t)
	rec := identitymodel.Session{
		ID: identitymodel.NewSessionID(), Principal: identitymodel.NewPrincipalID(),
		Tenant: identitymodel.PlatformTenantID, Basis: identitymodel.BasisVaultCredential,
		Trust: identitymodel.TrustService, StartedAt: clock(),
		ExpiresAt: clock().Add(time.Hour), Version: 1,
	}
	if _, err := store.StartSession(ctx, rec); err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, err := store.Session(foreignScope(t), rec.ID); !errors.Is(err, identitymodel.ErrSessionNotFound) {
		t.Fatalf("a foreign-tenant session read must be not-found, got %v", err)
	}
	if err := store.RevokeSession(foreignScope(t), rec.ID, clock()); !errors.Is(err, identitymodel.ErrSessionNotFound) {
		t.Fatalf("a foreign-tenant session revocation must be not-found, got %v", err)
	}
	if _, err := store.StartSession(foreignScope(t), rec); !isWrongTenant(t, err) {
		t.Fatalf("starting a session in a foreign tenant must be the wrong-tenant fault, got %v", err)
	}
}

// TestMembershipsListRefusesForeignTenants proves the membership list is
// scoped by the context's tenant.
func TestMembershipsListRefusesForeignTenants(t *testing.T) {
	store, ctx, _ := memFixture(t)
	rec := identitymodel.Principal{
		ID: identitymodel.NewPrincipalID(), Kind: identitymodel.KindStudent,
		Tenant: identitymodel.PlatformTenantID, CreatedAt: now(), UpdatedAt: now(), Version: 1,
	}
	if _, err := store.CreatePrincipal(ctx, rec); err != nil {
		t.Fatalf("create: %v", err)
	}
	memberships, err := store.Memberships(foreignScope(t), rec.ID, identitymodel.ScopeTenant)
	if err != nil {
		t.Fatalf("memberships: %v", err)
	}
	if len(memberships) != 0 {
		t.Fatalf("a foreign tenant's membership list must be empty, got %d", len(memberships))
	}
	if _, err := store.GrantMembership(foreignScope(t), identitymodel.Membership{
		ID: identitymodel.NewMembershipID(), Principal: rec.ID, Tenant: identitymodel.PlatformTenantID,
		ScopeKind: identitymodel.ScopeTenant, ScopeID: identitymodel.PlatformTenantID,
		Relation: identitymodel.RelationInhabitant, State: identitymodel.MembershipActive,
		GrantedAt: now(), Version: 1,
	}); !isWrongTenant(t, err) {
		t.Fatalf("granting a membership in a foreign tenant must be the wrong-tenant fault, got %v", err)
	}
}

// isWrongTenant reports whether the error is the wrong-tenant fault.
func isWrongTenant(t *testing.T, err error) bool {
	t.Helper()
	var fault *faults.Fault
	return errors.As(err, &fault) && fault.Code() == codeWrongTenant
}
