// The two-connection race tests prove the lease-recovery and prune
// contracts against the failure modes the reaper and the maintenance prune
// can create on their own: a worker that finishes or renews a lapsed-lease
// job at the same moment the reaper is recovering it, and an operator that
// requeues a finished job at the moment the prune is deleting finished
// records. The reaper must never reset a job the worker completed, must
// never steal a lease the worker renewed, in either effect-safety class,
// and the prune must never delete a job that is pending again.
//
// Each test runs the reaper through the store (over the pool) while a second
// direct connection plays the worker: two real database sessions, one race.
// The worker's writes stay uncommitted while the reaper's statement runs, so
// the reaper's candidate list is read from the pre-completion row version
// and its update must re-check what it assumed — exactly the interleaving a
// slow or stalled database produces in production.

package pgstore

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// settleBudget is how long the reaper goroutine may take to reach its
// blocked update; the local and hosted test databases answer in single
// milliseconds, so a quarter second is a generous bound that never lets the
// test flake on the fixed code — both orders of the fixed interleaving pass
// by construction.
const settleBudget = 250 * time.Millisecond

// reaperBudget bounds the whole race so a regression cannot hang the suite:
// the reaper either finishes promptly after the worker commits or the test
// fails on the timeout instead of blocking forever.
const reaperBudget = 15 * time.Second

// raceFixture is one fresh database with the store over the pool and an
// independent worker connection, so the reaper and the racing worker are
// genuinely two sessions on two connections.
type raceFixture struct {
	store  *Store
	worker *pgx.Conn
}

// newRaceFixture provisions the database, the started pool with the store's
// migrations, and the worker's direct connection.
func newRaceFixture(tb testing.TB) *raceFixture {
	tb.Helper()
	dsn := createTestDatabase(tb)
	pool, err := persistence.New(testSettings(), testScope(tb, dsn), testLogger(tb), Migrations())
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
	store, err := New(pool)
	if err != nil {
		tb.Fatalf("new store: %v", err)
	}
	worker, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		tb.Fatalf("connect worker: %v", err)
	}
	tb.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := worker.Close(ctx); err != nil {
			tb.Errorf("close worker: %v", err)
		}
	})
	return &raceFixture{store: store, worker: worker}
}

// expireLease pushes the claimed job's lease into the past on the worker's
// own committed connection: expiry is judged by the database clock, so this
// is exactly the lapsed lease the reaper exists to notice, made
// deterministic instead of slept for.
func (f *raceFixture) expireLease(tb testing.TB, ctx context.Context, id jobmodel.JobID) {
	tb.Helper()
	if _, err := f.worker.Exec(ctx,
		"UPDATE job_records SET lease_expires_at = now() - interval '5 minutes' WHERE id = $1",
		uuidArg(id)); err != nil {
		tb.Fatalf("expire lease: %v", err)
	}
}

// beginWorkerCompletion opens the worker's uncommitted completion: the row
// lock is held by the worker's session while the reaper runs.
func (f *raceFixture) beginWorkerCompletion(tb testing.TB, ctx context.Context, id jobmodel.JobID, fence uint64) pgx.Tx {
	tb.Helper()
	tx, err := f.worker.Begin(ctx)
	if err != nil {
		tb.Fatalf("begin worker completion: %v", err)
	}
	if _, err := tx.Exec(ctx,
		"UPDATE job_records SET state = 'succeeded', updated_at = now() WHERE id = $1 AND fence = $2 AND state = 'running'",
		uuidArg(id), fence); err != nil {
		tb.Fatalf("write worker completion: %v", err)
	}
	return tx
}

// beginWorkerRenewal opens the worker's uncommitted lease renewal.
func (f *raceFixture) beginWorkerRenewal(tb testing.TB, ctx context.Context, id jobmodel.JobID, fence uint64) pgx.Tx {
	tb.Helper()
	tx, err := f.worker.Begin(ctx)
	if err != nil {
		tb.Fatalf("begin worker renewal: %v", err)
	}
	if _, err := tx.Exec(ctx,
		"UPDATE job_records SET lease_expires_at = now() + interval '30 minutes' WHERE id = $1 AND fence = $2 AND state = 'running'",
		uuidArg(id), fence); err != nil {
		tb.Fatalf("write worker renewal: %v", err)
	}
	return tx
}

// runReaperAgainst runs one recovery pass concurrently and hands it back as
// a channel of its counts, so the caller controls when the worker commits.
func (f *raceFixture) runReaperAgainst(ctx context.Context) <-chan [2]int {
	done := make(chan [2]int, 1)
	go func() {
		repeated, uncertain, err := f.store.RecoverLapsed(ctx, jobmodel.RecoverRequest{Now: now(), Limit: 10})
		if err != nil {
			done <- [2]int{-1, -1}
			return
		}
		done <- [2]int{repeated, uncertain}
	}()
	return done
}

// awaitReaper collects the reaper's counts within the race budget.
func awaitReaper(tb testing.TB, counts <-chan [2]int) [2]int {
	tb.Helper()
	select {
	case got := <-counts:
		return got
	case <-time.After(reaperBudget):
		tb.Fatalf("reaper did not finish within %s", reaperBudget)
		return [2]int{}
	}
}

// TestRecoveryLeavesACompletedRepeatableJobAloneWhenTheyRace proves the
// safe-pass half of the Part 0 race: a repeatable job whose worker commits
// its completion while the reaper is recovering the same lapsed lease stays
// succeeded — never reset to pending — and the reaper reports recovering
// nothing.
func TestRecoveryLeavesACompletedRepeatableJobAloneWhenTheyRace(t *testing.T) {
	f := newRaceFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	job := newJob(t, jobmodel.Kind("race-alpha"), jobmodel.Queue("race"), "race-safe", 1, "")
	if err := f.store.Enqueue(ctx, job); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	claimed, ok, err := f.store.Claim(ctx, jobmodel.ClaimRequest{
		Worker:        jobmodel.WorkerID("race-worker"),
		Queues:        []jobmodel.Queue{jobmodel.Queue("race")},
		LeaseDuration: time.Hour,
	})
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}

	f.expireLease(t, ctx, claimed.ID)
	tx := f.beginWorkerCompletion(t, ctx, claimed.ID, claimed.Fence)

	counts := f.runReaperAgainst(ctx)
	time.Sleep(settleBudget)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit worker completion: %v", err)
	}
	got := awaitReaper(t, counts)
	if got != [2]int{0, 0} {
		t.Fatalf("reaper must recover nothing while the worker holds the row, got repeated=%d uncertain=%d", got[0], got[1])
	}

	after, err := f.store.Get(ctx, claimed.ID)
	if err != nil {
		t.Fatalf("get after the race: %v", err)
	}
	if after.State != jobmodel.StateSucceeded {
		t.Fatalf("the worker's completed job must stay succeeded, got %s", string(after.State))
	}
}

// TestRecoveryLeavesARenewedLeaseAloneWhenTheyRace proves the reaper never
// takes a lease the worker renewed: the job stays running with its new
// lease, never reset to pending.
func TestRecoveryLeavesARenewedLeaseAloneWhenTheyRace(t *testing.T) {
	f := newRaceFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	job := newJob(t, jobmodel.Kind("race-beta"), jobmodel.Queue("race"), "race-renew", 1, "")
	if err := f.store.Enqueue(ctx, job); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	claimed, ok, err := f.store.Claim(ctx, jobmodel.ClaimRequest{
		Worker:        jobmodel.WorkerID("race-worker"),
		Queues:        []jobmodel.Queue{jobmodel.Queue("race")},
		LeaseDuration: time.Hour,
	})
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}

	f.expireLease(t, ctx, claimed.ID)
	tx := f.beginWorkerRenewal(t, ctx, claimed.ID, claimed.Fence)

	counts := f.runReaperAgainst(ctx)
	time.Sleep(settleBudget)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit worker renewal: %v", err)
	}
	got := awaitReaper(t, counts)
	if got != [2]int{0, 0} {
		t.Fatalf("reaper must recover nothing while the worker holds the row, got repeated=%d uncertain=%d", got[0], got[1])
	}

	after, err := f.store.Get(ctx, claimed.ID)
	if err != nil {
		t.Fatalf("get after the race: %v", err)
	}
	if after.State != jobmodel.StateRunning {
		t.Fatalf("the renewed job must keep running, got %s", string(after.State))
	}
	var leaseExpiry time.Time
	if err := f.worker.QueryRow(ctx,
		"SELECT lease_expires_at FROM job_records WHERE id = $1", uuidArg(claimed.ID)).Scan(&leaseExpiry); err != nil {
		t.Fatalf("read lease after the race: %v", err)
	}
	if !leaseExpiry.After(time.Now().Add(20 * time.Minute)) {
		t.Fatalf("the renewed lease must reach into the future, got %s", leaseExpiry.UTC())
	}
}

// TestRecoveryLeavesACompletedOnceOnlyJobAloneWhenTheyRace proves the
// unsafe-pass half: a once-only job whose effect already started and whose
// worker commits its completion while the reaper recovers the same lapsed
// lease stays succeeded — never marked uncertain.
func TestRecoveryLeavesACompletedOnceOnlyJobAloneWhenTheyRace(t *testing.T) {
	f := newRaceFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	job := newJob(t, jobmodel.Kind("race-gamma"), jobmodel.Queue("race"), "race-unsafe", 1, "")
	job.EffectSafety = jobmodel.EffectOnceOnly
	if err := f.store.Enqueue(ctx, job); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	claimed, ok, err := f.store.Claim(ctx, jobmodel.ClaimRequest{
		Worker:        jobmodel.WorkerID("race-worker"),
		Queues:        []jobmodel.Queue{jobmodel.Queue("race")},
		LeaseDuration: time.Hour,
	})
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	if err := f.store.MarkEffectStarted(ctx, claimed.ID, claimed.Fence); err != nil {
		t.Fatalf("mark effect started: %v", err)
	}

	f.expireLease(t, ctx, claimed.ID)
	tx := f.beginWorkerCompletion(t, ctx, claimed.ID, claimed.Fence)

	counts := f.runReaperAgainst(ctx)
	time.Sleep(settleBudget)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit worker completion: %v", err)
	}
	got := awaitReaper(t, counts)
	if got != [2]int{0, 0} {
		t.Fatalf("reaper must recover nothing while the worker holds the row, got repeated=%d uncertain=%d", got[0], got[1])
	}

	after, err := f.store.Get(ctx, claimed.ID)
	if err != nil {
		t.Fatalf("get after the race: %v", err)
	}
	if after.State != jobmodel.StateSucceeded {
		t.Fatalf("the worker's completed once-only job must stay succeeded, got %s", string(after.State))
	}
}

// ageAsFinished puts the claimed job into a finished state old enough to
// prune, on the worker's own committed connection: the prune's eligibility
// is judged by updated_at against the database clock, so the ageing is
// deterministic instead of slept for.
func (f *raceFixture) ageAsFinished(tb testing.TB, ctx context.Context, id jobmodel.JobID, state string) {
	tb.Helper()
	if _, err := f.worker.Exec(ctx,
		"UPDATE job_records SET state = $2, lease_owner = '', lease_expires_at = 'epoch', updated_at = now() - interval '1 hour' WHERE id = $1",
		uuidArg(id), state); err != nil {
		tb.Fatalf("age as %s: %v", state, err)
	}
}

// beginWorkerRequeue opens the operator's uncommitted requeue: the failed
// job becomes pending again with a fresh updated_at, while the row lock is
// held by the worker's session and the prune is running.
func (f *raceFixture) beginWorkerRequeue(tb testing.TB, ctx context.Context, id jobmodel.JobID) pgx.Tx {
	tb.Helper()
	tx, err := f.worker.Begin(ctx)
	if err != nil {
		tb.Fatalf("begin worker requeue: %v", err)
	}
	if _, err := tx.Exec(ctx,
		"UPDATE job_records SET state = 'pending', fence = fence + 1, lease_owner = '', lease_expires_at = 'epoch', updated_at = now() WHERE id = $1 AND state = 'failed'",
		uuidArg(id)); err != nil {
		tb.Fatalf("write worker requeue: %v", err)
	}
	return tx
}

// runPruneAgainst runs one prune pass concurrently and hands its deleted
// count back as a channel, so the caller controls when the worker commits.
func (f *raceFixture) runPruneAgainst(ctx context.Context) <-chan int64 {
	done := make(chan int64, 1)
	go func() {
		removed, err := f.store.Prune(ctx, jobmodel.PruneRequest{FinishedBefore: now(), Limit: 10})
		if err != nil {
			done <- int64(-1)
			return
		}
		done <- removed
	}()
	return done
}

// awaitPrune collects the prune's count within the race budget.
func awaitPrune(tb testing.TB, removed <-chan int64) int64 {
	tb.Helper()
	select {
	case got := <-removed:
		return got
	case <-time.After(reaperBudget):
		tb.Fatalf("prune did not finish within %s", reaperBudget)
		return 0
	}
}

// TestPruneLeavesARequeuedJobAloneWhenTheyRace proves the prune's half of
// the locking discipline: a job the operator requeues (failed → pending,
// updated_at = now) at the moment the maintenance prune is deleting
// finished records survives as pending — never deleted with its attempt
// history — while an uncontended finished record of the same age is still
// pruned by the same pass, proving the fix does not stop the prune from
// pruning.
func TestPruneLeavesARequeuedJobAloneWhenTheyRace(t *testing.T) {
	f := newRaceFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// The racing job: finished, old enough to prune, requeued mid-prune.
	job := newJob(t, jobmodel.Kind("race-delta"), jobmodel.Queue("race"), "race-prune", 1, "")
	if err := f.store.Enqueue(ctx, job); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	claimed, ok, err := f.store.Claim(ctx, jobmodel.ClaimRequest{
		Worker:        jobmodel.WorkerID("race-worker"),
		Queues:        []jobmodel.Queue{jobmodel.Queue("race")},
		LeaseDuration: time.Hour,
	})
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	f.ageAsFinished(t, ctx, claimed.ID, "failed")

	// The control job: same finished age, nobody racing it — the same prune
	// pass must still delete it, or the fix would have stopped the prune.
	control := newJob(t, jobmodel.Kind("race-omega"), jobmodel.Queue("race"), "race-prune-control", 1, "")
	if err := f.store.Enqueue(ctx, control); err != nil {
		t.Fatalf("enqueue control: %v", err)
	}
	controlClaimed, ok, err := f.store.Claim(ctx, jobmodel.ClaimRequest{
		Worker:        jobmodel.WorkerID("race-worker"),
		Queues:        []jobmodel.Queue{jobmodel.Queue("race")},
		LeaseDuration: time.Hour,
	})
	if err != nil || !ok {
		t.Fatalf("claim control: ok=%v err=%v", ok, err)
	}
	f.ageAsFinished(t, ctx, controlClaimed.ID, "failed")

	// The racing requeue: uncommitted while the prune runs.
	tx := f.beginWorkerRequeue(t, ctx, claimed.ID)

	removed := f.runPruneAgainst(ctx)
	time.Sleep(settleBudget)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit worker requeue: %v", err)
	}
	got := awaitPrune(t, removed)
	if got < 0 {
		t.Fatalf("prune failed during the race")
	}

	// The requeued job must survive as pending with a fresh updated_at.
	after, err := f.store.Get(ctx, claimed.ID)
	if err != nil {
		t.Fatalf("get after the race: %v", err)
	}
	if after.State != jobmodel.StatePending {
		t.Fatalf("the requeued job must stay pending, got %s", string(after.State))
	}
	if !after.UpdatedAt.After(now().Add(-10 * time.Minute)) {
		t.Fatalf("the requeued job must carry the requeue's fresh updated_at, got %s", after.UpdatedAt.UTC())
	}

	// The uncontended control row must be gone, and only it.
	if _, err := f.store.Get(ctx, controlClaimed.ID); err == nil {
		t.Fatalf("the uncontended finished job must be pruned by the same pass")
	}
	if got != 1 {
		t.Fatalf("the prune must delete exactly the uncontended finished job, deleted %d", got)
	}
}
