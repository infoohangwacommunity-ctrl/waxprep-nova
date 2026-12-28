// The datalifecycle PostgreSQL store's live-database tests: every test runs
// against its own fresh database, provisioned for a dedicated non-superuser
// application role — the RLS-proof shape, because superusers bypass
// row-level security unconditionally and a pool connected as one would
// prove nothing about the walls. The suite proves the versioned policy
// registry with its seeded system default, the append-only transition
// history with its trigger coupling, the per-object event log with its
// sequence fence and its live race, the lineage edges, the recovery
// records, the sweeper claim's SKIP LOCKED shape, and the walls themselves:
// unstamped statements see no rows on all five tables, the policies read
// the same stamped session variables the persistence Runner writes, every
// table carries ENABLE and FORCE row-level security, and the events CHECK
// refuses a reserved type at the database level.

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle/internal/lifecyclemodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle/internal/storetest"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// The store implements the lifecyclemodel contract at compile time.
var _ lifecyclemodel.Store = (*Store)(nil)

// testDSNDefault is the local development default for the test database
// service; CI provisions the same shape through the workflow service
// definition.
const testDSNDefault = "postgres://waxprep@127.0.0.1:5432/postgres?sslmode=disable"

// testDSNEnvName carries the connection URL for the test database service.
const testDSNEnvName = "WAXPREP_TEST_DATABASE_URL"

// dbCounter keeps every test on its own database, so package tests can run
// in parallel without colliding.
var dbCounter atomic.Int64

// now returns the suite's reference clock; the store itself judges time by
// the values it is handed.
func now() time.Time { return time.Now().UTC() }

// stored truncates a clock reading to the database's microsecond precision,
// so records built by the tests round-trip through timestamptz exactly.
func stored(at time.Time) time.Time { return at.Truncate(time.Microsecond) }

// The stamped session variable names the row-level security policies read,
// duplicated from the persistence stamp's own fixed tokens so this suite
// pins the agreement between the DDL and the stamp without importing the
// identity tree's internal model.
const (
	stampTenantName    = "wax.tenant_id"
	stampPrincipalName = "wax.principal_id"
	stampActorKindName = "wax.actor_kind"
)

// codeIntegrityFault is the persistence translation table's code for a
// broken declared rule — the wrapped validation fault the database's CHECK
// constraints surface through the store.
const codeIntegrityFault = "PERSIST-INTEGRITY"

// The seeded system-default policy's fixed facts, from the approved DDL
// design: the identifier, the window's opening, and the document.
const (
	seedPolicyID       = "0193d2c6-0000-7000-8000-000000000007"
	seedPolicyFrom     = "2026-12-24T00:00:00Z"
	seedPolicyDocument = `{"v":1,"policy":"system-default","states":{"on_commit":"active"},"transitions":[],"retention":{"class":"standard","floor_days":90},"verify_reads":"full"}`
)

// testSettings are pool settings tuned for tests: small, fast and bounded.
func testSettings() persistence.Settings {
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

// testLogger builds the shared logger writing to the test's discard stream,
// so the pool logs through the same constructed channel as production.
func testLogger(tb testing.TB) *logging.Logger {
	tb.Helper()
	logger, err := logging.New(slog.LevelInfo, io.Discard)
	if err != nil {
		tb.Fatalf("logger: %v", err)
	}
	return logger
}

// databaseDSN reads the test database service connection URL.
func databaseDSN(tb testing.TB) string {
	tb.Helper()
	dsn := os.Getenv(testDSNEnvName)
	if dsn == "" {
		dsn = testDSNDefault
	}
	return dsn
}

// testRolePassword is the dedicated application role's test credential. It
// matches the workflow's test service credential shape, exists only inside
// per-test databases, and is never a production secret.
const testRolePassword = "waxprep"

// createTestDatabase provisions one empty database for the test, owned by a
// dedicated non-superuser application role, and returns the role's
// connection URL. The role is the point: superusers bypass row-level
// security unconditionally, so a test pool connected as the provisioning
// superuser would prove nothing about the policies. The role owns the
// database (and therefore its public schema and tables), which is exactly
// the production shape the policies assume: FORCE ROW LEVEL SECURITY binds
// the owner, DDL works for migrations, and no BYPASSRLS exists anywhere.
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
	name := fmt.Sprintf("waxprep_test_lifecycle_pgstore_%d", dbCounter.Add(1))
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
	return appRoleURL(base, name, role)
}

// appRoleURL rewrites the base URL to connect as the application role.
func appRoleURL(base string, database string, role string) string {
	parsed, err := url.Parse(base)
	if err != nil {
		return base
	}
	parsed.User = url.UserPassword(role, testRolePassword)
	parsed.Path = database
	return parsed.String()
}

// withDatabase copies the parsed config with a different database name.
func withDatabase(cfg *pgx.ConnConfig, database string) *pgx.ConnConfig {
	copied := cfg.Copy()
	copied.Database = database
	return copied
}

// testScope resolves a secrets scope carrying exactly the supplied
// connection URL, so the pool consumes its credential the way production
// does.
func testScope(tb testing.TB, dsn string) *secrets.Scope {
	tb.Helper()
	source := secrets.NewEnvSource(func() []string {
		return []string{"WAXPREP_SECRET_DATABASE_URL=" + dsn}
	})
	policy := secrets.Policy{AllowEnvironmentSource: true}
	vault, err := secrets.Resolve(context.Background(), source, policy, persistence.Requirement())
	if err != nil {
		tb.Fatalf("resolve vault: %v", err)
	}
	tb.Cleanup(func() { _ = vault.Close() })
	scope, err := vault.For(persistence.Consumer)
	if err != nil {
		tb.Fatalf("scope: %v", err)
	}
	return scope
}

// migrationHistoryFloor is the placeholder first step the test pools
// prepend: the global version sequence must ascend from one, and the
// datalifecycle steps begin at seventeen because jobs, the scheduler,
// identity and the objectstore hold one through sixteen in production. The
// placeholder owns no tables and changes nothing.
var migrationHistoryFloor = persistence.Migration{
	Version:       1,
	Name:          "lifecycle-tests-floor",
	Owner:         "internal/lifecycle-tests",
	SQL:           "SELECT 1",
	Compatibility: persistence.CompatibilityCompatible,
}

// testMigrations assembles the test pools' migration list: the floor
// placeholder plus the datalifecycle steps.
func testMigrations() []persistence.Migration {
	return append([]persistence.Migration{migrationHistoryFloor}, Migrations()...)
}

// newTestPool constructs a started pool over a fresh database with the
// datalifecycle migrations applied.
func newTestPool(tb testing.TB) *persistence.Pool {
	tb.Helper()
	pool, err := persistence.New(testSettings(), testScope(tb, createTestDatabase(tb)), testLogger(tb), testMigrations())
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

// serviceContext builds the test service security context in the platform
// tenant.
func serviceContext(tb testing.TB) identity.SecurityContext {
	tb.Helper()
	sec, err := identity.NewServiceContext(identity.NewPrincipalID(), identity.PlatformTenantID)
	if err != nil {
		tb.Fatalf("service context: %v", err)
	}
	return sec
}

// foreignServiceContext builds a service security context in a tenant that
// owns nothing: the wrong-tenant probes' actor.
func foreignServiceContext(tb testing.TB) identity.SecurityContext {
	tb.Helper()
	sec, err := identity.NewServiceContext(identity.NewPrincipalID(), identity.TenantID(uuid.New()))
	if err != nil {
		tb.Fatalf("foreign service context: %v", err)
	}
	return sec
}

// subjectContext builds a student security context for one principal in the
// platform tenant: the actor-kind wall's probe.
func subjectContext(tb testing.TB, principal identity.PrincipalID) identity.SecurityContext {
	tb.Helper()
	sec, err := identity.NewRehydratedContext(principal, identity.PlatformTenantID)
	if err != nil {
		tb.Fatalf("subject context: %v", err)
	}
	return sec
}

// committed runs fn inside one stamped transaction and fails the test when
// it errors: the shape the engine's own commit paths use. The callback
// receives the transaction's own context, which carries the security
// context and the stamp the Runner writes.
func committed(t *testing.T, pool *persistence.Pool, ctx context.Context, fn func(ctx context.Context, r persistence.Runner) error) {
	t.Helper()
	if err := pool.WithRunnerTx(ctx, fn); err != nil {
		t.Fatalf("the caller's transaction failed: %v", err)
	}
}

// jsonEquivalent proves two JSON documents are the same document: the
// database stores documents as jsonb, which renders in its canonical form
// with normalised whitespace and key order, so the honest comparison is
// semantic, not byte-wise.
func jsonEquivalent(t *testing.T, have, want []byte) {
	t.Helper()
	var parsedHave, parsedWant any
	if err := json.Unmarshal(have, &parsedHave); err != nil {
		t.Fatalf("the stored document is not JSON: %v", err)
	}
	if err := json.Unmarshal(want, &parsedWant); err != nil {
		t.Fatalf("the expected document is not JSON: %v", err)
	}
	if !reflect.DeepEqual(parsedHave, parsedWant) {
		t.Fatalf("the document must round-trip semantically: %s vs %s", have, want)
	}
}

// newPolicyRecord builds one complete system-shaped policy version.
func newPolicyRecord(tb testing.TB, at time.Time) lifecyclemodel.PolicyRecord {
	tb.Helper()
	stamp := stored(at)
	return lifecyclemodel.PolicyRecord{
		PolicyID:      lifecyclemodel.NewPolicyID(),
		Version:       1,
		AppliesShape:  lifecyclemodel.AppliesSystem,
		Document:      []byte(`{"v":1,"policy":"fixture.standard"}`),
		EffectiveFrom: stamp,
		State:         lifecyclemodel.PolicyActive,
		CreatedBy:     identity.NewPrincipalID(),
		CreatedAt:     stamp,
	}
}

// newRecord builds one complete policy-triggered transition record.
func newRecord(tb testing.TB, object objectstore.ObjectID, state objectstore.ObjectState, at time.Time) lifecyclemodel.LifecycleRecord {
	tb.Helper()
	policy := lifecyclemodel.NewPolicyID()
	return lifecyclemodel.LifecycleRecord{
		ID:            lifecyclemodel.NewLifecycleRecordID(),
		Tenant:        identity.PlatformTenantID,
		Object:        object,
		State:         state,
		EnteredAt:     stored(at),
		TriggerKind:   lifecyclemodel.TriggerPolicy,
		TriggerRef:    policy.String(),
		TriggerRule:   "age-timer",
		PolicyRef:     policy,
		PolicyVersion: 1,
	}
}

// newEventRecord builds one complete per-object event.
func newEventRecord(tb testing.TB, object objectstore.ObjectID, seq int, eventType lifecyclemodel.EventType, at time.Time) lifecyclemodel.EventRecord {
	tb.Helper()
	return lifecyclemodel.EventRecord{
		ID:             lifecyclemodel.NewEventID(),
		Tenant:         identity.PlatformTenantID,
		Object:         object,
		Seq:            seq,
		Type:           eventType,
		PayloadVersion: 1,
		Payload:        []byte(`{"v":1,"facts":{"fixture":true}}`),
		OccurredAt:     stored(at),
		RecordedAt:     stored(at),
		Correlation:    fmt.Sprintf("fixture-%d", seq),
	}
}

// newEdgeRecord builds one complete pinned lineage edge.
func newEdgeRecord(tb testing.TB, derived objectstore.ObjectID, input objectstore.ObjectID, at time.Time) lifecyclemodel.LineageRecord {
	tb.Helper()
	return lifecyclemodel.LineageRecord{
		ID:            lifecyclemodel.NewLineageEdgeID(),
		Tenant:        identity.PlatformTenantID,
		DerivedObject: derived,
		InputObject:   input,
		InputVersion:  2,
		BindingMode:   lifecyclemodel.BindingPinned,
		TransformKind: "fixture.embed",
		TransformRun:  "run-fixture",
		ValidFrom:     stored(at),
	}
}

// newRecoveryRecord builds one complete running drill record.
func newRecoveryRecord(tb testing.TB, at time.Time) lifecyclemodel.RecoveryRecord {
	tb.Helper()
	return lifecyclemodel.RecoveryRecord{
		ID:           lifecyclemodel.NewRecoveryID(),
		ManifestKind: lifecyclemodel.ManifestDrill,
		Manifest:     []byte(`{"v":1,"sample":2}`),
		StartedAt:    stored(at),
		Outcome:      lifecyclemodel.OutcomeRunning,
	}
}

// TestNewRejectsNilPool proves the construction gate.
func TestNewRejectsNilPool(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("a nil pool must be rejected at construction")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeNilPool {
		t.Fatalf("expected %s, got %v", codeNilPool, err)
	}
}

// TestNoContextIsAFault proves the store refuses unauthenticated calls with
// the fixed fault before any SQL runs, on both the read and the write
// surface.
func TestNoContextIsAFault(t *testing.T) {
	store, err := New(newTestPool(t))
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	if _, err := store.Policy(context.Background(), lifecyclemodel.NewPolicyID(), 1); err == nil {
		t.Fatal("a contextless read must be refused")
	} else {
		var fault *faults.Fault
		if !errors.As(err, &fault) || fault.Code() != codeNoContext || fault.Category() != faults.CategoryValidation {
			t.Fatalf("expected the no-context validation fault, got %v", err)
		}
	}
	// The write surface refuses the same way, and the refusal happens
	// before the Runner is ever touched.
	if _, err := store.InsertPolicy(context.Background(), nil, newPolicyRecord(t, now())); err == nil {
		t.Fatal("a contextless write must be refused")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeNoContext {
		t.Fatalf("expected %s on the write surface, got %v", codeNoContext, err)
	}
}

// TestMigrationsAreIdempotent proves a second pool over the same database
// reuses the applied history instead of re-running it.
func TestMigrationsAreIdempotent(t *testing.T) {
	dsn := createTestDatabase(t)
	ctx := context.Background()
	first, err := persistence.New(testSettings(), testScope(t, dsn), testLogger(t), testMigrations())
	if err != nil {
		t.Fatalf("new first pool: %v", err)
	}
	if err := first.Start(ctx); err != nil {
		t.Fatalf("start first pool: %v", err)
	}
	second, err := persistence.New(testSettings(), testScope(t, dsn), testLogger(t), testMigrations())
	if err != nil {
		t.Fatalf("new second pool: %v", err)
	}
	if err := second.Start(ctx); err != nil {
		t.Fatalf("start second pool: %v", err)
	}
	cleanup := func(pool *persistence.Pool) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := pool.Stop(ctx); err != nil {
			t.Errorf("stop pool: %v", err)
		}
	}
	cleanup(second)
	cleanup(first)
}

// TestSeededSystemDefaultPolicy proves the migration's seed: the
// system-default policy row exists with the fixed identifier, the system
// scope, the active state, the window that opens at the storage direction's
// date and never closes, and the seed document — readable through the store
// and resolved by the active-window read.
func TestSeededSystemDefaultPolicy(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx := identity.WithContext(context.Background(), serviceContext(t))

	id, err := lifecyclemodel.ParsePolicyID(seedPolicyID)
	if err != nil {
		t.Fatalf("the fixed seed identifier must parse: %v", err)
	}
	seed, err := store.Policy(ctx, id, 1)
	if err != nil {
		t.Fatalf("the seeded policy must load: %v", err)
	}
	if seed.AppliesShape != lifecyclemodel.AppliesSystem || seed.AppliesValue != "" || !seed.AppliesTenant.IsZero() {
		t.Fatalf("the seed must carry the system scope, got %+v", seed)
	}
	if seed.State != lifecyclemodel.PolicyActive {
		t.Fatalf("the seed must be active, got %s", seed.State)
	}
	from, err := time.Parse(time.RFC3339, seedPolicyFrom)
	if err != nil {
		t.Fatalf("the seed's window must parse: %v", err)
	}
	if !seed.EffectiveFrom.Equal(from) || !seed.EffectiveTo.IsZero() {
		t.Fatalf("the seed's window must open at the direction's date and never close, got %+v", seed)
	}
	jsonEquivalent(t, seed.Document, []byte(seedPolicyDocument))

	// The seed resolves through the active-window read, for service actors
	// of every tenant.
	active, err := store.ActivePolicies(ctx, now())
	if err != nil {
		t.Fatalf("resolve active policies: %v", err)
	}
	found := false
	for _, rec := range active {
		if rec.PolicyID == id && rec.Version == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("the seeded system default must be in force, got %+v", active)
	}
	foreign := identity.WithContext(context.Background(), foreignServiceContext(t))
	foreignActive, err := store.ActivePolicies(foreign, now())
	if err != nil {
		t.Fatalf("resolve active policies as a foreign service context: %v", err)
	}
	found = false
	for _, rec := range foreignActive {
		if rec.PolicyID == id {
			found = true
		}
	}
	if !found {
		t.Fatal("the seeded system default must resolve for a foreign tenant's service context")
	}
	// The seed's own registry answers the seeded id with version two
	// nothing: activating it appends the second version and closes the
	// seed's window — the versioning discipline applies to the seed too.
	activated, err := func() (lifecyclemodel.PolicyRecord, error) {
		var next lifecyclemodel.PolicyRecord
		err := pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
			var activateErr error
			next, activateErr = store.ActivatePolicy(ctx, r, id, 1, []byte(`{"v":1,"policy":"system-default","transitions":[]}`), identity.NewPrincipalID(), stored(now()))
			return activateErr
		})
		return next, err
	}()
	if err != nil {
		t.Fatalf("activating the seed must append: %v", err)
	}
	if activated.Version != 2 {
		t.Fatalf("the seed's activation must append the second version, got %d", activated.Version)
	}
	seedAfter, err := store.Policy(ctx, id, 1)
	if err != nil {
		t.Fatalf("reload the seed after activation: %v", err)
	}
	if seedAfter.EffectiveTo.IsZero() {
		t.Fatal("the seed's window must close under its successor")
	}
}

// TestEventSequenceRaceMapsToConflict proves the sequence fence's live
// race: a holder appends inside a transaction it keeps open, a racer
// presents the same sequence on another connection, and whichever way the
// contention resolves — the racer blocks on the unique entry and loses, or
// it arrives late and loses the fence — the answer is the retryable
// ErrSeqConflict, and the retry with the moved sequence lands.
func TestEventSequenceRaceMapsToConflict(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	peer, err := New(pool)
	if err != nil {
		t.Fatalf("new peer store: %v", err)
	}
	ctx := identity.WithContext(context.Background(), serviceContext(t))
	object := objectstore.NewObjectID()
	first := newEventRecord(t, object, 1, lifecyclemodel.EventObjectCommitted, now())
	racerEvent := newEventRecord(t, object, 1, lifecyclemodel.EventObjectArchived, now())

	// The holder appends the first event and keeps the transaction open,
	// holding the unique index entry.
	inserted := make(chan struct{})
	release := make(chan struct{})
	holder := make(chan error, 1)
	go func() {
		holder <- pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
			if err := store.AppendEvent(ctx, r, first); err != nil {
				return err
			}
			close(inserted)
			<-release
			return nil
		})
	}()
	<-inserted

	// The racer presents the same sequence through the peer. Whether it
	// blocks on the entry the holder holds and takes the unique violation,
	// or arrives after the holder's commit and takes the fence's refusal,
	// the sentinel is the same and the race cannot flake.
	racer := make(chan error, 1)
	go func() {
		racer <- pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
			return peer.AppendEvent(ctx, r, racerEvent)
		})
	}()
	time.Sleep(200 * time.Millisecond)
	close(release)
	if err := <-holder; err != nil {
		t.Fatalf("the holder's append must commit: %v", err)
	}
	if err := <-racer; !errors.Is(err, lifecyclemodel.ErrSeqConflict) {
		t.Fatalf("the racer must take the conflict sentinel, got %v", err)
	}
	// The retry with the moved sequence lands.
	retry := newEventRecord(t, object, 2, lifecyclemodel.EventObjectArchived, now())
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.AppendEvent(ctx, r, retry)
	})
	last, err := store.LatestSeq(ctx, identity.PlatformTenantID, object)
	if err != nil || last != 2 {
		t.Fatalf("the sequence must be two after the retry: %v %d", err, last)
	}
}

// TestClaimSkipsLockedRows proves the sweeper claim's SKIP LOCKED shape
// live: a transaction holding the claimed rows makes a concurrent claim
// skip them — answering nothing rather than blocking or double-claiming —
// and the rows are claimable again once the holding transaction ends.
func TestClaimSkipsLockedRows(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	peer, err := New(pool)
	if err != nil {
		t.Fatalf("new peer store: %v", err)
	}
	ctx := identity.WithContext(context.Background(), serviceContext(t))
	platform := identity.PlatformTenantID
	objects := []objectstore.ObjectID{objectstore.NewObjectID(), objectstore.NewObjectID(), objectstore.NewObjectID()}
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		for i, object := range objects {
			if _, err := store.InsertLifecycleRecord(ctx, r, newRecord(t, object, objectstore.ObjectActive, now().Add(-time.Duration(i+1)*time.Hour))); err != nil {
				return err
			}
		}
		return nil
	})

	// The holder claims every candidate and keeps the transaction open.
	claimed := make(chan struct{})
	release := make(chan struct{})
	holder := make(chan error, 1)
	go func() {
		holder <- pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
			rows, err := store.ClaimDueTransitions(ctx, r, platform, 10)
			if err != nil {
				return err
			}
			if len(rows) != len(objects) {
				return fmt.Errorf("the holder must claim every candidate, got %d", len(rows))
			}
			close(claimed)
			<-release
			return nil
		})
	}()
	<-claimed

	// The peer's claim skips the locked rows and answers nothing.
	var skipped []lifecyclemodel.LifecycleRecord
	skippedErr := make(chan error, 1)
	go func() {
		skippedErr <- pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
			rows, err := peer.ClaimDueTransitions(ctx, r, platform, 10)
			skipped = rows
			return err
		})
	}()
	time.Sleep(200 * time.Millisecond)
	if err := <-skippedErr; err != nil {
		t.Fatalf("the concurrent claim must answer cleanly: %v", err)
	}
	if len(skipped) != 0 {
		t.Fatalf("a concurrent claim must skip the locked candidates, got %+v", skipped)
	}
	// The holder's transaction ends without applying anything, and the
	// candidates are claimable again — the claim writes nothing; applying
	// is the engine's half.
	close(release)
	if err := <-holder; err != nil {
		t.Fatalf("the holder's claim must commit: %v", err)
	}
	var reclaimed []lifecyclemodel.LifecycleRecord
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		var err error
		reclaimed, err = store.ClaimDueTransitions(ctx, r, platform, 10)
		return err
	})
	if len(reclaimed) != len(objects) {
		t.Fatalf("the candidates must be claimable again, got %+v", reclaimed)
	}
}

// TestRowLevelSecurityDeniesUnstampedAccess proves the database's wall
// directly: through the shared pool, outside the store, an unstamped
// statement over every datalifecycle table sees no rows — a clean deny,
// never an error — on the pool's own non-superuser application-role
// connection, the owner the FORCE clause binds. A stamped service
// transaction sees the rows its stamp is allowed to see; a foreign
// tenant's stamp sees the global registries but none of the platform
// tenant's student rows; a subject stamp sees nothing anywhere.
func TestRowLevelSecurityDeniesUnstampedAccess(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx := context.Background()
	service := identity.WithContext(ctx, serviceContext(t))
	object := objectstore.NewObjectID()
	committed(t, pool, service, func(ctx context.Context, r persistence.Runner) error {
		if _, err := store.InsertPolicy(ctx, r, newPolicyRecord(t, now())); err != nil {
			return err
		}
		if _, err := store.InsertLifecycleRecord(ctx, r, newRecord(t, object, objectstore.ObjectActive, now())); err != nil {
			return err
		}
		if err := store.AppendEvent(ctx, r, newEventRecord(t, object, 1, lifecyclemodel.EventObjectCommitted, now())); err != nil {
			return err
		}
		if _, err := store.InsertLineage(ctx, r, newEdgeRecord(t, objectstore.NewObjectID(), object, now())); err != nil {
			return err
		}
		_, err := store.InsertRecoveryRecord(ctx, r, newRecoveryRecord(t, now()))
		return err
	})

	// Unstamped, outside any transaction: no rows, no error — on all five
	// tables, student and global alike.
	for _, probe := range []struct {
		statement string
		table     string
	}{
		{"SELECT count(*) FROM lifecycle_policies", "lifecycle_policies"},
		{"SELECT count(*) FROM lifecycle_records", "lifecycle_records"},
		{"SELECT count(*) FROM lifecycle_events", "lifecycle_events"},
		{"SELECT count(*) FROM lineage_edges", "lineage_edges"},
		{"SELECT count(*) FROM recovery_records", "recovery_records"},
	} {
		var unstamped int
		if err := pool.QueryRow(ctx, probe.statement).Scan(&unstamped); err != nil {
			t.Fatalf("unstamped count over %s: %v", probe.table, err)
		}
		if unstamped != 0 {
			t.Fatalf("an unstamped statement over %s must see no rows, saw %d", probe.table, unstamped)
		}
	}

	// Unstamped inside a transaction: still no rows.
	var unstampedTx int
	err = pool.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM lifecycle_events").Scan(&unstampedTx)
	})
	if err != nil {
		t.Fatalf("unstamped transactional count: %v", err)
	}
	if unstampedTx != 0 {
		t.Fatalf("an unstamped transaction must see no rows, saw %d", unstampedTx)
	}

	// Stamped as the service: the tenant's student rows appear, and the two
	// global registries appear too — the seeded system default makes the
	// policy count at least two.
	stamp := identity.StampOf(serviceContext(t))
	var records, events, edges, policies, recoveries int
	err = pool.WithTx(persistence.WithStamp(ctx, stamp), func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM lifecycle_records").Scan(&records); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM lifecycle_events").Scan(&events); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM lineage_edges").Scan(&edges); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM lifecycle_policies").Scan(&policies); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT count(*) FROM recovery_records").Scan(&recoveries)
	})
	if err != nil {
		t.Fatalf("stamped counts: %v", err)
	}
	if records != 1 || events != 1 || edges != 1 || recoveries != 1 {
		t.Fatalf("the service-stamped transaction must see the tenant's rows: %d %d %d %d", records, events, edges, recoveries)
	}
	if policies < 2 {
		t.Fatalf("the service-stamped transaction must see the seeded and inserted policies, saw %d", policies)
	}

	// A stamp of a foreign tenant sees none of the platform tenant's
	// student rows, and the global registries still appear: the registries'
	// wall is the actor kind, not the tenant.
	foreign := identity.StampOf(foreignServiceContext(t))
	var foreignRecords, foreignPolicies int
	err = pool.WithTx(persistence.WithStamp(ctx, foreign), func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM lifecycle_records").Scan(&foreignRecords); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT count(*) FROM lifecycle_policies").Scan(&foreignPolicies)
	})
	if err != nil {
		t.Fatalf("foreign-stamped counts: %v", err)
	}
	if foreignRecords != 0 {
		t.Fatalf("a foreign tenant's stamp must see no student rows, saw %d", foreignRecords)
	}
	if foreignPolicies != policies {
		t.Fatalf("the global registries must appear for the foreign service stamp, saw %d of %d", foreignPolicies, policies)
	}

	// A subject stamp sees nothing anywhere: the student tables carry no
	// subject-facing read surface, and the global registries answer the
	// service actor kind only.
	subject := identity.StampOf(subjectContext(t, identity.NewPrincipalID()))
	var subjectRecords, subjectPolicies int
	err = pool.WithTx(persistence.WithStamp(ctx, subject), func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM lifecycle_records").Scan(&subjectRecords); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT count(*) FROM lifecycle_policies").Scan(&subjectPolicies)
	})
	if err != nil {
		t.Fatalf("subject-stamped counts: %v", err)
	}
	if subjectRecords != 0 || subjectPolicies != 0 {
		t.Fatalf("a subject stamp must see nothing, saw %d records and %d policies", subjectRecords, subjectPolicies)
	}
}

// TestPoliciesUseTheStampedSettings proves the migration policies read the
// same session variable names the persistence stamp writes, so the two
// halves of the wall cannot drift apart silently — the identity suite's
// probe, over the datalifecycle's four steps.
func TestPoliciesUseTheStampedSettings(t *testing.T) {
	joined := migrationLifecycleV1 + migrationLifecycleV2 +
		migrationLifecycleV3 + migrationLifecycleV4
	// The datalifecycle's walls read the tenant and the actor kind; the
	// policies carry no subject-facing read surface at all, so the
	// principal stamp is deliberately absent from every step.
	for _, name := range []string{
		stampTenantName,
		stampActorKindName,
	} {
		if !strings.Contains(joined, name) {
			t.Errorf("the datalifecycle migrations must read the stamped setting %s", name)
		}
	}
	if strings.Contains(joined, stampPrincipalName) {
		t.Errorf("the datalifecycle steps carry no owner policy; a principal-scoped read surface would be a new owner decision")
	}
}

// TestTablesCarryForcedSecurityAndPolicies proves the walls on the live
// catalog: every one of the five tables carries ENABLE and FORCE row-level
// security and at least one policy, and every service policy's own
// expression reads the stamped settings it must read.
func TestTablesCarryForcedSecurityAndPolicies(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	for _, table := range []string{
		"lifecycle_policies", "lifecycle_records", "lifecycle_events",
		"lineage_edges", "recovery_records",
	} {
		var enabled, forced bool
		// PostgreSQL 18 renames the catalog's force flag to relforcerowsecurity
		// and makes owner-subject row security the default; the migrations'
		// ENABLE and FORCE clauses set both flags, and the unstamped-access
		// probe proves the force semantics behaviourally: the pool connects as
		// the tables' own non-superuser owner and still sees nothing
		// unstamped.
		if err := pool.QueryRow(ctx,
			"SELECT relrowsecurity, relforcerowsecurity FROM pg_class WHERE relname = $1", table).
			Scan(&enabled, &forced); err != nil {
			t.Fatalf("probe %s: %v", table, err)
		}
		if !enabled || !forced {
			t.Errorf("table %s must carry ENABLE and FORCE row level security", table)
		}
		var policies int
		if err := pool.QueryRow(ctx,
			"SELECT count(*) FROM pg_policies WHERE tablename = $1", table).Scan(&policies); err != nil {
			t.Fatalf("count policies on %s: %v", table, err)
		}
		if policies == 0 {
			t.Errorf("table %s must carry at least one row-level security policy", table)
		}
	}

	// The per-policy probe: each policy's USING and WITH CHECK expressions
	// read exactly the stamped settings its table's wall is built on.
	probes := []struct {
		table  string
		policy string
		reads  []string
	}{
		{"lifecycle_policies", "lifecycle_policies_service", []string{stampActorKindName}},
		{"lifecycle_records", "lifecycle_records_service", []string{stampTenantName, stampActorKindName}},
		{"lifecycle_events", "lifecycle_events_service", []string{stampTenantName, stampActorKindName}},
		{"lineage_edges", "lineage_edges_service", []string{stampTenantName, stampActorKindName}},
		{"recovery_records", "recovery_records_service", []string{stampActorKindName}},
	}
	for _, probe := range probes {
		var expression string
		if err := pool.QueryRow(ctx,
			"SELECT qual || ' ' || coalesce(with_check, '') FROM pg_policies WHERE tablename = $1 AND policyname = $2",
			probe.table, probe.policy).Scan(&expression); err != nil {
			t.Fatalf("read policy %s on %s: %v", probe.policy, probe.table, err)
		}
		for _, setting := range probe.reads {
			if !strings.Contains(expression, setting) {
				t.Errorf("policy %s on %s must read the stamped setting %s", probe.policy, probe.table, setting)
			}
		}
	}
}

// TestEventsCheckRefusesReservedTypeAtTheDatabase proves the emit guard's
// second wall directly: the events table's CHECK constraint carries only
// the seventeen shipped types, so a reserved type is refused by the
// database itself, through a stamped transaction, with the wrapped
// validation fault — and the refusal rolls back with its transaction.
func TestEventsCheckRefusesReservedTypeAtTheDatabase(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	stamp := identity.StampOf(serviceContext(t))
	object := objectstore.NewObjectID()
	at := stored(now())
	insert := func(eventType string) error {
		return pool.WithTx(persistence.WithStamp(ctx, stamp), func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx,
				`INSERT INTO lifecycle_events (
                                    event_id, tenant_id, object_id, seq, type, payload_version,
                                    payload, occurred_at, recorded_at, correlation)
                                    VALUES ($1, $2, $3, 1, $4, 1, '{"v":1}', $5, $5, '')`,
				uuid.New(), identity.PlatformTenantID, object, eventType, at)
			return err
		})
	}
	// A shipped type lands through the raw surface.
	if err := insert("object.committed"); err != nil {
		t.Fatalf("a shipped type must land at the database level: %v", err)
	}
	// The reserved types are refused: no shipped code path may emit one,
	// and the database CHECK is the proof's ground truth. The raw statement
	// surfaces the driver's own error; the persistence translation is the
	// same one the store applies to its own statements.
	for _, reserved := range []string{
		"object.purge.requested", "object.purged", "subject.erasure.requested",
		"erasure.propagation.completed", "erasure.propagation.failed",
		"derivation.recomputed", "legal.hold.applied", "legal.hold.released",
	} {
		translated := persistence.Translate(insert(reserved))
		if code, ok := faults.CodeOf(translated); !ok || code != codeIntegrityFault {
			t.Fatalf("the reserved type %s must be refused by the CHECK as the integrity fault, got %v", reserved, translated)
		} else if category, _, classified := faults.Classify(translated); !classified || category != faults.CategoryValidation {
			t.Fatalf("the CHECK refusal must classify as validation, got %v", translated)
		}
	}
	// The refusals rolled back: the object's history carries the one
	// shipped event only.
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	service := identity.WithContext(ctx, serviceContext(t))
	last, err := store.LatestSeq(service, identity.PlatformTenantID, object)
	if err != nil || last != 1 {
		t.Fatalf("the refused inserts must leave the sequence at one: %v %d", err, last)
	}
}

// TestRecordsCheckRefusesReservedState proves the transition history's
// state CHECK the same way: the five shipped states land, the reserved
// deletion-stage state is refused by the database itself.
func TestRecordsCheckRefusesReservedState(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	stamp := identity.StampOf(serviceContext(t))
	at := stored(now())
	insert := func(state string) error {
		return pool.WithTx(persistence.WithStamp(ctx, stamp), func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx,
				`INSERT INTO lifecycle_records (
                                    id, tenant_id, object_id, state, entered_at, trigger_kind,
                                    trigger_ref, trigger_rule, policy_id, policy_version)
                                    VALUES ($1, $2, $3, $4, $5, 'operator', $6, '', NULL, 0)`,
				uuid.New(), identity.PlatformTenantID, objectstore.NewObjectID(), state, at,
				identity.NewPrincipalID().String())
			return err
		})
	}
	if err := insert("active"); err != nil {
		t.Fatalf("a shipped state must land at the database level: %v", err)
	}
	translated := persistence.Translate(insert("purge_pending"))
	if code, ok := faults.CodeOf(translated); !ok || code != codeIntegrityFault {
		t.Fatalf("the reserved state must be refused by the CHECK as the integrity fault, got %v", translated)
	}
}

// TestContractSuite runs the shared contract suite against two stores over
// one pool and one database, isolation probes included: the pair's
// transaction surface is the pool's own Runner transaction, the one agreed
// way the engine's commit paths span the store's statements. Each section's
// factory call provisions its own fresh database — the suite's sections are
// born with their state — and the test's own driver owns the provisioning,
// because the pool harness here is typed against testing.TB while the
// factory receives the suite's structural TB.
func TestContractSuite(t *testing.T) {
	storetest.RunContract(t, func(storetest.TB) storetest.StorePair {
		pool := newTestPool(t)
		primary, err := New(pool)
		if err != nil {
			t.Fatalf("new primary store: %v", err)
		}
		peer, err := New(pool)
		if err != nil {
			t.Fatalf("new peer store: %v", err)
		}
		return storetest.StorePair{Primary: primary, Peer: peer, InTx: pool.WithRunnerTx}
	}, now)
}
