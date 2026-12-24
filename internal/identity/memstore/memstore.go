// Package memstore implements the identity domain's in-memory store: the
// identitymodel.Store contract over maps, seeded with the same platform
// tenant and day-one grants the migrations seed, enforcing the same walls
// the PostgreSQL store's row-level security enforces — no context is a
// fault, a foreign tenant is a fault, and another principal's records are
// indistinguishable from records that never existed. The shared contract
// suite runs against both stores, so the memory model and the database are
// held to one contract on the one property where silent divergence would be
// a breach instead of a bug.
//
// It does not own: the decision engine (the parent package), the record
// vocabularies' meanings (internal/identitymodel), or any persistence
// mechanics. Development and tests construct it; production constructs the
// PostgreSQL store.
package memstore

import (
	"context"
	"sync"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
)

// Store fault codes, fixed technical identifiers.
const (
	codeNilClock    = "IDENT-NIL-CLOCK"
	codeNoContext   = "IDENT-NO-CONTEXT"
	codeWrongTenant = "IDENT-WRONG-TENANT"
	codeStoreFault  = "IDENT-STORE-FAULT"
)

// Fault details, fixed technical strings.
const (
	detailNilClock    = "a clock is required; the store judges sessions and retention against injected time, never ambient time"
	detailNoContext   = "the request carries no security context; unauthenticated is denied, never defaulted"
	detailWrongTenant = "the request's tenant does not match the record's tenant; the tenant is resolved by the system, never claimed by the caller"
	detailStoreFault  = "the identity store operation failed"
)

// Store is the identity domain's in-memory store. The zero value is not
// usable; New constructs it, seeded with the platform tenant and the
// day-one grants.
type Store struct {
	mu     sync.Mutex
	now    func() time.Time
	next   int64
	tenant identitymodel.Tenant

	principals map[identitymodel.PrincipalID]identitymodel.Principal
	external   map[identitymodel.ExternalID]identitymodel.ExternalIdentity
	byIndex    map[identitymodel.BlindIndex]identitymodel.ExternalID
	sessions   map[identitymodel.SessionID]identitymodel.Session
	members    map[identitymodel.MembershipID]identitymodel.Membership
	grants     map[identitymodel.GrantID]identitymodel.AccessGrant
	events     []identitymodel.SecurityEvent
}

// New constructs the seeded in-memory store. A nil clock is a construction
// fault.
func New(now func() time.Time) (*Store, error) {
	if now == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilClock, detailNilClock)
	}
	store := &Store{
		now:        now,
		tenant:     identitymodel.PlatformTenantRecord(),
		principals: make(map[identitymodel.PrincipalID]identitymodel.Principal),
		external:   make(map[identitymodel.ExternalID]identitymodel.ExternalIdentity),
		byIndex:    make(map[identitymodel.BlindIndex]identitymodel.ExternalID),
		sessions:   make(map[identitymodel.SessionID]identitymodel.Session),
		members:    make(map[identitymodel.MembershipID]identitymodel.Membership),
		grants:     make(map[identitymodel.GrantID]identitymodel.AccessGrant),
	}
	for _, grant := range identitymodel.DayOneGrantRecords() {
		store.grants[grant.ID] = grant
	}
	return store, nil
}

// secured requires the security context, exactly as the PostgreSQL store
// does: a request without one is unauthenticated, and unauthenticated is
// denied before any map is touched.
func secured(ctx context.Context) (identitymodel.SecurityContext, error) {
	sec, err := identitymodel.RequireContext(ctx)
	if err != nil {
		return identitymodel.SecurityContext{}, faults.Wrap(err, faults.CategoryAuthorization, codeNoContext, detailNoContext)
	}
	return sec, nil
}

// guardTenant refuses a record whose tenant differs from the context's.
func guardTenant(sec identitymodel.SecurityContext, tenant identitymodel.TenantID) error {
	if tenant != sec.Tenant() {
		return faults.New(faults.CategoryAuthorization, codeWrongTenant, detailWrongTenant)
	}
	return nil
}

// guardService refuses a context whose principal is not a service: the
// row-level security policies grant the insert surfaces to service actors
// only, and the memory model mirrors the same clean denial so a green
// memory-based test can never mask a production refusal.
func guardService(sec identitymodel.SecurityContext) error {
	if sec.Kind() != identitymodel.KindService {
		return faults.New(faults.CategoryAuthorization, codeDenied, detailDenied)
	}
	return nil
}

// denyDenied mirrors the pgstore codes for the parity matrix.
const (
	codeDenied   = "IDENT-DENIED"
	detailDenied = "the access decision denied the request"
)

// ownsRecord reports whether the context may see the principal's rows: a
// service actor inside the record's tenant, or the principal itself — the
// owner policies' SELECT shape.
func ownsRecord(sec identitymodel.SecurityContext, principal identitymodel.PrincipalID, tenant identitymodel.TenantID) bool {
	if tenant != sec.Tenant() {
		return false
	}
	return sec.Kind() == identitymodel.KindService || principal == sec.Principal()
}

// Tenant loads one tenant record.
func (s *Store) Tenant(ctx context.Context, id identitymodel.TenantID) (identitymodel.Tenant, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.Tenant{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return identitymodel.Tenant{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// The tenants table is platform configuration: a service actor reads it,
	// anyone else is not-found — the memory mirror of the tenants policy's
	// clean deny.
	if sec.Kind() != identitymodel.KindService || id != s.tenant.ID || id != sec.Tenant() {
		return identitymodel.Tenant{}, identitymodel.ErrTenantNotFound
	}
	return s.tenant, nil
}

// CreatePrincipal stores one principal record and the inhabitant membership
// that binds it to its tenant, atomically in the map world.
func (s *Store) CreatePrincipal(ctx context.Context, rec identitymodel.Principal) (identitymodel.Principal, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.Principal{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return identitymodel.Principal{}, err
	}
	if err := guardTenant(sec, rec.Tenant); err != nil {
		return identitymodel.Principal{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.principals[rec.ID]; exists {
		return identitymodel.Principal{}, identitymodel.ErrPrincipalExists
	}
	s.principals[rec.ID] = rec
	membership := identitymodel.Membership{
		ID:        identitymodel.NewMembershipID(),
		Principal: rec.ID,
		Tenant:    rec.Tenant,
		ScopeKind: identitymodel.ScopeTenant,
		ScopeID:   rec.Tenant,
		Relation:  identitymodel.RelationInhabitant,
		State:     identitymodel.MembershipActive,
		GrantedAt: rec.CreatedAt,
		Version:   1,
	}
	s.members[membership.ID] = membership
	return rec, nil
}

// Principal loads one principal record in the security context's tenant.
func (s *Store) Principal(ctx context.Context, id identitymodel.PrincipalID) (identitymodel.Principal, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.Principal{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return identitymodel.Principal{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.principals[id]
	if !exists || !ownsRecord(sec, rec.ID, rec.Tenant) {
		return identitymodel.Principal{}, identitymodel.ErrPrincipalNotFound
	}
	return rec, nil
}

// RegisterPrincipal stores one principal record, its inhabitant membership
// and its first sealed external identity atomically: the trio exists
// together or not at all, so a first-contact resolution can never strand an
// unreachable principal — the memory mirror of the store contract's atomic
// registration.
func (s *Store) RegisterPrincipal(ctx context.Context, principal identitymodel.Principal, external identitymodel.ExternalIdentity) (identitymodel.Principal, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.Principal{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return identitymodel.Principal{}, err
	}
	if err := guardService(sec); err != nil {
		return identitymodel.Principal{}, err
	}
	if err := guardTenant(sec, principal.Tenant); err != nil {
		return identitymodel.Principal{}, err
	}
	if external.Principal != principal.ID || external.Tenant != principal.Tenant {
		return identitymodel.Principal{}, faults.New(faults.CategoryValidation, codeExternalMismatch, detailExternalMismatch)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.principals[principal.ID]; exists {
		return identitymodel.Principal{}, identitymodel.ErrPrincipalExists
	}
	for _, existing := range s.external {
		if existing.Authority == external.Authority && existing.KeyIndex == external.KeyIndex {
			return identitymodel.Principal{}, identitymodel.ErrExternalIdentityExists
		}
	}
	s.principals[principal.ID] = principal
	membership := identitymodel.Membership{
		ID:        identitymodel.NewMembershipID(),
		Principal: principal.ID,
		Tenant:    principal.Tenant,
		ScopeKind: identitymodel.ScopeTenant,
		ScopeID:   principal.Tenant,
		Relation:  identitymodel.RelationInhabitant,
		State:     identitymodel.MembershipActive,
		GrantedAt: principal.CreatedAt,
		Version:   1,
	}
	s.members[membership.ID] = membership
	s.external[external.ID] = external
	s.byIndex[external.KeyIndex] = external.ID
	return principal, nil
}

// codeExternalMismatch and its detail guard the atomic registration's own
// shape: the external identity must name the principal it arrives with.
const (
	codeExternalMismatch   = "IDENT-EXTERNAL-MISMATCH"
	detailExternalMismatch = "the external identity does not name the principal it arrives with"
)

// RegisterExternalIdentity stores one sealed external identity record.
func (s *Store) RegisterExternalIdentity(ctx context.Context, rec identitymodel.ExternalIdentity) (identitymodel.ExternalIdentity, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.ExternalIdentity{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return identitymodel.ExternalIdentity{}, err
	}
	if err := guardTenant(sec, rec.Tenant); err != nil {
		return identitymodel.ExternalIdentity{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.external[rec.ID]; exists {
		return identitymodel.ExternalIdentity{}, identitymodel.ErrExternalIdentityExists
	}
	for _, existing := range s.external {
		if existing.Authority == rec.Authority && existing.KeyIndex == rec.KeyIndex {
			return identitymodel.ExternalIdentity{}, identitymodel.ErrExternalIdentityExists
		}
	}
	s.external[rec.ID] = rec
	s.byIndex[rec.KeyIndex] = rec.ID
	return rec, nil
}

// ResolveExternalIndex finds one external identity by exact match on its
// blind index.
func (s *Store) ResolveExternalIndex(ctx context.Context, authority identitymodel.ExternalAuthority, index identitymodel.BlindIndex) (identitymodel.ExternalIdentity, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.ExternalIdentity{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return identitymodel.ExternalIdentity{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id, exists := s.byIndex[index]
	if !exists {
		return identitymodel.ExternalIdentity{}, identitymodel.ErrExternalIdentityNotFound
	}
	rec := s.external[id]
	if rec.Authority != authority || !ownsRecord(sec, rec.Principal, rec.Tenant) {
		return identitymodel.ExternalIdentity{}, identitymodel.ErrExternalIdentityNotFound
	}
	return rec, nil
}

// SetExternalIdentityState changes an external identity record's state and
// continuity signal: identity discontinuity is a state change, never a
// deletion.
func (s *Store) SetExternalIdentityState(ctx context.Context, id identitymodel.ExternalID, state identitymodel.ExternalIdentityState, identityHash []byte, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.external[id]
	if !exists || rec.Tenant != sec.Tenant() || sec.Kind() != identitymodel.KindService {
		return identitymodel.ErrExternalIdentityNotFound
	}
	rec.State = state
	if identityHash != nil {
		rec.IdentityHash = append([]byte(nil), identityHash...)
	}
	rec.LastSeenAt = at
	rec.Version++
	s.external[id] = rec
	return nil
}

// TouchExternalIdentity records the last time the external identity
// resolved.
func (s *Store) TouchExternalIdentity(ctx context.Context, id identitymodel.ExternalID, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.external[id]
	if !exists || rec.Tenant != sec.Tenant() || sec.Kind() != identitymodel.KindService {
		return identitymodel.ErrExternalIdentityNotFound
	}
	rec.LastSeenAt = at
	rec.Version++
	s.external[id] = rec
	return nil
}

// StartSession stores one session record.
func (s *Store) StartSession(ctx context.Context, rec identitymodel.Session) (identitymodel.Session, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.Session{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return identitymodel.Session{}, err
	}
	if err := guardService(sec); err != nil {
		return identitymodel.Session{}, err
	}
	if err := guardTenant(sec, rec.Tenant); err != nil {
		return identitymodel.Session{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.sessions[rec.ID]; exists {
		return identitymodel.Session{}, identitymodel.ErrSessionExists
	}
	s.sessions[rec.ID] = rec
	return rec, nil
}

// Session loads one session record. A session is readable by its principal
// or by a service principal: a student asking for another student's session
// receives the same not-found sentinel as asking for one that never existed.
func (s *Store) Session(ctx context.Context, id identitymodel.SessionID) (identitymodel.Session, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.Session{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return identitymodel.Session{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.sessions[id]
	if !exists || rec.Tenant != sec.Tenant() {
		return identitymodel.Session{}, identitymodel.ErrSessionNotFound
	}
	if sec.Kind() != identitymodel.KindService && rec.Principal != sec.Principal() {
		return identitymodel.Session{}, identitymodel.ErrSessionNotFound
	}
	return rec, nil
}

// RevokeSession revokes one session: effective from the next read, recorded
// forever.
func (s *Store) RevokeSession(ctx context.Context, id identitymodel.SessionID, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.sessions[id]
	if !exists || rec.Tenant != sec.Tenant() || sec.Kind() != identitymodel.KindService {
		return identitymodel.ErrSessionNotFound
	}
	if !rec.RevokedAt.IsZero() {
		return identitymodel.ErrSessionNotFound
	}
	rec.RevokedAt = at
	rec.Version++
	s.sessions[id] = rec
	return nil
}

// GrantMembership stores one membership record.
func (s *Store) GrantMembership(ctx context.Context, rec identitymodel.Membership) (identitymodel.Membership, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.Membership{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return identitymodel.Membership{}, err
	}
	if err := guardTenant(sec, rec.Tenant); err != nil {
		return identitymodel.Membership{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.members {
		if existing.Principal == rec.Principal && existing.ScopeKind == rec.ScopeKind &&
			existing.ScopeID == rec.ScopeID && existing.Relation == rec.Relation {
			return identitymodel.Membership{}, identitymodel.ErrMembershipExists
		}
	}
	s.members[rec.ID] = rec
	return rec, nil
}

// Memberships lists one principal's memberships in scopes of one kind,
// scoped by the security context's tenant.
func (s *Store) Memberships(ctx context.Context, principal identitymodel.PrincipalID, scope identitymodel.ScopeKind) ([]identitymodel.Membership, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []identitymodel.Membership
	for _, rec := range s.members {
		if rec.Principal != principal || rec.ScopeKind != scope || rec.Tenant != sec.Tenant() {
			continue
		}
		// The owner policies' SELECT shape: a service actor sees the
		// principal's memberships; the principal sees its own; anyone else
		// sees nothing — the memory mirror of the RLS filter.
		if sec.Kind() != identitymodel.KindService && rec.Principal != sec.Principal() {
			continue
		}
		out = append(out, rec)
	}
	return out, nil
}

// RevokeMembership revokes one membership: effective from the next decision,
// recorded forever.
func (s *Store) RevokeMembership(ctx context.Context, id identitymodel.MembershipID, at time.Time, by identitymodel.PrincipalID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.members[id]
	if !exists || rec.Tenant != sec.Tenant() || sec.Kind() != identitymodel.KindService {
		return identitymodel.ErrMembershipNotFound
	}
	if rec.State != identitymodel.MembershipActive {
		return identitymodel.ErrMembershipNotFound
	}
	rec.State = identitymodel.MembershipRevoked
	rec.RevokedAt = at
	rec.RevokedBy = by
	rec.Version++
	s.members[id] = rec
	return nil
}

// AppendGrant stores one access-grant record.
func (s *Store) AppendGrant(ctx context.Context, rec identitymodel.AccessGrant) (identitymodel.AccessGrant, error) {
	if err := ctx.Err(); err != nil {
		return identitymodel.AccessGrant{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return identitymodel.AccessGrant{}, err
	}
	if err := guardService(sec); err != nil {
		return identitymodel.AccessGrant{}, err
	}
	if !rec.ResourceTenant.IsZero() && rec.ResourceTenant != sec.Tenant() {
		return identitymodel.AccessGrant{}, faults.New(faults.CategoryAuthorization, codeWrongTenant, detailWrongTenant)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.grants[rec.ID]; exists {
		return identitymodel.AccessGrant{}, identitymodel.ErrGrantExists
	}
	s.grants[rec.ID] = rec
	return rec, nil
}

// Grants lists the active grants whose resource tenant matches, or whose
// resource is platform-level by design.
func (s *Store) Grants(ctx context.Context, tenant identitymodel.TenantID) ([]identitymodel.AccessGrant, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if err := guardTenant(sec, tenant); err != nil {
		return nil, err
	}
	if sec.Kind() != identitymodel.KindService {
		return nil, nil
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []identitymodel.AccessGrant
	for _, rec := range s.grants {
		if !rec.Active(now) {
			continue
		}
		if rec.ResourceTenant.IsZero() || rec.ResourceTenant == tenant {
			out = append(out, rec)
		}
	}
	return out, nil
}

// RevokeGrant revokes one grant: effective from the next decision, recorded
// forever.
func (s *Store) RevokeGrant(ctx context.Context, id identitymodel.GrantID, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.grants[id]
	if !exists || !rec.RevokedAt.IsZero() || sec.Kind() != identitymodel.KindService {
		return identitymodel.ErrGrantNotFound
	}
	rec.RevokedAt = at
	rec.Version++
	s.grants[id] = rec
	return nil
}

// AppendSecurityEvent appends one security event to the audit trail.
func (s *Store) AppendSecurityEvent(ctx context.Context, rec identitymodel.SecurityEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	if err := guardTenant(sec, rec.Tenant); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, rec)
	return nil
}

// SecurityEvents lists the audit trail's events for one tenant, the
// monitoring read Stage 19 will consume. Service contexts only: the audit
// trail is the repudiation defence, and its readers are the platform's own.
func (s *Store) SecurityEvents(ctx context.Context, tenant identitymodel.TenantID) ([]identitymodel.SecurityEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if sec.Kind() != identitymodel.KindService {
		return nil, faults.New(faults.CategoryAuthorization, codeDenied, detailDenied)
	}
	if tenant != sec.Tenant() {
		return nil, faults.New(faults.CategoryAuthorization, codeWrongTenant, detailWrongTenant)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []identitymodel.SecurityEvent
	for i := len(s.events) - 1; i >= 0; i-- {
		if s.events[i].Tenant == tenant {
			out = append(out, s.events[i])
		}
	}
	return out, nil
}

// PruneSecurityEvents removes security events that occurred strictly before
// the cutoff and returns how many: the one deliberate deletion the contract
// carries, mirroring every PostgreSQL wall — service contexts only, each
// tenant's sweep confined to its own events, and the strict pre-cutoff
// comparison riding with the events themselves.
func (s *Store) PruneSecurityEvents(ctx context.Context, before time.Time) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return 0, err
	}
	if err := guardService(sec); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := make([]identitymodel.SecurityEvent, 0, len(s.events))
	removed := int64(0)
	for _, event := range s.events {
		if event.Tenant == sec.Tenant() && event.OccurredAt.Before(before) {
			removed++
			continue
		}
		kept = append(kept, event)
	}
	s.events = kept
	return removed, nil
}
