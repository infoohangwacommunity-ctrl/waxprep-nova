// The objectstore service's own tests: every test runs against its own fresh
// database, provisioned for a dedicated non-superuser application role — the
// RLS-proof shape, because superusers bypass row-level security
// unconditionally and a pool connected as one would prove nothing about the
// walls. The suite proves the component lifecycle (construction gates, key
// resolution, readiness, idempotent stop), the version append path with its
// correction coupling and immutability, the per-object version quota, and
// the integrity passes (the audit pass that quarantines corrupted bytes, the
// reconciliation pass that reaps expired staging bytes through the one
// destructive call the discipline sanctions). The two-phase transfer
// protocol's tests live in transfers_test.go over the same fixture, and the
// presign authority's unit tests live in token_test.go.

package objectstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	otelmetric "go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/memprovider"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/pgstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/memstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// testKindSlug is the suite's registered kind: the registry's dot grammar
// accepts it, no kind-level size ceiling exists, and no media family is
// constrained — the permissive shape the protocol tests build on, with the
// wall variants registering their own kinds.
const testKindSlug = objectmodel.KindSlug("test.document")

// The test database service's connection facts, mirroring the pgstore suite's
// shape: CI provisions the same service through the workflow definition.
const (
	testDSNDefault   = "postgres://waxprep@127.0.0.1:5432/postgres?sslmode=disable"
	testDSNEnvName   = "WAXPREP_TEST_DATABASE_URL"
	testRolePassword = "waxprep"
	testMeterName    = "waxprep/objectstore-tests"
)

// objectstoreSelfPackage is this package's own import path: the governed
// reveal allow list carries it, and the access the reveal-path test builds
// admits exactly this identity, verified from the call stack the way the
// provenance boundary verifies every reveal.
const objectstoreSelfPackage = "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"

// testKEKMaterial is the fixed test key-encryption-key material: exactly the
// 32 bytes the AES-256/HMAC key set requires, never a production secret.
func testKEKMaterial() []byte { return []byte(strings.Repeat("k", 32)) }

// dbCounter keeps every test on its own database, so package tests can run
// in parallel without colliding.
var dbCounter atomic.Int64

// databaseDSN reads the test database service connection URL.
func databaseDSN(tb testing.TB) string {
	tb.Helper()
	dsn := os.Getenv(testDSNEnvName)
	if dsn == "" {
		dsn = testDSNDefault
	}
	return dsn
}

// createTestDatabase provisions one empty database for the test, owned by a
// dedicated non-superuser application role, and returns the role's
// connection URL — the pgstore suite's shape, for the same reason: the role
// is the point, because superusers bypass row-level security unconditionally.
func createTestDatabase(tb testing.TB) string {
	tb.Helper()
	base := databaseDSN(tb)
	cfg, err := pgx.ParseConfig(base)
	if err != nil {
		tb.Fatalf("parse test dsn: %v", err)
	}
	adminDatabase := cfg.Database
	if adminDatabase == "" {
		adminDatabase = "postgres"
	}
	name := fmt.Sprintf("waxprep_test_objectstore_service_%d", dbCounter.Add(1))
	role := name + "_app"
	admin, err := pgx.ConnectConfig(context.Background(), withDatabase(cfg, adminDatabase))
	if err != nil {
		tb.Fatalf("connect admin: %v", err)
	}
	tb.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = admin.Exec(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", name))
		_, _ = admin.Exec(ctx, fmt.Sprintf("DROP ROLE IF EXISTS %s", role))
		_ = admin.Close(ctx)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := admin.Exec(ctx, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s'", role, testRolePassword)); err != nil {
		tb.Fatalf("create role: %v", err)
	}
	if _, err := admin.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s OWNER %s", name, role)); err != nil {
		tb.Fatalf("create database: %v", err)
	}
	parsed, err := url.Parse(base)
	if err != nil {
		tb.Fatalf("parse base url: %v", err)
	}
	parsed.User = url.UserPassword(role, testRolePassword)
	parsed.Path = name
	return parsed.String()
}

// withDatabase copies the parsed config with a different database name.
func withDatabase(cfg *pgx.ConnConfig, database string) *pgx.ConnConfig {
	copied := cfg.Copy()
	copied.Database = database
	return copied
}

// testScopes resolves one vault carrying both consumers' requirements — the
// objectstore's key-encryption-key and the pool's connection URL — and
// returns the pool's and the service's scopes, so both consume their
// credentials the way production does: through the vault, never the
// environment.
func testScopes(tb testing.TB, dsn string) (poolScope, serviceScope *secrets.Scope) {
	tb.Helper()
	source := secrets.NewEnvSource(func() []string {
		return []string{
			"WAXPREP_SECRET_OBJECTSTORE_KEK=" + string(testKEKMaterial()),
			"WAXPREP_SECRET_DATABASE_URL=" + dsn,
		}
	})
	policy := secrets.Policy{AllowEnvironmentSource: true}
	vault, err := secrets.Resolve(context.Background(), source, policy, KERequirement(), persistence.Requirement())
	if err != nil {
		tb.Fatalf("resolve vault: %v", err)
	}
	tb.Cleanup(func() { _ = vault.Close() })
	poolScope, err = vault.For(persistence.Consumer)
	if err != nil {
		tb.Fatalf("persistence scope: %v", err)
	}
	serviceScope, err = vault.For(Consumer)
	if err != nil {
		tb.Fatalf("objectstore scope: %v", err)
	}
	return poolScope, serviceScope
}

// poolSettings are pool settings tuned for tests: small, fast and bounded.
func poolSettings() persistence.Settings {
	return persistence.Settings{
		MinConns:                  1,
		MaxConns:                  4,
		ConnectTimeout:            3 * time.Second,
		MaxConnLifetime:           30 * time.Minute,
		MaxConnIdleTime:           5 * time.Minute,
		StatementTimeout:          10 * time.Second,
		LockTimeout:               10 * time.Second,
		IdleTxTimeout:             30 * time.Second,
		MigrationStatementTimeout: 30 * time.Second,
		MigrationLockTimeout:      10 * time.Second,
	}
}

// migrationHistoryFloor is the placeholder first step the test pools prepend:
// the global version sequence must ascend from one, and the objectstore steps
// begin at thirteen because jobs, the scheduler and identity hold one through
// twelve in production.
var migrationHistoryFloor = persistence.Migration{
	Version:       1,
	Name:          "objectstore-service-tests-floor",
	Owner:         "internal/objectstore-tests",
	SQL:           "SELECT 1",
	Compatibility: persistence.CompatibilityCompatible,
}

// testLogger builds the shared logger writing to the test's discard stream.
func testLogger(tb testing.TB) *logging.Logger {
	tb.Helper()
	logger, err := logging.New(slog.LevelInfo, io.Discard)
	if err != nil {
		tb.Fatalf("logger: %v", err)
	}
	return logger
}

// newTestPool constructs a started pool over a fresh database with the floor
// migration and the objectstore's schema steps applied.
func newTestPool(tb testing.TB, scope *secrets.Scope) *persistence.Pool {
	tb.Helper()
	migrations := append([]persistence.Migration{migrationHistoryFloor}, Migrations()...)
	pool, err := persistence.New(poolSettings(), scope, testLogger(tb), migrations)
	if err != nil {
		tb.Fatalf("new pool: %v", err)
	}
	if err := pool.Start(context.Background()); err != nil {
		tb.Fatalf("start pool: %v", err)
	}
	tb.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := pool.Stop(ctx); err != nil {
			tb.Errorf("stop pool: %v", err)
		}
	})
	return pool
}

// mutableClock is the suite's injectable clock: the service, the metadata
// store and the presign authority all judge time by it, so the expiry and
// sweep tests advance one clock instead of waiting one window.
type mutableClock struct {
	mu sync.Mutex
	at time.Time
}

// newMutableClock freezes the clock at one deterministic reference time.
func newMutableClock() *mutableClock {
	return &mutableClock{at: time.Date(2026, 2, 20, 12, 0, 0, 0, time.UTC)}
}

// Now returns the clock's current reading.
func (c *mutableClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

// advance moves the clock forward by one duration.
func (c *mutableClock) advance(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}

// recordingDecider is the suite's authorization stand-in: it records every
// request the service asks and answers from one injected policy, so each
// test proves the service asks the identity engine the right question —
// the engine's own behaviour is the identity suite's tested surface.
type recordingDecider struct {
	mu     sync.Mutex
	asked  []identity.Request
	policy func(identity.Request) identity.Decision
}

// Decide records the request and answers from the policy; a decider without
// a policy is a broken test, never a silent allow.
func (d *recordingDecider) Decide(_ context.Context, req identity.Request) (identity.Decision, error) {
	d.mu.Lock()
	d.asked = append(d.asked, req)
	policy := d.policy
	d.mu.Unlock()
	if policy == nil {
		return identity.Decision{}, faults.New(faults.CategoryInternal, codeDenied, "the test decider carries no policy")
	}
	return policy(req), nil
}

// requests returns a copy of every request the service asked so far.
func (d *recordingDecider) requests() []identity.Request {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]identity.Request(nil), d.asked...)
}

// denyAllAnswered installs a policy that denies everything, for the deny-path
// probes.
func (d *recordingDecider) denyAllAnswered() {
	d.mu.Lock()
	d.policy = func(identity.Request) identity.Decision {
		return identity.Decision{Allow: false, Reason: identity.ReasonNoGrant}
	}
	d.mu.Unlock()
}

// requireAsked proves the service asked one exact request: the recorded
// requests must contain the wanted one, with every field compared.
func (d *recordingDecider) requireAsked(tb testing.TB, want identity.Request) {
	tb.Helper()
	for _, req := range d.requests() {
		if req == want {
			return
		}
	}
	tb.Fatalf("the service never asked %v; the recorded requests are %+v", want, d.requests())
}

// ownerRuleOrServiceGrant mirrors the identity engine's structural owner rule
// plus the service-grant stand-in the composition root would install: a
// principal may act on the records they own, and a service principal holds
// the tenant's object-management grant. Every other shape denies.
func ownerRuleOrServiceGrant(req identity.Request) identity.Decision {
	if req.Resource.Owner == req.Principal && req.Resource.Shape == identity.ResourceOwnerClass {
		return identity.Decision{Allow: true, Reason: identity.ReasonOwnerRule}
	}
	if req.Kind == identity.KindService && req.Resource.Tenant == req.Tenant {
		return identity.Decision{Allow: true, Reason: identity.ReasonServiceGrant}
	}
	return identity.Decision{Allow: false, Reason: identity.ReasonNoGrant}
}

// countingProvider wraps one provider and counts the calls the multipart
// assembly and the destructive-call discipline make, so the tests can prove
// the assembler's part traffic and the reaper's exact call count. The memory
// driver it wraps implements no presigning capability, and neither does the
// wrapper: promotion through the interface stays honest.
type countingProvider struct {
	objectmodel.Provider
	uploadParts      atomic.Int64
	destructiveReaps atomic.Int64
}

// UploadPart counts one landed part before delegating.
func (p *countingProvider) UploadPart(ctx context.Context, upload objectmodel.MultipartHandle, number int32, body io.Reader, size int64) (objectmodel.PartDescriptor, error) {
	p.uploadParts.Add(1)
	return p.Provider.UploadPart(ctx, upload, number, body, size)
}

// DeleteIfUnreferenced counts one destructive call before delegating.
func (p *countingProvider) DeleteIfUnreferenced(ctx context.Context, key string) error {
	p.destructiveReaps.Add(1)
	return p.Provider.DeleteIfUnreferenced(ctx, key)
}

// serviceFixture carries one constructed service and its collaborators: the
// injected metadata store, the counting provider wrapper, the pool, the
// mutable clock, the recording decider, the service context the
// service-scope operations run under, and the student principal the uploaded
// documents belong to.
type serviceFixture struct {
	service    *Service
	store      objectmodel.Store
	provider   *countingProvider
	pool       *persistence.Pool
	clock      *mutableClock
	decider    *recordingDecider
	serviceSec identity.SecurityContext
	student    identity.PrincipalID
}

// serviceCtx returns the fixture's service-scope context: the service
// principal in the platform tenant, with the row-level security stamp
// attached.
func (f *serviceFixture) serviceCtx() context.Context {
	return identity.WithContext(context.Background(), f.serviceSec)
}

// studentContext returns one subject-scope context for the given principal
// in the platform tenant.
func studentContext(tb testing.TB, principal identity.PrincipalID) identity.SecurityContext {
	tb.Helper()
	sec, err := identity.NewRehydratedContext(principal, identity.PlatformTenantID)
	if err != nil {
		tb.Fatalf("student context: %v", err)
	}
	return sec
}

// testSettings are the suite's base settings: the memory provider, a one
// mebibyte global ceiling, a 512 KiB multipart threshold split into 256 KiB
// parts, a one-minute presign ceiling, a one-hour staging window and quotas
// with generous headroom.
func testSettings() Settings {
	return Settings{
		Provider:               ProviderMemory,
		MaxObjectBytes:         1 << 20,
		MultipartThresholdByte: 512 * 1024,
		MultipartPartBytes:     256 * 1024,
		PresignTTL:             time.Minute,
		StagingTTL:             time.Hour,
		Quotas: QuotaSettings{
			MaxBytes:             10 << 20,
			MaxObjects:           100,
			MaxVersionsPerObject: 10,
		},
		AuditSampleRate: 1,
	}
}

// newConfiguredService builds one started service over the injected
// collaborators: a fresh per-test database pool, the metadata store the
// variant names (the memory store for the fast path, the PostgreSQL store
// over the same pool for the integration variants), the counting memory
// provider and the mutable clock. The suite's kind is registered through the
// store the way the owning stage's authorization-gated registration would.
func newConfiguredService(tb testing.TB, settings Settings, overPostgreSQL bool) *serviceFixture {
	tb.Helper()
	poolScope, serviceScope := testScopes(tb, createTestDatabase(tb))
	pool := newTestPool(tb, poolScope)
	clock := newMutableClock()
	decider := &recordingDecider{policy: ownerRuleOrServiceGrant}
	service, err := New(settings, serviceScope, testLogger(tb), pool, decider,
		metricnoop.NewMeterProvider().Meter(testMeterName), clock.Now)
	if err != nil {
		tb.Fatalf("construct service: %v", err)
	}
	provider := &countingProvider{Provider: memprovider.New()}
	service.buildProvider = func() (objectmodel.Provider, error) { return provider, nil }
	var store objectmodel.Store
	if overPostgreSQL {
		pgStore, err := pgstore.New(pool)
		if err != nil {
			tb.Fatalf("construct postgres store: %v", err)
		}
		store = pgStore
		service.buildStore = func(*persistence.Pool) (objectmodel.Store, error) { return pgStore, nil }
	} else {
		mem := memstore.New(clock.Now)
		store = mem
		service.buildStore = func(*persistence.Pool) (objectmodel.Store, error) { return mem, nil }
	}
	serviceSec, err := identity.NewServiceContext(identity.NewPrincipalID(), identity.PlatformTenantID)
	if err != nil {
		tb.Fatalf("service context: %v", err)
	}
	if err := service.Start(context.Background()); err != nil {
		tb.Fatalf("start service: %v", err)
	}
	fixture := &serviceFixture{
		service:    service,
		store:      store,
		provider:   provider,
		pool:       pool,
		clock:      clock,
		decider:    decider,
		serviceSec: serviceSec,
		student:    identity.NewPrincipalID(),
	}
	fixture.registerKind(tb, testKindSlug, 0, nil)
	return fixture
}

// newConfiguredServiceWithProvider builds the fixture over an injected
// provider double — the tier and repair tests' construction seam.
func newConfiguredServiceWithProvider(tb testing.TB, overPostgreSQL bool, provider objectmodel.Provider) (*serviceFixture, objectmodel.Provider) {
	tb.Helper()
	poolScope, serviceScope := testScopes(tb, createTestDatabase(tb))
	pool := newTestPool(tb, poolScope)
	clock := newMutableClock()
	decider := &recordingDecider{policy: ownerRuleOrServiceGrant}
	service, err := New(testSettings(), serviceScope, testLogger(tb), pool, decider,
		metricnoop.NewMeterProvider().Meter(testMeterName), clock.Now)
	if err != nil {
		tb.Fatalf("construct service: %v", err)
	}
	service.buildProvider = func() (objectmodel.Provider, error) { return provider, nil }
	var store objectmodel.Store
	if overPostgreSQL {
		pgStore, err := pgstore.New(pool)
		if err != nil {
			tb.Fatalf("construct postgres store: %v", err)
		}
		store = pgStore
		service.buildStore = func(*persistence.Pool) (objectmodel.Store, error) { return pgStore, nil }
	} else {
		mem := memstore.New(clock.Now)
		store = mem
		service.buildStore = func(*persistence.Pool) (objectmodel.Store, error) { return mem, nil }
	}
	serviceSec, err := identity.NewServiceContext(identity.NewPrincipalID(), identity.PlatformTenantID)
	if err != nil {
		tb.Fatalf("service context: %v", err)
	}
	if err := service.Start(context.Background()); err != nil {
		tb.Fatalf("start service: %v", err)
	}
	fixture := &serviceFixture{
		service: service, store: store, provider: &countingProvider{Provider: provider}, pool: pool,
		clock: clock, decider: decider, serviceSec: serviceSec,
		student: identity.NewPrincipalID(),
	}
	fixture.registerKind(tb, testKindSlug, 0, nil)
	return fixture, provider
}

// newTestService builds the fast-path fixture: the memory metadata store
// over the base settings.
func newTestService(tb testing.TB) *serviceFixture {
	tb.Helper()
	return newConfiguredService(tb, testSettings(), false)
}

// newPostgresTestService builds the integration fixture: the PostgreSQL
// metadata store over the same per-test pool, for the variants of the key
// protocol tests.
func newPostgresTestService(tb testing.TB) *serviceFixture {
	tb.Helper()
	return newConfiguredService(tb, testSettings(), true)
}

// registerKind registers one kind row through the store: the blank check's
// own mechanism, the way the owning stage's registration flow would.
func (f *serviceFixture) registerKind(tb testing.TB, slug objectmodel.KindSlug, maxSize int64, families []objectmodel.MediaFamily) {
	tb.Helper()
	kind := objectmodel.KindRecord{
		ID:             objectmodel.NewKindID(),
		Kind:           slug,
		MaxSizeBytes:   maxSize,
		MediaFamilies:  families,
		RetentionClass: objectmodel.ClassStandard,
		State:          objectmodel.KindActive,
		CreatedBy:      f.serviceSec.Principal(),
		CreatedAt:      f.clock.Now(),
		UpdatedAt:      f.clock.Now(),
	}
	if err := f.pool.WithRunnerTx(f.serviceCtx(), func(ctx context.Context, r persistence.Runner) error {
		_, err := f.store.RegisterKind(ctx, r, kind)
		return err
	}); err != nil {
		tb.Fatalf("register kind %s: %v", slug, err)
	}
}

// deprecateKind flips one registered kind to the deprecated state, which
// refuses new writes and leaves existing objects untouched.
func (f *serviceFixture) deprecateKind(tb testing.TB, slug objectmodel.KindSlug) {
	tb.Helper()
	if err := f.pool.WithRunnerTx(f.serviceCtx(), func(ctx context.Context, r persistence.Runner) error {
		return f.store.SetKindState(ctx, r, slug, objectmodel.KindDeprecated, f.clock.Now())
	}); err != nil {
		tb.Fatalf("deprecate kind %s: %v", slug, err)
	}
}

// contentHash derives one blob's content address from its plaintext.
func contentHash(content []byte) objectmodel.ContentHash {
	sum := sha256.Sum256(content)
	return objectmodel.ContentHash(sum)
}

// uploadObject performs one complete small upload — open, stream, commit —
// and fails the test unless every step succeeds. The mutate hook adjusts the
// open request (a pinned hash, an existing object, a different kind) before
// the session opens.
func (f *serviceFixture) uploadObject(tb testing.TB, content []byte, mutate func(*OpenUploadRequest)) (UploadSession, ObjectRef) {
	tb.Helper()
	session := f.openSession(tb, content, mutate)
	ref, err := f.service.Transfers().CommitUpload(f.serviceCtx(), session.ID, CommitOptions{})
	if err != nil {
		tb.Fatalf("commit upload: %v", err)
	}
	return session, ref
}

// openSession opens one upload session and streams one body into it, without
// committing: the byte-landing vehicle the append, expiry and quota tests
// use.
func (f *serviceFixture) openSession(tb testing.TB, content []byte, mutate func(*OpenUploadRequest)) UploadSession {
	tb.Helper()
	req := OpenUploadRequest{
		Tenant:       identity.PlatformTenantID,
		Kind:         testKindSlug,
		Owner:        f.student,
		DeclaredSize: int64(len(content)),
	}
	if mutate != nil {
		mutate(&req)
	}
	session, err := f.service.Transfers().OpenUpload(f.serviceCtx(), req)
	if err != nil {
		tb.Fatalf("open upload: %v", err)
	}
	if err := f.service.Transfers().UploadBytes(f.serviceCtx(), session.ID, bytes.NewReader(content)); err != nil {
		tb.Fatalf("upload bytes: %v", err)
	}
	return session
}

// readAll drains one verified read and proves it closes cleanly.
func readAll(tb testing.TB, stream io.ReadCloser) []byte {
	tb.Helper()
	data, err := io.ReadAll(stream)
	if err != nil {
		tb.Fatalf("the verified read failed: %v", err)
	}
	if err := stream.Close(); err != nil {
		tb.Fatalf("closing the read: %v", err)
	}
	return data
}

// faultCode proves one error carries exactly the expected STORE-* code.
func faultCode(tb testing.TB, err error, want string) {
	tb.Helper()
	if err == nil {
		tb.Fatalf("expected the %s fault, got none", want)
	}
	if code, ok := faults.CodeOf(err); !ok || code != want {
		tb.Fatalf("fault code = %q (%v), want %q", code, err, want)
	}
}

// readVersion opens one verified read of one exact object version and drains
// it.
func (f *serviceFixture) readVersion(tb testing.TB, ref ObjectRef) []byte {
	tb.Helper()
	stream, _, err := f.service.Read(f.serviceCtx(), ref, objectmodel.RangeSpec{}, VerifyFull)
	if err != nil {
		tb.Fatalf("read %+v: %v", ref, err)
	}
	return readAll(tb, stream)
}

// TestServiceConstructionGates proves construction fails closed on every
// missing collaborator, a missing meter and each invalid settings value,
// with the settings judged before the collaborators.
func TestServiceConstructionGates(t *testing.T) {
	settings := testSettings()
	logger := testLogger(t)
	poolScope, serviceScope := testScopes(t, "postgres://fixture@127.0.0.1:5432/fixture?sslmode=disable")
	pool, err := persistence.New(poolSettings(), poolScope, logger, []persistence.Migration{})
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	meter := metricnoop.NewMeterProvider().Meter(testMeterName)
	decider := &recordingDecider{policy: ownerRuleOrServiceGrant}
	invalidSettings := testSettings()
	invalidSettings.Provider = ProviderSelection("unknown")
	zeroQuotas := testSettings()
	zeroQuotas.Quotas = QuotaSettings{}
	cases := []struct {
		name     string
		settings Settings
		scope    *secrets.Scope
		logger   *logging.Logger
		pool     *persistence.Pool
		decider  Decider
		meter    otelmetric.Meter
		now      func() time.Time
		want     string
	}{
		{name: "invalid-settings", settings: invalidSettings, scope: serviceScope, logger: logger, pool: pool, decider: decider, meter: meter, now: time.Now, want: codeProviderConfig},
		{name: "settings-judged-first", settings: invalidSettings, logger: logger, pool: pool, decider: decider, meter: meter, now: time.Now, want: codeProviderConfig},
		{name: "zero-quotas", settings: zeroQuotas, scope: serviceScope, logger: logger, pool: pool, decider: decider, meter: meter, now: time.Now, want: codeProviderConfig},
		{name: "nil-scope", settings: settings, logger: logger, pool: pool, decider: decider, meter: meter, now: time.Now, want: codeNilScope},
		{name: "nil-logger", settings: settings, scope: serviceScope, pool: pool, decider: decider, meter: meter, now: time.Now, want: codeNilLogger},
		{name: "nil-pool", settings: settings, scope: serviceScope, logger: logger, decider: decider, meter: meter, now: time.Now, want: codeNilPool},
		{name: "nil-decider", settings: settings, scope: serviceScope, logger: logger, pool: pool, meter: meter, now: time.Now, want: codeNilDecider},
		{name: "nil-meter", settings: settings, scope: serviceScope, logger: logger, pool: pool, decider: decider, now: time.Now, want: codeNilMeter},
		{name: "nil-now", settings: settings, scope: serviceScope, logger: logger, pool: pool, decider: decider, meter: meter, want: codeNilNow},
	}
	for _, c := range cases {
		_, err := New(c.settings, c.scope, c.logger, c.pool, c.decider, c.meter, c.now)
		if err == nil {
			t.Fatalf("%s: construction must fail", c.name)
		}
		if code, ok := faults.CodeOf(err); !ok || code != c.want {
			t.Fatalf("%s: fault code = %q (%v), want %q", c.name, code, err, c.want)
		}
	}
}

// TestServiceStartResolvesKeysAndReports proves the component lifecycle: a
// report before Start is not ready, Start resolves the key material from the
// vault's scope and turns ready, a second Start is the start-state fault,
// and Stop is idempotent while withdrawing readiness.
func TestServiceStartResolvesKeysAndReports(t *testing.T) {
	// Before Start: not ready, with the not-started detail.
	poolScope, serviceScope := testScopes(t, createTestDatabase(t))
	pool := newTestPool(t, poolScope)
	clock := newMutableClock()
	decider := &recordingDecider{policy: ownerRuleOrServiceGrant}
	service, err := New(testSettings(), serviceScope, testLogger(t), pool, decider,
		metricnoop.NewMeterProvider().Meter(testMeterName), clock.Now)
	if err != nil {
		t.Fatalf("construct service: %v", err)
	}
	service.buildProvider = func() (objectmodel.Provider, error) { return memprovider.New(), nil }
	service.buildStore = func(*persistence.Pool) (objectmodel.Store, error) { return memstore.New(clock.Now), nil }
	if report := service.Report(context.Background()); report.Ready {
		t.Fatalf("an unstarted service must not report ready: %+v", report)
	} else if report.Detail != detailNotStarted {
		t.Fatalf("the unstarted report detail = %q, want %q", report.Detail, detailNotStarted)
	}
	// Start resolves the key material and the provider, and reports ready.
	if err := service.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	if report := service.Report(context.Background()); !report.Ready || report.Detail != detailStarted {
		t.Fatalf("the started report = %+v, want ready with %q", report, detailStarted)
	}
	if service.Name() != "objectstore" {
		t.Fatalf("component name = %q, want %q", service.Name(), "objectstore")
	}
	// A second Start is the start-state fault.
	faultCode(t, service.Start(context.Background()), codeStartState)
	// Stop is idempotent and withdraws readiness.
	ctx := context.Background()
	if err := service.Stop(ctx); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if err := service.Stop(ctx); err != nil {
		t.Fatalf("second stop must be idempotent: %v", err)
	}
	if report := service.Report(context.Background()); report.Ready || report.Detail != detailNotStarted {
		t.Fatalf("the stopped report = %+v, want not ready with %q", report, detailNotStarted)
	}
}

// TestServiceStartRefusesUnusableKeyMaterial proves Start fails closed when
// the vault resolves the key-encryption-key but the material is not the
// required length: the service never starts half-alive, and the fault names
// the key resolution.
func TestServiceStartRefusesUnusableKeyMaterial(t *testing.T) {
	poolScope, _ := testScopes(t, createTestDatabase(t))
	source := secrets.NewEnvSource(func() []string {
		return []string{"WAXPREP_SECRET_OBJECTSTORE_KEK=too-short"}
	})
	vault, err := secrets.Resolve(context.Background(), source, secrets.Policy{AllowEnvironmentSource: true}, KERequirement())
	if err != nil {
		t.Fatalf("resolve vault: %v", err)
	}
	t.Cleanup(func() { _ = vault.Close() })
	serviceScope, err := vault.For(Consumer)
	if err != nil {
		t.Fatalf("objectstore scope: %v", err)
	}
	pool := newTestPool(t, poolScope)
	clock := newMutableClock()
	decider := &recordingDecider{policy: ownerRuleOrServiceGrant}
	service, err := New(testSettings(), serviceScope, testLogger(t), pool, decider,
		metricnoop.NewMeterProvider().Meter(testMeterName), clock.Now)
	if err != nil {
		t.Fatalf("construct service: %v", err)
	}
	faultCode(t, service.Start(context.Background()), codeKeyResolution)
	if report := service.Report(context.Background()); report.Ready {
		t.Fatal("a refused Start must leave the service not ready")
	}
}

// TestServiceAppendVersionPath proves the versioned-write path end to end: a
// committed object's next version arrives through a second session targeting
// the same object — the two-phase protocol's byte-landing path — with the
// commit's reason carrying the correction coupling, the original version's
// bytes stay immutable, the AppendVersion method appends a metadata-only
// correction, and a correction naming itself is refused by the version
// chain's own grammar.
func TestServiceAppendVersionPath(t *testing.T) {
	fx := newTestService(t)
	ctx := fx.serviceCtx()
	original := []byte("the original document body")
	_, first := fx.uploadObject(t, original, nil)
	if first.Version != 1 {
		t.Fatalf("the initial commit must produce version 1, got %d", first.Version)
	}

	// A session committed onto the existing object as a correction naming
	// itself — the appended version would be 2, and 2 naming 2 contradicts
	// the chain's grammar — is refused before any row moves.
	selfNaming := []byte("the refused body")
	selfSession := fx.openSession(t, selfNaming, func(req *OpenUploadRequest) { req.Object = first.Object })
	_, err := fx.service.Transfers().CommitUpload(ctx, selfSession.ID, CommitOptions{Reason: objectmodel.ReasonCorrect, CorrectsVersion: 2})
	faultCode(t, err, codeTransferDecode)
	if err := fx.service.Transfers().AbortUpload(ctx, selfSession.ID); err != nil {
		t.Fatalf("abort the refused session: %v", err)
	}

	// The correction that names version 1 validates: version 2 is the
	// corrected content, and the landed bytes serve.
	corrected := []byte("the corrected document body")
	correctedSession := fx.openSession(t, corrected, func(req *OpenUploadRequest) { req.Object = first.Object })
	second, err := fx.service.Transfers().CommitUpload(ctx, correctedSession.ID, CommitOptions{Reason: objectmodel.ReasonCorrect, CorrectsVersion: 1})
	if err != nil {
		t.Fatalf("commit the correction: %v", err)
	}
	if second.Version != 2 {
		t.Fatalf("the appended version = %d, want 2", second.Version)
	}
	current := ObjectRef{Tenant: first.Tenant, Object: first.Object}
	stat, err := fx.service.Stat(ctx, current)
	if err != nil {
		t.Fatalf("stat the corrected object: %v", err)
	}
	if stat.Ref.Version != 2 || stat.Version.Reason != objectmodel.ReasonCorrect || stat.Version.CorrectsVersion != 1 {
		t.Fatalf("the current version's facts drifted: %+v", stat)
	}
	// Immutability: version 1 still serves its original bytes, and version 2
	// the corrected ones.
	if got := fx.readVersion(t, ObjectRef{Tenant: first.Tenant, Object: first.Object, Version: 1}); !bytes.Equal(got, original) {
		t.Fatalf("version 1 must serve its original bytes, got %q", got)
	}
	if got := fx.readVersion(t, ObjectRef{Tenant: first.Tenant, Object: first.Object, Version: 2}); !bytes.Equal(got, corrected) {
		t.Fatalf("version 2 must serve the corrected bytes, got %q", got)
	}

	// The AppendVersion method appends one metadata-only correction of
	// version 1: no blob, no bytes, the version chain's third row.
	var appended ObjectRef
	if err := fx.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		var err error
		appended, err = fx.service.AppendVersion(ctx, r, VersionRequest{
			Tenant:          identity.PlatformTenantID,
			Object:          first.Object,
			Kind:            testKindSlug,
			Reason:          objectmodel.ReasonCorrect,
			CorrectsVersion: 1,
			Metadata:        []byte(`{"note":"metadata-only"}`),
			Basis:           identity.ReasonServiceGrant,
		})
		return err
	}); err != nil {
		t.Fatalf("append the metadata-only correction: %v", err)
	}
	if appended.Version != 3 {
		t.Fatalf("the metadata-only append = %d, want 3", appended.Version)
	}
	// A metadata-only version carries no blob, so its byte read is the
	// key-not-found refusal, never invented bytes.
	_, _, err = fx.service.Read(ctx, appended, objectmodel.RangeSpec{}, VerifyFull)
	faultCode(t, err, codeKeyNotFound)

	// A correction naming the version it would create — itself — is refused
	// by the version row's own grammar.
	err = fx.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := fx.service.AppendVersion(ctx, r, VersionRequest{
			Tenant:          identity.PlatformTenantID,
			Object:          first.Object,
			Kind:            testKindSlug,
			Reason:          objectmodel.ReasonCorrect,
			CorrectsVersion: 4,
			Metadata:        []byte(`{"note":"self"}`),
			Basis:           identity.ReasonServiceGrant,
		})
		return err
	})
	faultCode(t, err, codeTransferDecode)

	// A request whose kind disagrees with the object's kind is the
	// kind-unknown refusal, exactly as the method's own wall promises.
	other := objectmodel.KindSlug("test.other")
	fx.registerKind(t, other, 0, nil)
	err = fx.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := fx.service.AppendVersion(ctx, r, VersionRequest{
			Tenant:   identity.PlatformTenantID,
			Object:   first.Object,
			Kind:     other,
			Reason:   objectmodel.ReasonRevision,
			Basis:    identity.ReasonServiceGrant,
			Metadata: []byte(`{}`),
		})
		return err
	})
	faultCode(t, err, codeKindUnknown)

	// The decider was asked the owner-class write question for the append,
	// with the exact principal, kind, tenant, action and resource.
	fx.decider.requireAsked(t, identity.Request{
		Principal: fx.serviceSec.Principal(),
		Kind:      identity.KindService,
		Tenant:    identity.PlatformTenantID,
		Action:    identity.ActionObjectWrite,
		Resource: identity.Resource{
			Shape:  identity.ResourceOwnerClass,
			Tenant: identity.PlatformTenantID,
			Owner:  fx.serviceSec.Principal(),
			Value:  string(testKindSlug),
		},
	})
}

// TestServiceVersionQuotaRefusesAppend proves the per-object version quota:
// with a ceiling of two versions, the initial commit and the first appended
// version pass, and the third is the quota refusal — on both the commit path
// and the AppendVersion method.
func TestServiceVersionQuotaRefusesAppend(t *testing.T) {
	settings := testSettings()
	settings.Quotas.MaxVersionsPerObject = 2
	fx := newConfiguredService(t, settings, false)
	ctx := fx.serviceCtx()
	original := []byte("version one under a tight version quota")
	_, first := fx.uploadObject(t, original, nil)
	second := []byte("version two under a tight version quota")
	session := fx.openSession(t, second, func(req *OpenUploadRequest) { req.Object = first.Object })
	if _, err := fx.service.Transfers().CommitUpload(ctx, session.ID, CommitOptions{Reason: objectmodel.ReasonRevision}); err != nil {
		t.Fatalf("commit the second version: %v", err)
	}
	third := []byte("version three over the quota")
	overSession := fx.openSession(t, third, func(req *OpenUploadRequest) { req.Object = first.Object })
	_, err := fx.service.Transfers().CommitUpload(ctx, overSession.ID, CommitOptions{Reason: objectmodel.ReasonRevision})
	faultCode(t, err, codeQuotaExceeded)
	// The method's own wall refuses the same way.
	err = fx.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := fx.service.AppendVersion(ctx, r, VersionRequest{
			Tenant:   identity.PlatformTenantID,
			Object:   first.Object,
			Kind:     testKindSlug,
			Reason:   objectmodel.ReasonRevision,
			Metadata: []byte(`{}`),
			Basis:    identity.ReasonServiceGrant,
		})
		return err
	})
	faultCode(t, err, codeQuotaExceeded)
}

// TestServiceAuditPassVerifiesAndQuarantines proves the audit pass: one
// committed object's blob passes the recomputed content address, the blob's
// last-verified time is stamped, and after the provider's bytes are
// corrupted the second pass quarantines the blob and the object's byte read
// refuses.
func TestServiceAuditPassVerifiesAndQuarantines(t *testing.T) {
	fx := newTestService(t)
	ctx := fx.serviceCtx()
	content := []byte("the audited document body")
	_, ref := fx.uploadObject(t, content, nil)
	blobRef := objectmodel.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectmodel.AlgorithmSHA256, Hash: contentHash(content)}

	checked, err := fx.service.RunAuditPass(ctx, identity.PlatformTenantID, 10)
	if err != nil {
		t.Fatalf("audit pass: %v", err)
	}
	if checked != 1 {
		t.Fatalf("the pass checked %d blobs, want 1", checked)
	}
	blob, err := fx.store.Blob(fx.serviceCtx(), blobRef)
	if err != nil {
		t.Fatalf("load the audited blob: %v", err)
	}
	if blob.State != objectmodel.BlobAvailable {
		t.Fatalf("a passing audit must leave the blob available, got %q", blob.State)
	}
	if !blob.LastVerified.Equal(fx.clock.Now()) {
		t.Fatalf("the audit must stamp the blob verified at the clock's now, got %v want %v", blob.LastVerified, fx.clock.Now())
	}

	// Corrupt the canonical bytes at the provider — the sealed stream no
	// longer decrypts to the recorded content address — and the next pass
	// quarantines: the read path refuses the object's bytes afterwards.
	// The replacement payload declares its own exact length, the provider
	// contract's own shape.
	corrupt := []byte("corrupted canonical bytes")
	if _, err := fx.provider.Put(ctx, blobRef.Key(), bytes.NewReader(corrupt), int64(len(corrupt))); err != nil {
		t.Fatalf("corrupt the provider bytes: %v", err)
	}
	checked, err = fx.service.RunAuditPass(ctx, identity.PlatformTenantID, 10)
	if err != nil {
		t.Fatalf("second audit pass: %v", err)
	}
	if checked != 1 {
		t.Fatalf("the second pass checked %d blobs, want 1", checked)
	}
	blob, err = fx.store.Blob(fx.serviceCtx(), blobRef)
	if err != nil {
		t.Fatalf("reload the audited blob: %v", err)
	}
	if blob.State != objectmodel.BlobQuarantined {
		t.Fatalf("the corrupted blob must be quarantined, got %q", blob.State)
	}
	_, _, err = fx.service.Read(ctx, ref, objectmodel.RangeSpec{}, VerifyFull)
	faultCode(t, err, codeObjectUnknown)

	// The audit asks the object-manage question: the service-context
	// tenant-shape request, exactly.
	fx.decider.requireAsked(t, identity.Request{
		Principal: fx.serviceSec.Principal(),
		Kind:      identity.KindService,
		Tenant:    identity.PlatformTenantID,
		Action:    identity.ActionObjectManage,
		Resource:  identity.Resource{Shape: identity.ResourceTenant, Tenant: identity.PlatformTenantID},
	})
}

// TestServiceAuditPassDeniedRefuses proves the audit and reconciliation
// passes enforce the authorization decision: a decider that denies the
// object-manage question refuses both passes with the deny fault before any
// blob is touched.
func TestServiceAuditPassDeniedRefuses(t *testing.T) {
	fx := newTestService(t)
	fx.decider.denyAllAnswered()
	_, err := fx.service.RunAuditPass(fx.serviceCtx(), identity.PlatformTenantID, 10)
	if code, ok := faults.CodeOf(err); !ok || code != codeDenied {
		t.Fatalf("the denied audit pass must be the deny fault, got %q (%v)", code, err)
	}
	_, err = fx.service.RunReconcilePass(fx.serviceCtx(), identity.PlatformTenantID, 10)
	if code, ok := faults.CodeOf(err); !ok || code != codeDenied {
		t.Fatalf("the denied reconcile pass must be the deny fault, got %q (%v)", code, err)
	}
}

// TestServiceReconcilePassReapsExpiredStaging proves the reconciliation
// sweeper's first invariant: an expired staging session — its bytes present
// at the provider, never committed — is abandoned, its staged bytes are
// reaped through the one destructive call the discipline sanctions (exactly
// once for the session), and a committed object's canonical bytes survive
// the pass untouched.
func TestServiceReconcilePassReapsExpiredStaging(t *testing.T) {
	fx := newTestService(t)
	ctx := fx.serviceCtx()
	committed := []byte("the committed document body survives the sweep")
	_, ref := fx.uploadObject(t, committed, nil)
	staged := []byte("the staged bytes never became an object")
	session := fx.openSession(t, staged, nil)
	stagingKey := stagingKeyOf(identity.PlatformTenantID, session.ID)
	if _, _, err := fx.provider.Get(ctx, stagingKey, objectmodel.RangeSpec{}); err != nil {
		t.Fatalf("the staged bytes must be present before the sweep: %v", err)
	}
	before := fx.provider.destructiveReaps.Load()

	// Advance the clock past the staging window (the base settings hold one
	// hour) and run the pass.
	fx.clock.advance(2 * time.Hour)
	reaped, err := fx.service.RunReconcilePass(ctx, identity.PlatformTenantID, 10)
	if err != nil {
		t.Fatalf("reconcile pass: %v", err)
	}
	if reaped != 1 {
		t.Fatalf("the pass reaped %d sessions, want 1", reaped)
	}
	if calls := fx.provider.destructiveReaps.Load() - before; calls != 1 {
		t.Fatalf("the reaper made %d destructive calls for the session, want exactly 1", calls)
	}
	transfer, err := fx.store.Transfer(fx.serviceCtx(), identity.PlatformTenantID, session.ID)
	if err != nil {
		t.Fatalf("load the swept session: %v", err)
	}
	if transfer.State != objectmodel.TransferAbandoned {
		t.Fatalf("the expired session must be abandoned, got %q", transfer.State)
	}
	if _, _, err := fx.provider.Get(ctx, stagingKey, objectmodel.RangeSpec{}); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("the reaped staging bytes must be gone, got %v", err)
	}
	// The committed object is untouched: its bytes still serve.
	if got := fx.readVersion(t, ref); !bytes.Equal(got, committed) {
		t.Fatalf("the committed object's bytes must survive the sweep, got %q", got)
	}
}

// TestPostgresServiceAppendVersionPath is the integration variant of the
// append path: the PostgreSQL metadata store over the same per-test pool,
// where the version chain's fences and the correction coupling are the
// database's own constraints.
func TestPostgresServiceAppendVersionPath(t *testing.T) {
	fx := newPostgresTestService(t)
	ctx := fx.serviceCtx()
	original := []byte("the postgres original body")
	_, first := fx.uploadObject(t, original, nil)
	corrected := []byte("the postgres corrected body")
	session := fx.openSession(t, corrected, func(req *OpenUploadRequest) { req.Object = first.Object })
	second, err := fx.service.Transfers().CommitUpload(ctx, session.ID, CommitOptions{Reason: objectmodel.ReasonCorrect, CorrectsVersion: 1})
	if err != nil {
		t.Fatalf("commit the correction over postgres: %v", err)
	}
	if second.Version != 2 {
		t.Fatalf("the appended version = %d, want 2", second.Version)
	}
	// The correction coupling is the version row's own grammar: the next
	// row would be version 3, and a correction naming the version it would
	// create — itself — never reaches a row.
	selfSession := fx.openSession(t, corrected, func(req *OpenUploadRequest) { req.Object = first.Object })
	_, err = fx.service.Transfers().CommitUpload(ctx, selfSession.ID, CommitOptions{Reason: objectmodel.ReasonCorrect, CorrectsVersion: 3})
	faultCode(t, err, codeTransferDecode)
	if err := fx.service.Transfers().AbortUpload(ctx, selfSession.ID); err != nil {
		t.Fatalf("abort the refused session: %v", err)
	}
	if got := fx.readVersion(t, ObjectRef{Tenant: first.Tenant, Object: first.Object, Version: 1}); !bytes.Equal(got, original) {
		t.Fatalf("version 1 must keep its original bytes over postgres, got %q", got)
	}
	if got := fx.readVersion(t, ObjectRef{Tenant: first.Tenant, Object: first.Object, Version: 2}); !bytes.Equal(got, corrected) {
		t.Fatalf("version 2 must serve the corrected bytes over postgres, got %q", got)
	}
	// Exactly two version rows exist for the object.
	var versions int
	if err := fx.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return r.QueryRow(ctx, "SELECT count(*) FROM object_versions WHERE object_id = $1", first.Object[:]).Scan(&versions)
	}); err != nil {
		t.Fatalf("count the version rows: %v", err)
	}
	if versions != 2 {
		t.Fatalf("the object carries %d version rows, want exactly 2", versions)
	}
}

// TestPostgresServiceAuditPassRecordsRows is the integration variant of the
// audit pass: the integrity-check rows land in the database, one per pass,
// and the quarantine is the blob row's recorded state.
func TestPostgresServiceAuditPassRecordsRows(t *testing.T) {
	fx := newPostgresTestService(t)
	ctx := fx.serviceCtx()
	content := []byte("the postgres audited body")
	_, ref := fx.uploadObject(t, content, nil)

	checked, err := fx.service.RunAuditPass(ctx, identity.PlatformTenantID, 10)
	if err != nil {
		t.Fatalf("audit pass: %v", err)
	}
	if checked != 1 {
		t.Fatalf("the pass checked %d blobs, want 1", checked)
	}
	var passed int
	if err := fx.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return r.QueryRow(ctx, "SELECT count(*) FROM object_integrity_checks WHERE check_type = 'audit' AND outcome = 'passed'").Scan(&passed)
	}); err != nil {
		t.Fatalf("count the audit rows: %v", err)
	}
	if passed != 1 {
		t.Fatalf("the pass wrote %d passed audit rows, want exactly 1", passed)
	}

	// Corrupt the canonical bytes and the second pass writes the failed
	// audit row and quarantines the blob.
	blobRef := objectmodel.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectmodel.AlgorithmSHA256, Hash: contentHash(content)}
	corrupt := []byte("corrupted postgres canonical bytes")
	if _, err := fx.provider.Put(ctx, blobRef.Key(), bytes.NewReader(corrupt), int64(len(corrupt))); err != nil {
		t.Fatalf("corrupt the provider bytes: %v", err)
	}
	if _, err := fx.service.RunAuditPass(ctx, identity.PlatformTenantID, 10); err != nil {
		t.Fatalf("second audit pass: %v", err)
	}
	var failed int
	if err := fx.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return r.QueryRow(ctx, "SELECT count(*) FROM object_integrity_checks WHERE check_type = 'audit' AND outcome = 'failed'").Scan(&failed)
	}); err != nil {
		t.Fatalf("count the failed audit rows: %v", err)
	}
	if failed != 1 {
		t.Fatalf("the second pass wrote %d failed audit rows, want exactly 1", failed)
	}
	blob, err := fx.store.Blob(fx.serviceCtx(), blobRef)
	if err != nil {
		t.Fatalf("load the quarantined blob: %v", err)
	}
	if blob.State != objectmodel.BlobQuarantined {
		t.Fatalf("the corrupted blob must be quarantined, got %q", blob.State)
	}
	_, _, err = fx.service.Read(ctx, ref, objectmodel.RangeSpec{}, VerifyFull)
	faultCode(t, err, codeObjectUnknown)
}

// recordingSink captures the commit facts the lifecycle seam receives, so
// the suite can prove what the objectstore hands its sink: the objectstore
// owns the fact's construction, the data lifecycle owns its meaning.
type recordingSink struct {
	mu       sync.Mutex
	commits  []CommitFact
	presigns int
	quotas   int
	restores []RestoreFact
	facts    []IntegrityFact
}

// OnCommit records one commit fact.
func (s *recordingSink) OnCommit(_ context.Context, _ persistence.Runner, fact CommitFact) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commits = append(s.commits, fact)
	return nil
}

// OnPresignIssued counts one presign fact.
func (s *recordingSink) OnPresignIssued(_ context.Context, _ persistence.Runner, _ PresignFact) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.presigns++
	return nil
}

// OnQuotaRefused counts one quota fact.
func (s *recordingSink) OnQuotaRefused(_ context.Context, _ QuotaFact) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.quotas++
	return nil
}

// OnIntegrity records one integrity fact.
func (s *recordingSink) OnIntegrity(_ context.Context, _ persistence.Runner, fact IntegrityFact) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.facts = append(s.facts, fact)
	return nil
}

// integrityFacts returns the recorded integrity facts.
func (s *recordingSink) integrityFacts() []IntegrityFact {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]IntegrityFact(nil), s.facts...)
}

// OnRestored records one restore fact.
func (s *recordingSink) OnRestored(_ context.Context, _ persistence.Runner, fact RestoreFact) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restores = append(s.restores, fact)
	return nil
}

// snapshot returns the recorded commit facts.
func (s *recordingSink) snapshot() []CommitFact {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]CommitFact(nil), s.commits...)
}

// TestCommitFactCarriesTheLiveAnchorSet proves the lifecycle seam's commit
// fact: a fresh commit's anchor set is the binding the commit itself made,
// and a later version append on the anchored object still carries the
// object's live anchor set — the set the policy resolution's anchor-role
// stage consults, never the detached history.
func TestCommitFactCarriesTheLiveAnchorSet(t *testing.T) {
	f := newTestService(t)
	sink := &recordingSink{}
	f.service.SetSink(sink)
	anchorRef := [16]byte{9, 8, 7, 6}
	_, ref := f.uploadObject(t, []byte("anchored content"), func(req *OpenUploadRequest) {
		req.Anchors = []AnchorBinding{{
			AnchorKind: objectmodel.AnchorPrincipal, AnchorRef: anchorRef, Role: "note.primary",
		}}
	})
	facts := sink.snapshot()
	if len(facts) != 1 {
		t.Fatalf("one commit must deliver exactly one fact, got %d", len(facts))
	}
	fact := facts[0]
	if fact.Tenant != identity.PlatformTenantID || fact.Object != ref.Object || fact.Version != 1 {
		t.Fatalf("the fact must name the committed identity: %+v", fact)
	}
	if fact.Kind != testKindSlug || fact.Owner != f.student || fact.Reason != objectmodel.ReasonInitial {
		t.Fatalf("the fact must carry the object's meaning: %+v", fact)
	}
	if len(fact.Anchors) != 1 || fact.Anchors[0].Role != "note.primary" || fact.Anchors[0].IsDetached {
		t.Fatalf("the fact must carry the commit's one live binding: %+v", fact.Anchors)
	}
	if fact.Anchors[0].AnchorRef != anchorRef || fact.Anchors[0].Object != ref.Object {
		t.Fatalf("the fact's binding must be the object's own: %+v", fact.Anchors[0])
	}

	// A later version append carries the object's live anchor set: the
	// store's committed answer, the decision-input read the seam resolves
	// its anchor-role stage from.
	hash := contentHash([]byte("anchored content"))
	blobRef := objectmodel.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectmodel.AlgorithmSHA256, Hash: hash}
	if err := f.pool.WithRunnerTx(f.serviceCtx(), func(ctx context.Context, r persistence.Runner) error {
		_, err := f.service.AppendVersion(ctx, r, VersionRequest{
			Tenant: identity.PlatformTenantID, Object: ref.Object, Kind: testKindSlug,
			Owner: f.student, Blob: blobRef, Size: int64(len("anchored content")),
			Reason: objectmodel.ReasonRevision, Basis: identity.ReasonOwnerRule, Correlation: "sink-test",
		})
		return err
	}); err != nil {
		t.Fatalf("append the second version: %v", err)
	}
	facts = sink.snapshot()
	if len(facts) != 2 {
		t.Fatalf("the version append must deliver its own fact, got %d", len(facts))
	}
	appended := facts[1]
	if appended.Version != 2 || appended.Reason != objectmodel.ReasonRevision {
		t.Fatalf("the append's fact must name the appended version: %+v", appended)
	}
	if len(appended.Anchors) != 1 || appended.Anchors[0].Role != "note.primary" || appended.Anchors[0].IsDetached {
		t.Fatalf("the append's fact must still carry the object's live anchor set: %+v", appended.Anchors)
	}
}
