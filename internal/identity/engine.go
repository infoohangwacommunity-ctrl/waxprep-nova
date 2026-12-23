package identity

import (
	"context"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
)

// Request is one authorization question: an action, asked about a resource,
// by the principal the context authenticated. The principal is never
// asserted by the caller — the engine reads it from the security context the
// caller's context carries, and a request whose asserted principal disagrees
// with the authenticated one is malformed and denied.
type Request struct {
	// Principal is the principal the request claims; it must equal the
	// context's authenticated principal.
	Principal PrincipalID
	// Kind is the principal's kind; it must equal the context's.
	Kind identitymodel.PrincipalKind
	// Tenant is the resolved tenant; it must equal the context's.
	Tenant TenantID
	// Action is the typed action being asked about.
	Action identitymodel.Action
	// Resource is what the action would touch.
	Resource Resource
}

// Resource is what an authorization question is about. The shapes are
// structural: a tenant boundary, a class of principal-owned records, or a
// named system capability. No resource shape can describe message content —
// the grammar has no word for it, and that is a design property, not a
// convention.
type Resource struct {
	// Shape is the resource's shape.
	Shape identitymodel.ResourceShape
	// Tenant is the tenant the resource lives in.
	Tenant TenantID
	// Owner is the principal that owns the resource, for owner-class
	// resources; the zero value otherwise.
	Owner PrincipalID
	// Value names the owner class or system capability, for the shapes that
	// need one.
	Value string
}

// Decision is the engine's answer: allow or deny, and the reason — on allow
// and deny alike, so the audit trail can be read, not only stored.
type Decision struct {
	// Allow is whether the request is allowed.
	Allow bool
	// Reason is the fixed basis of the decision.
	Reason identitymodel.ReasonCode
}

// Engine decides access: the authorization half of this stage, a small,
// typed, relationship-aware core that reads grants from the store per
// request, with no cache, because a revoked grant or membership must deny on
// the very next call and correctness must never be TTL arithmetic.
//
// The engine is fail-closed: an empty grant table denies everything, an
// unresolvable request denies with a reason, and the only structural rule —
// a principal may act on the records they own — is part of the engine
// itself, never a deletable grant row. Decisions are data; enforcement is
// code; the two never mix.
type Engine struct {
	store identitymodel.Store
	now   func() time.Time
}

// NewEngine constructs the decision engine. A nil store or clock is a
// construction fault.
func NewEngine(store identitymodel.Store, now func() time.Time) (*Engine, error) {
	if store == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilStore, detailNilStore)
	}
	if now == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilNow, detailNilNow)
	}
	return &Engine{store: store, now: now}, nil
}

// Decide answers one authorization question. The context must carry a
// security context — unauthenticated is denied — and the request's
// principal, kind and tenant must agree with it. Store failures return an
// error; denials return a Decision, because "no" is an answer, not a
// failure.
func (e *Engine) Decide(ctx context.Context, req Request) (Decision, error) {
	sec, err := identitymodel.RequireContext(ctx)
	if err != nil {
		return deny(identitymodel.ReasonMalformedRequest), nil
	}
	if req.Principal != sec.Principal() || req.Kind != sec.Kind() || req.Tenant != sec.Tenant() {
		return deny(identitymodel.ReasonMalformedRequest), nil
	}
	if !req.Action.Valid() || !req.Resource.Shape.Valid() {
		return deny(identitymodel.ReasonMalformedRequest), nil
	}
	if !req.Resource.Tenant.IsZero() && req.Resource.Tenant != req.Tenant {
		return deny(identitymodel.ReasonTenantMismatch), nil
	}
	// The structural owner rule: a principal may act on the records they
	// own. This is a rule of the engine itself — the one deliberate
	// non-data rule, declared, tested and documented — so it cannot degrade
	// into a data defect, be accidentally deleted, or be granted to someone
	// else.
	if req.Resource.Shape == identitymodel.ResourceOwnerClass && req.Resource.Owner == req.Principal {
		return allow(identitymodel.ReasonOwnerRule), nil
	}
	grants, err := e.store.Grants(ctx, req.Tenant)
	if err != nil {
		return Decision{}, err
	}
	now := e.now()
	for _, grant := range grants {
		if !grant.Active(now) || grant.Action != req.Action || !grantMatchesResource(grant, req.Resource) {
			continue
		}
		matched, err := e.grantMatchesSubject(ctx, grant, sec)
		if err != nil {
			return Decision{}, err
		}
		if matched {
			switch grant.SubjectShape {
			case identitymodel.SubjectPrincipalKind:
				return allow(identitymodel.ReasonServiceGrant), nil
			case identitymodel.SubjectScopeRelation:
				return allow(identitymodel.ReasonMembershipRelation), nil
			default:
				return allow(identitymodel.ReasonServiceGrant), nil
			}
		}
	}
	return deny(identitymodel.ReasonNoGrant), nil
}

// grantMatchesSubject reports whether the grant's subject pattern matches
// the authenticated principal. The scope-relation shape asks the store for
// the principal's memberships — per request, no cache.
func (e *Engine) grantMatchesSubject(ctx context.Context, grant identitymodel.AccessGrant, sec SecurityContext) (bool, error) {
	switch grant.SubjectShape {
	case identitymodel.SubjectPrincipal:
		return grant.SubjectPrincipal == sec.Principal(), nil
	case identitymodel.SubjectPrincipalKind:
		return grant.SubjectPrincipalKind == sec.Kind(), nil
	case identitymodel.SubjectScopeRelation:
		memberships, err := e.store.Memberships(ctx, sec.Principal(), grant.SubjectScopeKind)
		if err != nil {
			return false, err
		}
		for _, membership := range memberships {
			if membership.State == identitymodel.MembershipActive && membership.Relation == grant.SubjectRelation {
				return true, nil
			}
		}
		return false, nil
	default:
		return false, nil
	}
}

// grantMatchesResource reports whether the grant's resource pattern matches
// the request's resource.
func grantMatchesResource(grant identitymodel.AccessGrant, resource Resource) bool {
	if grant.ResourceShape != resource.Shape {
		return false
	}
	switch resource.Shape {
	case identitymodel.ResourceTenant:
		return grant.ResourceTenant == resource.Tenant
	case identitymodel.ResourceOwnerClass, identitymodel.ResourceCapability:
		return grant.ResourceValue == resource.Value
	default:
		return false
	}
}

// allow builds an allow decision with its basis.
func allow(reason identitymodel.ReasonCode) Decision { return Decision{Allow: true, Reason: reason} }

// deny builds a deny decision with its reason: the state of the universe,
// recorded so the audit trail can say why.
func deny(reason identitymodel.ReasonCode) Decision { return Decision{Allow: false, Reason: reason} }
