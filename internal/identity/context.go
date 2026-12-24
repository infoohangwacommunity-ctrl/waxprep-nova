package identity

import (
	"context"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// SecurityContext is the immutable "who is asking" that travels with a
// request through the whole system. The type is owned by the identity tree's
// internal model; this alias is the surface the rest of the repository sees.
// Only the identity tree can construct one, and only through validating
// constructors: the construction monopoly is the compiler's, not a
// convention's.
type SecurityContext = identitymodel.SecurityContext

// PrincipalID, TenantID and SessionID are re-exported so consumers never
// need the internal model package.
type (
	// PrincipalID identifies one principal; its string form is the owner
	// string the scheduler stores.
	PrincipalID = identitymodel.PrincipalID
	// TenantID identifies one isolation boundary.
	TenantID = identitymodel.TenantID
	// SessionID identifies one server-side session record.
	SessionID = identitymodel.SessionID
)

// NewServiceContext constructs the security context of a named internal
// service principal: authenticated by its vault credentials, trusted as a
// service, scoped to its tenant. Service principals are constructed at
// composition time, exactly the way the migrator credential is, and their
// grants key on the principal kind, never on a per-boot identifier.
func NewServiceContext(principal PrincipalID, tenant TenantID) (SecurityContext, error) {
	return identitymodel.NewSecurityContext(principal, identitymodel.KindService, tenant, SessionID{}, identitymodel.TrustService, identitymodel.BasisVaultCredential)
}

// NewWorkerContext constructs the security context of one engine instance of
// background execution: constructed identity, service-grade trust.
func NewWorkerContext(worker PrincipalID, tenant TenantID) (SecurityContext, error) {
	return identitymodel.NewSecurityContext(worker, identitymodel.KindWorker, tenant, SessionID{}, identitymodel.TrustService, identitymodel.BasisConstruction)
}

// NewRehydratedContext constructs the subject context background execution
// acts on behalf of: the principal is the payload's subject, the trust is
// the worker's, and the basis records that the identifier was rehydrated
// from a payload, not presented live at an edge. A subsystem acting with a
// different principal constructs its own context; it never edits its
// caller's.
func NewRehydratedContext(subject PrincipalID, tenant TenantID) (SecurityContext, error) {
	return identitymodel.NewSecurityContext(subject, identitymodel.KindStudent, tenant, SessionID{}, identitymodel.TrustService, identitymodel.BasisRehydratedPayload)
}

// NewSystemContext constructs the break-glass context: the platform itself,
// for maintenance and recovery paths that must never be anonymous. Its
// construction is stamped break-glass and is written to the security-event
// log at the moment of construction, not first use — emergency power is
// never anonymous. The database's admin role is its only matching shape.
func NewSystemContext(tenant TenantID) (SecurityContext, error) {
	return identitymodel.NewSecurityContext(mintSystemPrincipal(), identitymodel.KindSystem, tenant, SessionID{}, identitymodel.TrustBreakGlass, identitymodel.BasisConstruction)
}

// WithContext returns a context that carries the security context and, with
// it, the row-level security stamp the persistence Runner writes into every
// transaction the context opens: one attach, both halves. A context that
// carries no security context means the request is unauthenticated, and
// unauthenticated is denied, never defaulted.
func WithContext(ctx context.Context, sec SecurityContext) context.Context {
	return persistence.WithStamp(identitymodel.WithContext(ctx, sec), StampOf(sec))
}

// FromContext returns the security context the context carries, if any.
func FromContext(ctx context.Context) (SecurityContext, bool) {
	return identitymodel.FromContext(ctx)
}

// StampOf renders the persistence stamp of one security context: the
// transaction-local session variables the row-level security policies read.
// The stamp carries technical identifiers only — the tenant, the principal
// and the principal's kind — never content and never key material.
func StampOf(sec SecurityContext) persistence.Stamp {
	return persistence.Stamp{
		TenantID:    sec.Tenant().String(),
		PrincipalID: sec.Principal().String(),
		ActorKind:   string(sec.Kind()),
	}
}

// mintSystemPrincipal mints the per-construction system principal
// identifier: break-glass power is scoped to one construction and auditable
// to one identifier, minted fresh each time so the audit trail can
// distinguish two break-glass events.
func mintSystemPrincipal() PrincipalID {
	return identitymodel.NewPrincipalID()
}

// ownerUnresolvable wraps the owner bridge's refusal: an owner that cannot
// be resolved is refused, not guessed, exactly as the product refuses to
// present uncertainty as certainty.
func ownerUnresolvable(err error) error {
	return faults.Wrap(err, authorizationCategory, codeOwnerUnresolvable, detailOwnerUnresolvable)
}
