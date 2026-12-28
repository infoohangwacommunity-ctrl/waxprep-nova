package identitymodel

import "testing"

func TestVocabulariesAcceptTheirFixedValues(t *testing.T) {
	kinds := []PrincipalKind{KindStudent, KindOperator, KindService, KindWorker, KindSystem}
	for _, kind := range kinds {
		if !kind.Valid() {
			t.Errorf("PrincipalKind %q must be valid", kind)
		}
	}
	trusts := []Trust{TrustChannelVerified, TrustResolved, TrustService, TrustBreakGlass}
	for _, trust := range trusts {
		if !trust.Valid() {
			t.Errorf("Trust %q must be valid", trust)
		}
	}
	bases := []Basis{BasisWebhookVerified, BasisVaultCredential, BasisConstruction, BasisRehydratedPayload}
	for _, basis := range bases {
		if !basis.Valid() {
			t.Errorf("Basis %q must be valid", basis)
		}
	}
	actions := []Action{ActionScheduleManage, ActionJobManage, ActionMaintenanceRun, ActionIdentityManage, ActionOwnerRead,
		ActionObjectRead, ActionObjectWrite, ActionObjectManage, ActionKindRegister, ActionPolicyActivate,
		ActionLifecycleManage, ActionObjectPurge}
	for _, action := range actions {
		if !action.Valid() {
			t.Errorf("Action %q must be valid", action)
		}
	}
	if !RelationInhabitant.Valid() {
		t.Errorf("Relation %q must be valid", RelationInhabitant)
	}
	if !ScopeTenant.Valid() {
		t.Errorf("ScopeKind %q must be valid", ScopeTenant)
	}
	authorities := []ExternalAuthority{AuthorityWhatsApp, AuthorityTelegram, AuthorityWaxPrepStaff}
	for _, authority := range authorities {
		if !authority.Valid() {
			t.Errorf("ExternalAuthority %q must be valid", authority)
		}
	}
	states := []ExternalIdentityState{StateActive, StateSuspended, StateSuperseded}
	for _, state := range states {
		if !state.Valid() {
			t.Errorf("ExternalIdentityState %q must be valid", state)
		}
	}
	membershipStates := []MembershipState{MembershipActive, MembershipRevoked}
	for _, state := range membershipStates {
		if !state.Valid() {
			t.Errorf("MembershipState %q must be valid", state)
		}
	}
	shapes := []GrantShape{SubjectPrincipal, SubjectPrincipalKind, SubjectScopeRelation}
	for _, shape := range shapes {
		if !shape.Valid() {
			t.Errorf("GrantShape %q must be valid", shape)
		}
	}
	resources := []ResourceShape{ResourceTenant, ResourceOwnerClass, ResourceCapability}
	for _, resource := range resources {
		if !resource.Valid() {
			t.Errorf("ResourceShape %q must be valid", resource)
		}
	}
	compatibilities := []GrantCompatibility{CompatibilityAdditive, CompatibilityBreaking}
	for _, compatibility := range compatibilities {
		if !compatibility.Valid() {
			t.Errorf("GrantCompatibility %q must be valid", compatibility)
		}
	}
	reasons := []ReasonCode{ReasonOwnerRule, ReasonServiceGrant, ReasonMembershipRelation, ReasonNoGrant, ReasonMalformedRequest, ReasonTenantMismatch}
	for _, reason := range reasons {
		if !reason.Valid() {
			t.Errorf("ReasonCode %q must be valid", reason)
		}
	}
}

func TestVocabulariesRejectForeignValues(t *testing.T) {
	// A fixed vocabulary refuses values it never declared, so nothing can
	// smuggle a new kind, relation or authority in as a string.
	invalid := map[string]bool{
		"PrincipalKind": PrincipalKind("guardian").Valid(),
		"Relation":      Relation("guardian").Valid(),
		"RelationAdmin": Relation("admin").Valid(),
		"Authority":     ExternalAuthority("email").Valid(),
		"Action":        Action("read-everything").Valid(),
		"Trust":         Trust("trusted").Valid(),
		"Basis":         Basis("because").Valid(),
		"GrantShape":    GrantShape("content").Valid(),
		"Reason":        ReasonCode("because-i-said-so").Valid(),
	}
	for name, valid := range invalid {
		if valid {
			t.Errorf("%s: a value outside the fixed vocabulary must be invalid", name)
		}
	}
}

func TestGuardianRelationIsDeliberatelyAbsent(t *testing.T) {
	// The founder deferred guardian and parental features past the final
	// stage; the vocabulary ships exactly one relation, and this test keeps
	// that deferral structural — adding a relation becomes an owner decision
	// with a migration and a review, not a silent string.
	if Relation("guardian").Valid() {
		t.Fatalf("the guardian relation must not exist in Stage 07's vocabulary")
	}
}
