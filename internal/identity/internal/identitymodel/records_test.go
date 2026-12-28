package identitymodel

import (
	"testing"
	"time"
)

// TestDayOneGrantRecordsAreComplete proves the seeded grant set: exactly one
// grant per day-one action, each carrying the service-kind subject shape
// and the platform tenant resource, with the fixed identifiers the
// migrations also carry — the four Stage 07 grants and the two Stage 08
// storage grants, each pair at its own fixed granted-at.
func TestDayOneGrantRecordsAreComplete(t *testing.T) {
	grants := DayOneGrantRecords()
	if len(grants) != 6 {
		t.Fatalf("the day-one grant set is exactly six grants, got %d", len(grants))
	}
	wantActions := map[Action]bool{
		ActionScheduleManage: true, ActionJobManage: true,
		ActionMaintenanceRun: true, ActionIdentityManage: true,
		ActionObjectManage: true, ActionLifecycleManage: true,
	}
	seen := map[Action]AccessGrant{}
	for _, grant := range grants {
		if err := grant.Validate(); err != nil {
			t.Fatalf("a day-one grant must validate: %v", err)
		}
		if !wantActions[grant.Action] {
			t.Fatalf("an unexpected action appeared in the day-one set: %q", grant.Action)
		}
		seen[grant.Action] = grant
		if !grant.Active(time.Now().UTC()) {
			t.Fatalf("the day-one grant for %s must be active", grant.Action)
		}
		if grant.ID.IsZero() {
			t.Fatalf("the day-one grant for %s must carry its fixed identifier", grant.Action)
		}
	}
	if len(seen) != 6 {
		t.Fatalf("every day-one action carries exactly one grant, got %d", len(seen))
	}
	// The fixed identifiers the migrations carry, cross-checked so the DDL
	// seed and this seed cannot drift apart silently.
	for id, want := range map[string]Action{
		DayOneGrantSchedule:        ActionScheduleManage,
		DayOneGrantJobs:            ActionJobManage,
		DayOneGrantMaintenance:     ActionMaintenanceRun,
		DayOneGrantIdentity:        ActionIdentityManage,
		DayOneGrantObjectManage:    ActionObjectManage,
		DayOneGrantLifecycleManage: ActionLifecycleManage,
	} {
		if seen[want].ID.String() != id {
			t.Fatalf("the %s grant's identifier drifted from the fixed value", want)
		}
	}
	// The Stage 08 storage grants carry the founder's storage direction
	// date; the Stage 07 grants keep their original day-one date, so a
	// mixed-up granted-at fails here instead of drifting silently.
	for action, grantedAt := range map[Action]time.Time{
		ActionScheduleManage:  dayOneGrantedAt,
		ActionJobManage:       dayOneGrantedAt,
		ActionMaintenanceRun:  dayOneGrantedAt,
		ActionIdentityManage:  dayOneGrantedAt,
		ActionObjectManage:    dayOneStorageGrantedAt,
		ActionLifecycleManage: dayOneStorageGrantedAt,
	} {
		if !seen[action].GrantedAt.Equal(grantedAt) {
			t.Fatalf("the %s grant's granted-at drifted from its fixed date", action)
		}
	}
}

// TestPlatformTenantRecordIsFixed proves the seeded tenant record: the fixed
// identifier and a positive creation time.
func TestPlatformTenantRecordIsFixed(t *testing.T) {
	tenant := PlatformTenantRecord()
	if tenant.ID != PlatformTenantID || tenant.Version != 1 {
		t.Fatalf("the platform tenant record drifted: %+v", tenant)
	}
	if tenant.CreatedAt.IsZero() {
		t.Fatal("the platform tenant record must carry its fixed creation time")
	}
}

// TestRecordValidateBranches walks every validation refusal: each record
// refuses exactly the incomplete shapes it must, so the blank check is
// structural at the record level too.
func TestRecordValidateBranches(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	principal := Principal{ID: NewPrincipalID(), Kind: KindStudent, Tenant: PlatformTenantID, CreatedAt: now, UpdatedAt: now, Version: 1}
	if err := principal.Validate(); err != nil {
		t.Fatalf("a complete principal must validate: %v", err)
	}
	for name, rec := range map[string]Principal{
		"no id":            {Kind: KindStudent, Tenant: PlatformTenantID, CreatedAt: now, UpdatedAt: now, Version: 1},
		"no tenant":        {ID: NewPrincipalID(), Kind: KindStudent, CreatedAt: now, UpdatedAt: now, Version: 1},
		"foreign kind":     {ID: NewPrincipalID(), Kind: "robot", Tenant: PlatformTenantID, CreatedAt: now, UpdatedAt: now, Version: 1},
		"no creation time": {ID: NewPrincipalID(), Kind: KindStudent, Tenant: PlatformTenantID, UpdatedAt: now, Version: 1},
		"no version":       {ID: NewPrincipalID(), Kind: KindStudent, Tenant: PlatformTenantID, CreatedAt: now, UpdatedAt: now},
	} {
		if err := rec.Validate(); err == nil {
			t.Errorf("a principal with %s must be refused", name)
		}
	}
	external := ExternalIdentity{
		ID: NewExternalID(), Authority: AuthorityWhatsApp, Principal: NewPrincipalID(),
		Tenant: PlatformTenantID, State: StateActive, KeyCiphertext: []byte("sealed"),
		KeyVersion: 1, KeyIndex: BlindIndex{1}, FirstSeenAt: now, LastSeenAt: now, Version: 1,
	}
	if err := external.Validate(); err != nil {
		t.Fatalf("a complete external identity must validate: %v", err)
	}
	for name, mutate := range map[string]func(*ExternalIdentity){
		"no authority":   func(e *ExternalIdentity) { e.Authority = "" },
		"foreign state":  func(e *ExternalIdentity) { e.State = "deleted" },
		"no ciphertext":  func(e *ExternalIdentity) { e.KeyCiphertext = nil },
		"no key version": func(e *ExternalIdentity) { e.KeyVersion = 0 },
		"no blind index": func(e *ExternalIdentity) { e.KeyIndex = BlindIndex{} },
		"no first seen":  func(e *ExternalIdentity) { e.FirstSeenAt = time.Time{} },
	} {
		rec := external
		mutate(&rec)
		if err := rec.Validate(); err == nil {
			t.Errorf("an external identity with %s must be refused", name)
		}
	}
	session := Session{
		ID: NewSessionID(), Principal: NewPrincipalID(), Tenant: PlatformTenantID,
		Basis: BasisVaultCredential, Trust: TrustService,
		StartedAt: now, ExpiresAt: now.Add(time.Hour), Version: 1,
	}
	if err := session.Validate(); err != nil {
		t.Fatalf("a complete session must validate: %v", err)
	}
	for name, mutate := range map[string]func(*Session){
		"no basis":        func(s *Session) { s.Basis = "" },
		"foreign trust":   func(s *Session) { s.Trust = "trusted" },
		"inverted window": func(s *Session) { s.ExpiresAt = now.Add(-time.Hour) },
		"equal window":    func(s *Session) { s.ExpiresAt = now },
		"no version":      func(s *Session) { s.Version = 0 },
	} {
		rec := session
		mutate(&rec)
		if err := rec.Validate(); err == nil {
			t.Errorf("a session with %s must be refused", name)
		}
	}
	membership := Membership{
		ID: NewMembershipID(), Principal: NewPrincipalID(), Tenant: PlatformTenantID,
		ScopeKind: ScopeTenant, ScopeID: PlatformTenantID, Relation: RelationInhabitant,
		State: MembershipActive, GrantedAt: now, Version: 1,
	}
	if err := membership.Validate(); err != nil {
		t.Fatalf("a complete membership must validate: %v", err)
	}
	for name, mutate := range map[string]func(*Membership){
		"no scope":             func(m *Membership) { m.ScopeID = TenantID{} },
		"foreign relation":     func(m *Membership) { m.Relation = "guardian" },
		"foreign state":        func(m *Membership) { m.State = "pending" },
		"no grant time":        func(m *Membership) { m.GrantedAt = time.Time{} },
		"revoked without time": func(m *Membership) { m.State = MembershipRevoked },
	} {
		rec := membership
		mutate(&rec)
		if err := rec.Validate(); err == nil {
			t.Errorf("a membership with %s must be refused", name)
		}
	}
	grant := AccessGrant{
		ID: NewGrantID(), SubjectShape: SubjectPrincipalKind, SubjectPrincipalKind: KindService,
		Action: ActionJobManage, ResourceShape: ResourceTenant, ResourceTenant: PlatformTenantID,
		Compatibility: CompatibilityAdditive, GrantedAt: now, Version: 1,
	}
	if err := grant.Validate(); err != nil {
		t.Fatalf("a complete grant must validate: %v", err)
	}
	for name, mutate := range map[string]func(*AccessGrant){
		"no id":                 func(g *AccessGrant) { g.ID = GrantID{} },
		"foreign subject":       func(g *AccessGrant) { g.SubjectShape = "content" },
		"foreign resource":      func(g *AccessGrant) { g.ResourceShape = "everything" },
		"foreign action":        func(g *AccessGrant) { g.Action = "read-everything" },
		"foreign compatibility": func(g *AccessGrant) { g.Compatibility = "silent" },
		"no grant time":         func(g *AccessGrant) { g.GrantedAt = time.Time{} },
		"missing principal":     func(g *AccessGrant) { g.SubjectShape = SubjectPrincipal },
		"missing kind":          func(g *AccessGrant) { g.SubjectPrincipalKind = "" },
		"missing relation":      func(g *AccessGrant) { g.SubjectShape = SubjectScopeRelation; g.SubjectRelation = "" },
		"missing tenant":        func(g *AccessGrant) { g.ResourceTenant = TenantID{} },
		"missing capability":    func(g *AccessGrant) { g.ResourceShape = ResourceCapability },
	} {
		rec := grant
		mutate(&rec)
		if err := rec.Validate(); err == nil {
			t.Errorf("a grant with %s must be refused", name)
		}
	}
	event := SecurityEvent{ID: NewEventID(), OccurredAt: now, Kind: EventDenied, Tenant: PlatformTenantID, Reason: ReasonNoGrant}
	if err := event.Validate(); err != nil {
		t.Fatalf("a complete security event must validate: %v", err)
	}
	for name, mutate := range map[string]func(*SecurityEvent){
		"no id":        func(e *SecurityEvent) { e.ID = EventID{} },
		"foreign kind": func(e *SecurityEvent) { e.Kind = "something-happened" },
		"no time":      func(e *SecurityEvent) { e.OccurredAt = time.Time{} },
	} {
		rec := event
		mutate(&rec)
		if err := rec.Validate(); err == nil {
			t.Errorf("a security event with %s must be refused", name)
		}
	}
}

// TestSecurityContextAccessors prove the immutable context's accessors return
// exactly the constructed values.
func TestSecurityContextAccessors(t *testing.T) {
	principal := NewPrincipalID()
	session := NewSessionID()
	sec, err := NewSecurityContext(principal, KindWorker, PlatformTenantID, session, TrustService, BasisConstruction)
	if err != nil {
		t.Fatalf("construct: %v", err)
	}
	if sec.Principal() != principal || sec.Tenant() != PlatformTenantID || sec.Session() != session {
		t.Fatalf("the accessors must return the constructed identifiers")
	}
	if sec.Kind() != KindWorker || sec.Trust() != TrustService || sec.Basis() != BasisConstruction {
		t.Fatalf("the accessors must return the constructed vocabularies: %q %q %q", sec.Kind(), sec.Trust(), sec.Basis())
	}
	// A copy of the context carries the same values: the struct is a value,
	// and no mutation path exists.
	copied := sec
	if copied != sec {
		t.Fatal("a security context is a value; copies are equal")
	}
}
