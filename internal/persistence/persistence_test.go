package persistence

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// testDSNDefault is the local development default for the test database
// service; CI provisions the same shape through the workflow service
// definition.
const testDSNDefault = "postgres://waxprep@127.0.0.1:5432/postgres?sslmode=disable"

// testDSNEnvName carries the connection URL for the test database service.
const testDSNEnvName = "WAXPREP_TEST_DATABASE_URL"

// dbCounter keeps every test on its own database, so package tests can run in
// parallel without colliding.
var dbCounter atomic.Int64

// testSettings are pool settings tuned for tests: small, fast and bounded.
func testSettings() Settings {
	return Settings{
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

// testLogger builds the shared logger writing to the test's discard stream, so
// the pool logs through the same constructed channel as production.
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

// createTestDatabase provisions one empty database for the test and returns
// its connection URL. The database is dropped when the test ends.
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
	name := fmt.Sprintf("waxprep_test_persistence_%d", dbCounter.Add(1))
	admin, err := pgx.ConnectConfig(context.Background(), withDatabase(cfg, adminDatabase))
	if err != nil {
		tb.Fatalf("connect admin: %v", err)
	}
	tb.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = admin.Exec(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", name))
		_ = admin.Close(ctx)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := admin.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s", name)); err != nil {
		tb.Fatalf("create database: %v", err)
	}
	return withDatabaseURL(base, name)
}

// withDatabase copies the parsed config with a different database name.
func withDatabase(cfg *pgx.ConnConfig, database string) *pgx.ConnConfig {
	copied := cfg.Copy()
	copied.Database = database
	return copied
}

// withDatabaseURL rewrites the URL's path segment to the database name. The
// test URLs are ordinary postgres:// URLs, so the first path segment is the
// database.
func withDatabaseURL(base string, database string) string {
	parsed, err := url.Parse(base)
	if err != nil {
		return base
	}
	parsed.Path = database
	return parsed.String()
}

// testScope resolves a secrets scope that carries exactly the supplied
// connection URL, so the pool consumes its credential the same way production
// does.
func testScope(tb testing.TB, dsn string) *secrets.Scope {
	tb.Helper()
	source := secrets.NewEnvSource(func() []string {
		return []string{"WAXPREP_SECRET_DATABASE_URL=" + dsn}
	})
	policy := secrets.Policy{AllowEnvironmentSource: true}
	vault, err := secrets.Resolve(context.Background(), source, policy, Requirement())
	if err != nil {
		tb.Fatalf("resolve vault: %v", err)
	}
	tb.Cleanup(func() { _ = vault.Close() })
	scope, err := vault.For(Consumer)
	if err != nil {
		tb.Fatalf("scope: %v", err)
	}
	return scope
}

// newTestPool constructs a started pool over a fresh database with the given
// migrations applied.
func newTestPool(tb testing.TB, migrations []Migration) *Pool {
	tb.Helper()
	scope := testScope(tb, createTestDatabase(tb))
	pool, err := New(testSettings(), scope, testLogger(tb), migrations)
	if err != nil {
		tb.Fatalf("new: %v", err)
	}
	if err := pool.Start(context.Background()); err != nil {
		tb.Fatalf("start: %v", err)
	}
	tb.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := pool.Stop(ctx); err != nil {
			tb.Errorf("stop: %v", err)
		}
	})
	return pool
}

// ownerTests is the owner identity the runner tests' histories declare.
const ownerTests = "internal/persistence-tests"

// tinyMigrations is a two-step history used by the runner tests.
func tinyMigrations() []Migration {
	return []Migration{
		{Version: 1, Name: "alpha", Owner: ownerTests, Compatibility: CompatibilityCompatible, SQL: "CREATE TABLE alpha_step (id integer PRIMARY KEY)"},
		{Version: 2, Name: "beta", Owner: ownerTests, Compatibility: CompatibilityCompatible, SQL: "CREATE TABLE beta_step (id integer PRIMARY KEY)"},
	}
}

func TestSettingsValidate(t *testing.T) {
	tests := []struct {
		name     string
		settings Settings
		wantErr  bool
	}{
		{name: "valid", settings: testSettings()},
		{name: "zero ceiling", settings: Settings{}, wantErr: true},
		{name: "floor above ceiling", settings: Settings{MinConns: 5, MaxConns: 2, ConnectTimeout: time.Second, MaxConnLifetime: time.Minute, MaxConnIdleTime: time.Minute}, wantErr: true},
		{name: "negative floor", settings: Settings{MinConns: -1, MaxConns: 2, ConnectTimeout: time.Second, MaxConnLifetime: time.Minute, MaxConnIdleTime: time.Minute}, wantErr: true},
		{name: "zero connect timeout", settings: Settings{MaxConns: 2, ConnectTimeout: 0, MaxConnLifetime: time.Minute, MaxConnIdleTime: time.Minute}, wantErr: true},
		{name: "zero lifetime", settings: Settings{MaxConns: 2, ConnectTimeout: time.Second, MaxConnLifetime: 0, MaxConnIdleTime: time.Minute}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.settings.Validate()
			if tt.wantErr && err == nil {
				t.Fatal("expected invalid settings to be rejected")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("expected valid settings, got %v", err)
			}
			if tt.wantErr {
				code, ok := faults.CodeOf(err)
				if !ok || code != codeInvalidSettings {
					t.Fatalf("expected %s, got %v", codeInvalidSettings, err)
				}
			}
		})
	}
}

func TestNewRejectsMissingInputs(t *testing.T) {
	migrations := tinyMigrations()
	if _, err := New(testSettings(), nil, testLogger(t), migrations); !hasCode(t, err, codeNilScope) {
		t.Fatalf("expected %s, got %v", codeNilScope, err)
	}
	if _, err := New(testSettings(), testScope(t, "postgres://127.0.0.1:5432/postgres"), nil, migrations); !hasCode(t, err, codeNilLogger) {
		t.Fatalf("expected %s, got %v", codeNilLogger, err)
	}
	if _, err := New(testSettings(), testScope(t, "postgres://127.0.0.1:5432/postgres"), testLogger(t), nil); !hasCode(t, err, codeNilMigrations) {
		t.Fatalf("expected %s, got %v", codeNilMigrations, err)
	}
	if _, err := New(testSettings(), testScope(t, "postgres://127.0.0.1:5432/postgres"), testLogger(t), []Migration{{Version: 2, Name: "gap", SQL: "SELECT 1"}}); !hasCode(t, err, codeMigrationConflict) {
		t.Fatalf("expected %s, got %v", codeMigrationConflict, err)
	}
	if _, err := New(testSettings(), testScope(t, "postgres://127.0.0.1:5432/postgres"), testLogger(t), []Migration{{Version: 1, Name: "empty", SQL: ""}}); !hasCode(t, err, codeMigrationSql) {
		t.Fatalf("expected %s, got %v", codeMigrationSql, err)
	}
}

func TestStartConnectsAppliesMigrationsAndReportsReady(t *testing.T) {
	pool := newTestPool(t, tinyMigrations())

	report := pool.Report(context.Background())
	if !report.Ready {
		t.Fatalf("expected ready pool, got %q", report.Detail)
	}

	var count int
	err := pool.QueryRow(context.Background(), "SELECT count(*) FROM waxprep_migrations").Scan(&count)
	if err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if count != 2 {
		t.Fatalf("expected 2 applied migrations, got %d", count)
	}

	if _, err := pool.Exec(context.Background(), "INSERT INTO alpha_step (id) VALUES ($1)", 7); err != nil {
		t.Fatalf("insert: %v", err)
	}
}

func TestStartIsOnceOnly(t *testing.T) {
	pool := newTestPool(t, tinyMigrations())
	if err := pool.Start(context.Background()); !hasCode(t, err, codeStartState) {
		t.Fatalf("expected %s, got %v", codeStartState, err)
	}
}

func TestStartFailsClosedOnUnreachableDatabase(t *testing.T) {
	scope := testScope(t, "postgres://127.0.0.1:1/postgres?sslmode=disable")
	pool, err := New(testSettings(), scope, testLogger(t), tinyMigrations())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// The pool may surface the dead endpoint at creation or at the startup
	// ping; both are the same dependency failure.
	err = pool.Start(ctx)
	code, ok := faults.CodeOf(err)
	if !ok || (code != codeConnectFailed && code != codePingFailed) {
		t.Fatalf("expected %s or %s, got %v", codeConnectFailed, codePingFailed, err)
	}
	// A failed start owns its own cleanup: the pool reports not started and
	// stop succeeds without panicking.
	if report := pool.Report(ctx); report.Ready {
		t.Fatal("expected a failed start to withdraw readiness")
	}
	if err := pool.Stop(ctx); err != nil {
		t.Fatalf("stop after failed start: %v", err)
	}
}

func TestStartRejectsMissingSecret(t *testing.T) {
	// A scope granted a different requirement lacks the pool's credential;
	// the pool must fail closed instead of guessing a location.
	other := secrets.Requirement{Name: "other-credential", Consumer: Consumer}
	source := secrets.NewEnvSource(func() []string {
		return []string{"WAXPREP_SECRET_OTHER_CREDENTIAL=placeholder"}
	})
	policy := secrets.Policy{AllowEnvironmentSource: true}
	vault, err := secrets.Resolve(context.Background(), source, policy, other)
	if err != nil {
		t.Fatalf("resolve vault: %v", err)
	}
	t.Cleanup(func() { _ = vault.Close() })
	scope, err := vault.For(Consumer)
	if err != nil {
		t.Fatalf("scope: %v", err)
	}
	pool, err := New(testSettings(), scope, testLogger(t), tinyMigrations())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := pool.Start(context.Background()); !hasCode(t, err, codeSecretMissing) {
		t.Fatalf("expected %s, got %v", codeSecretMissing, err)
	}
}

func TestStopIsIdempotentAndClosesThePool(t *testing.T) {
	pool := newTestPool(t, tinyMigrations())
	ctx := context.Background()
	if err := pool.Stop(ctx); err != nil {
		t.Fatalf("first stop: %v", err)
	}
	if err := pool.Stop(ctx); err != nil {
		t.Fatalf("second stop: %v", err)
	}
	if _, err := pool.Exec(ctx, "SELECT 1"); !hasCode(t, err, codeStopped) {
		t.Fatalf("expected %s, got %v", codeStopped, err)
	}
	if report := pool.Report(ctx); report.Ready {
		t.Fatal("expected a stopped pool to withdraw readiness")
	}
}

func TestWithTxCommitsAndRollsBack(t *testing.T) {
	pool := newTestPool(t, tinyMigrations())
	ctx := context.Background()

	err := pool.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO alpha_step (id) VALUES ($1)", 1); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("commit path: %v", err)
	}

	sentinel := errors.New("rollback me")
	err = pool.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO alpha_step (id) VALUES ($1)", 2); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected the callback error to survive unwrapped, got %v", err)
	}

	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM alpha_step").Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected 1 surviving row, got %d", count)
	}
}

func TestMigrationRunnerIsIdempotentAndConflictsOnDivergence(t *testing.T) {
	dsn := createTestDatabase(t)
	ctx := context.Background()

	// First pool applies the full history.
	first, err := New(testSettings(), testScope(t, dsn), testLogger(t), tinyMigrations())
	if err != nil {
		t.Fatalf("new first: %v", err)
	}
	if err := first.Start(ctx); err != nil {
		t.Fatalf("start first: %v", err)
	}

	// Second pool over the same database reuses the applied history without
	// re-running it.
	second, err := New(testSettings(), testScope(t, dsn), testLogger(t), tinyMigrations())
	if err != nil {
		t.Fatalf("new second: %v", err)
	}
	if err := second.Start(ctx); err != nil {
		t.Fatalf("expected idempotent restart, got %v", err)
	}
	if err := second.Stop(ctx); err != nil {
		t.Fatalf("stop second: %v", err)
	}
	if err := first.Stop(ctx); err != nil {
		t.Fatalf("stop first: %v", err)
	}

	// A renamed applied migration is a conflict, never a silent divergence.
	renamed := []Migration{
		{Version: 1, Name: "renamed", Owner: ownerTests, Compatibility: CompatibilityCompatible, SQL: tinyMigrations()[0].SQL},
		{Version: 2, Name: "beta", Owner: ownerTests, Compatibility: CompatibilityCompatible, SQL: tinyMigrations()[1].SQL},
	}
	divergent, err := New(testSettings(), testScope(t, dsn), testLogger(t), renamed)
	if err != nil {
		t.Fatalf("new divergent: %v", err)
	}
	if err := divergent.Start(ctx); !hasCode(t, err, codeMigrationConflict) {
		t.Fatalf("expected %s, got %v", codeMigrationConflict, err)
	}
	if err := divergent.Stop(ctx); err != nil {
		t.Fatalf("stop divergent: %v", err)
	}
}

func TestFailedMigrationRollsBackAndStaysUnapplied(t *testing.T) {
	broken := []Migration{
		{Version: 1, Name: "good", Owner: ownerTests, Compatibility: CompatibilityCompatible, SQL: "CREATE TABLE good_step (id integer PRIMARY KEY)"},
		{Version: 2, Name: "broken", Owner: ownerTests, Compatibility: CompatibilityCompatible, SQL: "THIS IS NOT SQL AT ALL"},
	}
	dsn := createTestDatabase(t)
	pool, err := New(testSettings(), testScope(t, dsn), testLogger(t), broken)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := pool.Start(ctx); !hasCode(t, err, codeMigrationApply) {
		t.Fatalf("expected %s, got %v", codeMigrationApply, err)
	}

	// The good step is applied and recorded; the broken one is not.
	admin, err := pgx.ConnectConfig(ctx, mustParse(t, dsn))
	if err != nil {
		t.Fatalf("admin: %v", err)
	}
	defer admin.Close(ctx)
	var count int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM waxprep_migrations").Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected 1 applied migration, got %d", count)
	}
}

func TestConcurrentStartsSerialiseThroughTheAdvisoryLock(t *testing.T) {
	dsn := createTestDatabase(t)
	// The scopes are resolved on the test goroutine before the starters
	// run, so a helper failure can never strand a background goroutine.
	scopes := make([]*secrets.Scope, 0, 3)
	for i := 0; i < 3; i++ {
		scopes = append(scopes, testScope(t, dsn))
	}
	const starters = 3
	var wg sync.WaitGroup
	errs := make(chan error, starters)
	for i := 0; i < starters; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			pool, err := New(testSettings(), scopes[i], testLogger(t), tinyMigrations())
			if err != nil {
				errs <- fmt.Errorf("starter %d: %w", i, err)
				return
			}
			if err := pool.Start(context.Background()); err != nil {
				errs <- fmt.Errorf("starter %d start: %w", i, err)
				return
			}
			errs <- pool.Stop(context.Background())
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	admin, err := pgx.ConnectConfig(ctx, mustParse(t, dsn))
	if err != nil {
		t.Fatalf("admin: %v", err)
	}
	defer admin.Close(ctx)
	var count int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM waxprep_migrations").Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 2 {
		t.Fatalf("expected exactly 2 applied migrations after concurrent starts, got %d", count)
	}
}

// hasCode asserts the error carries the expected stable fault code.
func hasCode(tb testing.TB, err error, code string) bool {
	tb.Helper()
	if err == nil {
		tb.Fatalf("expected error %s, got nil", code)
	}
	found, ok := faults.CodeOf(err)
	return ok && found == code
}

// mustParse parses a test DSN or fails the test.
func mustParse(tb testing.TB, dsn string) *pgx.ConnConfig {
	tb.Helper()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		tb.Fatalf("parse %q: %v", dsn, err)
	}
	return cfg
}
