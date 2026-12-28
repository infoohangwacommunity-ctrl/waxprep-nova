package identitymodel

import (
	"context"
	"errors"
	"time"
)

// Store sentinels. Reads that cannot find a record, or that find a record the
// caller may not see, return the same sentinel: indistinguishable, exactly as
// the scheduler's owner-scoped reads have always been.
var (
	// ErrTenantNotFound is returned when the tenant record does not exist.
	ErrTenantNotFound = errors.New("identitymodel: tenant record not found")
	// ErrPrincipalNotFound is returned when the principal record does not
	// exist — or exists in another tenant.
	ErrPrincipalNotFound = errors.New("identitymodel: principal record not found")
	// ErrPrincipalExists is returned when creating a principal that already
	// exists.
	ErrPrincipalExists = errors.New("identitymodel: principal record already exists")
	// ErrExternalIdentityNotFound is returned when the external identity does
	// not exist — or belongs to another tenant.
	ErrExternalIdentityNotFound = errors.New("identitymodel: external identity record not found")
	// ErrExternalIdentityExists is returned when registering an external
	// identity whose (authority, blind index) pair already exists.
	ErrExternalIdentityExists = errors.New("identitymodel: external identity record already exists")
	// ErrSessionNotFound is returned when the session record does not exist —
	// or belongs to another principal.
	ErrSessionNotFound = errors.New("identitymodel: session record not found")
	// ErrSessionExists is returned when starting a session that already
	// exists.
	ErrSessionExists = errors.New("identitymodel: session record already exists")
	// ErrMembershipNotFound is returned when the membership record does not
	// exist — or belongs to another principal.
	ErrMembershipNotFound = errors.New("identitymodel: membership record not found")
	// ErrMembershipExists is returned when granting a membership that already
	// exists.
	ErrMembershipExists = errors.New("identitymodel: membership record already exists")
	// ErrGrantNotFound is returned when the grant record does not exist — or
	// belongs to another tenant.
	ErrGrantNotFound = errors.New("identitymodel: grant record not found")
	// ErrGrantExists is returned when appending a grant that already exists.
	ErrGrantExists = errors.New("identitymodel: grant record already exists")
)

// Store is the identity data contract both the PostgreSQL store and the
// in-memory store implement, so the shared contract suite — isolation probes
// included — can hold both to the same wall.
//
// Every operation requires a security context on the context.Context: a
// call without one is unauthenticated and refuses before any storage is
// touched. Service operations run under the identity service's own service
// context; subject-scoped operations run under the principal's context, and
// the tenant of the data must match the tenant of the context or the
// operation refuses. A student reading another student's record receives the
// same not-found sentinel as reading a record that never existed.
//
// The contract deliberately contains no student-data deletion operation of
// any kind: deletion mechanics belong, per the founder's direction of
// 2026-12-24, to the post-deployment deletion stage. The one deliberate
// exception is PruneSecurityEvents — audit-record retention pruning against
// the configured budget, never student data — added by Stage 08's data
// lifecycle direction (D4). Revocation — of sessions, memberships and
// grants — is a recorded state change and is part of this contract.
type Store interface {
	// Tenant loads one tenant record.
	Tenant(ctx context.Context, id TenantID) (Tenant, error)

	// CreatePrincipal stores one principal record and the inhabitant
	// membership that binds it to its tenant, in one transaction: a principal
	// exists in its tenant or not at all. The record must be complete and
	// carry a minted identifier.
	CreatePrincipal(ctx context.Context, rec Principal) (Principal, error)

	// Principal loads one principal record. The record must exist in the
	// security context's tenant.
	Principal(ctx context.Context, id PrincipalID) (Principal, error)

	// RegisterPrincipal stores one principal record, its inhabitant
	// membership and its first sealed external identity in one transaction:
	// the trio exists together or not at all, so a first-contact resolution
	// can never strand an unreachable principal — the atomic half of
	// resolution's find-or-create.
	RegisterPrincipal(ctx context.Context, principal Principal, external ExternalIdentity) (Principal, error)

	// RegisterExternalIdentity stores one sealed external identity record. A
	// new external identity resolves to exactly one principal; linking is a
	// deliberate future operation that no code path here performs.
	RegisterExternalIdentity(ctx context.Context, rec ExternalIdentity) (ExternalIdentity, error)

	// ResolveExternalIndex finds the external identity record for one
	// authority and blind index: exact-match lookup, nothing else. The record
	// must exist in the security context's tenant.
	ResolveExternalIndex(ctx context.Context, authority ExternalAuthority, index BlindIndex) (ExternalIdentity, error)

	// SetExternalIdentityState changes an external identity record's state
	// and continuity signal: identity discontinuity is a state change, never
	// a deletion.
	SetExternalIdentityState(ctx context.Context, id ExternalID, state ExternalIdentityState, identityHash []byte, at time.Time) error

	// TouchExternalIdentity records the last time the external identity
	// resolved.
	TouchExternalIdentity(ctx context.Context, id ExternalID, at time.Time) error

	// StartSession stores one session record.
	StartSession(ctx context.Context, rec Session) (Session, error)

	// Session loads one session record. A session is readable only by its
	// principal or by a service principal.
	Session(ctx context.Context, id SessionID) (Session, error)

	// RevokeSession revokes one session: effective from the next read,
	// recorded forever. Revocation is a state change, not a deletion.
	RevokeSession(ctx context.Context, id SessionID, at time.Time) error

	// GrantMembership stores one membership record.
	GrantMembership(ctx context.Context, rec Membership) (Membership, error)

	// Memberships lists the memberships of one principal in scopes of one
	// kind. The list is scoped by the principal — and by the security
	// context's tenant — because every list, count and aggregate in this
	// platform is scoped.
	Memberships(ctx context.Context, principal PrincipalID, scope ScopeKind) ([]Membership, error)

	// RevokeMembership revokes one membership: effective from the next
	// decision, recorded forever.
	RevokeMembership(ctx context.Context, id MembershipID, at time.Time, by PrincipalID) error

	// AppendGrant stores one access-grant record. Grants only grant; the
	// absence of a grant is the refusal.
	AppendGrant(ctx context.Context, rec AccessGrant) (AccessGrant, error)

	// Grants lists the active grants of one tenant: the grant table the
	// decision engine reads per request, with no cache, because a revoked
	// grant must deny on the very next call.
	Grants(ctx context.Context, tenant TenantID) ([]AccessGrant, error)

	// RevokeGrant revokes one grant: effective from the next decision,
	// recorded forever.
	RevokeGrant(ctx context.Context, id GrantID, at time.Time) error

	// AppendSecurityEvent appends one security event to the audit trail.
	// Events are append-only.
	AppendSecurityEvent(ctx context.Context, rec SecurityEvent) error

	// PruneSecurityEvents removes security events that occurred strictly
	// before the cutoff and returns how many; the Stage 08 data
	// lifecycle's retention sweep calls it under the lifecycle-manage
	// grant. This is the one deliberate exception to the contract's
	// no-deletion posture — audit-record retention pruning against the
	// configured budget (WAXPREP_IDENTITY_SECURITY_EVENT_RETENTION),
	// never student data — and it is service-principal-only.
	PruneSecurityEvents(ctx context.Context, before time.Time) (int64, error)
}
