package identity

import (
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/pgstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// The identity domain's vocabularies and record shapes are re-exported here
// so consumers code against identity, never against the internal tree: the
// same discipline the jobs and scheduler packages apply to their models.
type (
	// PrincipalKind names what kind of actor a principal is.
	PrincipalKind = identitymodel.PrincipalKind
	// Trust names how much the authentication of a request is trusted.
	Trust = identitymodel.Trust
	// Basis names why the security context believes its principal.
	Basis = identitymodel.Basis
	// Action names one operation an authorization decision is asked about.
	Action = identitymodel.Action
	// Relation names the relationship between a principal and a scope.
	Relation = identitymodel.Relation
	// ScopeKind names what kind of thing a membership scope is.
	ScopeKind = identitymodel.ScopeKind
	// ExternalAuthority names who vouches for an external identity.
	ExternalAuthority = identitymodel.ExternalAuthority
	// ExternalIdentityState names an external identity's state.
	ExternalIdentityState = identitymodel.ExternalIdentityState
	// MembershipState names whether a membership currently grants.
	MembershipState = identitymodel.MembershipState
	// GrantShape names what a grant's subject pattern matches.
	GrantShape = identitymodel.GrantShape
	// ResourceShape names what a grant's resource pattern matches.
	ResourceShape = identitymodel.ResourceShape
	// GrantCompatibility declares a grant's change discipline.
	GrantCompatibility = identitymodel.GrantCompatibility
	// EventKind names what happened in a security event.
	EventKind = identitymodel.EventKind
	// ReasonCode names the basis of an authorization decision.
	ReasonCode = identitymodel.ReasonCode
	// ExternalKey is the opaque, self-redacting external identity value.
	ExternalKey = identitymodel.ExternalKey
	// BlindIndex is the deterministic blind index of an external identity
	// value.
	BlindIndex = identitymodel.BlindIndex
	// ExternalID identifies one external identity record.
	ExternalID = identitymodel.ExternalID
	// MembershipID identifies one membership record.
	MembershipID = identitymodel.MembershipID
	// GrantID identifies one access-grant record.
	GrantID = identitymodel.GrantID
	// EventID identifies one security-event record.
	EventID = identitymodel.EventID
	// Store is the identity data contract both stores implement.
	Store = identitymodel.Store
	// Principal is one actor record.
	Principal = identitymodel.Principal
	// Tenant is one isolation boundary record.
	Tenant = identitymodel.Tenant
	// ExternalIdentity is one sealed external identity record.
	ExternalIdentity = identitymodel.ExternalIdentity
	// Session is one server-side session record.
	Session = identitymodel.Session
	// Membership is one principal-scope relationship record.
	Membership = identitymodel.Membership
	// AccessGrant is one stored rule that grants access.
	AccessGrant = identitymodel.AccessGrant
	// SecurityEvent is one audit-trail record.
	SecurityEvent = identitymodel.SecurityEvent
)

// The principal kinds, trust levels, bases, actions, relations, authorities,
// states, shapes and reason codes are re-exported as the fixed technical
// vocabularies consumers may reference.
const (
	// Principal kinds.
	KindStudent  = identitymodel.KindStudent
	KindOperator = identitymodel.KindOperator
	KindService  = identitymodel.KindService
	KindWorker   = identitymodel.KindWorker
	KindSystem   = identitymodel.KindSystem

	// Trust levels.
	TrustChannelVerified = identitymodel.TrustChannelVerified
	TrustResolved        = identitymodel.TrustResolved
	TrustService         = identitymodel.TrustService
	TrustBreakGlass      = identitymodel.TrustBreakGlass

	// Authentication bases.
	BasisWebhookVerified   = identitymodel.BasisWebhookVerified
	BasisVaultCredential   = identitymodel.BasisVaultCredential
	BasisConstruction      = identitymodel.BasisConstruction
	BasisRehydratedPayload = identitymodel.BasisRehydratedPayload

	// Actions.
	ActionScheduleManage  = identitymodel.ActionScheduleManage
	ActionJobManage       = identitymodel.ActionJobManage
	ActionMaintenanceRun  = identitymodel.ActionMaintenanceRun
	ActionIdentityManage  = identitymodel.ActionIdentityManage
	ActionOwnerRead       = identitymodel.ActionOwnerRead
	ActionObjectRead      = identitymodel.ActionObjectRead
	ActionObjectWrite     = identitymodel.ActionObjectWrite
	ActionObjectManage    = identitymodel.ActionObjectManage
	ActionKindRegister    = identitymodel.ActionKindRegister
	ActionPolicyActivate  = identitymodel.ActionPolicyActivate
	ActionLifecycleManage = identitymodel.ActionLifecycleManage
	ActionObjectPurge     = identitymodel.ActionObjectPurge

	// Relations and scopes.
	RelationInhabitant = identitymodel.RelationInhabitant
	ScopeTenant        = identitymodel.ScopeTenant

	// External authorities and states.
	AuthorityWhatsApp     = identitymodel.AuthorityWhatsApp
	AuthorityTelegram     = identitymodel.AuthorityTelegram
	AuthorityWaxPrepStaff = identitymodel.AuthorityWaxPrepStaff
	StateActive           = identitymodel.StateActive
	StateSuspended        = identitymodel.StateSuspended
	StateSuperseded       = identitymodel.StateSuperseded

	// Membership states.
	MembershipActive  = identitymodel.MembershipActive
	MembershipRevoked = identitymodel.MembershipRevoked

	// Grant shapes and resource shapes.
	SubjectPrincipal      = identitymodel.SubjectPrincipal
	SubjectPrincipalKind  = identitymodel.SubjectPrincipalKind
	SubjectScopeRelation  = identitymodel.SubjectScopeRelation
	ResourceTenant        = identitymodel.ResourceTenant
	ResourceOwnerClass    = identitymodel.ResourceOwnerClass
	ResourceCapability    = identitymodel.ResourceCapability
	CompatibilityAdditive = identitymodel.CompatibilityAdditive
	CompatibilityBreaking = identitymodel.CompatibilityBreaking

	// Reason codes.
	ReasonOwnerRule          = identitymodel.ReasonOwnerRule
	ReasonServiceGrant       = identitymodel.ReasonServiceGrant
	ReasonMembershipRelation = identitymodel.ReasonMembershipRelation
	ReasonNoGrant            = identitymodel.ReasonNoGrant
	ReasonMalformedRequest   = identitymodel.ReasonMalformedRequest
	ReasonTenantMismatch     = identitymodel.ReasonTenantMismatch
)

// NewPrincipalID mints a principal identifier; NewSessionID mints a session
// identifier. The store sentinels are re-exported for the consumers that
// need to distinguish not-found from refusal.
var (
	// NewPrincipalID mints a new principal identifier.
	NewPrincipalID = identitymodel.NewPrincipalID
	// NewSessionID mints a new session identifier.
	NewSessionID = identitymodel.NewSessionID
	// NewExternalKey validates and wraps one external identity value.
	NewExternalKey = identitymodel.NewExternalKey
	// ParsePrincipalID parses a principal identifier's canonical string form.
	ParsePrincipalID = identitymodel.ParsePrincipalID
	// ErrTenantNotFound is the tenant-not-found sentinel.
	ErrTenantNotFound = identitymodel.ErrTenantNotFound
	// ErrPrincipalNotFound is the principal-not-found sentinel.
	ErrPrincipalNotFound = identitymodel.ErrPrincipalNotFound
	// ErrPrincipalExists is the principal-exists sentinel.
	ErrPrincipalExists = identitymodel.ErrPrincipalExists
	// ErrExternalIdentityNotFound is the external-identity-not-found sentinel.
	ErrExternalIdentityNotFound = identitymodel.ErrExternalIdentityNotFound
	// ErrExternalIdentityExists is the external-identity-exists sentinel.
	ErrExternalIdentityExists = identitymodel.ErrExternalIdentityExists
	// ErrSessionNotFound is the session-not-found sentinel.
	ErrSessionNotFound = identitymodel.ErrSessionNotFound
	// ErrSessionExists is the session-exists sentinel.
	ErrSessionExists = identitymodel.ErrSessionExists
	// ErrMembershipNotFound is the membership-not-found sentinel.
	ErrMembershipNotFound = identitymodel.ErrMembershipNotFound
	// ErrMembershipExists is the membership-exists sentinel.
	ErrMembershipExists = identitymodel.ErrMembershipExists
	// ErrGrantNotFound is the grant-not-found sentinel.
	ErrGrantNotFound = identitymodel.ErrGrantNotFound
	// ErrGrantExists is the grant-exists sentinel.
	ErrGrantExists = identitymodel.ErrGrantExists
	// ErrNoSecurityContext is the no-security-context sentinel.
	ErrNoSecurityContext = identitymodel.ErrNoSecurityContext
	// ErrWrongTenant is the wrong-tenant sentinel.
	ErrWrongTenant = identitymodel.ErrWrongTenant
)

// PlatformTenantID is the fixed identifier of the platform tenant, the one
// tenant that exists today.
var PlatformTenantID = identitymodel.PlatformTenantID

// NewPostgresStore constructs the identity store over the shared pool: the
// composition root's builder path, re-exported exactly the way the jobs and
// scheduler packages re-export theirs.
func NewPostgresStore(pool *persistence.Pool) (Store, error) {
	return pgstore.New(pool)
}

// Migrations returns the identity store's schema steps, ordered by version:
// six tables, the platform tenant seed, and the row-level security policies
// that make tenant and principal walls the database's own law.
func Migrations() []persistence.Migration {
	return pgstore.Migrations()
}

// newStore is the service's internal construction path for its store.
func newStore(pool *persistence.Pool) (identitymodel.Store, error) {
	store, err := pgstore.New(pool)
	if err != nil {
		return nil, err
	}
	return store, nil
}
