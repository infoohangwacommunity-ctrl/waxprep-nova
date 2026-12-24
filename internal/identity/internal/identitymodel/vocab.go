package identitymodel

// PrincipalKind names what kind of actor a principal is. It is a fixed
// technical vocabulary: values are added by owner decision with a migration
// and a review, never assembled from strings.
type PrincipalKind string

// The principal kinds. Students are people with privacy law attached;
// every other kind is a technical actor with no personal data.
const (
	// KindStudent is one human student using the tutor. Student principal
	// rows begin with Stage 15 traffic; the kind exists from Stage 07.
	KindStudent PrincipalKind = "student"
	// KindOperator is a human on the staff side. The seat is reserved; the
	// credential flow is deliberately deferred (Stage 07 research, 8.5).
	KindOperator PrincipalKind = "operator"
	// KindService is a named internal subsystem acting on its own behalf,
	// constructed at composition time like the migrator credential.
	KindService PrincipalKind = "service"
	// KindWorker is one engine instance of background execution.
	KindWorker PrincipalKind = "worker"
	// KindSystem is the platform itself, for maintenance and recovery paths
	// that must never be anonymous.
	KindSystem PrincipalKind = "system"
)

// Valid reports whether the value is one of the fixed kinds.
func (k PrincipalKind) Valid() bool {
	switch k {
	case KindStudent, KindOperator, KindService, KindWorker, KindSystem:
		return true
	default:
		return false
	}
}

// Trust names how much the authenticated identity of a request is trusted.
// It is a fixed technical vocabulary.
type Trust string

// The trust levels.
const (
	// TrustChannelVerified is a channel-verified identity: the transport
	// proved the sender (Stage 15 webhooks).
	TrustChannelVerified Trust = "channel-verified"
	// TrustResolved is a resolved identity: the external identity resolved,
	// but no continuity signal vouched for it.
	TrustResolved Trust = "resolved"
	// TrustService is a constructed service or worker identity.
	TrustService Trust = "service"
	// TrustBreakGlass is the emergency system identity; its construction is
	// written to the security-event log.
	TrustBreakGlass Trust = "break-glass"
)

// Valid reports whether the value is one of the fixed trust levels.
func (t Trust) Valid() bool {
	switch t {
	case TrustChannelVerified, TrustResolved, TrustService, TrustBreakGlass:
		return true
	default:
		return false
	}
}

// Basis names why the security context believes its principal. It is a fixed
// technical vocabulary.
type Basis string

// The authentication bases.
const (
	// BasisWebhookVerified is a signature-verified webhook (Stage 15).
	BasisWebhookVerified Basis = "webhook-verified"
	// BasisVaultCredential is a vault-held credential presented at the edge.
	BasisVaultCredential Basis = "vault-credential"
	// BasisConstruction is a composition-time constructed identity.
	BasisConstruction Basis = "construction"
	// BasisRehydratedPayload is a subject identifier rehydrated from a job
	// payload for background execution.
	BasisRehydratedPayload Basis = "rehydrated-payload"
)

// Valid reports whether the value is one of the fixed bases.
func (b Basis) Valid() bool {
	switch b {
	case BasisWebhookVerified, BasisVaultCredential, BasisConstruction, BasisRehydratedPayload:
		return true
	default:
		return false
	}
}

// Action names one operation an authorization decision is asked about. It is
// a fixed, typed, named-constant set: actions are added by stage with owner
// review, never invented by concatenating strings, and no action's decision
// ever inspects message content.
type Action string

// The actions Stage 07 needs. Later stages add their own with owner review.
const (
	// ActionScheduleManage covers creating, changing and dispatching the
	// scheduler's own records for resolved owners.
	ActionScheduleManage Action = "schedule-manage"
	// ActionJobManage covers enqueueing, claiming, renewing and recovering
	// job records.
	ActionJobManage Action = "job-manage"
	// ActionMaintenanceRun covers running declared maintenance work such as
	// cleanup passes.
	ActionMaintenanceRun Action = "maintenance-run"
	// ActionIdentityManage covers the identity service's own bookkeeping:
	// resolution, session records, grants and security events.
	ActionIdentityManage Action = "identity-manage"
	// ActionOwnerRead covers a student reading records they own. The
	// owner-rule enforces this structurally; the constant exists so denials
	// and audit events can name it.
	ActionOwnerRead Action = "owner-read"
)

// The actions Stage 08's object storage and data lifecycle stage adds by
// owner decision (D13). The service-scoped ones name what the platform's
// own subsystems may be granted; the owner rule keeps covering a student's
// own reads and writes without any grant row.
const (
	// ActionObjectRead covers reading stored objects. A student's own
	// reads ride the structural owner rule; the constant names the read a
	// service grant could allow.
	ActionObjectRead Action = "object-read"
	// ActionObjectWrite covers writing stored objects and their
	// versions. A student's own writes ride the structural owner rule; the
	// constant names the write a service grant could allow.
	ActionObjectWrite Action = "object-write"
	// ActionObjectManage covers the object storage service's own
	// bookkeeping: the storage surface's records, kinds and housekeeping.
	ActionObjectManage Action = "object-manage"
	// ActionKindRegister covers registering object kinds, the storage
	// vocabulary data future stages write under owner approval.
	ActionKindRegister Action = "kind-register"
	// ActionPolicyActivate covers activating lifecycle policies, the
	// recorded decision that makes a retention rule govern.
	ActionPolicyActivate Action = "policy-activate"
	// ActionLifecycleManage covers the data lifecycle's own bookkeeping:
	// the retention sweeps and the events they append.
	ActionLifecycleManage Action = "lifecycle-manage"
	// ActionObjectPurge is reserved: the deferred deletion stage's verb;
	// emitted by no shipped code path — vocabulary only, no grant is
	// seeded for it.
	ActionObjectPurge Action = "object-purge"
)

// Valid reports whether the value is one of the fixed actions.
func (a Action) Valid() bool {
	switch a {
	case ActionScheduleManage, ActionJobManage, ActionMaintenanceRun, ActionIdentityManage,
		ActionOwnerRead, ActionObjectRead, ActionObjectWrite, ActionObjectManage,
		ActionKindRegister, ActionPolicyActivate, ActionLifecycleManage, ActionObjectPurge:
		return true
	default:
		return false
	}
}

// Relation names the recorded relationship between a principal and a scope.
// Membership is data, not a role enum: relations are added by owner decision
// as new vocabulary values with a migration, and a row, never a schema
// change. Stage 07 ships exactly one populated relation; guardian and every
// other future relation are deliberately absent per the founder's deferral.
type Relation string

// The relations.
const (
	// RelationInhabitant records that a principal inhabits its tenant. Every
	// principal carries this membership; it is the one relation Stage 07
	// populates.
	RelationInhabitant Relation = "inhabitant"
)

// Valid reports whether the value is one of the fixed relations.
func (r Relation) Valid() bool {
	switch r {
	case RelationInhabitant:
		return true
	default:
		return false
	}
}

// ScopeKind names what kind of thing a membership scope is. Fixed technical
// vocabulary; later stages (conversations, workspaces) add values with owner
// review.
type ScopeKind string

// The scope kinds.
const (
	// ScopeTenant is the tenant isolation boundary itself.
	ScopeTenant ScopeKind = "tenant"
)

// Valid reports whether the value is one of the fixed scope kinds.
func (k ScopeKind) Valid() bool {
	switch k {
	case ScopeTenant:
		return true
	default:
		return false
	}
}

// ExternalAuthority names who vouches for an external identity. Fixed
// technical vocabulary: adding an authority is an owner decision with a
// migration, so a pull request cannot smuggle one in as a string. Stage 07
// reserves the channel authorities for Stage 15; no adapter exists yet and
// no linking between authorities exists by design.
type ExternalAuthority string

// The external authorities.
const (
	// AuthorityWhatsApp is the WhatsApp platform (phone-derived keys and
	// Business-Scoped User IDs). Stage 15 builds the adapter.
	AuthorityWhatsApp ExternalAuthority = "whatsapp"
	// AuthorityTelegram is the Telegram platform. Stage 15 builds the
	// adapter.
	AuthorityTelegram ExternalAuthority = "telegram"
	// AuthorityWaxPrepStaff is a future staff login authority; the seat is
	// reserved.
	AuthorityWaxPrepStaff ExternalAuthority = "waxprep-staff"
)

// Valid reports whether the value is one of the fixed authorities.
func (a ExternalAuthority) Valid() bool {
	switch a {
	case AuthorityWhatsApp, AuthorityTelegram, AuthorityWaxPrepStaff:
		return true
	default:
		return false
	}
}

// ExternalIdentityState names the state of an external identity's
// relationship with its principal. Identity discontinuity is a state change,
// never a deletion.
type ExternalIdentityState string

// The external identity states.
const (
	// StateActive resolves normally.
	StateActive ExternalIdentityState = "active"
	// StateSuspended refuses resolution until re-verification.
	StateSuspended ExternalIdentityState = "suspended"
	// StateSuperseded has been replaced by another external identity.
	StateSuperseded ExternalIdentityState = "superseded"
)

// Valid reports whether the value is one of the fixed states.
func (s ExternalIdentityState) Valid() bool {
	switch s {
	case StateActive, StateSuspended, StateSuperseded:
		return true
	default:
		return false
	}
}

// MembershipState names whether a membership currently grants. Revocation is
// effective from the next decision and recorded forever.
type MembershipState string

// The membership states.
const (
	// MembershipActive grants.
	MembershipActive MembershipState = "active"
	// MembershipRevoked no longer grants.
	MembershipRevoked MembershipState = "revoked"
)

// Valid reports whether the value is one of the fixed states.
func (s MembershipState) Valid() bool {
	switch s {
	case MembershipActive, MembershipRevoked:
		return true
	default:
		return false
	}
}

// GrantShape names what a grant's subject pattern matches. Fixed technical
// vocabulary: the pattern grammar has no word for content, so no grant can
// ever say what a student's message means.
type GrantShape string

// The grant subject shapes.
const (
	// SubjectPrincipal matches exactly one principal.
	SubjectPrincipal GrantShape = "principal"
	// SubjectPrincipalKind matches every principal of one fixed kind, which
	// is how per-boot constructed service principals receive their grants.
	SubjectPrincipalKind GrantShape = "principal-kind"
	// SubjectScopeRelation matches principals holding an active membership
	// with one relation in a scope of one kind.
	SubjectScopeRelation GrantShape = "scope-relation"
)

// Valid reports whether the value is one of the fixed shapes.
func (s GrantShape) Valid() bool {
	switch s {
	case SubjectPrincipal, SubjectPrincipalKind, SubjectScopeRelation:
		return true
	default:
		return false
	}
}

// ResourceShape names what a grant's resource pattern matches.
type ResourceShape string

// The grant resource shapes.
const (
	// ResourceTenant matches everything inside one tenant boundary.
	ResourceTenant ResourceShape = "tenant"
	// ResourceOwnerClass matches records of one class owned by the asking
	// principal (the classes later stages define, such as their tables).
	ResourceOwnerClass ResourceShape = "owner-class"
	// ResourceCapability matches one named system capability.
	ResourceCapability ResourceShape = "capability"
)

// Valid reports whether the value is one of the fixed shapes.
func (s ResourceShape) Valid() bool {
	switch s {
	case ResourceTenant, ResourceOwnerClass, ResourceCapability:
		return true
	default:
		return false
	}
}

// GrantCompatibility declares whether adding the grant changes what already
// existed, the migration discipline applied to access rules.
type GrantCompatibility string

// The grant compatibility declarations.
const (
	// CompatibilityAdditive grants power that did not exist before.
	CompatibilityAdditive GrantCompatibility = "additive"
	// CompatibilityBreaking redefines an existing grant.
	CompatibilityBreaking GrantCompatibility = "breaking"
)

// Valid reports whether the value is one of the fixed declarations.
func (c GrantCompatibility) Valid() bool {
	switch c {
	case CompatibilityAdditive, CompatibilityBreaking:
		return true
	default:
		return false
	}
}

// EventKind names what happened in a security event. Fixed technical
// vocabulary; security events carry technical identifiers and vocabularies
// only, never content and never external key material.
type EventKind string

// The security event kinds.
const (
	// EventSessionStarted records a session starting.
	EventSessionStarted EventKind = "session-started"
	// EventSessionRevoked records a session's revocation.
	EventSessionRevoked EventKind = "session-revoked"
	// EventResolutionSuspended records an external identity entering the
	// suspended state after a continuity mismatch.
	EventResolutionSuspended EventKind = "resolution-suspended"
	// EventGrantAppended records a grant being added.
	EventGrantAppended EventKind = "grant-appended"
	// EventGrantRevoked records a grant being revoked.
	EventGrantRevoked EventKind = "grant-revoked"
	// EventMembershipGranted records a membership being granted.
	EventMembershipGranted EventKind = "membership-granted"
	// EventMembershipRevoked records a membership being revoked.
	EventMembershipRevoked EventKind = "membership-revoked"
	// EventPrincipalRegistered records a principal being created.
	EventPrincipalRegistered EventKind = "principal-registered"
	// EventExternalRegistered records an external identity being registered.
	EventExternalRegistered EventKind = "external-registered"
	// EventBreakGlassConstructed records the construction of the emergency
	// system context: emergency power is never anonymous.
	EventBreakGlassConstructed EventKind = "break-glass-constructed"
	// EventDenied records an authorization denial with its reason code.
	EventDenied EventKind = "denied"
)

// Valid reports whether the value is one of the fixed kinds.
func (k EventKind) Valid() bool {
	switch k {
	case EventSessionStarted, EventSessionRevoked, EventResolutionSuspended,
		EventGrantAppended, EventGrantRevoked, EventMembershipGranted,
		EventMembershipRevoked, EventPrincipalRegistered, EventExternalRegistered,
		EventBreakGlassConstructed, EventDenied:
		return true
	default:
		return false
	}
}

// ReasonCode names the basis of an authorization decision, on allow and deny
// alike, so the audit trail can be read and not only stored.
type ReasonCode string

// The decision reason codes.
const (
	// ReasonOwnerRule allowed the request because the asking principal owns
	// the resource: the structural rule that is part of the engine, not a
	// deletable grant row.
	ReasonOwnerRule ReasonCode = "owner-rule"
	// ReasonServiceGrant allowed the request because a grant matched the
	// service principal's kind.
	ReasonServiceGrant ReasonCode = "service-grant"
	// ReasonMembershipRelation allowed the request because a grant matched a
	// membership the principal holds.
	ReasonMembershipRelation ReasonCode = "membership-relation"
	// ReasonNoGrant denied the request because no grant exists: the state of
	// the universe, never a row.
	ReasonNoGrant ReasonCode = "no-grant"
	// ReasonMalformedRequest denied the request because the request itself
	// was not decidable.
	ReasonMalformedRequest ReasonCode = "malformed-request"
	// ReasonTenantMismatch denied the request because the resource tenant
	// differs from the request tenant: cross-tenant operation is not a
	// feature of this design.
	ReasonTenantMismatch ReasonCode = "tenant-mismatch"
)

// Valid reports whether the value is one of the fixed reason codes.
func (r ReasonCode) Valid() bool {
	switch r {
	case ReasonOwnerRule, ReasonServiceGrant, ReasonMembershipRelation,
		ReasonNoGrant, ReasonMalformedRequest, ReasonTenantMismatch:
		return true
	default:
		return false
	}
}
