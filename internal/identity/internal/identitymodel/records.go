package identitymodel

import (
	"errors"
	"time"
)

// ExternalID identifies one external identity record: the row that binds one
// authority's identifier (a phone number, a Business-Scoped User ID, a
// Telegram user identifier) to exactly one principal.
type ExternalID [16]byte

// MembershipID identifies one membership record.
type MembershipID [16]byte

// GrantID identifies one access-grant record.
type GrantID [16]byte

// EventID identifies one security-event record.
type EventID [16]byte

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id ExternalID) IsZero() bool { return id == ExternalID{} }

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id MembershipID) IsZero() bool { return id == MembershipID{} }

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id GrantID) IsZero() bool { return id == GrantID{} }

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id EventID) IsZero() bool { return id == EventID{} }

// String renders the external identity record's identifier in its canonical
// UUID form.
func (id ExternalID) String() string { return uuidString(id) }

// String renders the membership record's identifier in its canonical UUID
// form.
func (id MembershipID) String() string { return uuidString(id) }

// String renders the grant record's identifier in its canonical UUID form.
func (id GrantID) String() string { return uuidString(id) }

// String renders the security event's identifier in its canonical UUID form.
func (id EventID) String() string { return uuidString(id) }

// NewExternalID mints a new external identity record identifier.
func NewExternalID() ExternalID { return ExternalID(mintUUIDV7("external identity record")) }

// NewMembershipID mints a new membership record identifier.
func NewMembershipID() MembershipID { return MembershipID(mintUUIDV7("membership record")) }

// NewGrantID mints a new grant record identifier.
func NewGrantID() GrantID { return GrantID(mintUUIDV7("grant record")) }

// NewEventID mints a new security event record identifier.
func NewEventID() EventID { return EventID(mintUUIDV7("security event record")) }

// Tenant is one isolation boundary. Stage 07 creates exactly one — the
// platform tenant — and no code path special-cases the single case.
type Tenant struct {
	// ID identifies the tenant.
	ID TenantID
	// CreatedAt is when the tenant record was created.
	CreatedAt time.Time
	// Version is the optimistic-concurrency bookkeeping version.
	Version int64
}

// Principal is one actor: a student, an operator, a service, a worker or the
// system. The record is a pointer, not a profile: it holds the identifier,
// the fixed kind and the tenant, and nothing else, because no column for a
// descriptive fact about a person exists — by construction, not convention.
type Principal struct {
	// ID identifies the principal.
	ID PrincipalID
	// Kind is the fixed principal kind.
	Kind PrincipalKind
	// Tenant is the isolation boundary the principal lives in.
	Tenant TenantID
	// CreatedAt is when the record was created.
	CreatedAt time.Time
	// UpdatedAt is when the record last changed.
	UpdatedAt time.Time
	// Version is the optimistic-concurrency bookkeeping version.
	Version int64
}

// Validate proves the principal record is internally consistent.
func (p Principal) Validate() error {
	if p.ID.IsZero() || p.Tenant.IsZero() {
		return errors.New("identitymodel: a principal record needs an identifier and a tenant")
	}
	if !p.Kind.Valid() {
		return errors.New("identitymodel: a principal record needs a valid kind")
	}
	if p.CreatedAt.IsZero() || p.UpdatedAt.IsZero() {
		return errors.New("identitymodel: a principal record needs creation and update times")
	}
	if p.Version < 1 {
		return errors.New("identitymodel: a principal record needs a positive version")
	}
	return nil
}

// ExternalIdentity is one authority's identifier bound to one principal. The
// key material arrives already sealed by the identity service: KeyCiphertext
// holds the envelope-encrypted value and KeyIndex holds its blind index, so
// this record never carries plaintext. A new external identity creates a new
// principal by default; linking two external identities to one principal is
// a deliberate, audited operation that no Stage 07 code path performs.
type ExternalIdentity struct {
	// ID identifies the record.
	ID ExternalID
	// Authority is who vouches for the identifier.
	Authority ExternalAuthority
	// Principal is the principal the identifier resolves to.
	Principal PrincipalID
	// Tenant is the isolation boundary of the principal.
	Tenant TenantID
	// State is the record's state; identity discontinuity is a state change,
	// never a deletion.
	State ExternalIdentityState
	// KeyCiphertext is the sealed external identity value.
	KeyCiphertext []byte
	// KeyVersion is which key version sealed the value, so rotation can find
	// the rows it must re-seal.
	KeyVersion int
	// KeyIndex is the blind index used for exact-match resolution.
	KeyIndex BlindIndex
	// IdentityHash is the authority's continuity signal when it provides
	// one; a mismatch suspends resolution.
	IdentityHash []byte
	// FirstSeenAt is when the identifier was first registered.
	FirstSeenAt time.Time
	// LastSeenAt is when the identifier last resolved.
	LastSeenAt time.Time
	// Version is the optimistic-concurrency bookkeeping version.
	Version int64
}

// Validate proves the external identity record is internally consistent. It
// does not — and cannot — inspect the ciphertext or the blind index for
// meaning: those are opaque bytes by design.
func (e ExternalIdentity) Validate() error {
	if e.ID.IsZero() || e.Principal.IsZero() || e.Tenant.IsZero() {
		return errors.New("identitymodel: an external identity record needs its identifiers and tenant")
	}
	if !e.Authority.Valid() {
		return errors.New("identitymodel: an external identity record needs a valid authority")
	}
	if !e.State.Valid() {
		return errors.New("identitymodel: an external identity record needs a valid state")
	}
	if len(e.KeyCiphertext) == 0 || e.KeyVersion < 1 {
		return errors.New("identitymodel: an external identity record needs sealed key material and a key version")
	}
	if e.KeyIndex.IsZero() {
		return errors.New("identitymodel: an external identity record needs a blind index")
	}
	if e.FirstSeenAt.IsZero() || e.LastSeenAt.IsZero() {
		return errors.New("identitymodel: an external identity record needs first-seen and last-seen times")
	}
	if e.Version < 1 {
		return errors.New("identitymodel: an external identity record needs a positive version")
	}
	return nil
}

// Session is one server-side, revocable, expiring session record. A session
// row revokes with one write; a revoked session denies from the next read,
// and expiry is a read of truth, not token arithmetic.
type Session struct {
	// ID identifies the session.
	ID SessionID
	// Principal is the session's principal.
	Principal PrincipalID
	// Tenant is the isolation boundary of the principal.
	Tenant TenantID
	// Basis records why the session started.
	Basis Basis
	// Trust records the session's trust level.
	Trust Trust
	// StartedAt is when the session started.
	StartedAt time.Time
	// ExpiresAt is when the session expires; the store judge's clock decides
	// the reading.
	ExpiresAt time.Time
	// RevokedAt is when the session was revoked, or the zero time when it
	// was not. Revocation is a state change, not a deletion.
	RevokedAt time.Time
	// Version is the optimistic-concurrency bookkeeping version.
	Version int64
}

// Validate proves the session record is internally consistent.
func (s Session) Validate() error {
	if s.ID.IsZero() || s.Principal.IsZero() || s.Tenant.IsZero() {
		return errors.New("identitymodel: a session record needs its identifiers and tenant")
	}
	if !s.Basis.Valid() || !s.Trust.Valid() {
		return errors.New("identitymodel: a session record needs valid basis and trust values")
	}
	if s.StartedAt.IsZero() || s.ExpiresAt.IsZero() || !s.ExpiresAt.After(s.StartedAt) {
		return errors.New("identitymodel: a session record needs a positive lifetime")
	}
	if s.Version < 1 {
		return errors.New("identitymodel: a session record needs a positive version")
	}
	return nil
}

// Active reports whether the session is live at the given reading of the
// clock: not revoked and not expired.
func (s Session) Active(now time.Time) bool {
	return !s.StartedAt.After(now) && s.ExpiresAt.After(now) && s.RevokedAt.IsZero()
}

// Membership is the recorded relationship between a principal and a scope.
// Membership is data, not a role enum: relations arrive as rows with their
// own vocabulary values, grants and revocations are events, and the engine
// reads the graph. Stage 07 populates exactly one relation — every principal
// inhabits its tenant — and defers every other (guardian included) by the
// founder's direction.
type Membership struct {
	// ID identifies the membership record.
	ID MembershipID
	// Principal is who holds the membership.
	Principal PrincipalID
	// Tenant is the isolation boundary of the scope.
	Tenant TenantID
	// ScopeKind is what kind of thing the scope is.
	ScopeKind ScopeKind
	// ScopeID is the scope's identifier.
	ScopeID TenantID
	// Relation is the named relation the principal holds in the scope.
	Relation Relation
	// State is whether the membership currently grants.
	State MembershipState
	// GrantedAt is when the membership was granted.
	GrantedAt time.Time
	// GrantedBy is the principal that granted it, or the zero value when the
	// platform itself did.
	GrantedBy PrincipalID
	// RevokedAt is when the membership was revoked, or the zero time.
	RevokedAt time.Time
	// RevokedBy is the principal that revoked it, or the zero value.
	RevokedBy PrincipalID
	// Version is the optimistic-concurrency bookkeeping version.
	Version int64
}

// Validate proves the membership record is internally consistent.
func (m Membership) Validate() error {
	if m.ID.IsZero() || m.Principal.IsZero() || m.Tenant.IsZero() || m.ScopeID.IsZero() {
		return errors.New("identitymodel: a membership record needs its identifiers, tenant and scope")
	}
	if !m.ScopeKind.Valid() || !m.Relation.Valid() || !m.State.Valid() {
		return errors.New("identitymodel: a membership record needs valid scope, relation and state values")
	}
	if m.GrantedAt.IsZero() {
		return errors.New("identitymodel: a membership record needs a grant time")
	}
	if m.State == MembershipRevoked && m.RevokedAt.IsZero() {
		return errors.New("identitymodel: a revoked membership needs a revocation time")
	}
	if m.Version < 1 {
		return errors.New("identitymodel: a membership record needs a positive version")
	}
	return nil
}

// AccessGrant is one stored rule that grants access. Policies only grant:
// the absence of a grant is the refusal, so an empty grant table denies
// everything and no grant bug can open a room that was closed. The subject
// and resource patterns match structural facts only — principals, kinds,
// scopes, relations, tenants, owner classes and named capabilities — because
// the grammar has no word for content, by design.
type AccessGrant struct {
	// ID identifies the grant record.
	ID GrantID
	// SubjectShape is what the subject pattern matches.
	SubjectShape GrantShape
	// SubjectPrincipal is the principal a SubjectPrincipal grant matches.
	SubjectPrincipal PrincipalID
	// SubjectPrincipalKind is the kind a SubjectPrincipalKind grant matches.
	SubjectPrincipalKind PrincipalKind
	// SubjectRelation is the relation a SubjectScopeRelation grant matches.
	SubjectRelation Relation
	// SubjectScopeKind is the scope kind a SubjectScopeRelation grant
	// matches.
	SubjectScopeKind ScopeKind
	// Action is the one typed action the grant allows.
	Action Action
	// ResourceShape is what the resource pattern matches.
	ResourceShape ResourceShape
	// ResourceTenant is the tenant a ResourceTenant grant is scoped to.
	ResourceTenant TenantID
	// ResourceValue names the owner class or system capability the grant is
	// scoped to, when the resource shape needs one.
	ResourceValue string
	// Compatibility declares whether adding the grant changes what already
	// existed, the migration discipline applied to access rules.
	Compatibility GrantCompatibility
	// GrantedBy is the principal that granted it, or the zero value when a
	// migration seeded it.
	GrantedBy PrincipalID
	// GrantedAt is when the grant was recorded.
	GrantedAt time.Time
	// RevokedAt is when the grant was revoked, or the zero time.
	RevokedAt time.Time
	// Version is the optimistic-concurrency bookkeeping version.
	Version int64
}

// Validate proves the grant record is internally consistent for its shape.
func (g AccessGrant) Validate() error {
	if g.ID.IsZero() {
		return errors.New("identitymodel: a grant record needs an identifier")
	}
	if !g.SubjectShape.Valid() || !g.ResourceShape.Valid() {
		return errors.New("identitymodel: a grant record needs valid subject and resource shapes")
	}
	if !g.Action.Valid() {
		return errors.New("identitymodel: a grant record needs a valid action")
	}
	if !g.Compatibility.Valid() {
		return errors.New("identitymodel: a grant record needs a compatibility declaration")
	}
	if g.GrantedAt.IsZero() || g.Version < 1 {
		return errors.New("identitymodel: a grant record needs a grant time and a positive version")
	}
	switch g.SubjectShape {
	case SubjectPrincipal:
		if g.SubjectPrincipal.IsZero() {
			return errors.New("identitymodel: a principal-subject grant needs its principal")
		}
	case SubjectPrincipalKind:
		if !g.SubjectPrincipalKind.Valid() {
			return errors.New("identitymodel: a principal-kind-subject grant needs a valid kind")
		}
	case SubjectScopeRelation:
		if !g.SubjectRelation.Valid() || !g.SubjectScopeKind.Valid() {
			return errors.New("identitymodel: a scope-relation-subject grant needs valid relation and scope kind values")
		}
	}
	switch g.ResourceShape {
	case ResourceTenant:
		if g.ResourceTenant.IsZero() {
			return errors.New("identitymodel: a tenant-resource grant needs its tenant")
		}
	case ResourceOwnerClass, ResourceCapability:
		if g.ResourceValue == "" {
			return errors.New("identitymodel: a class or capability grant needs its value")
		}
	}
	return nil
}

// Active reports whether the grant currently grants at the given time.
func (g AccessGrant) Active(now time.Time) bool {
	return !g.GrantedAt.After(now) && g.RevokedAt.IsZero()
}

// SecurityEvent is one record in the identity-owned audit trail: what
// happened, when, to which principal, in which tenant, with which decision
// reason. Events carry technical identifiers and fixed vocabularies only —
// never content, never external key material — so long retention is safe by
// construction.
type SecurityEvent struct {
	// ID identifies the event record.
	ID EventID
	// OccurredAt is when the event happened.
	OccurredAt time.Time
	// Kind is the fixed event kind.
	Kind EventKind
	// Principal is the event's principal, or the zero value when none is
	// involved.
	Principal PrincipalID
	// Tenant is the event's tenant.
	Tenant TenantID
	// Reason is the decision reason when the event records a decision, or
	// the empty value otherwise.
	Reason ReasonCode
	// Details is a fixed technical token carried by some event kinds, or the
	// empty string. It is never free text and never carries identifiers or
	// key material.
	Details string
}

// Validate proves the event record is internally consistent.
func (e SecurityEvent) Validate() error {
	if e.ID.IsZero() || e.Tenant.IsZero() || e.OccurredAt.IsZero() {
		return errors.New("identitymodel: a security event needs its identifier, tenant and time")
	}
	if !e.Kind.Valid() {
		return errors.New("identitymodel: a security event needs a valid kind")
	}
	if e.Reason != "" && !e.Reason.Valid() {
		return errors.New("identitymodel: a security event needs a valid reason when it carries one")
	}
	return nil
}

// BlindIndex is the deterministic HMAC-SHA256 index of an external identity
// value: the only queryable form of the value. Exact-match lookup only, by
// design.
type BlindIndex [32]byte

// IsZero reports whether the index is the zero value, which is invalid.
func (i BlindIndex) IsZero() bool { return i == BlindIndex{} }
