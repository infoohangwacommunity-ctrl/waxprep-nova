// pgstore_test proves the PostgreSQL schedule store against a real local
// PostgreSQL service: it runs the shared contract suite with two stores over
// one pool (the cross-instance guarantees the expected-next-due guard and the
// unique constraints exist for) and adds the store-specific facts the suite
// cannot see — migration idempotence, the governed reveal round trip for a
// real instruction, the closed-door reveal without access, the real-rule
// persistence round trip, the refusal of an unreadable stored rule version,
// and a fire race between two stores. The tests are white-box (package
// pgstore) so they may reach the pool's statements directly and — as the
// one allow-listed package — reveal the instruction the store persisted.
// Tests create per-test databases through a maintenance connection; the
// connection URL comes from WAXPREP_TEST_DATABASE_URL with a local default,
// the pattern internal/persistence established.
package pgstore

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/recurrence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/schedmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/storetest"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// testDSNDefault is the local development default for the test database
// service; CI provisions the same shape through the workflow service
// definition.
const testDSNDefault = "postgres://waxprep@127.0.0.1:5432/postgres?sslmode=disable"

// testDSNEnvName carries the connection URL for the test database service.
const testDSNEnvName = "WAXPREP_TEST_DATABASE_URL"

// selfPackage is this package's own import path: the caller identity the
// governed access verifies, so the tests build an access that admits exactly
// the store and its white-box tests.
const selfPackage = provenance.PackagePath("github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/pgstore")

// fault codes the white-box tests assert on, re-declared from the store's
// own constants so a rename breaks the test.
const (
	testCodeRevealDenied = "SCHED-REVEAL-DENIED"
	testCodeRulesVersion = "SCHED-RULES-VERSION"
)

// testTB is the slice of the test framework the store's own helpers need:
// a helper marker, a fatal failure and a cleanup hook. *testing.T satisfies
// it, and so does the shared contract suite's TB, so the helpers can build a
// fresh per-section database inside the suite's factory.
type testTB interface {
	Helper()
	Fatalf(format string, args ...any)
	Errorf(format string, args ...any)
	Cleanup(f func())
}

// dbCounter keeps every test on its own database, so package tests can run in
// parallel without colliding.
var dbCounter atomic.Int64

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

// testStampTenant is the platform tenant's fixed identifier, the same value
// the identity migrations seed and the scheduler's tenant migration carries
// as its column default; the value is duplicated here because the identity
// tree's model is internal to it, and the duplication is honest: a test
// constant, not a shared contract.
const testStampTenant = "0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c"

// testStamp is the scheduler service principal's security stamp the tests
// attach: the platform tenant, a fresh service principal, the service kind.
// The test pools connect as the provisioning superuser, which row-level
// security does not bind, so the stamp proves the statement path (every
// operation runs inside a stamped transaction) while the policies' own walls
// are proven by the identity suite's non-superuser probes.
func testStamp() persistence.Stamp {
	id, err := uuid.NewV7()
	if err != nil {
		panic("pgstore tests: minting a service principal failed: " + err.Error())
	}
	return persistence.Stamp{
		TenantID:    testStampTenant,
		PrincipalID: id.String(),
		ActorKind:   "service",
	}
}

// testLogger builds the shared logger writing to the test's discard stream,
// so the pool logs through the same constructed channel as production.
func testLogger(tb testTB) *logging.Logger {
	tb.Helper()
	logger, err := logging.New(slog.LevelInfo, io.Discard)
	if err != nil {
		tb.Fatalf("logger: %v", err)
	}
	return logger
}

// databaseDSN reads the test database service connection URL.
func databaseDSN(tb testTB) string {
	tb.Helper()
	dsn := os.Getenv(testDSNEnvName)
	if dsn == "" {
		dsn = testDSNDefault
	}
	return dsn
}

// createTestDatabase provisions one empty database for the test and returns
// its connection URL. The database is dropped when the test ends.
func createTestDatabase(tb testTB) string {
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
	name := fmt.Sprintf("waxprep_test_sched_pgstore_%d", dbCounter.Add(1))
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
func testScope(tb testTB, dsn string) *secrets.Scope {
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

// testBaseMigration is the version-1 step the test history needs: the
// migration runner requires a history ascending strictly from one, and this
// store's own step is version two because the composition root places the
// job store's step first in production. Each test owns a fresh database, so
// its history begins here.
func testMigrations() []persistence.Migration {
	list := append([]persistence.Migration{{
		Version: 1, Name: "pgstore-test-base", Owner: "internal/scheduler-tests",
		Compatibility: persistence.CompatibilityCompatible, SQL: "SELECT 1",
	}}, Migrations()...)
	return list
}

// newTestPool constructs a started pool over a fresh database with this
// store's migrations applied.
func newTestPool(tb testTB) *persistence.Pool {
	tb.Helper()
	scope := testScope(tb, createTestDatabase(tb))
	pool, err := persistence.New(testSettings(), scope, testLogger(tb), testMigrations())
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

// testAccess builds the governed reveal access for this package's own tests.
// Only the store's production files and this white-box package are on the
// allow list; the access built here admits exactly that identity, verified
// from the call stack.
func testAccess() *provenance.Access {
	return provenance.NewAccess(selfPackage)
}

// now is the tests' reference clock; the store itself stamps revision
// bookkeeping with the database clock.
func now() time.Time { return time.Now().UTC() }

// TestContractAgainstPostgreSQLStore runs the full schedule store contract
// suite with two stores over one pool, so every cross-instance check proves
// the cross-server guarantees: firing atomicity under the expected-next-due
// guard, owner filtering at the SQL level, and the visibility of one
// store's writes to the other.
func TestContractAgainstPostgreSQLStore(t *testing.T) {
	// Every section gets its own database through the factory, so the
	// suite's sequential sections see exactly the rows they create — the
	// same isolation a fresh memory store gives the other run.
	storetest.RunContract(t, func(t storetest.TB) storetest.StorePair {
		pool := newTestPool(t)
		primary, err := New(pool, testAccess(), testStamp())
		if err != nil {
			t.Fatalf("construct primary store: %v", err)
		}
		peer, err := New(pool, testAccess(), testStamp())
		if err != nil {
			t.Fatalf("construct peer store: %v", err)
		}
		return storetest.StorePair{Primary: primary, Peer: peer}
	}, now)
}

// TestNewRejectsMissingPool proves the construction gate: the store owns no
// connection logic of its own, so a missing pool cannot be guessed.
func TestNewRejectsMissingPool(t *testing.T) {
	if _, err := New(nil, testAccess(), testStamp()); err == nil {
		t.Fatal("the store must reject a nil pool")
	}
}

// TestMigrationsAreIdempotent proves a second pool over the same database
// reuses the applied history without re-running it, and that the step carries
// the declared version and name.
func TestMigrationsAreIdempotent(t *testing.T) {
	migrations := Migrations()
	if len(migrations) != 3 {
		t.Fatalf("the store declares exactly three migrations, got %d", len(migrations))
	}
	if migrations[0].Version != 2 || migrations[0].Name != "scheduler-v1" {
		t.Fatalf("the first migration must be version 2 scheduler-v1, got %d %v", migrations[0].Version, migrations[0].Name)
	}
	if migrations[1].Version != 4 || migrations[1].Name != "scheduler-v2-integrity" {
		t.Fatalf("the second migration must be version 4 scheduler-v2-integrity, got %d %v", migrations[1].Version, migrations[1].Name)
	}
	if migrations[2].Version != 12 || migrations[2].Name != "scheduler-v3-tenant-isolation" {
		t.Fatalf("the third migration must be version 12 scheduler-v3-tenant-isolation, got %d %v", migrations[2].Version, migrations[2].Name)
	}
	dsn := createTestDatabase(t)
	ctx := context.Background()
	first, err := persistence.New(testSettings(), testScope(t, dsn), testLogger(t), testMigrations())
	if err != nil {
		t.Fatalf("new first: %v", err)
	}
	if err := first.Start(ctx); err != nil {
		t.Fatalf("start first: %v", err)
	}
	second, err := persistence.New(testSettings(), testScope(t, dsn), testLogger(t), testMigrations())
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
}

// TestRevealRoundTripPersistsExactInstruction proves the governed reveal round
// trip: a real instruction is revealed inside this package, persisted by the
// store, read back through the contract as an opaque value, and compared —
// inside this test — against both the revealed text and the raw column. The
// store never persists a redaction marker; the column holds exactly the
// revealed bytes.
func TestRevealRoundTripPersistsExactInstruction(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool, testAccess(), testStamp())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	ctx := context.Background()
	const raw = "walk through the oxidation_robustness plan before the mock exam"
	instruction := provenance.NewModelInterpretation(raw)
	revealed, err := instruction.Reveal(testAccess())
	if err != nil {
		t.Fatalf("reveal inside the allow-listed package: %v", err)
	}
	if revealed != raw {
		t.Fatalf("the reveal must return the wrapped text inside the allow-listed package, got %d bytes", len(revealed))
	}
	schedule, revision := fixtureSchedule(t)
	revision.Instruction = instruction
	if err := store.Create(ctx, schedule, revision); err != nil {
		t.Fatalf("create: %v", err)
	}
	var stored string
	if err := pool.QueryRow(ctx,
		"SELECT instruction FROM schedule_revisions WHERE schedule_id = $1 AND number = $2",
		uuidArg(schedule.ID), revision.Number).Scan(&stored); err != nil {
		t.Fatalf("raw column read: %v", err)
	}
	if stored != revealed {
		t.Fatalf("the stored instruction text must equal the revealed text, got %d bytes", len(stored))
	}
	got, err := store.GetRevision(ctx, schedule.ID, revision.Number)
	if err != nil {
		t.Fatalf("get revision: %v", err)
	}
	storedRevealed, err := got.Instruction.Reveal(testAccess())
	if err != nil {
		t.Fatalf("reveal the round-tripped instruction: %v", err)
	}
	if storedRevealed != revealed {
		t.Fatalf("the round-tripped instruction must reveal the same text, got %d bytes", len(storedRevealed))
	}
	if got.Instruction.Bytes() != instruction.Bytes() {
		t.Fatalf("the instruction's byte length must survive, got %d want %d",
			got.Instruction.Bytes(), instruction.Bytes())
	}
}

// TestRevealDeniedFailsClosed proves the store fails closed without the
// governed access: creating a revision that must persist an instruction
// cannot write a redaction marker or an empty guess instead.
func TestRevealDeniedFailsClosed(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool, nil, testStamp())
	if err != nil {
		t.Fatalf("new without access must construct (the door is closed at reveal time): %v", err)
	}
	schedule, revision := fixtureSchedule(t)
	revision.Instruction = provenance.NewModelInterpretation("a real instruction the door must hold")
	err = store.Create(context.Background(), schedule, revision)
	if err == nil {
		t.Fatal("persisting an instruction without access must fail")
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != testCodeRevealDenied {
		t.Fatalf("expected %s, got %v", testCodeRevealDenied, err)
	}
	// The failed create owns its own cleanup: neither record may exist.
	var count int
	if err := pool.QueryRow(context.Background(),
		"SELECT count(*) FROM schedule_records WHERE id = $1", uuidArg(schedule.ID)).Scan(&count); err != nil {
		t.Fatalf("count after failed create: %v", err)
	}
	if count != 0 {
		t.Fatal("a failed create must leave no schedule behind")
	}
}

// TestRealRulesRoundTrip proves a real rule grammar survives the jsonb
// round trip semantically: the decoded rule set encodes identically and
// produces the same preview, which is the property the firing loop depends
// on when it derives the next due from stored rules.
func TestRealRulesRoundTrip(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool, testAccess(), testStamp())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	ctx := context.Background()
	rules := recurrence.RuleSet{
		Zone: "Europe/Berlin",
		Rules: []recurrence.Rule{
			{
				Start: recurrence.LocalDateTime{
					Date:  recurrence.LocalDate{Year: 2027, Month: time.March, Day: 28},
					Clock: recurrence.LocalClock{Hour: 2, Minute: 30},
				},
				Step: recurrence.Step{Count: 1, Unit: recurrence.UnitDays},
			},
		},
	}
	if err := rules.Validate(recurrence.Limits{MaxRules: 4, Horizon: 30 * 24 * time.Hour}); err != nil {
		t.Fatalf("fixture rules must be valid: %v", err)
	}
	schedule, revision := fixtureSchedule(t)
	revision.Rules = rules
	revision.Instruction = provenance.NewModelInterpretation("probe the schedule grammar")
	if err := store.Create(ctx, schedule, revision); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := store.GetRevision(ctx, schedule.ID, revision.Number)
	if err != nil {
		t.Fatalf("get revision: %v", err)
	}
	if got.Rules.Zone != rules.Zone || len(got.Rules.Rules) != 1 {
		t.Fatalf("the stored grammar must keep its zone and rule count, got zone %v rules %d",
			got.Rules.Zone, len(got.Rules.Rules))
	}
	wantStored, err := rules.Encode()
	if err != nil {
		t.Fatalf("encode original: %v", err)
	}
	gotStored, err := got.Rules.Encode()
	if err != nil {
		t.Fatalf("encode round-tripped: %v", err)
	}
	if wantStored.Version != gotStored.Version || wantStored.Zone != gotStored.Zone {
		t.Fatal("the encoded rule set must survive the round trip identically")
	}
	if len(gotStored.Rules) != len(wantStored.Rules) {
		t.Fatalf("the encoded rule count must survive, got %d want %d", len(gotStored.Rules), len(wantStored.Rules))
	}
	limits := recurrence.Limits{MaxRules: 4, Horizon: 30 * 24 * time.Hour}
	// The reference sits inside the horizon of the fixture's first
	// occurrence: the daily rule begins on Berlin's 2027 spring-gap day.
	ref := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	wantPreview, err := rules.Preview(ref, 5, limits)
	if err != nil {
		t.Fatalf("preview original: %v", err)
	}
	gotPreview, err := got.Rules.Preview(ref, 5, limits)
	if err != nil {
		t.Fatalf("preview round-tripped: %v", err)
	}
	if len(wantPreview) != len(gotPreview) {
		t.Fatalf("the preview must survive the round trip, got %d want %d", len(gotPreview), len(wantPreview))
	}
	for i := range wantPreview {
		if !wantPreview[i].Equal(gotPreview[i]) {
			t.Fatalf("preview entry %d must survive: want %v got %v", i, wantPreview[i], gotPreview[i])
		}
	}
	// A daylight-saving spring gap proves the zone interpretation survived,
	// not just the strings: the 02:30 local start on the transition day is
	// shifted to 03:30 local, the engine's documented gap rule.
	if len(gotPreview) == 0 {
		t.Fatal("the fixture must produce a preview")
	}
	first := gotPreview[0].UTC()
	if first.Hour() != 1 || first.Minute() != 30 {
		t.Fatalf("the Berlin spring gap must fire at the shifted instant, got %v", first)
	}
}

// TestUnreadableStoredRulesVersion proves a stored rule-set version this
// build cannot read is a validation fault, never a guess: the row is written
// by hand with a future version, and the revision read refuses it.
func TestUnreadableStoredRulesVersion(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool, testAccess(), testStamp())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	ctx := context.Background()
	schedule, revision := fixtureSchedule(t)
	revision.Instruction = provenance.NewModelInterpretation("an instruction the version gate protects")
	if err := store.Create(ctx, schedule, revision); err != nil {
		t.Fatalf("create: %v", err)
	}
	const futureRulesJSON = `{"v":99,"zone":"UTC","rules":null,"exclusions":null,"extras":null}`
	if _, err := pool.Exec(ctx,
		"UPDATE schedule_revisions SET rules_json = $1 WHERE schedule_id = $2 AND number = $3",
		futureRulesJSON, uuidArg(schedule.ID), revision.Number); err != nil {
		t.Fatalf("rewrite rules json: %v", err)
	}
	_, err = store.GetRevision(ctx, schedule.ID, revision.Number)
	if err == nil {
		t.Fatal("an unreadable stored version must be refused")
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != testCodeRulesVersion {
		t.Fatalf("expected %s, got %v", testCodeRulesVersion, err)
	}
}

// TestFireRaceBetweenTwoStores proves two stores over one pool never fire one
// due time twice: both fire with the same expectation concurrently, and
// exactly one transaction wins the row lock.
func TestFireRaceBetweenTwoStores(t *testing.T) {
	pool := newTestPool(t)
	primary, err := New(pool, testAccess(), testStamp())
	if err != nil {
		t.Fatalf("new primary: %v", err)
	}
	peer, err := New(pool, testAccess(), testStamp())
	if err != nil {
		t.Fatalf("new peer: %v", err)
	}
	ctx := context.Background()
	schedule, revision := fixtureSchedule(t)
	revision.Instruction = provenance.NewModelInterpretation("a fire race instruction")
	if err := primary.Create(ctx, schedule, revision); err != nil {
		t.Fatalf("create: %v", err)
	}
	newDue := schedule.NextDue.Add(24 * time.Hour)
	fire := func(store schedmodel.Store) bool {
		occurrence := schedmodel.Occurrence{
			ID:             schedmodel.OccurrenceID(mustUUID(t)),
			ScheduleID:     schedule.ID,
			RevisionNumber: revision.Number,
			Due:            schedule.NextDue,
			State:          schedmodel.OccurrenceRecorded,
			CreatedAt:      now(),
		}
		fired, err := store.Fire(ctx, schedmodel.FireRequest{
			ScheduleID:      schedule.ID,
			ExpectedNextDue: schedule.NextDue,
			Occurrence:      occurrence,
			NewNextDue:      newDue,
		})
		if err != nil {
			t.Errorf("fire race must not error: %v", err)
			return false
		}
		return fired
	}
	const racers = 2
	results := make(chan bool, racers)
	var wg sync.WaitGroup
	for i := 0; i < racers; i++ {
		store := primary
		if i == 1 {
			store = peer
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- fire(store)
		}()
	}
	wg.Wait()
	close(results)
	wins := 0
	for fired := range results {
		if fired {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("exactly one racer must win the fire, got %d", wins)
	}
	states, err := primary.OccurrenceStates(ctx, schedule.ID)
	if err != nil {
		t.Fatalf("occurrence states: %v", err)
	}
	if states[schedmodel.OccurrenceRecorded] != 1 {
		t.Fatalf("exactly one occurrence may be recorded, got %v", states)
	}
}

// fixtureSchedule builds one active schedule and its first revision with
// real rules and a real instruction.
func fixtureSchedule(t *testing.T) (schedmodel.Schedule, schedmodel.Revision) {
	t.Helper()
	rules := recurrence.RuleSet{
		Zone: "UTC",
		Rules: []recurrence.Rule{
			{
				Start: recurrence.LocalDateTime{
					Date:  recurrence.LocalDate{Year: 2027, Month: time.March, Day: 28},
					Clock: recurrence.LocalClock{Hour: 2, Minute: 30},
				},
				Step: recurrence.Step{Count: 1, Unit: recurrence.UnitDays},
			},
		},
	}
	if err := rules.Validate(recurrence.Limits{MaxRules: 4, Horizon: 30 * 24 * time.Hour}); err != nil {
		t.Fatalf("fixture rules must be valid: %v", err)
	}
	at := now().Truncate(time.Microsecond)
	schedule := schedmodel.Schedule{
		ID:             schedmodel.ScheduleID(mustUUID(t)),
		Owner:          "pgstore-fixture-owner",
		State:          schedmodel.ScheduleActive,
		RevisionNumber: 1,
		NextDue:        at.Add(24 * time.Hour).Truncate(time.Microsecond),
		CreatedAt:      at,
		UpdatedAt:      at,
	}
	revision := schedmodel.Revision{
		ScheduleID:       schedule.ID,
		Number:           1,
		Rules:            rules,
		Instruction:      provenance.NewModelInterpretation("a fixture instruction"),
		MissedPolicy:     schedmodel.MissedRunOnceLate,
		OverlapPolicy:    schedmodel.OverlapSkip,
		UsefulnessWindow: time.Hour,
	}
	return schedule, revision
}

// mustUUID builds one fixture identifier.
func mustUUID(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("fixture id: %v", err)
	}
	return id
}
