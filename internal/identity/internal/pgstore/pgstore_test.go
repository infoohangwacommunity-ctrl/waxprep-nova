package pgstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/storetest"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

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
// the database clock.
func now() time.Time { return time.Now().UTC() }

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
func testLogger(tb storetest.TB) *logging.Logger {
	tb.Helper()
	logger, err := logging.New(slog.LevelInfo, io.Discard)
	if err != nil {
		tb.Fatalf("logger: %v", err)
	}
	return logger
}

// databaseDSN reads the test database service connection URL.
func databaseDSN(tb storetest.TB) string {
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
func createTestDatabase(tb storetest.TB) string {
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
	name := fmt.Sprintf("waxprep_test_identity_pgstore_%d", dbCounter.Add(1))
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

// withDatabaseURL rewrites the URL's path segment to the database name.
func withDatabaseURL(base string, database string) string {
	parsed, err := url.Parse(base)
	if err != nil {
		return base
	}
	parsed.Path = database
	return parsed.String()
}

// testScope resolves a secrets scope carrying exactly the supplied
// connection URL, so the pool consumes its credential the way production
// does.
func testScope(tb storetest.TB, dsn string) *secrets.Scope {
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
// identity steps begin at six because jobs and scheduler hold one through
// five in production. The placeholder owns no tables and changes nothing.
var migrationHistoryFloor = persistence.Migration{
	Version:       1,
	Name:          "identity-tests-floor",
	Owner:         "internal/identity-tests",
	SQL:           "SELECT 1",
	Compatibility: persistence.CompatibilityCompatible,
}

// testMigrations assembles the test pools' migration list: the floor
// placeholder plus the identity steps.
func testMigrations() []persistence.Migration {
	return append([]persistence.Migration{migrationHistoryFloor}, Migrations()...)
}

// newTestPool constructs a started pool over a fresh database with the
// identity migrations applied.
func newTestPool(tb storetest.TB) *persistence.Pool {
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

// contractPair builds the pair the contract suite runs against: the primary
// store and a second store over the same pool, which is what makes the
// suite's cross-instance tests prove the cross-server guarantees.
func contractPair(tb storetest.TB) storetest.StorePair {
	tb.Helper()
	pool := newTestPool(tb)
	primary, err := New(pool)
	if err != nil {
		tb.Fatalf("new primary store: %v", err)
	}
	peer, err := New(pool)
	if err != nil {
		tb.Fatalf("new peer store: %v", err)
	}
	return storetest.StorePair{Primary: primary, Peer: peer}
}

// serviceContext builds the test service security context.
func serviceContext(tb testing.TB) identitymodel.SecurityContext {
	tb.Helper()
	sec, err := identitymodel.NewSecurityContext(
		identitymodel.NewPrincipalID(), identitymodel.KindService,
		identitymodel.PlatformTenantID, identitymodel.SessionID{},
		identitymodel.TrustService, identitymodel.BasisVaultCredential)
	if err != nil {
		tb.Fatalf("service context: %v", err)
	}
	return sec
}

// newPrincipalRecord builds one complete student principal record.
func newPrincipalRecord(tb testing.TB) identitymodel.Principal {
	tb.Helper()
	return identitymodel.Principal{
		ID:        identitymodel.NewPrincipalID(),
		Kind:      identitymodel.KindStudent,
		Tenant:    identitymodel.PlatformTenantID,
		CreatedAt: now(),
		UpdatedAt: now(),
		Version:   1,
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

// TestContractSuite runs the shared contract suite against two stores over
// one pool and one database, isolation probes included.
func TestContractSuite(t *testing.T) {
	storetest.RunContract(t, func(t storetest.TB) storetest.StorePair {
		pair := contractPair(t)
		if pair.Primary == nil || pair.Peer == nil {
			t.Fatal("the contract pair must carry both stores")
		}
		return pair
	}, now)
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

// TestRowLevelSecurityDeniesUnstampedAccess proves the database's wall
// directly: through the shared pool, outside the store, an unstamped
// statement over the identity tables sees no rows — a clean deny, never an
// error — while a stamped transaction sees the rows its stamp is allowed to
// see. This is the wall underneath the store's typed enforcement.
func TestRowLevelSecurityDeniesUnstampedAccess(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx := context.Background()
	service := identitymodel.WithContext(ctx, serviceContext(t))
	if _, err := store.CreatePrincipal(service, newPrincipalRecord(t)); err != nil {
		t.Fatalf("create principal: %v", err)
	}
	// Unstamped, outside any transaction: no rows, no error.
	var unstamped int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM principals").Scan(&unstamped); err != nil {
		t.Fatalf("unstamped count: %v", err)
	}
	if unstamped != 0 {
		t.Fatalf("an unstamped statement must see no rows, saw %d", unstamped)
	}
	// Unstamped inside a transaction: still no rows.
	var unstampedTx int
	err = pool.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM principals").Scan(&unstampedTx)
	})
	if err != nil {
		t.Fatalf("unstamped transactional count: %v", err)
	}
	if unstampedTx != 0 {
		t.Fatalf("an unstamped transaction must see no rows, saw %d", unstampedTx)
	}
	// Stamped as the service: the row is visible.
	stamp := persistence.Stamp{
		TenantID:    identitymodel.PlatformTenantID.String(),
		PrincipalID: serviceContext(t).Principal().String(),
		ActorKind:   string(identitymodel.KindService),
	}
	var stamped int
	err = pool.WithTx(persistence.WithStamp(ctx, stamp), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM principals").Scan(&stamped)
	})
	if err != nil {
		t.Fatalf("stamped count: %v", err)
	}
	if stamped != 1 {
		t.Fatalf("the service-stamped transaction must see the platform tenant's rows, saw %d", stamped)
	}
	// A subject stamp sees only its own row: the owner policy.
	subject := newPrincipalRecord(t)
	if _, err := store.CreatePrincipal(service, subject); err != nil {
		t.Fatalf("create subject principal: %v", err)
	}
	subjectStamp := persistence.Stamp{
		TenantID:    identitymodel.PlatformTenantID.String(),
		PrincipalID: subject.ID.String(),
		ActorKind:   string(identitymodel.KindStudent),
	}
	var owned int
	err = pool.WithTx(persistence.WithStamp(ctx, subjectStamp), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM principals").Scan(&owned)
	})
	if err != nil {
		t.Fatalf("subject-stamped count: %v", err)
	}
	if owned != 1 {
		t.Fatalf("a subject stamp must see exactly its own principal row, saw %d", owned)
	}
}

// TestPoliciesUseTheStampedSettings proves the migration policies read the
// same session variable names the persistence stamp writes, so the two
// halves of the wall cannot drift apart silently.
func TestPoliciesUseTheStampedSettings(t *testing.T) {
	joined := migrationIdentityV1 + migrationIdentityV2 + migrationIdentityV3 +
		migrationIdentityV4 + migrationIdentityV5 + migrationIdentityV6
	for _, name := range []string{
		identitymodel.StampTenantName,
		identitymodel.StampPrincipalName,
		identitymodel.StampActorKindName,
	} {
		if !strings.Contains(joined, name) {
			t.Errorf("the identity migrations must read the stamped setting %s", name)
		}
	}
}

// TestDayOneGrantSeedAgreesWithTheModel proves the DDL seed and the
// in-memory seed carry the same grant set: drift between them fails a named
// test, not a security review.
func TestDayOneGrantSeedAgreesWithTheModel(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx := identitymodel.WithContext(context.Background(), serviceContext(t))
	grants, err := store.Grants(ctx, identitymodel.PlatformTenantID)
	if err != nil {
		t.Fatalf("load grants: %v", err)
	}
	if len(grants) != len(identitymodel.DayOneGrantRecords()) {
		t.Fatalf("the database seed and the model seed disagree: %d vs %d",
			len(grants), len(identitymodel.DayOneGrantRecords()))
	}
	byAction := map[identitymodel.Action]identitymodel.AccessGrant{}
	for _, grant := range grants {
		byAction[grant.Action] = grant
	}
	for _, want := range identitymodel.DayOneGrantRecords() {
		have, ok := byAction[want.Action]
		if !ok {
			t.Fatalf("the database seed is missing the %s grant", want.Action)
		}
		if have.ID != want.ID || have.SubjectShape != want.SubjectShape ||
			have.SubjectPrincipalKind != want.SubjectPrincipalKind ||
			have.ResourceShape != want.ResourceShape || have.ResourceTenant != want.ResourceTenant {
			t.Fatalf("the %s grant drifted between the seeds: %+v vs %+v", want.Action, have, want)
		}
		// The Stage 08 additions carry their own granted-at — the
		// founder's storage direction date — so the seeds must agree
		// on that field too, as instants: a scanned timestamp carries
		// the connection's location, and instant equality is the
		// honest comparison. Compatibility and version join the drift
		// comparison for the same reason: every declared field of the
		// seed rows, or the agreement proves less than it claims.
		if !have.GrantedAt.Equal(want.GrantedAt) || have.Compatibility != want.Compatibility ||
			have.Version != want.Version {
			t.Fatalf("the %s grant drifted between the seeds: %+v vs %+v", want.Action, have, want)
		}
	}
	// The reserved Stage 08 verbs carry grants on neither side: the DDL
	// seeds no row for them and the model records no record.
	for _, reserved := range []identitymodel.Action{
		identitymodel.ActionObjectRead, identitymodel.ActionObjectWrite,
		identitymodel.ActionKindRegister, identitymodel.ActionPolicyActivate,
		identitymodel.ActionObjectPurge,
	} {
		if _, seeded := byAction[reserved]; seeded {
			t.Fatalf("the reserved action %s must carry no seeded grant", reserved)
		}
	}
}

// TestNoContextIsAFault proves the store refuses unauthenticated calls with
// the fixed fault before any SQL runs.
func TestNoContextIsAFault(t *testing.T) {
	store, err := New(newTestPool(t))
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	if _, err := store.Principal(context.Background(), identitymodel.NewPrincipalID()); err == nil {
		t.Fatal("a contextless read must be refused")
	} else {
		var fault *faults.Fault
		if !errors.As(err, &fault) || fault.Code() != codeNoContext || fault.Category() != faults.CategoryAuthorization {
			t.Fatalf("expected the no-context authorization fault, got %v", err)
		}
	}
}
