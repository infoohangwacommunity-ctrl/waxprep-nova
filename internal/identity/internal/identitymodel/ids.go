package identitymodel

import (
	"fmt"

	"github.com/google/uuid"
)

// PrincipalID identifies one principal: a student, an operator, a service, a
// worker or the system. It is a time-ordered UUID (version 7) so identifier
// order matches creation order. Its canonical string form is the scheduler's
// owner string — the Stage 07 bridge — so a principal renders exactly the way
// schedule owners have always been stored.
type PrincipalID [16]byte

// TenantID identifies one isolation boundary that groups data and principals.
// Exactly one tenant exists today (the platform tenant, seeded by migration
// with a fixed identifier); the dimension is carried everywhere so populating
// it later is adding rows, not redesigning the platform.
type TenantID [16]byte

// SessionID identifies one server-side session record.
type SessionID [16]byte

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id PrincipalID) IsZero() bool { return id == PrincipalID{} }

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id TenantID) IsZero() bool { return id == TenantID{} }

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id SessionID) IsZero() bool { return id == SessionID{} }

// String renders the principal identifier in its canonical UUID form. This
// string is the owner string the scheduler stores, and it is technical audit
// material, never personal data.
func (id PrincipalID) String() string { return uuid.UUID(id).String() }

// String renders the tenant identifier in its canonical UUID form.
func (id TenantID) String() string { return uuid.UUID(id).String() }

// String renders the session identifier in its canonical UUID form.
func (id SessionID) String() string { return uuid.UUID(id).String() }

// NewPrincipalID mints a new principal identifier. Callers that need a stable
// identity for an existing principal must load it from the store instead.
func NewPrincipalID() PrincipalID { return PrincipalID(mintUUIDV7("principal")) }

// NewSessionID mints a new session identifier.
func NewSessionID() SessionID { return SessionID(mintUUIDV7("session")) }

// ParsePrincipalID parses a principal identifier's canonical string form. It
// is the read side of the owner bridge: owner strings arriving from the
// scheduler are parsed here, and a string that is not a principal
// identifier's form is refused rather than guessed.
func ParsePrincipalID(s string) (PrincipalID, error) {
	parsed, err := parseUUID16(s)
	if err != nil {
		return PrincipalID{}, fmt.Errorf("identitymodel: not a principal identifier: %w", err)
	}
	return PrincipalID(parsed), nil
}

// ParseTenantID parses a tenant identifier's canonical string form.
func ParseTenantID(s string) (TenantID, error) {
	parsed, err := parseUUID16(s)
	if err != nil {
		return TenantID{}, fmt.Errorf("identitymodel: not a tenant identifier: %w", err)
	}
	return TenantID(parsed), nil
}

// parseUUID16 parses a canonical UUID string into a 16-byte array, the shared
// read side of every fixed identifier constant.
func parseUUID16(s string) ([16]byte, error) {
	parsed, err := uuid.Parse(s)
	if err != nil {
		return [16]byte{}, err
	}
	return parsed, nil
}

// PlatformTenantID is the fixed identifier of the platform tenant, the one
// tenant that exists today. The migration that creates the tenants table
// seeds this exact value, and every security context the composition root
// constructs before real student traffic carries it. It is technical
// configuration, not personal data.
var PlatformTenantID = mustTenantID("0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c")

// mustTenantID parses a fixed tenant identifier at initialisation or panics;
// it exists only for the platform constant above, whose value is a literal
// the migrations also carry, so a parse failure is a build-time defect.
func mustTenantID(s string) TenantID {
	id, err := ParseTenantID(s)
	if err != nil {
		panic("identitymodel: the platform tenant identifier constant is not a UUID")
	}
	return id
}

// mintUUIDV7 mints one time-ordered UUID for the identifier kind named by
// what, refusing instead of degrading when the platform's randomness source
// fails: an identifier minted without randomness would be guessable.
func mintUUIDV7(what string) uuid.UUID {
	id, err := uuid.NewV7()
	if err != nil {
		panic(fmt.Sprintf("identitymodel: minting a %s identifier failed: %v", what, err))
	}
	return id
}

// uuidString renders any of the 16-byte identifier types in its canonical
// UUID form.
func uuidString(id [16]byte) string { return uuid.UUID(id).String() }
