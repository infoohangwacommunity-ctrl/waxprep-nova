package identitymodel

import (
	"testing"
)

func TestIdentifierZeroValuesAreInvalid(t *testing.T) {
	var principal PrincipalID
	var tenant TenantID
	var session SessionID
	var external ExternalID
	var membership MembershipID
	var grant GrantID
	var event EventID
	var index BlindIndex
	for name, zero := range map[string]bool{
		"PrincipalID":  principal.IsZero(),
		"TenantID":     tenant.IsZero(),
		"SessionID":    session.IsZero(),
		"ExternalID":   external.IsZero(),
		"MembershipID": membership.IsZero(),
		"GrantID":      grant.IsZero(),
		"EventID":      event.IsZero(),
		"BlindIndex":   index.IsZero(),
	} {
		if !zero {
			t.Errorf("%s: the zero value must report IsZero", name)
		}
	}
}

func TestIdentifierMintAndParseRoundTrip(t *testing.T) {
	principal := NewPrincipalID()
	parsed, err := ParsePrincipalID(principal.String())
	if err != nil {
		t.Fatalf("parsing a minted principal identifier failed: %v", err)
	}
	if parsed != principal {
		t.Errorf("the minted principal identifier did not round-trip through its string form")
	}
	if _, err := ParsePrincipalID("not-a-uuid"); err == nil {
		t.Errorf("parsing a non-identifier string must fail, not guess")
	}
	session := NewSessionID()
	if session.IsZero() || session.String() == "" {
		t.Errorf("a minted session identifier must be non-zero and renderable")
	}
	external := NewExternalID()
	membership := NewMembershipID()
	grant := NewGrantID()
	event := NewEventID()
	for name, id := range map[string]string{
		"ExternalID":   external.String(),
		"MembershipID": membership.String(),
		"GrantID":      grant.String(),
		"EventID":      event.String(),
	} {
		if id == "" {
			t.Errorf("%s: a minted identifier must render its string form", name)
		}
	}
}

func TestTenantParseRoundTrip(t *testing.T) {
	parsed, err := ParseTenantID(PlatformTenantID.String())
	if err != nil {
		t.Fatalf("parsing the platform tenant identifier failed: %v", err)
	}
	if parsed != PlatformTenantID {
		t.Errorf("the platform tenant identifier did not round-trip through its string form")
	}
}

func TestPrincipalIDStringIsTheOwnerBridgeForm(t *testing.T) {
	// The scheduler stores owner values as text; the principal identifier's
	// string form must be that exact value, so existing owner strings remain
	// valid exactly because a principal renders the same way.
	id := NewPrincipalID()
	if len(id.String()) != 36 {
		t.Errorf("the principal identifier's string form must be the canonical UUID form the owner column stores")
	}
}
