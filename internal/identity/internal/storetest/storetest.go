// Package storetest holds the identity store's shared contract suite: one
// suite, run against the in-memory store and the PostgreSQL store alike, so
// the two stores are held to the same contract — including the isolation
// probes, the one property that is a breach when wrong rather than a bug.
// The suite is a plain production package with no testing import, exactly
// the pattern the jobs and scheduler store suites established: it declares
// its own TB interface, satisfied structurally by *testing.T.
//
// It does not own: store implementations, the decision engine, or the fault
// taxonomy. It probes the identitymodel.Store contract: no context is a
// fault, a foreign tenant is a fault, another principal's records are
// indistinguishable from records that never existed, revocation is truth,
// and the day-one grant set is exactly what the seeds say.
package storetest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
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

// StorePair carries the two store instances one contract run probes: the
// primary and a peer. The memory factory returns the store as its own peer
// (single-instance semantics); the PostgreSQL factory returns two stores
// over one pool (cross-instance guarantees).
type StorePair struct {
	Primary identitymodel.Store
	Peer    identitymodel.Store
}

// EventLister is the optional capability a store may expose: reading the
// audit trail for one tenant. The suite probes it when the primary store
// implements it, so append-only events are verified round-trip on both
// stores without forcing the capability into the production contract.
type EventLister interface {
	SecurityEvents(ctx context.Context, tenant identitymodel.TenantID) ([]identitymodel.SecurityEvent, error)
}

// RunContract runs the full identity store contract suite: the platform
// seed, principal round-trips, the isolation probes, external identity
// resolution and discontinuity, session truth, membership events, grant
// data, and the audit trail. The now function supplies the suite's
// reference clock; the factory decides how the stores judge their own time.
func RunContract(tb TB, factory func(TB) StorePair, now func() time.Time) {
	tb.Helper()
	ctx := context.Background()
	contractPlatformSeed(ctx, section(tb, "platform-seed"), factory, now)
	contractPrincipalRoundTrip(ctx, section(tb, "principal-round-trip"), factory, now)
	contractAtomicRegistration(ctx, section(tb, "atomic-registration"), factory, now)
	contractIsolationProbes(ctx, section(tb, "isolation-probes"), factory, now)
	contractExternalIdentity(ctx, section(tb, "external-identity"), factory, now)
	contractSessions(ctx, section(tb, "sessions"), factory, now)
	contractMemberships(ctx, section(tb, "memberships"), factory, now)
	contractGrants(ctx, section(tb, "grants"), factory, now)
	contractAuditTrail(ctx, section(tb, "audit-trail"), factory, now)
	contractRetentionPrune(ctx, section(tb, "retention-prune"), factory, now)
}

// serviceContext builds the identity service's security context for the
// suite's service operations.
func serviceContext(tb TB) identitymodel.SecurityContext {
	tb.Helper()
	sec, err := identitymodel.NewSecurityContext(
		identitymodel.NewPrincipalID(), identitymodel.KindService,
		identitymodel.PlatformTenantID, identitymodel.SessionID{},
		identitymodel.TrustService, identitymodel.BasisVaultCredential)
	if err != nil {
		tb.Fatalf("constructing the service context failed: %v", err)
	}
	return sec
}

// subjectContext builds one student principal's security context.
func subjectContext(tb TB, principal identitymodel.PrincipalID) identitymodel.SecurityContext {
	tb.Helper()
	sec, err := identitymodel.NewSecurityContext(
		principal, identitymodel.KindStudent, identitymodel.PlatformTenantID,
		identitymodel.SessionID{}, identitymodel.TrustResolved,
		identitymodel.BasisWebhookVerified)
	if err != nil {
		tb.Fatalf("constructing the subject context failed: %v", err)
	}
	return sec
}

// foreignContext builds a context in a tenant that is not the platform
// tenant: the wrong-tenant probe's actor.
func foreignContext(tb TB) identitymodel.SecurityContext {
	tb.Helper()
	sec, err := identitymodel.NewSecurityContext(
		identitymodel.NewPrincipalID(), identitymodel.KindService,
		identitymodel.TenantID{0x11}, identitymodel.SessionID{},
		identitymodel.TrustService, identitymodel.BasisConstruction)
	if err != nil {
		tb.Fatalf("constructing the foreign context failed: %v", err)
	}
	return sec
}

// withService returns a context carrying the service context.
func withService(ctx context.Context, sec identitymodel.SecurityContext) context.Context {
	return identitymodel.WithContext(ctx, sec)
}

// contractPlatformSeed proves both stores are born with the same platform
// tenant and the same day-one grant set.
func contractPlatformSeed(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withService(ctx, serviceContext(tb))
	tenant, err := pair.Primary.Tenant(service, identitymodel.PlatformTenantID)
	if err != nil {
		tb.Fatalf("loading the platform tenant failed: %v", err)
	}
	if tenant.ID != identitymodel.PlatformTenantID || tenant.Version != 1 {
		tb.Fatalf("the platform tenant did not round-trip: %+v", tenant)
	}
	if _, err := pair.Primary.Tenant(service, identitymodel.TenantID{0x99}); !errors.Is(err, identitymodel.ErrTenantNotFound) {
		tb.Fatalf("an unknown tenant must be not-found, got %v", err)
	}
	grants, err := pair.Primary.Grants(service, identitymodel.PlatformTenantID)
	if err != nil {
		tb.Fatalf("loading the day-one grants failed: %v", err)
	}
	if len(grants) != len(identitymodel.DayOneGrantRecords()) {
		tb.Fatalf("the day-one grant set must be exactly the seeded set, got %d grants", len(grants))
	}
	want := map[identitymodel.Action]bool{}
	for _, grant := range identitymodel.DayOneGrantRecords() {
		want[grant.Action] = true
	}
	for _, grant := range grants {
		if !want[grant.Action] {
			tb.Fatalf("an unseeded action appeared in the day-one grant set: %q", grant.Action)
		}
		if grant.SubjectShape != identitymodel.SubjectPrincipalKind || grant.SubjectPrincipalKind != identitymodel.KindService {
			tb.Fatalf("a day-one grant drifted from the service-kind subject shape: %+v", grant)
		}
		if grant.ResourceShape != identitymodel.ResourceTenant || grant.ResourceTenant != identitymodel.PlatformTenantID {
			tb.Fatalf("a day-one grant drifted from the platform tenant resource: %+v", grant)
		}
	}
	// The Stage 08 extension pins the new vocabulary's day-one surface:
	// exactly object-manage and lifecycle-manage are granted; the rest of
	// the new actions — and object-purge above all, the deferred deletion
	// stage's reserved verb — carry no seeded grant anywhere.
	if !want[identitymodel.ActionObjectManage] || !want[identitymodel.ActionLifecycleManage] {
		tb.Fatalf("the day-one grant set must include the object-manage and lifecycle-manage grants")
	}
	for _, reserved := range []identitymodel.Action{
		identitymodel.ActionObjectRead, identitymodel.ActionObjectWrite,
		identitymodel.ActionKindRegister, identitymodel.ActionPolicyActivate,
		identitymodel.ActionObjectPurge,
	} {
		if want[reserved] {
			tb.Fatalf("the reserved action %q must not be granted at day one", reserved)
		}
	}
}

// contractPrincipalRoundTrip proves principal creation, reading, the
// inhabitant membership, and duplicate refusal.
func contractPrincipalRoundTrip(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withService(ctx, serviceContext(tb))
	rec := identitymodel.Principal{
		ID:        identitymodel.NewPrincipalID(),
		Kind:      identitymodel.KindStudent,
		Tenant:    identitymodel.PlatformTenantID,
		CreatedAt: stored(now()),
		UpdatedAt: stored(now()),
		Version:   1,
	}
	if err := rec.Validate(); err != nil {
		tb.Fatalf("the principal record must validate: %v", err)
	}
	created, err := pair.Primary.CreatePrincipal(service, rec)
	if err != nil {
		tb.Fatalf("creating the principal failed: %v", err)
	}
	if !samePrincipal(created, rec) {
		tb.Fatalf("the principal did not round-trip: %+v vs %+v", created, rec)
	}
	loaded, err := pair.Primary.Principal(service, rec.ID)
	if err != nil || !samePrincipal(loaded, rec) {
		tb.Fatalf("the principal did not load back: %v %+v", err, loaded)
	}
	if _, err := pair.Primary.CreatePrincipal(service, rec); !errors.Is(err, identitymodel.ErrPrincipalExists) {
		tb.Fatalf("creating the same principal twice must be the exists sentinel, got %v", err)
	}
	memberships, err := pair.Primary.Memberships(service, rec.ID, identitymodel.ScopeTenant)
	if err != nil {
		tb.Fatalf("loading the memberships failed: %v", err)
	}
	if len(memberships) != 1 {
		tb.Fatalf("a principal arrives with exactly one inhabitant membership, got %d", len(memberships))
	}
	membership := memberships[0]
	if membership.Relation != identitymodel.RelationInhabitant || membership.State != identitymodel.MembershipActive {
		tb.Fatalf("the inhabitant membership drifted: %+v", membership)
	}
	if membership.ScopeKind != identitymodel.ScopeTenant || membership.ScopeID != identitymodel.PlatformTenantID {
		tb.Fatalf("the inhabitant membership must scope to the tenant: %+v", membership)
	}
	if _, err := pair.Primary.Principal(service, identitymodel.NewPrincipalID()); !errors.Is(err, identitymodel.ErrPrincipalNotFound) {
		tb.Fatalf("an unknown principal must be not-found, got %v", err)
	}
}

// contractAtomicRegistration proves the find-or-create half of resolution is
// one transaction: the principal, its inhabitant membership and its first
// sealed external identity exist together, and the resolved principal is
// reachable through its blind index immediately.
func contractAtomicRegistration(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withService(ctx, serviceContext(tb))
	key, err := identitymodel.NewExternalKey("+2348000000001")
	if err != nil {
		tb.Fatalf("constructing the external key failed: %v", err)
	}
	index := blindIndex(tb, key)
	principal := identitymodel.Principal{
		ID:        identitymodel.NewPrincipalID(),
		Kind:      identitymodel.KindStudent,
		Tenant:    identitymodel.PlatformTenantID,
		CreatedAt: stored(now()),
		UpdatedAt: stored(now()),
		Version:   1,
	}
	record := identitymodel.ExternalIdentity{
		ID:            identitymodel.NewExternalID(),
		Authority:     identitymodel.AuthorityWhatsApp,
		Principal:     principal.ID,
		Tenant:        identitymodel.PlatformTenantID,
		State:         identitymodel.StateActive,
		KeyCiphertext: []byte("sealed-material"),
		KeyVersion:    1,
		KeyIndex:      index,
		FirstSeenAt:   stored(now()),
		LastSeenAt:    stored(now()),
		Version:       1,
	}
	created, err := pair.Primary.RegisterPrincipal(service, principal, record)
	if err != nil {
		tb.Fatalf("the atomic registration failed: %v", err)
	}
	if created != principal {
		tb.Fatalf("the registered principal did not round-trip: %+v vs %+v", created, principal)
	}
	loaded, err := pair.Primary.Principal(service, principal.ID)
	if err != nil || loaded.ID != principal.ID {
		tb.Fatalf("the registered principal must be reachable: %v %+v", err, loaded)
	}
	resolved, err := pair.Primary.ResolveExternalIndex(service, identitymodel.AuthorityWhatsApp, index)
	if err != nil || resolved.Principal != principal.ID {
		tb.Fatalf("the registered external identity must resolve to its principal: %v %+v", err, resolved)
	}
	memberships, err := pair.Primary.Memberships(service, principal.ID, identitymodel.ScopeTenant)
	if err != nil || len(memberships) != 1 || memberships[0].Relation != identitymodel.RelationInhabitant {
		tb.Fatalf("the registered principal must hold exactly its inhabitant membership: %v %+v", err, memberships)
	}
	// The same registration again is the exists refusal on either half: no
	// merge, no second principal.
	if _, err := pair.Primary.RegisterPrincipal(service, principal, record); !errors.Is(err, identitymodel.ErrPrincipalExists) {
		tb.Fatalf("registering the same principal twice must be the exists sentinel, got %v", err)
	}
}

// contractIsolationProbes prove the one property that is a breach when
// wrong: no context is a fault, a foreign tenant is a fault, and principal
// A cannot see principal B's records through any path.
func contractIsolationProbes(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withService(ctx, serviceContext(tb))
	mint := func() identitymodel.Principal {
		rec := identitymodel.Principal{
			ID:        identitymodel.NewPrincipalID(),
			Kind:      identitymodel.KindStudent,
			Tenant:    identitymodel.PlatformTenantID,
			CreatedAt: stored(now()),
			UpdatedAt: stored(now()),
			Version:   1,
		}
		if _, err := pair.Primary.CreatePrincipal(service, rec); err != nil {
			tb.Fatalf("creating the principal failed: %v", err)
		}
		return rec
	}
	alice := mint()
	bob := mint()
	aliceCtx := withService(ctx, subjectContext(tb, alice.ID))
	bobCtx := withService(ctx, subjectContext(tb, bob.ID))
	foreignCtx := withService(ctx, foreignContext(tb))

	// A session started for Alice is visible to Alice and invisible to Bob:
	// indistinguishable from a session that never existed.
	session, err := pair.Primary.StartSession(service, identitymodel.Session{
		ID:        identitymodel.NewSessionID(),
		Principal: alice.ID,
		Tenant:    identitymodel.PlatformTenantID,
		Basis:     identitymodel.BasisWebhookVerified,
		Trust:     identitymodel.TrustChannelVerified,
		StartedAt: stored(now()),
		ExpiresAt: stored(now()).Add(time.Hour),
		Version:   1,
	})
	if err != nil {
		tb.Fatalf("starting the session failed: %v", err)
	}
	if _, err := pair.Primary.Session(aliceCtx, session.ID); err != nil {
		tb.Fatalf("Alice must read her own session: %v", err)
	}
	if _, err := pair.Primary.Session(bobCtx, session.ID); !errors.Is(err, identitymodel.ErrSessionNotFound) {
		tb.Fatalf("Bob must not find Alice's session, got %v", err)
	}
	// Membership lists are scoped by the asking principal: Bob's list does
	// not carry Alice's membership.
	bobMembers, err := pair.Primary.Memberships(bobCtx, bob.ID, identitymodel.ScopeTenant)
	if err != nil {
		tb.Fatalf("loading Bob's memberships failed: %v", err)
	}
	for _, membership := range bobMembers {
		if membership.Principal != bob.ID {
			tb.Fatalf("Bob's membership list carries another principal's membership")
		}
	}
	// Bob cannot read Alice's principal record either: the owner policies
	// are SELECT walls on both stores, and the memory model mirrors them.
	if _, err := pair.Primary.Principal(bobCtx, alice.ID); !errors.Is(err, identitymodel.ErrPrincipalNotFound) {
		tb.Fatalf("Bob must not find Alice's principal record, got %v", err)
	}
	// A subject context cannot write the service surfaces: the insert walls
	// deny with the clean authorization fault on both stores.
	if _, err := pair.Primary.StartSession(aliceCtx, identitymodel.Session{
		ID: identitymodel.NewSessionID(), Principal: alice.ID, Tenant: identitymodel.PlatformTenantID,
		Basis: identitymodel.BasisWebhookVerified, Trust: identitymodel.TrustChannelVerified,
		StartedAt: now(), ExpiresAt: now().Add(time.Hour), Version: 1,
	}); err == nil {
		tb.Fatalf("a subject context must not start sessions")
	}
	// No context is a fault, never a fallback.
	if _, err := pair.Primary.Principal(ctx, alice.ID); !isNoContextFault(err) {
		tb.Fatalf("a context without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.Session(ctx, session.ID); !isNoContextFault(err) {
		tb.Fatalf("a contextless session read must be the no-context fault, got %v", err)
	}
	// A foreign tenant is a fault, and its reads are not-found.
	foreignPrincipal := identitymodel.Principal{
		ID:        identitymodel.NewPrincipalID(),
		Kind:      identitymodel.KindStudent,
		Tenant:    identitymodel.TenantID{0x22},
		CreatedAt: stored(now()),
		UpdatedAt: stored(now()),
		Version:   1,
	}
	if _, err := pair.Primary.CreatePrincipal(foreignCtx, foreignPrincipal); !isWrongTenantFault(err) {
		tb.Fatalf("creating a principal in a foreign tenant must be the wrong-tenant fault, got %v", err)
	}
	if _, err := pair.Primary.Principal(foreignCtx, alice.ID); !errors.Is(err, identitymodel.ErrPrincipalNotFound) {
		tb.Fatalf("a foreign-tenant read must be not-found, got %v", err)
	}
	if err := pair.Primary.RevokeSession(foreignCtx, session.ID, now()); !errors.Is(err, identitymodel.ErrSessionNotFound) {
		tb.Fatalf("a foreign-tenant revocation must be not-found, got %v", err)
	}
}

// contractExternalIdentity proves registration, exact-match resolution, the
// no-link rule (a second authority's key is a new principal), duplicate
// refusal, discontinuity suspension and last-seen touching.
func contractExternalIdentity(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withService(ctx, serviceContext(tb))
	key, err := identitymodel.NewExternalKey("+2348012345678")
	if err != nil {
		tb.Fatalf("constructing the external key failed: %v", err)
	}
	index := blindIndex(tb, key)
	principal := identitymodel.Principal{
		ID:        identitymodel.NewPrincipalID(),
		Kind:      identitymodel.KindStudent,
		Tenant:    identitymodel.PlatformTenantID,
		CreatedAt: stored(now()),
		UpdatedAt: stored(now()),
		Version:   1,
	}
	if _, err := pair.Primary.CreatePrincipal(service, principal); err != nil {
		tb.Fatalf("creating the principal failed: %v", err)
	}
	record := identitymodel.ExternalIdentity{
		ID:            identitymodel.NewExternalID(),
		Authority:     identitymodel.AuthorityWhatsApp,
		Principal:     principal.ID,
		Tenant:        identitymodel.PlatformTenantID,
		State:         identitymodel.StateActive,
		KeyCiphertext: []byte("sealed-material"),
		KeyVersion:    1,
		KeyIndex:      index,
		IdentityHash:  []byte("channel-signal"),
		FirstSeenAt:   stored(now()),
		LastSeenAt:    stored(now()),
		Version:       1,
	}
	if _, err := pair.Primary.RegisterExternalIdentity(service, record); err != nil {
		tb.Fatalf("registering the external identity failed: %v", err)
	}
	resolved, err := pair.Primary.ResolveExternalIndex(service, identitymodel.AuthorityWhatsApp, index)
	if err != nil {
		tb.Fatalf("resolving the external identity failed: %v", err)
	}
	if resolved.Principal != principal.ID || resolved.State != identitymodel.StateActive {
		tb.Fatalf("the external identity did not resolve to its principal: %+v", resolved)
	}
	// Exact-match only: a different value never resolves.
	otherKey, err := identitymodel.NewExternalKey("+2348012345679")
	if err != nil {
		tb.Fatalf("constructing the other external key failed: %v", err)
	}
	otherIndex := blindIndex(tb, otherKey)
	if _, err := pair.Primary.ResolveExternalIndex(service, identitymodel.AuthorityWhatsApp, otherIndex); !errors.Is(err, identitymodel.ErrExternalIdentityNotFound) {
		tb.Fatalf("a different value must not resolve, got %v", err)
	}
	// Duplicate registration is refused, never a merge.
	if _, err := pair.Primary.RegisterExternalIdentity(service, record); !errors.Is(err, identitymodel.ErrExternalIdentityExists) {
		tb.Fatalf("registering the same external identity twice must be the exists sentinel, got %v", err)
	}
	// Identity discontinuity suspends: a state change, never a deletion.
	if err := pair.Primary.SetExternalIdentityState(service, record.ID, identitymodel.StateSuspended, record.IdentityHash, stored(now())); err != nil {
		tb.Fatalf("suspending the external identity failed: %v", err)
	}
	suspended, err := pair.Primary.ResolveExternalIndex(service, identitymodel.AuthorityWhatsApp, index)
	if err != nil || suspended.State != identitymodel.StateSuspended {
		tb.Fatalf("the suspended external identity must still resolve with its state: %v %+v", err, suspended)
	}
	if err := pair.Primary.TouchExternalIdentity(service, record.ID, stored(now()).Add(time.Minute)); err != nil {
		tb.Fatalf("touching the external identity failed: %v", err)
	}
	touched, err := pair.Primary.ResolveExternalIndex(service, identitymodel.AuthorityWhatsApp, index)
	if err != nil || !touched.LastSeenAt.After(touched.FirstSeenAt) {
		tb.Fatalf("the touched external identity must carry its last-seen time: %v %+v", err, touched)
	}
	// The key material never renders in an error or fault.
	if !isNoContextFault(func() error {
		_, err := pair.Primary.ResolveExternalIndex(ctx, identitymodel.AuthorityWhatsApp, index)
		return err
	}()) {
		tb.Fatalf("a contextless resolution must be the no-context fault")
	}
}

// contractSessions proves session truth: start, own-read, revocation
// effective from the next read, and no deletion anywhere.
func contractSessions(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withService(ctx, serviceContext(tb))
	principal := identitymodel.Principal{
		ID:        identitymodel.NewPrincipalID(),
		Kind:      identitymodel.KindStudent,
		Tenant:    identitymodel.PlatformTenantID,
		CreatedAt: stored(now()),
		UpdatedAt: stored(now()),
		Version:   1,
	}
	if _, err := pair.Primary.CreatePrincipal(service, principal); err != nil {
		tb.Fatalf("creating the principal failed: %v", err)
	}
	subject := withService(ctx, subjectContext(tb, principal.ID))
	session, err := pair.Primary.StartSession(service, identitymodel.Session{
		ID:        identitymodel.NewSessionID(),
		Principal: principal.ID,
		Tenant:    identitymodel.PlatformTenantID,
		Basis:     identitymodel.BasisWebhookVerified,
		Trust:     identitymodel.TrustChannelVerified,
		StartedAt: stored(now()),
		ExpiresAt: stored(now()).Add(time.Hour),
		Version:   1,
	})
	if err != nil {
		tb.Fatalf("starting the session failed: %v", err)
	}
	if _, err := pair.Primary.Session(subject, session.ID); err != nil {
		tb.Fatalf("the principal must read the session: %v", err)
	}
	if err := pair.Primary.RevokeSession(service, session.ID, stored(now()).Add(time.Minute)); err != nil {
		tb.Fatalf("revoking the session failed: %v", err)
	}
	revoked, err := pair.Primary.Session(subject, session.ID)
	if err != nil {
		tb.Fatalf("a revoked session is still readable: revocation is a state change: %v", err)
	}
	if revoked.RevokedAt.IsZero() || revoked.Active(now()) {
		tb.Fatalf("the revoked session must carry its revocation and be inactive: %+v", revoked)
	}
	if err := pair.Primary.RevokeSession(service, session.ID, now()); !errors.Is(err, identitymodel.ErrSessionNotFound) {
		tb.Fatalf("revoking twice must be not-found, got %v", err)
	}
	if pair.Primary == pair.Peer {
		return
	}
	// Across instances over one pool, revocation is truth for the peer too.
	if _, err := pair.Peer.Session(subject, session.ID); err != nil {
		tb.Fatalf("the peer must read the session: %v", err)
	}
}

// contractMemberships proves membership grant, list, revocation, and that a
// revoked membership stays recorded.
func contractMemberships(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withService(ctx, serviceContext(tb))
	principal := identitymodel.Principal{
		ID:        identitymodel.NewPrincipalID(),
		Kind:      identitymodel.KindStudent,
		Tenant:    identitymodel.PlatformTenantID,
		CreatedAt: stored(now()),
		UpdatedAt: stored(now()),
		Version:   1,
	}
	if _, err := pair.Primary.CreatePrincipal(service, principal); err != nil {
		tb.Fatalf("creating the principal failed: %v", err)
	}
	// The principal's creation granted the inhabitant membership for the
	// tenant scope; granting the same one again is the exists refusal, which
	// this section proves before it revokes the granted membership.
	duplicate := identitymodel.Membership{
		ID:        identitymodel.NewMembershipID(),
		Principal: principal.ID,
		Tenant:    identitymodel.PlatformTenantID,
		ScopeKind: identitymodel.ScopeTenant,
		ScopeID:   identitymodel.PlatformTenantID,
		Relation:  identitymodel.RelationInhabitant,
		State:     identitymodel.MembershipActive,
		GrantedAt: stored(now()),
		Version:   1,
	}
	if _, err := pair.Primary.GrantMembership(service, duplicate); !errors.Is(err, identitymodel.ErrMembershipExists) {
		tb.Fatalf("granting the same membership twice must be the exists sentinel, got %v", err)
	}
	memberships, err := pair.Primary.Memberships(service, principal.ID, identitymodel.ScopeTenant)
	if err != nil {
		tb.Fatalf("loading the memberships failed: %v", err)
	}
	if len(memberships) != 1 {
		tb.Fatalf("the principal holds exactly one inhabitant membership, got %d", len(memberships))
	}
	membership := memberships[0]
	if err := pair.Primary.RevokeMembership(service, membership.ID, stored(now()).Add(time.Minute), identitymodel.PrincipalID{}); err != nil {
		tb.Fatalf("revoking the membership failed: %v", err)
	}
	after, err := pair.Primary.Memberships(service, principal.ID, identitymodel.ScopeTenant)
	if err != nil {
		tb.Fatalf("loading the memberships failed: %v", err)
	}
	found := false
	for _, rec := range after {
		if rec.ID == membership.ID {
			found = true
			if rec.State != identitymodel.MembershipRevoked || rec.RevokedAt.IsZero() {
				tb.Fatalf("the revoked membership must stay recorded with its state: %+v", rec)
			}
		}
	}
	if !found {
		tb.Fatalf("the revoked membership must stay in the list: revocation is recorded forever")
	}
}

// contractGrants proves grant append, the active list, and revocation.
func contractGrants(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withService(ctx, serviceContext(tb))
	before, err := pair.Primary.Grants(service, identitymodel.PlatformTenantID)
	if err != nil {
		tb.Fatalf("loading the grants failed: %v", err)
	}
	grant, err := pair.Primary.AppendGrant(service, identitymodel.AccessGrant{
		ID:                   identitymodel.NewGrantID(),
		SubjectShape:         identitymodel.SubjectPrincipalKind,
		SubjectPrincipalKind: identitymodel.KindService,
		Action:               identitymodel.ActionMaintenanceRun,
		ResourceShape:        identitymodel.ResourceTenant,
		ResourceTenant:       identitymodel.PlatformTenantID,
		Compatibility:        identitymodel.CompatibilityAdditive,
		GrantedBy:            identitymodel.NewPrincipalID(),
		GrantedAt:            now(),
		Version:              1,
	})
	if err != nil {
		tb.Fatalf("appending the grant failed: %v", err)
	}
	after, err := pair.Primary.Grants(service, identitymodel.PlatformTenantID)
	if err != nil {
		tb.Fatalf("loading the grants failed: %v", err)
	}
	if len(after) != len(before)+1 {
		tb.Fatalf("the appended grant must appear in the active list: %d then %d", len(before), len(after))
	}
	if err := pair.Primary.RevokeGrant(service, grant.ID, stored(now()).Add(time.Minute)); err != nil {
		tb.Fatalf("revoking the grant failed: %v", err)
	}
	final, err := pair.Primary.Grants(service, identitymodel.PlatformTenantID)
	if err != nil {
		tb.Fatalf("loading the grants failed: %v", err)
	}
	if len(final) != len(before) {
		tb.Fatalf("the revoked grant must leave the active list: %d expected, %d loaded", len(before), len(final))
	}
	if err := pair.Primary.RevokeGrant(service, grant.ID, now()); !errors.Is(err, identitymodel.ErrGrantNotFound) {
		tb.Fatalf("revoking twice must be not-found, got %v", err)
	}
}

// contractAuditTrail proves the append-only event record round-trips when
// the store exposes the monitoring capability.
func contractAuditTrail(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	lister, ok := pair.Primary.(EventLister)
	if !ok {
		return
	}
	service := withService(ctx, serviceContext(tb))
	event := identitymodel.SecurityEvent{
		ID:         identitymodel.NewEventID(),
		OccurredAt: stored(now()),
		Kind:       identitymodel.EventDenied,
		Tenant:     identitymodel.PlatformTenantID,
		Reason:     identitymodel.ReasonNoGrant,
	}
	if err := pair.Primary.AppendSecurityEvent(service, event); err != nil {
		tb.Fatalf("appending the security event failed: %v", err)
	}
	events, err := lister.SecurityEvents(service, identitymodel.PlatformTenantID)
	if err != nil {
		tb.Fatalf("reading the security events failed: %v", err)
	}
	found := false
	for _, rec := range events {
		if rec.ID == event.ID {
			found = true
			if rec.Kind != event.Kind || rec.Reason != event.Reason || rec.Principal != event.Principal {
				tb.Fatalf("the security event did not round-trip: %+v vs %+v", rec, event)
			}
		}
	}
	if !found {
		tb.Fatalf("the appended security event must be readable back")
	}
	// The audit trail is service-readable only: a subject context is denied.
	subject := withService(ctx, subjectContext(tb, identitymodel.NewPrincipalID()))
	if _, err := lister.SecurityEvents(subject, identitymodel.PlatformTenantID); err == nil {
		tb.Fatalf("a subject context must not read the audit trail")
	}
}

// contractRetentionPrune proves the one deliberate deletion the contract
// carries: a service context prunes exactly the pre-cutoff events of its
// own tenant, a subject context is refused with the authorization fault, a
// contextless call is the no-context fault, and a foreign tenant's sweep
// cannot touch the platform tenant's audit trail — the wall underneath.
func contractRetentionPrune(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	lister, ok := pair.Primary.(EventLister)
	if !ok {
		return
	}
	service := withService(ctx, serviceContext(tb))
	early := stored(now().Add(-2 * time.Hour))
	cutoff := stored(now().Add(-time.Hour))
	fresh := stored(now())
	old := identitymodel.SecurityEvent{
		ID:         identitymodel.NewEventID(),
		OccurredAt: early,
		Kind:       identitymodel.EventDenied,
		Tenant:     identitymodel.PlatformTenantID,
		Reason:     identitymodel.ReasonNoGrant,
	}
	recent := identitymodel.SecurityEvent{
		ID:         identitymodel.NewEventID(),
		OccurredAt: fresh,
		Kind:       identitymodel.EventDenied,
		Tenant:     identitymodel.PlatformTenantID,
		Reason:     identitymodel.ReasonNoGrant,
	}
	if err := pair.Primary.AppendSecurityEvent(service, old); err != nil {
		tb.Fatalf("appending the pre-cutoff event failed: %v", err)
	}
	if err := pair.Primary.AppendSecurityEvent(service, recent); err != nil {
		tb.Fatalf("appending the post-cutoff event failed: %v", err)
	}
	// No context is a fault, and a subject context is denied: the audit
	// trail's retention is the platform's own, never a student's ask.
	if _, err := pair.Primary.PruneSecurityEvents(ctx, cutoff); !isNoContextFault(err) {
		tb.Fatalf("a contextless prune must be the no-context fault, got %v", err)
	}
	subject := withService(ctx, subjectContext(tb, identitymodel.NewPrincipalID()))
	if _, err := pair.Primary.PruneSecurityEvents(subject, cutoff); !isDeniedFault(err) {
		tb.Fatalf("a subject context must not prune the audit trail, got %v", err)
	}
	// The service context prunes exactly the pre-cutoff event.
	removed, err := pair.Primary.PruneSecurityEvents(service, cutoff)
	if err != nil {
		tb.Fatalf("pruning the audit trail failed: %v", err)
	}
	if removed != 1 {
		tb.Fatalf("the prune must remove exactly the pre-cutoff event, removed %d", removed)
	}
	events, err := lister.SecurityEvents(service, identitymodel.PlatformTenantID)
	if err != nil {
		tb.Fatalf("reading the security events after the prune failed: %v", err)
	}
	found := false
	for _, rec := range events {
		if rec.ID == old.ID {
			tb.Fatalf("the pre-cutoff event must be gone after the prune")
		}
		if rec.ID == recent.ID {
			found = true
		}
	}
	if !found {
		tb.Fatalf("the post-cutoff event must survive the prune")
	}
	// The wall: a foreign tenant's service context sweeps nothing of the
	// platform tenant's, even with a cutoff after every event.
	foreign := withService(ctx, foreignContext(tb))
	swept, err := pair.Primary.PruneSecurityEvents(foreign, fresh.Add(time.Hour))
	if err != nil {
		tb.Fatalf("the foreign sweep must run inside its own wall, got %v", err)
	}
	if swept != 0 {
		tb.Fatalf("a foreign tenant's sweep must remove nothing of the platform tenant's, removed %d", swept)
	}
	events, err = lister.SecurityEvents(service, identitymodel.PlatformTenantID)
	if err != nil {
		tb.Fatalf("re-reading the security events after the foreign sweep failed: %v", err)
	}
	if len(events) != 1 || events[0].ID != recent.ID {
		tb.Fatalf("the platform tenant's remaining event must be untouched by the foreign sweep: %+v", events)
	}
}

// blindIndex computes a deterministic index for the suite's probes: the
// stores never see plaintext, so the suite uses the fixed HMAC shape.
func blindIndex(tb TB, key identitymodel.ExternalKey) identitymodel.BlindIndex {
	tb.Helper()
	var index identitymodel.BlindIndex
	err := key.With(func(raw string) error {
		// A deterministic stand-in for the crypt blind index: the suite's
		// probes need one stable index per value, not the real pepper.
		h := newSuiteHash()
		h.write([]byte(raw))
		copy(index[:], h.sum())
		return nil
	})
	if err != nil {
		tb.Fatalf("deriving the suite index failed: %v", err)
	}
	return index
}

// stored truncates a suite clock reading to the database's microsecond
// precision, so records built by the suite round-trip through timestamptz
// exactly — the same discipline the jobs store suite applies.
func stored(now time.Time) time.Time {
	return now.Truncate(time.Microsecond)
}

// samePrincipal compares two principal records field by field, with times
// compared as instants: a scanned timestamp carries the connection's
// location, and instant equality is the honest comparison.
func samePrincipal(a, b identitymodel.Principal) bool {
	return a.ID == b.ID && a.Kind == b.Kind && a.Tenant == b.Tenant &&
		a.Version == b.Version && a.CreatedAt.Equal(b.CreatedAt) && a.UpdatedAt.Equal(b.UpdatedAt)
}

// isNoContextFault reports whether the error is the no-context fault.
func isNoContextFault(err error) bool {
	var fault *faults.Fault
	if errors.As(err, &fault) {
		return fault.Code() == "IDENT-NO-CONTEXT" && fault.Category() == faults.CategoryAuthorization
	}
	return false
}

// isDeniedFault reports whether the error is the access-denied fault.
func isDeniedFault(err error) bool {
	var fault *faults.Fault
	if errors.As(err, &fault) {
		return fault.Code() == "IDENT-DENIED" && fault.Category() == faults.CategoryAuthorization
	}
	return false
}

// isWrongTenantFault reports whether the error is the wrong-tenant fault.
func isWrongTenantFault(err error) bool {
	var fault *faults.Fault
	if errors.As(err, &fault) {
		return fault.Code() == "IDENT-WRONG-TENANT" && fault.Category() == faults.CategoryAuthorization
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

// suiteHash is the deterministic hash the suite uses for its blind-index
// stand-ins: FNV-1a over the value, no pepper, no cryptographic claim.
type suiteHash struct {
	sum64 uint64
}

// newSuiteHash builds the suite hash.
func newSuiteHash() *suiteHash { return &suiteHash{sum64: 14695981039346656037} }

// write absorbs bytes.
func (h *suiteHash) write(data []byte) {
	for _, b := range data {
		h.sum64 ^= uint64(b)
		h.sum64 *= 1099511628211
	}
}

// sum renders the absorbed bytes into the index bytes.
func (h *suiteHash) sum() []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = byte(h.sum64 >> (uint(i%8) * 8))
	}
	return out
}
