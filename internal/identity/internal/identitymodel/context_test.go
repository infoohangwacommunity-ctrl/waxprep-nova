package identitymodel

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestNewSecurityContextValidates(t *testing.T) {
	principal := NewPrincipalID()
	valid, err := NewSecurityContext(principal, KindService, PlatformTenantID, SessionID{}, TrustService, BasisConstruction)
	if err != nil {
		t.Fatalf("a complete context must construct: %v", err)
	}
	if valid.Principal() != principal || valid.Kind() != KindService || valid.Tenant() != PlatformTenantID {
		t.Errorf("the accessors must return the constructed values")
	}
	if !valid.Session().IsZero() {
		t.Errorf("a context constructed without a session must report the zero session")
	}
	session := NewSessionID()
	withSession, err := NewSecurityContext(principal, KindStudent, PlatformTenantID, session, TrustResolved, BasisRehydratedPayload)
	if err != nil {
		t.Fatalf("a context with a session must construct: %v", err)
	}
	if withSession.Session() != session {
		t.Errorf("the session accessor must return the constructed session")
	}
	invalid := map[string]error{
		"no principal": func() error {
			_, err := NewSecurityContext(PrincipalID{}, KindService, PlatformTenantID, SessionID{}, TrustService, BasisConstruction)
			return err
		}(),
		"no tenant": func() error {
			_, err := NewSecurityContext(principal, KindService, TenantID{}, SessionID{}, TrustService, BasisConstruction)
			return err
		}(),
		"foreign kind": func() error {
			_, err := NewSecurityContext(principal, PrincipalKind("robot"), PlatformTenantID, SessionID{}, TrustService, BasisConstruction)
			return err
		}(),
		"foreign trust": func() error {
			_, err := NewSecurityContext(principal, KindService, PlatformTenantID, SessionID{}, Trust("forever"), BasisConstruction)
			return err
		}(),
		"foreign basis": func() error {
			_, err := NewSecurityContext(principal, KindService, PlatformTenantID, SessionID{}, TrustService, Basis("because"))
			return err
		}(),
	}
	for name, err := range invalid {
		if err == nil {
			t.Errorf("%s: the constructor must refuse an incomplete context", name)
		}
	}
}

func TestContextCarriesAndDenies(t *testing.T) {
	principal := NewPrincipalID()
	sec, err := NewSecurityContext(principal, KindService, PlatformTenantID, SessionID{}, TrustService, BasisConstruction)
	if err != nil {
		t.Fatalf("constructing the context failed: %v", err)
	}
	ctx := WithContext(context.Background(), sec)
	loaded, ok := FromContext(ctx)
	if !ok || loaded != sec {
		t.Errorf("the context must round-trip through context.Context")
	}
	_, ok = FromContext(context.Background())
	if ok {
		t.Errorf("a context that carries no security context must be reported as absent, never defaulted")
	}
	if _, err := RequireContext(ctx); err != nil {
		t.Errorf("RequireContext must return the carried context: %v", err)
	}
	if _, err := RequireContext(context.Background()); !errors.Is(err, ErrNoSecurityContext) {
		t.Errorf("RequireContext must return the no-context sentinel, got %v", err)
	}
	// A later attach overwrites: the context is attached where the request is
	// authenticated, not downstream.
	other, err := NewSecurityContext(NewPrincipalID(), KindWorker, PlatformTenantID, SessionID{}, TrustService, BasisConstruction)
	if err != nil {
		t.Fatalf("constructing the second context failed: %v", err)
	}
	if loaded, _ := FromContext(WithContext(ctx, other)); loaded != other {
		t.Errorf("a second attach must replace the first")
	}
}

func TestSessionActiveJudgesTruthNotArithmetic(t *testing.T) {
	now := time.Now().UTC()
	base := Session{
		ID:        NewSessionID(),
		Principal: NewPrincipalID(),
		Tenant:    PlatformTenantID,
		Basis:     BasisConstruction,
		Trust:     TrustService,
		StartedAt: now.Add(-time.Minute),
		ExpiresAt: now.Add(time.Hour),
		Version:   1,
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("the session record must validate: %v", err)
	}
	if !base.Active(now) {
		t.Errorf("a live session must be active")
	}
	expired := base
	expired.ExpiresAt = now.Add(-time.Second)
	if expired.Active(now) {
		t.Errorf("an expired session must not be active")
	}
	revoked := base
	revoked.RevokedAt = now.Add(-time.Second)
	if revoked.Active(now) {
		t.Errorf("a revoked session must not be active")
	}
	if err := expired.Validate(); err != nil {
		t.Errorf("an expired-but-unrevoked session is still a well-formed record: %v", err)
	}
}

func TestRecordValidation(t *testing.T) {
	now := time.Now().UTC()
	validPrincipal := Principal{ID: NewPrincipalID(), Kind: KindStudent, Tenant: PlatformTenantID, CreatedAt: now, UpdatedAt: now, Version: 1}
	if err := validPrincipal.Validate(); err != nil {
		t.Errorf("a complete principal record must validate: %v", err)
	}
	noKind := validPrincipal
	noKind.Kind = PrincipalKind("")
	if err := noKind.Validate(); err == nil {
		t.Errorf("a principal without a kind must be refused")
	}
	validExternal := ExternalIdentity{
		ID:            NewExternalID(),
		Authority:     AuthorityWhatsApp,
		Principal:     NewPrincipalID(),
		Tenant:        PlatformTenantID,
		State:         StateActive,
		KeyCiphertext: []byte("sealed"),
		KeyVersion:    1,
		KeyIndex:      BlindIndex{1},
		FirstSeenAt:   now,
		LastSeenAt:    now,
		Version:       1,
	}
	if err := validExternal.Validate(); err != nil {
		t.Errorf("a complete external identity record must validate: %v", err)
	}
	noCiphertext := validExternal
	noCiphertext.KeyCiphertext = nil
	if err := noCiphertext.Validate(); err == nil {
		t.Errorf("an external identity without sealed material must be refused")
	}
	validMembership := Membership{
		ID:        NewMembershipID(),
		Principal: NewPrincipalID(),
		Tenant:    PlatformTenantID,
		ScopeKind: ScopeTenant,
		ScopeID:   PlatformTenantID,
		Relation:  RelationInhabitant,
		State:     MembershipActive,
		GrantedAt: now,
		Version:   1,
	}
	if err := validMembership.Validate(); err != nil {
		t.Errorf("a complete membership record must validate: %v", err)
	}
	revokedWithoutTime := validMembership
	revokedWithoutTime.State = MembershipRevoked
	if err := revokedWithoutTime.Validate(); err == nil {
		t.Errorf("a revoked membership without a revocation time must be refused")
	}
	validGrant := AccessGrant{
		ID:                   NewGrantID(),
		SubjectShape:         SubjectPrincipalKind,
		SubjectPrincipalKind: KindService,
		Action:               ActionScheduleManage,
		ResourceShape:        ResourceTenant,
		ResourceTenant:       PlatformTenantID,
		Compatibility:        CompatibilityAdditive,
		GrantedAt:            now,
		Version:              1,
	}
	if err := validGrant.Validate(); err != nil {
		t.Errorf("a complete grant record must validate: %v", err)
	}
	if !validGrant.Active(now) {
		t.Errorf("an unrevoked grant granted in the past must be active")
	}
	revoked := validGrant
	revoked.RevokedAt = now.Add(-time.Second)
	if revoked.Active(now) {
		t.Errorf("a revoked grant must not be active")
	}
	capabilityWithoutValue := validGrant
	capabilityWithoutValue.ResourceShape = ResourceCapability
	if err := capabilityWithoutValue.Validate(); err == nil {
		t.Errorf("a capability grant without its named value must be refused")
	}
	validEvent := SecurityEvent{ID: NewEventID(), OccurredAt: now, Kind: EventDenied, Tenant: PlatformTenantID, Reason: ReasonNoGrant}
	if err := validEvent.Validate(); err != nil {
		t.Errorf("a complete security event must validate: %v", err)
	}
	foreignReason := validEvent
	foreignReason.Reason = ReasonCode("because")
	if err := foreignReason.Validate(); err == nil {
		t.Errorf("a security event with a foreign reason must be refused")
	}
}
