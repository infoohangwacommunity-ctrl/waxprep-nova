// pgstore_test proves the PostgreSQL job store against a real local
// PostgreSQL service: it runs the shared contract suite with two stores over
// one pool (the cross-instance guarantees the partial unique index exists
// for) and adds the store-specific facts the suite cannot see — migration
// idempotence, claim contention between two workers, the concurrency partial
// index at the SQL level, and the attempt rows completions write. The tests
// are white-box (package pgstore) so they may reach the pool's statements
// directly. Tests create per-test databases through a maintenance
// connection; the connection URL comes from WAXPREP_TEST_DATABASE_URL with
// a local default, the same pattern internal/persistence established.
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
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/storetest"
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

// createTestDatabase provisions one empty database for the test and returns
// its connection URL. The database is dropped when the test ends.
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
	name := fmt.Sprintf("waxprep_test_jobs_pgstore_%d", dbCounter.Add(1))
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

// newTestPool constructs a started pool over a fresh database with the
// store's migrations applied.
func newTestPool(tb storetest.TB) *persistence.Pool {
	tb.Helper()
	pool, err := persistence.New(testSettings(), testScope(tb, createTestDatabase(tb)), testLogger(tb), Migrations())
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

// newTestStore constructs the store over a started pool.
func newTestStore(tb storetest.TB) *Store {
	tb.Helper()
	store, err := New(newTestPool(tb))
	if err != nil {
		tb.Fatalf("new store: %v", err)
	}
	return store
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

// newJob builds a due pending record with a fresh time-ordered identifier,
// the given concurrency key and a sequence-unique idempotency key.
func newJob(tb testing.TB, kind jobmodel.Kind, queue jobmodel.Queue, key string, seq int, concurrency string) jobmodel.Job {
	tb.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		tb.Fatalf("build identifier: %v", err)
	}
	return jobmodel.Job{
		ID:             jobmodel.JobID(id),
		Kind:           kind,
		PayloadVersion: 1,
		Payload:        []byte{byte(seq), 0x7a},
		Queue:          queue,
		Priority:       0,
		State:          jobmodel.StatePending,
		RunAt:          now().Add(-time.Minute),
		MaxAttempts:    3,
		IdempotencyKey: fmt.Sprintf("%s-%d", key, seq),
		ConcurrencyKey: concurrency,
		EffectSafety:   jobmodel.EffectRepeatable,
		CreatedAt:      now(),
		UpdatedAt:      now(),
	}
}

// claimRequest builds a claim request for one queue and kind.
func claimRequest(worker jobmodel.WorkerID, queue jobmodel.Queue, kind jobmodel.Kind) jobmodel.ClaimRequest {
	return jobmodel.ClaimRequest{
		Worker:        worker,
		Queues:        []jobmodel.Queue{queue},
		Kinds:         []jobmodel.Kind{kind},
		LeaseDuration: time.Hour,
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
// one pool and one database.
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
	first, err := persistence.New(testSettings(), testScope(t, dsn), testLogger(t), Migrations())
	if err != nil {
		t.Fatalf("new first pool: %v", err)
	}
	if err := first.Start(ctx); err != nil {
		t.Fatalf("start first pool: %v", err)
	}
	second, err := persistence.New(testSettings(), testScope(t, dsn), testLogger(t), Migrations())
	if err != nil {
		t.Fatalf("new second pool: %v", err)
	}
	if err := second.Start(ctx); err != nil {
		t.Fatalf("expected idempotent restart over the same database, got %v", err)
	}
	if err := second.Stop(ctx); err != nil {
		t.Fatalf("stop second pool: %v", err)
	}
	if err := first.Stop(ctx); err != nil {
		t.Fatalf("stop first pool: %v", err)
	}
}

// TestClaimContentionDistributesEveryJobOnce proves two workers claiming
// concurrently over the same pool collect exactly the enqueued jobs, every
// one exactly once: the single-statement claim with FOR UPDATE SKIP LOCKED
// is atomic across connections.
func TestClaimContentionDistributesEveryJobOnce(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	const total = 20
	for i := 0; i < total; i++ {
		job := newJob(t, jobmodel.Kind("contention-alpha"), jobmodel.Queue("contention"), "contention", i+1, "")
		if err := store.Enqueue(ctx, job); err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
	}
	workers := []jobmodel.WorkerID{jobmodel.WorkerID("contention-worker-1"), jobmodel.WorkerID("contention-worker-2")}
	seen := make(chan jobmodel.JobID, total)
	var wg sync.WaitGroup
	for _, worker := range workers {
		wg.Add(1)
		go func(worker jobmodel.WorkerID) {
			defer wg.Done()
			for {
				job, ok, err := store.Claim(ctx, claimRequest(worker, jobmodel.Queue("contention"), jobmodel.Kind("contention-alpha")))
				if err != nil {
					t.Errorf("claim by %s: %v", string(worker), err)
					return
				}
				if !ok {
					return
				}
				seen <- job.ID
			}
		}(worker)
	}
	wg.Wait()
	close(seen)
	distinct := make(map[jobmodel.JobID]bool, total)
	for id := range seen {
		if distinct[id] {
			t.Fatalf("job %s was claimed twice", jobID(id))
		}
		distinct[id] = true
	}
	if len(distinct) != total {
		t.Fatalf("two workers must collect exactly %d distinct jobs, got %d", total, len(distinct))
	}
}

// TestConcurrencyPartialIndexHoldsAcrossInstances proves the partial unique
// index at the SQL level: a raw running row with a concurrency key blocks a
// claim of another job with the same key through the statement's own
// subquery, and a second raw running row with the same key is rejected by
// the index itself — the cross-server guarantee the memory store can only
// approximate.
func TestConcurrencyPartialIndexHoldsAcrossInstances(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	const key = "raw-index-owner"
	running := newJob(t, jobmodel.Kind("index-alpha"), jobmodel.Queue("index"), "index-running", 1, key)
	running.State = jobmodel.StateRunning
	running.LeaseOwner = jobmodel.WorkerID("raw-index-worker")
	running.LeaseExpiresAt = now().Add(time.Minute)
	if _, err := store.pool.Exec(ctx, `INSERT INTO job_records (`+jobColumns+`)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15,
        $16, $17, $18, $19, $20, $21, $22, $23, $24, $25)`,
		jobArgs(running)...); err != nil {
		t.Fatalf("raw insert of the running row: %v", err)
	}
	blocked := newJob(t, jobmodel.Kind("index-alpha"), jobmodel.Queue("index"), "index-blocked", 2, key)
	if err := store.Enqueue(ctx, blocked); err != nil {
		t.Fatalf("enqueue blocked: %v", err)
	}
	if _, ok, err := store.Claim(ctx, claimRequest(jobmodel.WorkerID("index-worker"), jobmodel.Queue("index"), jobmodel.Kind("index-alpha"))); err != nil || ok {
		t.Fatalf("a concurrency key held by a raw running row must block the claim, got job %v err %v", ok, err)
	}
	duplicate := newJob(t, jobmodel.Kind("index-alpha"), jobmodel.Queue("index"), "index-duplicate", 3, key)
	duplicate.State = jobmodel.StateRunning
	duplicate.LeaseOwner = jobmodel.WorkerID("raw-index-worker")
	duplicate.LeaseExpiresAt = now().Add(time.Minute)
	_, err := store.pool.Exec(ctx, `INSERT INTO job_records (`+jobColumns+`)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15,
        $16, $17, $18, $19, $20, $21, $22, $23, $24, $25)`,
		jobArgs(duplicate)...)
	if !isUniqueViolation(err) {
		t.Fatalf("the partial unique index must reject a second running row with the same key, got %v", err)
	}
}

// TestAttemptRowsAndPruneCascade proves completions write exactly one
// attempt row and pruning removes the job with its attempts through the
// foreign-key cascade, read back through raw SQL rather than the public
// contract.
func TestAttemptRowsAndPruneCascade(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	job := newJob(t, jobmodel.Kind("attempt-alpha"), jobmodel.Queue("attempt"), "attempt", 1, "")
	if err := store.Enqueue(ctx, job); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	claimed, ok, err := store.Claim(ctx, claimRequest(jobmodel.WorkerID("attempt-worker"), jobmodel.Queue("attempt"), jobmodel.Kind("attempt-alpha")))
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	completion := jobmodel.Completion{
		JobID:            claimed.ID,
		Fence:            claimed.Fence,
		Outcome:          jobmodel.StateSucceeded,
		Attempt:          claimed.Attempts + claimed.Refunds,
		AttemptStartedAt: now(),
		AttemptEndedAt:   now(),
		AttemptOutcome:   jobmodel.AttemptSucceeded,
		AttemptWorker:    jobmodel.WorkerID("attempt-worker"),
		ResetSnoozes:     true,
	}
	if err := store.Complete(ctx, completion); err != nil {
		t.Fatalf("complete: %v", err)
	}
	// Verify the attempt row through the attempt table itself, not through
	// the record contract.
	var rows int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM job_attempts`).Scan(&rows); err != nil {
		t.Fatalf("count attempts: %v", err)
	}
	if rows != 1 {
		t.Fatalf("exactly one attempt row must exist for the completed job, got %d", rows)
	}
	var outcome string
	if err := store.pool.QueryRow(ctx, `SELECT outcome FROM job_attempts`).Scan(&outcome); err != nil {
		t.Fatalf("read attempt outcome: %v", err)
	}
	if jobmodel.AttemptOutcome(outcome) != jobmodel.AttemptSucceeded {
		t.Fatalf("attempt outcome must round-trip, got %q", outcome)
	}
	removed, err := store.Prune(ctx, jobmodel.PruneRequest{FinishedBefore: now().Add(time.Hour), Limit: 100})
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if removed != 1 {
		t.Fatalf("prune must remove the finished job, got %d", removed)
	}
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM job_attempts`).Scan(&rows); err != nil {
		t.Fatalf("count attempts after prune: %v", err)
	}
	if rows != 0 {
		t.Fatalf("pruning must cascade to the attempt rows, got %d", rows)
	}
}

// TestRequeueUsesSequentialParameterNumbering proves the requeue statement
// writes the fault code through its second parameter: a failed job moves
// back to pending carrying exactly the supplied code.
func TestRequeueUsesSequentialParameterNumbering(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	job := newJob(t, jobmodel.Kind("requeue-alpha"), jobmodel.Queue("requeue"), "requeue", 1, "")
	if err := store.Enqueue(ctx, job); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	claimed, ok, err := store.Claim(ctx, claimRequest(jobmodel.WorkerID("requeue-worker"), jobmodel.Queue("requeue"), jobmodel.Kind("requeue-alpha")))
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	completion := jobmodel.Completion{
		JobID:            claimed.ID,
		Fence:            claimed.Fence,
		Outcome:          jobmodel.StateFailed,
		Attempt:          claimed.Attempts + claimed.Refunds,
		AttemptStartedAt: now(),
		AttemptEndedAt:   now(),
		AttemptOutcome:   jobmodel.AttemptFailed,
		AttemptWorker:    jobmodel.WorkerID("requeue-worker"),
		ResetSnoozes:     true,
	}
	if err := store.Complete(ctx, completion); err != nil {
		t.Fatalf("complete: %v", err)
	}
	const requeueCode = "PGSTORE-REQUEUE-TEST"
	if err := store.Requeue(ctx, claimed.ID, requeueCode); err != nil {
		t.Fatalf("requeue: %v", err)
	}
	after, err := store.Get(ctx, claimed.ID)
	if err != nil {
		t.Fatalf("get after requeue: %v", err)
	}
	if after.State != jobmodel.StatePending {
		t.Fatalf("requeue must return the job to pending, got %q", string(after.State))
	}
	if after.FaultCode != requeueCode {
		t.Fatalf("requeue must persist the supplied fault code, got %q", after.FaultCode)
	}
	var owner string
	if err := store.pool.QueryRow(ctx, `SELECT lease_owner FROM job_records WHERE id = $1`, uuidArg(claimed.ID)).Scan(&owner); err != nil {
		t.Fatalf("read lease owner: %v", err)
	}
	if owner != "" {
		t.Fatalf("requeue must clear the lease owner, got %q", owner)
	}
	var expires pgtype.Timestamptz
	if err := store.pool.QueryRow(ctx, `SELECT lease_expires_at FROM job_records WHERE id = $1`, uuidArg(claimed.ID)).Scan(&expires); err != nil {
		t.Fatalf("read lease expiry: %v", err)
	}
	if !expires.Valid || !expires.Time.Equal(time.Unix(0, 0).UTC()) {
		t.Fatalf("requeue must reset the lease expiry to the epoch, got %+v", expires)
	}
}

// jobID renders a record identifier for failure messages.
func jobID(id jobmodel.JobID) string {
	value := pgtype.UUID{Bytes: id, Valid: true}
	return value.String()
}
