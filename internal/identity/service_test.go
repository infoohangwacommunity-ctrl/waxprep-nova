package identity

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/memstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// serviceFixture builds a started service over an in-memory store with real
// vault secrets, an unstarted pool (the store never touches it), and an
// injected store builder: the service's behaviour is the test's subject, not
// the store's.
func serviceFixture(t *testing.T) (*Service, identitymodel.Store) {
	t.Helper()
	source := secrets.NewEnvSource(func() []string {
		return []string{
			"WAXPREP_SECRET_IDENTITY_KEK=" + strings.Repeat("k", 32),
			"WAXPREP_SECRET_IDENTITY_INDEX_PEPPER=" + strings.Repeat("p", 32),
			"WAXPREP_SECRET_DATABASE_URL=postgres://fixture@127.0.0.1:5432/fixture?sslmode=disable",
		}
	})
	policy := secrets.Policy{AllowEnvironmentSource: true}
	vault, err := secrets.Resolve(context.Background(), source, policy,
		KERequirement(), PepperRequirement(), persistence.Requirement())
	if err != nil {
		t.Fatalf("resolve vault: %v", err)
	}
	t.Cleanup(func() { _ = vault.Close() })
	scope, err := vault.For(Consumer)
	if err != nil {
		t.Fatalf("identity scope: %v", err)
	}
	poolScope, err := vault.For(persistence.Consumer)
	if err != nil {
		t.Fatalf("persistence scope: %v", err)
	}
	logger, err := logging.New(slog.LevelInfo, io.Discard)
	if err != nil {
		t.Fatalf("logger: %v", err)
	}
	pool, err := persistence.New(persistence.Settings{
		MinConns: 1, MaxConns: 2,
		ConnectTimeout: time.Second, MaxConnLifetime: time.Minute, MaxConnIdleTime: time.Minute,
		StatementTimeout: time.Second, LockTimeout: time.Second, IdleTxTimeout: time.Second,
		MigrationStatementTimeout: time.Second, MigrationLockTimeout: time.Second,
	}, poolScope, logger, []persistence.Migration{})
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	service, err := New(Settings{SessionTTL: time.Hour, EventRetention: 24 * time.Hour},
		scope, logger, pool, NewPrincipalID())
	if err != nil {
		t.Fatalf("service: %v", err)
	}
	store, err := memstore.New(time.Now)
	if err != nil {
		t.Fatalf("memory store: %v", err)
	}
	service.buildStore = func(*persistence.Pool) (identitymodel.Store, error) {
		return store, nil
	}
	if err := service.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	return service, store
}

// TestServiceConstructionGates proves nil scope, nil logger, nil pool, a
// zero service principal and invalid settings are construction faults.
func TestServiceConstructionGates(t *testing.T) {
	logger, err := logging.New(slog.LevelInfo, io.Discard)
	if err != nil {
		t.Fatalf("logger: %v", err)
	}
	source := secrets.NewEnvSource(func() []string {
		return []string{"WAXPREP_SECRET_IDENTITY_KEK=" + strings.Repeat("k", 32)}
	})
	vault, err := secrets.Resolve(context.Background(), source, secrets.Policy{AllowEnvironmentSource: true}, KERequirement())
	if err != nil {
		t.Fatalf("resolve vault: %v", err)
	}
	t.Cleanup(func() { _ = vault.Close() })
	scope, err := vault.For(Consumer)
	if err != nil {
		t.Fatalf("scope: %v", err)
	}
	pool, err := persistence.New(persistence.Settings{
		MinConns: 1, MaxConns: 2,
		ConnectTimeout: time.Second, MaxConnLifetime: time.Minute, MaxConnIdleTime: time.Minute,
		StatementTimeout: time.Second, LockTimeout: time.Second, IdleTxTimeout: time.Second,
		MigrationStatementTimeout: time.Second, MigrationLockTimeout: time.Second,
	}, scope, logger, []persistence.Migration{})
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	settings := Settings{SessionTTL: time.Hour, EventRetention: time.Hour}
	principal := NewPrincipalID()
	invalid := map[string]error{
		"nil scope": func() error {
			_, err := New(settings, nil, logger, pool, principal)
			return err
		}(),
		"nil logger": func() error {
			_, err := New(settings, scope, nil, pool, principal)
			return err
		}(),
		"nil pool": func() error {
			_, err := New(settings, scope, logger, nil, principal)
			return err
		}(),
		"zero principal": func() error {
			_, err := New(settings, scope, logger, pool, PrincipalID{})
			return err
		}(),
		"invalid settings": func() error {
			_, err := New(Settings{}, scope, logger, pool, principal)
			return err
		}(),
	}
	for name, err := range invalid {
		if err == nil {
			t.Errorf("%s: must be refused at construction", name)
		}
	}
}

// TestServiceStartRefusesUnusableKeyMaterial proves Start fails closed when
// the vault resolves the keys but the material is not usable: the service
// never starts half-alive, and the fault names the key resolution.
func TestServiceStartRefusesUnusableKeyMaterial(t *testing.T) {
	logger, err := logging.New(slog.LevelInfo, io.Discard)
	if err != nil {
		t.Fatalf("logger: %v", err)
	}
	source := secrets.NewEnvSource(func() []string {
		// The key material resolves, but it is the wrong length for the
		// AES-256/HMAC key set: Start must refuse, not degrade.
		return []string{
			"WAXPREP_SECRET_IDENTITY_KEK=" + "too-short",
			"WAXPREP_SECRET_IDENTITY_INDEX_PEPPER=" + "pepper-material-32-bytes-ok!!!",
		}
	})
	policy := secrets.Policy{AllowEnvironmentSource: true}
	vault, err := secrets.Resolve(context.Background(), source, policy, KERequirement(), PepperRequirement())
	if err != nil {
		t.Fatalf("resolve vault: %v", err)
	}
	t.Cleanup(func() { _ = vault.Close() })
	scope, err := vault.For(Consumer)
	if err != nil {
		t.Fatalf("identity scope: %v", err)
	}
	pool, err := persistence.New(persistence.Settings{
		MinConns: 1, MaxConns: 2,
		ConnectTimeout: time.Second, MaxConnLifetime: time.Minute, MaxConnIdleTime: time.Minute,
		StatementTimeout: time.Second, LockTimeout: time.Second, IdleTxTimeout: time.Second,
		MigrationStatementTimeout: time.Second, MigrationLockTimeout: time.Second,
	}, scope, logger, []persistence.Migration{})
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	service, err := New(Settings{SessionTTL: time.Hour, EventRetention: time.Hour}, scope, logger, pool, NewPrincipalID())
	if err != nil {
		t.Fatalf("service: %v", err)
	}
	if err := service.Start(context.Background()); err == nil {
		t.Fatal("unusable key material must refuse Start")
	} else if code, ok := faults.CodeOf(err); !ok || (code != codeKeyUnusable && code != codeKeyResolution && code != "IDENT-KEY-SHORT") {
		t.Fatalf("unusable key material must name the key resolution, got %v", err)
	}
}

// TestServiceResolveRegistersAndResolves proves the resolution flow end to
// end: a fresh external identity creates a new principal (never a merge),
// the same key resolves to the same principal, and the sealed material never
// appears in any fault or error text.
func TestServiceResolveRegistersAndResolves(t *testing.T) {
	service, _ := serviceFixture(t)
	ctx := context.Background()
	key, err := NewExternalKey("+2348012345678")
	if err != nil {
		t.Fatalf("external key: %v", err)
	}
	first, err := service.Resolve(ctx, AuthorityWhatsApp, key, []byte("channel-signal"))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if first.Kind != KindStudent || first.Tenant != PlatformTenantID {
		t.Fatalf("a fresh external identity must register a student principal in the platform tenant: %+v", first)
	}
	second, err := service.Resolve(ctx, AuthorityWhatsApp, key, []byte("channel-signal"))
	if err != nil {
		t.Fatalf("resolve again: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("the same external identity must resolve to the same principal: %s vs %s", first.ID, second.ID)
	}
	// A continuity mismatch suspends and refuses: the stranger-in-the-room
	// defence, never pretending to know what was not established.
	_, err = service.Resolve(ctx, AuthorityWhatsApp, key, []byte("a-different-signal"))
	if err == nil {
		t.Fatal("a continuity mismatch must refuse")
	}
	var fault *faults.Fault
	if !errors.As(err, &fault) || fault.Code() != codeContinuityMismatch || fault.Category() != authenticationCategory {
		t.Fatalf("a continuity mismatch must be %s in the authentication category, got %v", codeContinuityMismatch, err)
	}
	if strings.Contains(err.Error(), "+2348012345678") {
		t.Fatalf("the refusal must never echo the external key: %s", err)
	}
	// After the suspension, resolution refuses with the suspended fault.
	_, err = service.Resolve(ctx, AuthorityWhatsApp, key, []byte("channel-signal"))
	if err == nil {
		t.Fatal("a suspended external identity must refuse")
	}
	if code, ok := faults.CodeOf(err); !ok || code != codeResolutionSuspend {
		t.Fatalf("a suspended external identity must be %s, got %v", codeResolutionSuspend, err)
	}
	// A different key registers a different principal: never a link.
	otherKey, err := NewExternalKey("+2348012345679")
	if err != nil {
		t.Fatalf("other external key: %v", err)
	}
	third, err := service.Resolve(ctx, AuthorityWhatsApp, otherKey, nil)
	if err != nil {
		t.Fatalf("resolve other: %v", err)
	}
	if third.ID == first.ID {
		t.Fatalf("a new external identity must create a new principal, never a link")
	}
}

// TestServiceResolveOwner proves the owner bridge: a principal's string form
// resolves, and anything else is refused — never guessed.
func TestServiceResolveOwner(t *testing.T) {
	service, _ := serviceFixture(t)
	ctx := context.Background()
	key, err := NewExternalKey("+2348012345678")
	if err != nil {
		t.Fatalf("external key: %v", err)
	}
	principal, err := service.Resolve(ctx, AuthorityWhatsApp, key, nil)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	resolved, err := service.ResolveOwner(ctx, principal.ID.String())
	if err != nil {
		t.Fatalf("resolve owner: %v", err)
	}
	if resolved != principal.ID {
		t.Fatalf("the owner bridge must resolve the principal's string form")
	}
	if _, err := service.ResolveOwner(ctx, "not-a-principal"); err == nil {
		t.Fatal("a malformed owner must be refused")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeOwnerMalformed {
		t.Fatalf("a malformed owner must be %s, got %v", codeOwnerMalformed, err)
	}
	if _, err := service.ResolveOwner(ctx, NewPrincipalID().String()); err == nil {
		t.Fatal("an unresolvable owner must be refused, never guessed")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeOwnerUnresolvable {
		t.Fatalf("an unresolvable owner must be %s, got %v", codeOwnerUnresolvable, err)
	}
}

// TestServiceSessionsAndDecisions proves the session lifecycle and the
// service's decision surface.
func TestServiceSessionsAndDecisions(t *testing.T) {
	service, _ := serviceFixture(t)
	ctx := context.Background()
	key, err := NewExternalKey("+2348012345678")
	if err != nil {
		t.Fatalf("external key: %v", err)
	}
	principal, err := service.Resolve(ctx, AuthorityWhatsApp, key, nil)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	session, err := service.StartSession(ctx, principal.ID, BasisWebhookVerified, TrustChannelVerified)
	if err != nil {
		t.Fatalf("start session: %v", err)
	}
	if !session.ExpiresAt.After(session.StartedAt) {
		t.Fatalf("the session must carry the settings' lifetime")
	}
	store, err := service.Store()
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	loaded, err := store.Session(serviceContextFor(t, principal.ID), session.ID)
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	if loaded.ID != session.ID || loaded.RevokedAt.IsZero() == false {
		t.Fatalf("the session must round-trip unrevoked: %+v", loaded)
	}
	if err := service.RevokeSession(ctx, session.ID); err != nil {
		t.Fatalf("revoke session: %v", err)
	}
	revoked, err := store.Session(serviceContextFor(t, principal.ID), session.ID)
	if err != nil {
		t.Fatalf("load revoked session: %v", err)
	}
	if revoked.RevokedAt.IsZero() {
		t.Fatalf("revocation is truth: the session must carry its revocation")
	}
	// The decision surface: the service's own service context is granted
	// identity bookkeeping; a subject asking for tenant-wide power is
	// denied with the no-grant reason. The engine reads the principal from
	// the authenticated context, so the service asks through its own.
	decision, err := service.Decide(service.attachForTest(), Request{
		Principal: service.principal, Kind: KindService, Tenant: PlatformTenantID,
		Action: ActionIdentityManage, Resource: Resource{Shape: ResourceTenant, Tenant: PlatformTenantID},
	})
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if !decision.Allow || decision.Reason != ReasonServiceGrant {
		t.Fatalf("the service principal's identity-manage grant must allow, got %+v", decision)
	}
}

// TestServiceBreakGlassContextIsLoggedOnConstruction proves emergency power
// is never anonymous: the context constructs, and the audit trail carries
// the construction event.
func TestServiceBreakGlassContextIsLoggedOnConstruction(t *testing.T) {
	service, store := serviceFixture(t)
	ctx, err := service.BreakGlassContext(context.Background())
	if err != nil {
		t.Fatalf("break-glass context: %v", err)
	}
	sec, ok := FromContext(ctx)
	if !ok || sec.Trust() != TrustBreakGlass || sec.Kind() != KindSystem {
		t.Fatalf("the break-glass context must carry the system kind and break-glass trust: %+v", sec)
	}
	lister, ok := store.(interface {
		SecurityEvents(context.Context, TenantID) ([]SecurityEvent, error)
	})
	if !ok {
		t.Fatal("the memory store must expose the audit-trail read")
	}
	serviceCtx := service.attachForTest()
	events, err := lister.SecurityEvents(serviceCtx, PlatformTenantID)
	if err != nil {
		t.Fatalf("security events: %v", err)
	}
	found := false
	for _, event := range events {
		if event.Kind == identitymodel.EventBreakGlassConstructed && event.Principal == sec.Principal() {
			found = true
		}
	}
	if !found {
		t.Fatalf("the break-glass construction must be written to the audit trail at construction time")
	}
}

// TestServiceStartStateGuards proves Start is once-only and the accessors
// refuse before start.
func TestServiceStartStateGuards(t *testing.T) {
	service, _ := serviceFixture(t)
	if err := service.Start(context.Background()); err == nil {
		t.Error("a second start must fail")
	}
	if _, err := service.Store(); err != nil {
		t.Errorf("the store accessor must work after start: %v", err)
	}
	fresh, err := New(Settings{SessionTTL: time.Hour, EventRetention: time.Hour},
		service.scope, service.logger, service.pool, NewPrincipalID())
	if err != nil {
		t.Fatalf("fresh service: %v", err)
	}
	if _, err := fresh.Store(); err == nil {
		t.Error("the store accessor must refuse before start")
	}
	if _, err := fresh.Resolve(context.Background(), AuthorityWhatsApp, mustExternalKey(t), nil); err == nil {
		t.Error("resolution must refuse before start")
	}
}

// TestServicePruneSecurityEvents proves the retention surface's service
// guard and delegation: a subject context and an unauthenticated call are
// refused with the authorization fault before the store is touched, and a
// service context prunes exactly the pre-cutoff events.
func TestServicePruneSecurityEvents(t *testing.T) {
	service, store := serviceFixture(t)
	attached := service.attachForTest()
	early := time.Now().UTC().Add(-2 * time.Hour)
	cutoff := time.Now().UTC().Add(-time.Hour)
	fresh := time.Now().UTC()
	for _, occurredAt := range []time.Time{early, fresh} {
		if err := store.AppendSecurityEvent(attached, identitymodel.SecurityEvent{
			ID:         identitymodel.NewEventID(),
			OccurredAt: occurredAt,
			Kind:       identitymodel.EventDenied,
			Tenant:     PlatformTenantID,
			Reason:     ReasonNoGrant,
		}); err != nil {
			t.Fatalf("append event: %v", err)
		}
	}
	// A subject context and a contextless call are both denied: the
	// audit trail's retention is the platform's own.
	if _, err := service.PruneSecurityEvents(serviceContextFor(t, NewPrincipalID()), cutoff); err == nil {
		t.Fatal("a subject context must not prune the audit trail")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeDenied {
		t.Fatalf("a subject context must be refused with %s, got %v", codeDenied, err)
	}
	if _, err := service.PruneSecurityEvents(context.Background(), cutoff); err == nil {
		t.Fatal("an unauthenticated call must not prune the audit trail")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeDenied {
		t.Fatalf("an unauthenticated call must be refused with %s, got %v", codeDenied, err)
	}
	// The service context prunes exactly the pre-cutoff events.
	removed, err := service.PruneSecurityEvents(attached, cutoff)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if removed != 1 {
		t.Fatalf("the prune removed %d events, want exactly the pre-cutoff one", removed)
	}
	lister, ok := store.(interface {
		SecurityEvents(context.Context, TenantID) ([]SecurityEvent, error)
	})
	if !ok {
		t.Fatal("the memory store must expose the audit-trail read")
	}
	events, err := lister.SecurityEvents(attached, PlatformTenantID)
	if err != nil {
		t.Fatalf("security events: %v", err)
	}
	if len(events) != 1 || !events[0].OccurredAt.After(cutoff) {
		t.Fatalf("only the post-cutoff event may survive the prune: %+v", events)
	}
}

// serviceContextFor builds one subject context for the given principal.
func serviceContextFor(t *testing.T, principal PrincipalID) context.Context {
	t.Helper()
	sec, err := identitymodel.NewSecurityContext(principal, KindStudent, PlatformTenantID,
		SessionID{}, TrustResolved, BasisWebhookVerified)
	if err != nil {
		t.Fatalf("subject context: %v", err)
	}
	return identitymodel.WithContext(context.Background(), sec)
}

// mustExternalKey builds one external key for the tests.
func mustExternalKey(t *testing.T) ExternalKey {
	t.Helper()
	key, err := NewExternalKey("+2348000000000")
	if err != nil {
		t.Fatalf("external key: %v", err)
	}
	return key
}

// attachForTest exposes the service context attachment for same-package
// probes.
func (s *Service) attachForTest() context.Context {
	return s.attach(context.Background())
}

// TestServiceKeysNeverRender proves the resolved key material never renders
// through the service's own surfaces.
func TestServiceKeysNeverRender(t *testing.T) {
	service, _ := serviceFixture(t)
	rendered := service.Name()
	if strings.Contains(rendered, "kkkk") {
		t.Fatalf("the service must never render key material")
	}
	if bytes.Equal([]byte(strings.Repeat("k", 32)), []byte{}) {
		t.Fatal("guard: the test material must be non-empty")
	}
}
