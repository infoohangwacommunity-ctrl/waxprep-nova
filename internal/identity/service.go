package identity

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/crypt"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/runtime"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// Settings is the validated identity service configuration, mapped once by
// the composition root from the WAXPREP_IDENTITY_* settings. It is a value;
// the service never re-reads the environment.
type Settings struct {
	// SessionTTL bounds one session's lifetime, from its start to its
	// expiry. Sessions are server-side records: revocation is one write,
	// expiry is a read of truth.
	SessionTTL time.Duration
	// EventRetention bounds how long the security-event audit records are
	// retained before the data lifecycle stage (Stage 08, and by the
	// founder's deferral, post-deployment) prunes them; the setting exists
	// so the retention decision is a recorded, tier-validated value rather
	// than an ambient habit.
	EventRetention time.Duration
}

// Validate proves the settings are internally consistent: every budget must
// be positive, because an unbounded session or retention window is a
// configuration defect, not a default.
func (s Settings) Validate() error {
	if s.SessionTTL <= 0 || s.EventRetention <= 0 {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailInvalidSettings)
	}
	return nil
}

// Service is the identity component: the runtime-owned unit that resolves
// its two vault key requirements at Start, constructs the identity store,
// and exposes resolution, the owner bridge, sessions, decisions and the
// break-glass context. The zero value is not usable; New constructs it.
type Service struct {
	settings  Settings
	scope     *secrets.Scope
	logger    *logging.Logger
	pool      *persistence.Pool
	principal PrincipalID
	tenant    TenantID
	sec       SecurityContext
	now       func() time.Time

	// buildStore constructs the identity store over the pool at Start. The
	// default is the PostgreSQL store; same-package tests substitute their
	// own construction to exercise the service without a database.
	buildStore func(*persistence.Pool) (identitymodel.Store, error)

	mu      sync.RWMutex
	started bool
	stopped bool
	keys    *crypt.KeySet
	store   identitymodel.Store
	engine  *Engine
}

// New constructs the unstarted identity service. The principal is the
// service principal the composition root minted for this component; the
// tenant is the platform tenant, the one that exists today, resolved from
// configuration — never from user input.
func New(s Settings, scope *secrets.Scope, logger *logging.Logger, pool *persistence.Pool, principal PrincipalID) (*Service, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	if scope == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilScope, detailNilScope)
	}
	if logger == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilLogger, detailNilLogger)
	}
	if pool == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilPool, detailNilPool)
	}
	if principal.IsZero() {
		return nil, faults.New(faults.CategoryConfiguration, codeInvalidSettings, "a service principal is required; the identity service never runs anonymously")
	}
	sec, err := NewServiceContext(principal, identitymodel.PlatformTenantID)
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryConfiguration, codeInvalidSettings, detailInvalidSettings)
	}
	return &Service{
		settings:   s,
		scope:      scope,
		logger:     logger,
		pool:       pool,
		principal:  principal,
		tenant:     identitymodel.PlatformTenantID,
		sec:        sec,
		now:        time.Now,
		buildStore: newStore,
	}, nil
}

// Name returns the component's stable diagnostic name.
func (s *Service) Name() string { return "identity" }

// Start resolves the identity key material from the vault, constructs the
// key set and the store, and prepares the decision engine. The key material
// is consumed only inside the Use callbacks and never stored as plain
// fields; the vault's Close wipes it at shutdown.
func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.stopped {
		return faults.New(faults.CategoryConfiguration, codeStartState, detailStartState)
	}
	kek, err := s.resolveKey(ctx, KERequirementName)
	if err != nil {
		return err
	}
	pepper, err := s.resolveKey(ctx, PepperRequirementName)
	if err != nil {
		return err
	}
	// Both materials are consumed inside the Use callbacks and never leave
	// them as plain fields: the key set copies what it needs, and the vault's
	// Close wipes its own material at shutdown.
	var keys *crypt.KeySet
	err = kek.Use(func(kekMaterial []byte) error {
		return pepper.Use(func(pepperMaterial []byte) error {
			created, createErr := crypt.NewKeySet(kekMaterial, pepperMaterial)
			if createErr != nil {
				return createErr
			}
			keys = created
			return nil
		})
	})
	if err != nil {
		var fault *faults.Fault
		if errors.As(err, &fault) {
			return err
		}
		return faults.Wrap(err, faults.CategoryConfiguration, codeKeyResolution, detailKeyUnusable)
	}
	store, err := s.buildStore(s.pool)
	if err != nil {
		return err
	}
	engine, err := NewEngine(store, s.now)
	if err != nil {
		return err
	}
	s.keys, s.store, s.engine = keys, store, engine
	s.started = true
	s.logger.Info(ctx, "identity started")
	return nil
}

// Report returns the component's readiness contribution: ready once the keys
// resolved and the store exists.
func (s *Service) Report(ctx context.Context) runtime.Report {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.started {
		return runtime.Report{Ready: false, Detail: "identity service not started"}
	}
	return runtime.Report{Ready: true, Detail: "identity keys resolved and store constructed"}
}

// Stop releases the component. The key material lives in the vault, whose
// Close wipes it at application shutdown; the store holds no resources of
// its own, so stopping is a state change.
func (s *Service) Stop(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return nil
	}
	s.stopped = true
	return nil
}

// Store returns the identity store once the service has started. A caller
// that reaches for the store before Start receives a fault, not a nil map of
// surprises.
func (s *Service) Store() (identitymodel.Store, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.started || s.store == nil {
		return nil, faults.New(faults.CategoryResource, codeStartState, "the identity store exists after start")
	}
	return s.store, nil
}

// Engine returns the decision engine once the service has started.
func (s *Service) Engine() (*Engine, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.started || s.engine == nil {
		return nil, faults.New(faults.CategoryResource, codeStartState, "the decision engine exists after start")
	}
	return s.engine, nil
}

// Decide answers one authorization question through the service's engine.
// Denials are audited: every "no" appends the denied security event with
// its reason, so a probing attacker leaves a trail and the audit trail can
// be read, not only stored.
func (s *Service) Decide(ctx context.Context, req Request) (Decision, error) {
	engine, err := s.Engine()
	if err != nil {
		return Decision{}, err
	}
	decision, err := engine.Decide(ctx, req)
	if err != nil {
		return decision, err
	}
	if !decision.Allow {
		if store, storeErr := s.Store(); storeErr == nil {
			principal := req.Principal
			stamped := s.attach(ctx)
			s.recordEvent(stamped, store, identitymodel.SecurityEvent{
				ID:         identitymodel.NewEventID(),
				OccurredAt: s.now(),
				Kind:       identitymodel.EventDenied,
				Principal:  principal,
				Tenant:     req.Tenant,
				Reason:     decision.Reason,
			})
		}
	}
	return decision, nil
}

// Resolve turns one external identity into a principal: exact-match lookup
// on the blind index, and — because a new external identity creates a new
// principal by default, never a merge — registration when no record exists.
// A suspended identity refuses; a continuity mismatch suspends and refuses;
// nothing in this path links two external identities to one principal.
func (s *Service) Resolve(ctx context.Context, authority identitymodel.ExternalAuthority, key identitymodel.ExternalKey, continuity []byte) (identitymodel.Principal, error) {
	store, keys, err := s.live()
	if err != nil {
		return identitymodel.Principal{}, err
	}
	ctx = s.attach(ctx)
	index, err := keys.BlindIndex(key)
	if err != nil {
		return identitymodel.Principal{}, err
	}
	record, err := store.ResolveExternalIndex(ctx, authority, index)
	if err != nil {
		if errors.Is(err, identitymodel.ErrExternalIdentityNotFound) {
			return s.register(ctx, store, keys, authority, key, index, continuity)
		}
		return identitymodel.Principal{}, err
	}
	switch record.State {
	case identitymodel.StateSuspended:
		return identitymodel.Principal{}, faults.New(authenticationCategory, codeResolutionSuspend, detailResolutionSuspend)
	case identitymodel.StateSuperseded:
		return identitymodel.Principal{}, faults.New(authenticationCategory, codeResolutionSuspend, detailResolutionSuspend)
	case identitymodel.StateActive:
	default:
		return identitymodel.Principal{}, faults.Wrap(errStateForeign, authenticationCategory, codeResolutionSuspend, detailResolutionSuspend)
	}
	if len(record.IdentityHash) > 0 {
		if len(continuity) == 0 || !bytes.Equal(record.IdentityHash, continuity) {
			// The channel's identity signal changed underneath a stable
			// external key: the stranger-in-the-room defence. The record
			// suspends and resolution refuses; re-verification is a future
			// edge's flow, and pretending to know what was not established
			// is exactly what this platform refuses to do. Both writes
			// propagate: a defence whose state change silently failed is a
			// costume, and a swap attempt that leaves no audit record is a
			// breach nobody can see.
			if err := store.SetExternalIdentityState(ctx, record.ID, identitymodel.StateSuspended, record.IdentityHash, s.now()); err != nil {
				return identitymodel.Principal{}, err
			}
			if err := store.AppendSecurityEvent(ctx, identitymodel.SecurityEvent{
				ID:         identitymodel.NewEventID(),
				OccurredAt: s.now(),
				Kind:       identitymodel.EventResolutionSuspended,
				Principal:  record.Principal,
				Tenant:     record.Tenant,
				Reason:     identitymodel.ReasonNoGrant,
			}); err != nil {
				return identitymodel.Principal{}, err
			}
			return identitymodel.Principal{}, faults.New(authenticationCategory, codeContinuityMismatch, detailContinuityMismatch)
		}
	}
	if err := store.TouchExternalIdentity(ctx, record.ID, s.now()); err != nil {
		return identitymodel.Principal{}, err
	}
	return store.Principal(ctx, record.Principal)
}

// ResolveOwner is the owner bridge: an owner string is parsed, resolved to a
// principal in this tenant, and refused — never guessed — when it cannot be.
func (s *Service) ResolveOwner(ctx context.Context, owner string) (PrincipalID, error) {
	store, _, err := s.live()
	if err != nil {
		return PrincipalID{}, err
	}
	id, err := identitymodel.ParsePrincipalID(owner)
	if err != nil {
		return PrincipalID{}, faults.Wrap(err, authorizationCategory, codeOwnerMalformed, detailOwnerMalformed)
	}
	ctx = s.attach(ctx)
	principal, err := store.Principal(ctx, id)
	if err != nil {
		return PrincipalID{}, ownerUnresolvable(err)
	}
	if principal.Tenant != s.tenant {
		return PrincipalID{}, ownerUnresolvable(errForeignTenant)
	}
	return principal.ID, nil
}

// StartSession records one server-side session for a principal with the
// service's session budget. The record is revocable with one write and
// expiring at a recorded time: reads of truth, never token arithmetic.
func (s *Service) StartSession(ctx context.Context, principal PrincipalID, basis identitymodel.Basis, trust identitymodel.Trust) (identitymodel.Session, error) {
	store, _, err := s.live()
	if err != nil {
		return identitymodel.Session{}, err
	}
	now := s.now()
	rec := identitymodel.Session{
		ID:        identitymodel.NewSessionID(),
		Principal: principal,
		Tenant:    s.tenant,
		Basis:     basis,
		Trust:     trust,
		StartedAt: now,
		ExpiresAt: now.Add(s.settings.SessionTTL),
		Version:   1,
	}
	if err := rec.Validate(); err != nil {
		return identitymodel.Session{}, faults.Wrap(err, faults.CategoryValidation, codeInvalidSettings, detailInvalidSettings)
	}
	ctx = s.attach(ctx)
	started, err := store.StartSession(ctx, rec)
	if err != nil {
		return identitymodel.Session{}, err
	}
	s.recordEvent(ctx, store, identitymodel.SecurityEvent{
		ID:         identitymodel.NewEventID(),
		OccurredAt: now,
		Kind:       identitymodel.EventSessionStarted,
		Principal:  principal,
		Tenant:     s.tenant,
	})
	return started, nil
}

// RevokeSession revokes one session: effective from the next read, recorded
// forever. Revocation is a state change, not a deletion.
func (s *Service) RevokeSession(ctx context.Context, id SessionID) error {
	store, _, err := s.live()
	if err != nil {
		return err
	}
	ctx = s.attach(ctx)
	if err := store.RevokeSession(ctx, id, s.now()); err != nil {
		return err
	}
	return store.AppendSecurityEvent(ctx, identitymodel.SecurityEvent{
		ID:         identitymodel.NewEventID(),
		OccurredAt: s.now(),
		Kind:       identitymodel.EventSessionRevoked,
		Tenant:     s.tenant,
	})
}

// PruneSecurityEvents removes security events that occurred strictly before
// the cutoff and returns how many: the Stage 08 data lifecycle's retention
// sweep calls it under the lifecycle-manage grant, against the retention
// budget the settings carry. The caller's context must carry a
// service-principal security context — unauthenticated calls and non-service
// contexts are refused with the authorization fault before the store is
// touched — and the store runs the operation through the service's own
// attached context, so the database's walls judge the sweep like any other
// service write.
func (s *Service) PruneSecurityEvents(ctx context.Context, before time.Time) (int64, error) {
	sec, ok := FromContext(ctx)
	if !ok || sec.Kind() != identitymodel.KindService {
		return 0, faults.New(faults.CategoryAuthorization, codeDenied, detailDenied)
	}
	store, _, err := s.live()
	if err != nil {
		return 0, err
	}
	return store.PruneSecurityEvents(s.attach(ctx), before)
}

// BreakGlassContext constructs the emergency system context and records its
// construction in the security-event log — on construction, not first use,
// because emergency power is never anonymous. The caller receives a context
// carrying the break-glass identity; the database's admin role is its only
// matching shape.
func (s *Service) BreakGlassContext(ctx context.Context) (context.Context, error) {
	store, _, err := s.live()
	if err != nil {
		return nil, err
	}
	sec, err := NewSystemContext(s.tenant)
	if err != nil {
		return nil, err
	}
	stamped := s.attach(ctx)
	if err := store.AppendSecurityEvent(stamped, identitymodel.SecurityEvent{
		ID:         identitymodel.NewEventID(),
		OccurredAt: s.now(),
		Kind:       identitymodel.EventBreakGlassConstructed,
		Principal:  sec.Principal(),
		Tenant:     s.tenant,
	}); err != nil {
		return nil, err
	}
	return WithContext(ctx, sec), nil
}

// live returns the started store and keys, refusing before start.
func (s *Service) live() (identitymodel.Store, *crypt.KeySet, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.started || s.store == nil || s.keys == nil {
		return nil, nil, faults.New(faults.CategoryResource, codeStartState, detailStartState)
	}
	return s.store, s.keys, nil
}

// attach returns a context carrying the service's own security context: the
// identity service authenticates with its vault credentials and acts inside
// the platform tenant. The context was validated at construction, so the
// attach is total.
func (s *Service) attach(ctx context.Context) context.Context {
	return WithContext(ctx, s.sec)
}

// resolveKey loads one named secret from the vault scope.
func (s *Service) resolveKey(ctx context.Context, name string) (secrets.Secret, error) {
	secret, err := s.scope.Secret(name)
	if err != nil {
		return secrets.Secret{}, faults.Wrap(err, faults.CategoryConfiguration, codeKeyResolution, detailKeyResolution)
	}
	return secret, nil
}

// register creates a new principal and its external identity: the
// find-or-create half of resolution. A new external identity creates a new
// principal by default — linking is a deliberate, audited operation that no
// Stage 07 code path performs — and the principal arrives with its inhabitant
// membership in the same transaction, so a principal exists in its tenant or
// not at all.
func (s *Service) register(ctx context.Context, store identitymodel.Store, keys *crypt.KeySet, authority identitymodel.ExternalAuthority, key identitymodel.ExternalKey, index identitymodel.BlindIndex, continuity []byte) (identitymodel.Principal, error) {
	now := s.now()
	var sealed []byte
	var keyVersion int
	err := key.With(func(raw string) error {
		ciphertext, version, err := keys.Seal(crypt.ClassExternalKey, []byte(raw))
		if err != nil {
			return err
		}
		sealed, keyVersion = ciphertext, version
		return nil
	})
	if err != nil {
		return identitymodel.Principal{}, faults.Wrap(err, faults.CategoryValidation, codeKeyUnusable, detailKeyUnusable)
	}
	principal := identitymodel.Principal{
		ID:        identitymodel.NewPrincipalID(),
		Kind:      identitymodel.KindStudent,
		Tenant:    s.tenant,
		CreatedAt: now,
		UpdatedAt: now,
		Version:   1,
	}
	record := identitymodel.ExternalIdentity{
		ID:            identitymodel.NewExternalID(),
		Authority:     authority,
		Principal:     principal.ID,
		Tenant:        s.tenant,
		State:         identitymodel.StateActive,
		KeyCiphertext: sealed,
		KeyVersion:    keyVersion,
		KeyIndex:      index,
		IdentityHash:  append([]byte(nil), continuity...),
		FirstSeenAt:   now,
		LastSeenAt:    now,
		Version:       1,
	}
	if err := principal.Validate(); err != nil {
		return identitymodel.Principal{}, faults.Wrap(err, faults.CategoryValidation, codeInvalidSettings, detailInvalidSettings)
	}
	if err := record.Validate(); err != nil {
		return identitymodel.Principal{}, faults.Wrap(err, faults.CategoryValidation, codeInvalidSettings, detailInvalidSettings)
	}
	// The atomic registration: principal, inhabitant membership and first
	// external identity commit together, so a first-contact resolution can
	// never strand an unreachable principal — the two-transaction shape the
	// review round found, closed by the store contract's own method.
	created, err := store.RegisterPrincipal(ctx, principal, record)
	if err != nil {
		if errors.Is(err, identitymodel.ErrExternalIdentityExists) {
			// Two first-contact resolutions of the same external identity
			// raced; the winner registered it. Re-resolve and return the
			// registered principal: the answer is the same fact either way,
			// and a benign race is not a caller's error.
			if resolved, resolveErr := store.ResolveExternalIndex(ctx, authority, index); resolveErr == nil {
				return store.Principal(ctx, resolved.Principal)
			}
		}
		return identitymodel.Principal{}, err
	}
	// The registration is committed; the observation events are best-effort
	// with a loud log, because failing the caller now would claim a
	// registration did not happen when it did.
	s.recordEvent(ctx, store, identitymodel.SecurityEvent{
		ID:         identitymodel.NewEventID(),
		OccurredAt: now,
		Kind:       identitymodel.EventPrincipalRegistered,
		Principal:  created.ID,
		Tenant:     s.tenant,
	})
	s.recordEvent(ctx, store, identitymodel.SecurityEvent{
		ID:         identitymodel.NewEventID(),
		OccurredAt: now,
		Kind:       identitymodel.EventExternalRegistered,
		Principal:  created.ID,
		Tenant:     s.tenant,
	})
	return created, nil
}

// recordEvent appends one observation event best-effort: the state it
// observes is already committed, so a failed event write is logged loudly
// and the caller's answer stands. State-change events — suspensions,
// revocations, break-glass construction — propagate instead, because those
// events are the record of a security decision.
func (s *Service) recordEvent(ctx context.Context, store identitymodel.Store, rec identitymodel.SecurityEvent) {
	if err := store.AppendSecurityEvent(ctx, rec); err != nil {
		s.logger.Warn(ctx, "security event append failed", slog.Any("kind", string(rec.Kind)))
	}
}

// errStateForeign and errForeignTenant are internal sentinels for wrap
// paths that never escape this package with variable text.
var (
	errStateForeign  = errors.New("the record carries a state outside the fixed vocabulary")
	errForeignTenant = errors.New("the record belongs to another tenant")
)
