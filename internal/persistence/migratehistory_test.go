// The Stage 06 migration-history tests: fingerprints make an edited
// applied migration catchable, the legacy Stage 05 history is upgraded in
// place on the first run that recognises it, the verify mode accepts a
// matching or compatibly-newer database and refuses a breaking one, and the
// concurrent mode builds indexes without a transaction and heals the
// half-built index an interrupted run leaves behind.

package persistence

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// verifySettings are pool settings in verify mode over the same generous
// test budgets.
func verifySettings() Settings {
	s := testSettings()
	s.MigrationMode = MigrationModeVerify
	return s
}

// startPool starts one pool over the supplied list and settings, returning
// the started pool or the start fault; the caller owns Stop on success.
func startPool(t *testing.T, settings Settings, dsn string, list []Migration) (*Pool, error) {
	t.Helper()
	pool, err := New(settings, testScope(t, dsn), testLogger(t), list)
	if err != nil {
		return nil, err
	}
	if err := pool.Start(context.Background()); err != nil {
		_ = pool.Stop(context.Background())
		return nil, err
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = pool.Stop(ctx)
	})
	return pool, nil
}

// adminConnect opens one direct connection for white-box history probes.
func adminConnect(t *testing.T, ctx context.Context, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("admin connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// TestFingerprintIsStableAndSensitive proves the fingerprint's two
// properties: identical declared fields always produce the identical
// value, and every field participates — changing the version, name, owner,
// compatibility or SQL changes the fingerprint.
func TestFingerprintIsStableAndSensitive(t *testing.T) {
	base := Migration{
		Version:       7,
		Name:          "step",
		Owner:         "internal/owner",
		Compatibility: CompatibilityCompatible,
		SQL:           "CREATE TABLE one (id integer)",
	}
	if Fingerprint(base) != Fingerprint(base) {
		t.Fatalf("the fingerprint of one migration must be stable")
	}
	mutations := map[string]func(*Migration){
		"version":       func(m *Migration) { m.Version++ },
		"name":          func(m *Migration) { m.Name = "other" },
		"owner":         func(m *Migration) { m.Owner = "internal/other" },
		"compatibility": func(m *Migration) { m.Compatibility = CompatibilityBreaking },
		"sql":           func(m *Migration) { m.SQL = "CREATE TABLE two (id integer)" },
	}
	baseFingerprint := Fingerprint(base)
	for name, mutate := range mutations {
		mutated := base
		mutate(&mutated)
		if Fingerprint(mutated) == baseFingerprint {
			t.Fatalf("the %s must change the fingerprint", name)
		}
	}
}

// TestEditedAppliedMigrationIsCaughtByItsFingerprint proves the rule the
// registry exists to enforce, at the only place it bites: a database that
// applied version 1 refuses to run when the supplied version 1's SQL has
// been edited, because the recorded fingerprint no longer matches. The
// correction path is a new migration, never an edit.
func TestEditedAppliedMigrationIsCaughtByItsFingerprint(t *testing.T) {
	dsn := createTestDatabase(t)
	if _, err := startPool(t, testSettings(), dsn, tinyMigrations()); err != nil {
		t.Fatalf("first start: %v", err)
	}

	edited := []Migration{
		tinyMigrations()[0],
		{Version: 2, Name: "beta", Owner: ownerTests, Compatibility: CompatibilityCompatible,
			SQL: "CREATE TABLE beta_step (id integer, edited integer)"},
	}
	_, err := startPool(t, testSettings(), dsn, edited)
	if !hasCode(t, err, codeMigrationEdited) {
		t.Fatalf("an edited applied migration must be caught, got %v", err)
	}
}

// TestLegacyHistoryIsUpgradedInPlace proves the Stage 05 history, recorded
// without fingerprints, is recognised and completed on the first Stage 06
// run: the owner, fingerprint and compatibility columns are filled from the
// supplied list, and the next run is the ordinary idempotent restart.
func TestLegacyHistoryIsUpgradedInPlace(t *testing.T) {
	dsn := createTestDatabase(t)
	ctx := context.Background()

	// A genuine Stage 05 database: the bookkeeping table in its old shape,
	// one row, no fingerprint.
	admin := adminConnect(t, ctx, dsn)
	if _, err := admin.Exec(ctx, "CREATE TABLE waxprep_migrations (version integer PRIMARY KEY, name text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())"); err != nil {
		t.Fatalf("legacy table: %v", err)
	}
	if _, err := admin.Exec(ctx, "INSERT INTO waxprep_migrations (version, name) VALUES (1, 'alpha')"); err != nil {
		t.Fatalf("legacy row: %v", err)
	}
	if _, err := admin.Exec(ctx, tinyMigrations()[0].SQL); err != nil {
		t.Fatalf("legacy step: %v", err)
	}

	// The Stage 06 run upgrades the row instead of conflicting.
	if _, err := startPool(t, testSettings(), dsn, tinyMigrations()); err != nil {
		t.Fatalf("the legacy history must upgrade in place: %v", err)
	}

	var owner, fingerprint, compatibility string
	if err := admin.QueryRow(ctx,
		"SELECT owner, fingerprint, compatibility FROM waxprep_migrations WHERE version = 1").
		Scan(&owner, &fingerprint, &compatibility); err != nil {
		t.Fatalf("read upgraded row: %v", err)
	}
	if owner != ownerTests || fingerprint == "" || compatibility != string(CompatibilityCompatible) {
		t.Fatalf("the upgraded row is incomplete: owner=%q fingerprint=%q compatibility=%q", owner, fingerprint, compatibility)
	}
	if fingerprint != Fingerprint(tinyMigrations()[0]) {
		t.Fatalf("the upgraded fingerprint must be the list's own fingerprint")
	}

	// And the next run is the ordinary idempotent restart.
	if _, err := startPool(t, testSettings(), dsn, tinyMigrations()); err != nil {
		t.Fatalf("the upgraded history must restart idempotently: %v", err)
	}
}

// TestVerifyModeAcceptsMatchingHistory proves the production application
// path: a database whose history matches the application's list exactly
// starts in verify mode without changing anything.
func TestVerifyModeAcceptsMatchingHistory(t *testing.T) {
	dsn := createTestDatabase(t)
	// Apply with an ordinary pool first.
	if _, err := startPool(t, testSettings(), dsn, tinyMigrations()); err != nil {
		t.Fatalf("apply: %v", err)
	}

	pool, err := startPool(t, verifySettings(), dsn, tinyMigrations())
	if err != nil {
		t.Fatalf("verify must accept the matching history: %v", err)
	}
	if pool == nil {
		t.Fatalf("the verifying pool must start")
	}

	// Readiness answers, and the history is unchanged: verify adds no rows.
	if report := pool.Report(context.Background()); !report.Ready {
		t.Fatalf("the verifying pool must report ready, got %+v", report)
	}
	admin := adminConnect(t, context.Background(), dsn)
	var count int
	if err := admin.QueryRow(context.Background(), "SELECT count(*) FROM waxprep_migrations").Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != len(tinyMigrations()) {
		t.Fatalf("verify must not change the history, got %d rows", count)
	}
}

// TestVerifyModeAcceptsCompatiblyNewerDatabase proves the rollback gap is
// closed in the safe direction: an older application starts against a
// newer database while every step it does not know declares itself
// compatible.
func TestVerifyModeAcceptsCompatiblyNewerDatabase(t *testing.T) {
	dsn := createTestDatabase(t)
	// A "newer release" applied three steps.
	newer := append(tinyMigrations(),
		Migration{Version: 3, Name: "gamma", Owner: ownerTests, Compatibility: CompatibilityCompatible,
			SQL: "CREATE TABLE gamma_step (id integer PRIMARY KEY, added integer)"})
	if _, err := startPool(t, testSettings(), dsn, newer); err != nil {
		t.Fatalf("apply newer: %v", err)
	}

	// The older release, knowing only two steps, still starts.
	if _, err := startPool(t, verifySettings(), dsn, tinyMigrations()); err != nil {
		t.Fatalf("an older application must start against a compatibly newer database: %v", err)
	}
}

// TestVerifyModeRefusesBreakingNewerDatabase proves the other direction: a
// breaking step the application does not know stops startup — rolling back
// a release keeps working, because the old version refuses to run against
// data it cannot handle rather than corrupting it.
func TestVerifyModeRefusesBreakingNewerDatabase(t *testing.T) {
	dsn := createTestDatabase(t)
	newer := append(tinyMigrations(),
		Migration{Version: 3, Name: "gamma-breaking", Owner: ownerTests, Compatibility: CompatibilityBreaking,
			SQL: "CREATE TABLE gamma_break (id integer PRIMARY KEY)"})
	if _, err := startPool(t, testSettings(), dsn, newer); err != nil {
		t.Fatalf("apply newer: %v", err)
	}

	_, err := startPool(t, verifySettings(), dsn, tinyMigrations())
	if !hasCode(t, err, codeMigrationTooNew) {
		t.Fatalf("a breaking newer step must stop startup, got %v", err)
	}
}

// TestVerifyModeRefusesBehindAndUninitialised proves the remaining refusals:
// a database missing steps the application requires needs the migration
// release step, and a database with no bookkeeping table at all has never
// been migrated.
func TestVerifyModeRefusesBehindAndUninitialised(t *testing.T) {
	dsn := createTestDatabase(t)
	// Behind: only step one is applied.
	partial := tinyMigrations()[:1]
	if _, err := startPool(t, testSettings(), dsn, partial); err != nil {
		t.Fatalf("apply partial: %v", err)
	}
	_, err := startPool(t, verifySettings(), dsn, tinyMigrations())
	if !hasCode(t, err, codeMigrationBehind) {
		t.Fatalf("a behind database must be refused, got %v", err)
	}

	// Uninitialised: a fresh database that never met the migration step.
	fresh := createTestDatabase(t)
	_, err = startPool(t, verifySettings(), fresh, tinyMigrations())
	if !hasCode(t, err, codeMigrationUninitial) {
		t.Fatalf("an uninitialised database must be refused, got %v", err)
	}
}

// TestVerifyModeCatchesEditedMigrationsToo proves verify mode enforces the
// fingerprint rule exactly like the applying mode.
func TestVerifyModeCatchesEditedMigrationsToo(t *testing.T) {
	dsn := createTestDatabase(t)
	if _, err := startPool(t, testSettings(), dsn, tinyMigrations()); err != nil {
		t.Fatalf("apply: %v", err)
	}
	edited := []Migration{
		{Version: 1, Name: "alpha", Owner: ownerTests, Compatibility: CompatibilityCompatible,
			SQL: "CREATE TABLE alpha_step (id integer, edited integer)"},
		tinyMigrations()[1],
	}
	_, err := startPool(t, verifySettings(), dsn, edited)
	if !hasCode(t, err, codeMigrationEdited) {
		t.Fatalf("verify must catch the edited migration, got %v", err)
	}
}

// concurrentMigrations is a history whose third step builds an index
// concurrently — outside any transaction.
func concurrentMigrations() []Migration {
	return append(tinyMigrations(),
		Migration{
			Version:       3,
			Name:          "concurrent-index",
			Owner:         ownerTests,
			Compatibility: CompatibilityCompatible,
			Concurrent:    true,
			SQL:           "CREATE INDEX CONCURRENTLY IF NOT EXISTS alpha_step_value ON alpha_step (id);",
		})
}

// TestConcurrentMigrationBuildsIndexOutsideTransactions proves the
// concurrent mode: the index exists and is valid, the step is recorded, and
// the restart is idempotent.
func TestConcurrentMigrationBuildsIndexOutsideTransactions(t *testing.T) {
	dsn := createTestDatabase(t)
	ctx := context.Background()
	if _, err := startPool(t, testSettings(), dsn, concurrentMigrations()); err != nil {
		t.Fatalf("apply: %v", err)
	}

	admin := adminConnect(t, ctx, dsn)
	var valid bool
	if err := admin.QueryRow(ctx,
		"SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE c.relname = 'alpha_step_value'").
		Scan(&valid); err != nil {
		t.Fatalf("the concurrent index must exist: %v", err)
	}
	if !valid {
		t.Fatalf("the concurrent index must be valid")
	}
	var count int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM waxprep_migrations").Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 3 {
		t.Fatalf("the concurrent step must be recorded, got %d rows", count)
	}

	if _, err := startPool(t, testSettings(), dsn, concurrentMigrations()); err != nil {
		t.Fatalf("restart: %v", err)
	}
}

// TestConcurrentMigrationHealsHalfBuiltIndexes proves the detection the
// concurrent mode exists for: an invalid index — the debris of an
// interrupted CONCURRENTLY build — that this migration names is dropped and
// rebuilt by the migration's own statement, and one the migration does not
// name is left alone.
func TestConcurrentMigrationHealsHalfBuiltIndexes(t *testing.T) {
	dsn := createTestDatabase(t)
	ctx := context.Background()

	// The interrupted predecessor: steps one and two applied, the third
	// step's index left invalid.
	partial := tinyMigrations()
	if _, err := startPool(t, testSettings(), dsn, partial); err != nil {
		t.Fatalf("apply partial: %v", err)
	}
	admin := adminConnect(t, ctx, dsn)
	if _, err := admin.Exec(ctx, "CREATE INDEX CONCURRENTLY alpha_step_value ON alpha_step (id)"); err != nil {
		t.Fatalf("seed index: %v", err)
	}
	if _, err := admin.Exec(ctx, "UPDATE pg_index SET indisvalid = false WHERE indexrelid = 'alpha_step_value'::regclass"); err != nil {
		t.Fatalf("mark invalid: %v", err)
	}
	// An invalid index this migration does not name: not its debris.
	if _, err := admin.Exec(ctx, "CREATE INDEX CONCURRENTLY beta_step_value ON beta_step (id)"); err != nil {
		t.Fatalf("seed foreign index: %v", err)
	}
	if _, err := admin.Exec(ctx, "UPDATE pg_index SET indisvalid = false WHERE indexrelid = 'beta_step_value'::regclass"); err != nil {
		t.Fatalf("mark foreign invalid: %v", err)
	}

	// The healing run: the named invalid index is dropped and rebuilt.
	if _, err := startPool(t, testSettings(), dsn, concurrentMigrations()); err != nil {
		t.Fatalf("the healing run must succeed: %v", err)
	}

	var valid bool
	if err := admin.QueryRow(ctx,
		"SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE c.relname = 'alpha_step_value'").
		Scan(&valid); err != nil || !valid {
		t.Fatalf("the named invalid index must be rebuilt valid, got err=%v valid=%v", err, valid)
	}
	var foreignValid bool
	if err := admin.QueryRow(ctx,
		"SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE c.relname = 'beta_step_value'").
		Scan(&foreignValid); err != nil || foreignValid {
		t.Fatalf("the unnamed invalid index must be left alone, got err=%v valid=%v", err, foreignValid)
	}
}

// TestSplitStatements proves the concurrent mode's statement divider keeps
// semicolons inside strings and comments intact and produces trimmed
// statements only.
func TestSplitStatements(t *testing.T) {
	sql := `CREATE INDEX CONCURRENTLY IF NOT EXISTS one ON t (a);
-- a line comment; with a semicolon
CREATE INDEX CONCURRENTLY IF NOT EXISTS two ON t (b);
/* a block comment; with a semicolon */
CREATE INDEX CONCURRENTLY IF NOT EXISTS three ON t ('not;a;column')`
	got := splitStatements(sql)
	want := []string{
		"CREATE INDEX CONCURRENTLY IF NOT EXISTS one ON t (a)",
		"-- a line comment; with a semicolon\nCREATE INDEX CONCURRENTLY IF NOT EXISTS two ON t (b)",
		"/* a block comment; with a semicolon */\nCREATE INDEX CONCURRENTLY IF NOT EXISTS three ON t ('not;a;column')",
	}
	if len(got) != len(want) {
		t.Fatalf("statement count: want %d, got %d: %q", len(want), len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("statement %d:\nwant %q\ngot  %q", i, want[i], got[i])
		}
	}
	if tail := splitStatements("SELECT 1;   "); len(tail) != 1 || tail[0] != "SELECT 1" {
		t.Fatalf("trailing whitespace must trim, got %q", tail)
	}
	if empty := splitStatements(";  ;\n"); len(empty) != 0 {
		t.Fatalf("empty statements must vanish, got %q", empty)
	}
}

// TestInvalidMigrationModeIsRejected proves an unknown mode token is a
// settings fault, never a guess.
func TestInvalidMigrationModeIsRejected(t *testing.T) {
	s := testSettings()
	s.MigrationMode = MigrationMode("sometimes")
	var fault *faults.Fault
	if err := s.Validate(); !errors.As(err, &fault) || fault.Code() != codeInvalidSettings {
		t.Fatalf("an unknown migration mode must be a settings fault, got %v", err)
	}
}

// TestMigrationListRejectsDuplicatesAndReorderings proves the merged-list
// rule the version gap allowance tightened: duplicates and non-ascending
// orders are conflicts — two owners that pick the same version fail loudly
// — while a gap between different owners' steps is the expected shape.
func TestMigrationListRejectsDuplicatesAndReorderings(t *testing.T) {
	step := func(version int) Migration {
		return Migration{Version: version, Name: "step", Owner: "internal/owner", Compatibility: CompatibilityCompatible, SQL: "SELECT 1"}
	}
	if err := validateMigrationList([]Migration{step(1), step(1)}); !hasCode(t, err, codeMigrationConflict) {
		t.Fatalf("a repeated version must conflict, got %v", err)
	}
	if err := validateMigrationList([]Migration{step(1), step(3), step(2)}); !hasCode(t, err, codeMigrationConflict) {
		t.Fatalf("a non-ascending list must conflict, got %v", err)
	}
	if err := validateMigrationList([]Migration{step(2)}); !hasCode(t, err, codeMigrationConflict) {
		t.Fatalf("a list not starting at version 1 must conflict, got %v", err)
	}
	if err := validateMigrationList([]Migration{step(1), step(4), step(9)}); err != nil {
		t.Fatalf("gaps between owners' steps are the expected shape, got %v", err)
	}
}
