package identitymodel

import (
	"context"
	"errors"
)

// contextKey is the unexported context key type under which the security
// context travels. It is unexported so no package outside identitymodel —
// and therefore no package outside the identity tree — can attach or read a
// security context by key; the rest of the repository sees only the parent
// package's re-exported WithContext and FromContext.
type contextKey struct{}

// ErrNoSecurityContext is the fault the stores raise when a context carries
// no security context: the request is unauthenticated, and unauthenticated is
// denied, never defaulted.
var ErrNoSecurityContext = errors.New("identitymodel: the request carries no security context")

// ErrWrongTenant is the fault the stores raise when a security context's
// tenant differs from the tenant of the data the request touches: the tenant
// is resolved by the system, never claimed by the caller.
var ErrWrongTenant = errors.New("identitymodel: the request's tenant does not match the data's tenant")

// SecurityContext is the unforgeable, immutable "who is asking" that travels
// with a request through the whole system: the authenticated principal, its
// kind, the resolved tenant, the session when one backs the request, and the
// trust and basis of the authentication. Authentication and authorization
// meet exactly here and nowhere else — one handshake, two gloves.
//
// The fields are unexported and the type is internal to the identity tree,
// so the value can be constructed only through this package's validating
// constructors and read only through its accessors: immutable after
// construction, with no setter and no mutation path. A subsystem acting with
// a different principal constructs its own context; it never edits its
// caller's.
//
// The context carries technical identifiers and vocabularies only: no
// student content, no external key material, nothing the log sanitizer must
// fear. Trace correlation rides the context.Context itself, unchanged from
// the Stage 03 convention.
type SecurityContext struct {
	principal PrincipalID
	kind      PrincipalKind
	tenant    TenantID
	session   SessionID
	trust     Trust
	basis     Basis
}

// NewSecurityContext constructs and validates one security context. The
// session may be the zero value when no session backs the request; every
// other value must be present and valid, because a context that cannot say
// who is asking, of what kind, in which tenant, on what basis, and with how
// much trust is not a security context.
func NewSecurityContext(principal PrincipalID, kind PrincipalKind, tenant TenantID, session SessionID, trust Trust, basis Basis) (SecurityContext, error) {
	zero := SecurityContext{}
	if principal.IsZero() || tenant.IsZero() {
		return zero, errors.New("identitymodel: a security context needs a principal and a tenant")
	}
	if !kind.Valid() || !trust.Valid() || !basis.Valid() {
		return zero, errors.New("identitymodel: a security context needs valid kind, trust and basis values")
	}
	return SecurityContext{principal: principal, kind: kind, tenant: tenant, session: session, trust: trust, basis: basis}, nil
}

// Principal returns the authenticated principal.
func (c SecurityContext) Principal() PrincipalID { return c.principal }

// Kind returns the authenticated principal's kind.
func (c SecurityContext) Kind() PrincipalKind { return c.kind }

// Tenant returns the resolved tenant. The tenant is set by the resolver,
// never by the caller.
func (c SecurityContext) Tenant() TenantID { return c.tenant }

// Session returns the session backing the request, or the zero SessionID
// when none does.
func (c SecurityContext) Session() SessionID { return c.session }

// Trust returns how much the authentication is trusted.
func (c SecurityContext) Trust() Trust { return c.trust }

// Basis returns why the principal is believed.
func (c SecurityContext) Basis() Basis { return c.basis }

// WithContext returns a context that carries the security context. It
// overwrites any security context the parent context carried, because a
// context is attached where the request is authenticated, not downstream.
func WithContext(ctx context.Context, sec SecurityContext) context.Context {
	return context.WithValue(ctx, contextKey{}, sec)
}

// FromContext returns the security context the context carries. A context
// that carries none means the request is unauthenticated: the caller decides
// how to deny, and the identity stores decide by fault.
func FromContext(ctx context.Context) (SecurityContext, bool) {
	sec, ok := ctx.Value(contextKey{}).(SecurityContext)
	return sec, ok
}

// RequireContext returns the security context or the no-context sentinel
// error, for the store enforcement points that refuse unauthenticated calls
// before any SQL runs.
func RequireContext(ctx context.Context) (SecurityContext, error) {
	sec, ok := FromContext(ctx)
	if !ok {
		return SecurityContext{}, ErrNoSecurityContext
	}
	return sec, nil
}

// StampTenantName is the session variable name the persistence stamp writes
// and the row-level security policies read for the tenant boundary. It is a
// fixed technical token.
const StampTenantName = "wax.tenant_id"

// StampPrincipalName is the session variable name the persistence stamp
// writes and the row-level security policies read for the acting principal.
const StampPrincipalName = "wax.principal_id"

// StampActorKindName is the session variable name the persistence stamp
// writes and the row-level security policies read for the acting principal's
// kind.
const StampActorKindName = "wax.actor_kind"
