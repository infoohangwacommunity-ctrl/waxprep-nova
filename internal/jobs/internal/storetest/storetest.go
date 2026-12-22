// Package storetest holds the shared contract suite every job store must
// pass: the in-memory store and the PostgreSQL store prove, through the same
// code, that they implement the jobmodel.Store contract identically. It
// implements the verification part of the responsibility line "Background
// execution: owns the job engine — registration, queues, claiming, leases,
// retries and safe repeats of at-least-once background work" in
// docs/ARCHITECTURE.md, for the internal/jobs tree.
//
// It does not own: store behaviour (each store owns its own), the engine
// (internal/jobs owns it), or any storage medium — the suite is pure test
// code and carries no production dependency beyond the model types.
//
// The suite is honest about what a single-process store can prove: a memory
// pair reports the same instance as its peer, so the cross-instance tests
// prove single-instance semantics only; a PostgreSQL pair shares one
// database, so the same tests prove the cross-server guarantees the partial
// unique index exists for. Attempt-record verification runs through the
// optional AttemptReader interface when the store implements it; the
// PostgreSQL store's attempt rows are proven against the table by its own
// tests. Lease expiry is made observable without advancing any clock by
// claiming with a negative lease duration: the claimed record is already
// lapsed for every store clock, including the database's.
package storetest

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
)

// Fixed technical vocabulary for the suite's own records: kinds, queues,
// workers and codes the contract exercises. They are test data, not engine
// vocabulary.
const (
	kindAlpha      = jobmodel.Kind("storetest-alpha")
	kindBeta       = jobmodel.Kind("storetest-beta")
	kindOnce       = jobmodel.Kind("storetest-once")
	queueMain      = jobmodel.Queue("storetest-main")
	queueOther     = jobmodel.Queue("storetest-other")
	workerOne      = jobmodel.WorkerID("storetest-worker-1")
	workerTwo      = jobmodel.WorkerID("storetest-worker-2")
	testFaultCode  = "STORETEST-FAULT"
	queueNonServed = jobmodel.Queue("storetest-none")
)

// leaseLong is a lease that cannot lapse during a test; leaseLapsed is a
// negative lease, so the claimed record is already expired for every store
// clock, including the database's.
const (
	leaseLong   = time.Hour
	leaseLapsed = -time.Second
)

// StorePair is the pair under test: Primary is a fresh isolated store; Peer
// is a second store over the SAME data for cross-instance semantics. A
// memory factory returns the primary itself as the peer — it is
// single-instance, so the suite's cross-instance tests then prove
// single-instance semantics; a PostgreSQL factory returns a second store
// over the same pool, proving the cross-server guarantees.
type StorePair struct {
	// Primary is the store the suite drives.
	Primary jobmodel.Store
	// Peer is a second store sharing the same underlying data.
	Peer jobmodel.Store
}

// AttemptReader is the optional interface a store may implement so the suite
// can verify the attempt records a completion writes. Both stores implement
// it; the PostgreSQL store's white-box tests additionally prove the rows
// against the job_attempts table itself.
type AttemptReader interface {
	// Attempts returns the job's attempt history, oldest first; an absent
	// job is jobmodel.ErrNotFound.
	Attempts(ctx context.Context, id jobmodel.JobID) ([]jobmodel.Attempt, error)
}

// RunContract runs the full store contract suite: enqueue round-trip and
// idempotency, claim atomicity, ordering and filters, the concurrency-key
// hold across stores, lease renewal, effect-started marking, every
// completion outcome with attempt accounting, cancellation requests,
// deliberate requeue, lapsed-lease recovery classes, depth, oldest-wait and
// per-state aggregates, pruning and full deletion. The now function supplies
// the suite's reference clock; the factory decides how the stores judge
// their own time (the memory store uses the same injected clock, the
// PostgreSQL store uses the database clock).
func RunContract(t *testing.T, factory func(t *testing.T) StorePair, now func() time.Time) {
	t.Helper()
	ctx := context.Background()
	t.Run("enqueue-round-trip", func(t *testing.T) {
		pair := factory(t)
		want := newJob(t, now, kindAlpha, queueMain, "round-trip", 1)
		want.Deadline = now().Add(time.Hour).Truncate(time.Microsecond)
		want.Payload = []byte{0x01, 0x02, 0x03, 0x04}
		want.MaxAttempts = 7
		want.ConcurrencyKey = "round-trip-owner"
		want.EffectSafety = jobmodel.EffectKeyed
		want.FaultCode = testFaultCode
		want.TraceParent = "trace-parent-token"
		mustEnqueue(t, pair.Primary, want)
		got, err := pair.Peer.Get(ctx, want.ID)
		if err != nil {
			t.Fatalf("get through peer: %v", err)
		}
		compareJobs(t, want, got)
	})
	t.Run("idempotent-enqueue", func(t *testing.T) {
		pair := factory(t)
		first := newJob(t, now, kindAlpha, queueMain, "idem", 1)
		mustEnqueue(t, pair.Primary, first)
		duplicate := newJob(t, now, kindAlpha, queueMain, "idem", 1)
		duplicate.Payload = append([]byte(nil), first.Payload...)
		if err := pair.Peer.Enqueue(ctx, duplicate); err != nil {
			t.Fatalf("identical re-enqueue must be a no-op, got %v", err)
		}
		depth := mustDepth(t, pair.Primary, jobmodel.DepthRequest{})
		if depth[queueMain] != 1 {
			t.Fatalf("identical re-enqueue created a second record: depth %d", depth[queueMain])
		}
		conflicting := newJob(t, now, kindAlpha, queueMain, "idem", 1)
		conflicting.Payload = []byte{0xff}
		err := pair.Primary.Enqueue(ctx, conflicting)
		if !errors.Is(err, jobmodel.ErrIdempotencyConflict) {
			t.Fatalf("expected idempotency conflict, got %v", err)
		}
	})
	t.Run("claim-atomicity-order-filters", func(t *testing.T) {
		pair := factory(t)
		solo := newJob(t, now, kindAlpha, queueMain, "claim-atomic", 1)
		mustEnqueue(t, pair.Primary, solo)
		winner, loser := claimRace(ctx, t, pair)
		if winner == nil {
			t.Fatal("exactly one claimer must win the race")
		}
		if loser != nil {
			t.Fatalf("the second claimer must find nothing, got job %s", winnerID(loser))
		}
		if winner.State != jobmodel.StateRunning {
			t.Fatalf("claimed job must be running, got %q", string(winner.State))
		}
		if winner.Fence != 1 || winner.Attempts != 1 {
			t.Fatalf("claim must set fence 1 and attempts 1, got fence %d attempts %d", winner.Fence, winner.Attempts)
		}
		if winner.LeaseOwner != workerOne && winner.LeaseOwner != workerTwo {
			t.Fatalf("claim must set the claiming worker as lease owner, got %q", string(winner.LeaseOwner))
		}
		if !winner.LeaseExpiresAt.After(now()) {
			t.Fatalf("claim must set a future lease from the store clock, got %v", winner.LeaseExpiresAt)
		}

		order := factory(t)
		lowPriority := newJob(t, now, kindAlpha, queueMain, "claim-low", 1)
		lowPriority.Priority = 1
		mustEnqueue(t, order.Primary, lowPriority)
		highLater := newJob(t, now, kindAlpha, queueMain, "claim-high-later", 1)
		highLater.Priority = 5
		highLater.RunAt = now().Add(-time.Minute).Truncate(time.Microsecond)
		mustEnqueue(t, order.Primary, highLater)
		highEarlier := newJob(t, now, kindAlpha, queueMain, "claim-high-earlier", 1)
		highEarlier.Priority = 5
		highEarlier.RunAt = now().Add(-2 * time.Minute).Truncate(time.Microsecond)
		mustEnqueue(t, order.Primary, highEarlier)
		first := mustClaim(t, order.Primary, queueMain, kindAlpha)
		if first.ID != highEarlier.ID {
			t.Fatalf("highest priority, earliest run time must claim first, got %s", winnerID(&first))
		}
		second := mustClaim(t, order.Primary, queueMain, kindAlpha)
		if second.ID != highLater.ID {
			t.Fatalf("next claim must take the remaining high-priority job, got %s", winnerID(&second))
		}
		third := mustClaim(t, order.Primary, queueMain, kindAlpha)
		if third.ID != lowPriority.ID {
			t.Fatalf("last claim must take the low-priority job, got %s", winnerID(&third))
		}

		filters := factory(t)
		otherQueue := newJob(t, now, kindAlpha, queueOther, "claim-queue", 1)
		mustEnqueue(t, filters.Primary, otherQueue)
		if _, ok, err := filters.Primary.Claim(ctx, claimReq(queueMain, kindAlpha)); err != nil || ok {
			t.Fatalf("claim for another queue must find nothing, got job %v err %v", ok, err)
		}
		fromOther := mustClaim(t, filters.Primary, queueOther, kindAlpha)
		if fromOther.ID != otherQueue.ID {
			t.Fatalf("claim must honour the queue filter, got %s", winnerID(&fromOther))
		}
		betaKind := newJob(t, now, kindBeta, queueMain, "claim-kind", 1)
		mustEnqueue(t, filters.Primary, betaKind)
		if _, ok, err := filters.Primary.Claim(ctx, claimReq(queueMain, kindAlpha)); err != nil || ok {
			t.Fatalf("claim for an unserved kind must find nothing, got job %v err %v", ok, err)
		}
		anyKind := mustClaim(t, filters.Primary, queueMain, "")
		if anyKind.ID != betaKind.ID {
			t.Fatalf("an empty kinds list must claim any kind, got %s", winnerID(&anyKind))
		}

		notDue := factory(t)
		future := newJob(t, now, kindAlpha, queueMain, "claim-future", 1)
		future.RunAt = now().Add(time.Hour).Truncate(time.Microsecond)
		mustEnqueue(t, notDue.Primary, future)
		if _, ok, err := notDue.Primary.Claim(ctx, claimReq(queueMain, kindAlpha)); err != nil || ok {
			t.Fatalf("a not-yet-due job must not be claimed, got job %v err %v", ok, err)
		}
	})
	t.Run("concurrency-key-holds-across-stores", func(t *testing.T) {
		pair := factory(t)
		held := newJob(t, now, kindAlpha, queueMain, "conc-held", 1)
		held.ConcurrencyKey = "shared-owner"
		mustEnqueue(t, pair.Primary, held)
		claimed := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		if claimed.ID != held.ID {
			t.Fatalf("expected the first job claimed, got %s", winnerID(&claimed))
		}
		blocked := newJob(t, now, kindAlpha, queueMain, "conc-blocked", 1)
		blocked.ConcurrencyKey = "shared-owner"
		mustEnqueue(t, pair.Primary, blocked)
		if _, ok, err := pair.Peer.Claim(ctx, claimReq(queueMain, kindAlpha)); err != nil || ok {
			t.Fatalf("a concurrency key held by a running job must block claims, got job %v err %v", ok, err)
		}
		if active, err := pair.Peer.HasActiveConcurrency(ctx, "shared-owner"); err != nil || !active {
			t.Fatalf("the key must report active while the job runs, got %v err %v", active, err)
		}
		unconstrained := newJob(t, now, kindAlpha, queueMain, "conc-free", 1)
		mustEnqueue(t, pair.Primary, unconstrained)
		free := mustClaim(t, pair.Peer, queueMain, kindAlpha)
		if free.ID != unconstrained.ID {
			t.Fatalf("a job without a key must be claimable, got %s", winnerID(&free))
		}
		// A key nobody carries any more must report inactive, so the overlap
		// policy can queue behind it again.
		isolated := newJob(t, now, kindAlpha, queueMain, "conc-solo", 1)
		isolated.ConcurrencyKey = "solo-owner"
		mustEnqueue(t, pair.Primary, isolated)
		isolatedClaim := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		if isolatedClaim.ID != isolated.ID {
			t.Fatalf("expected the isolated job claimed, got %s", winnerID(&isolatedClaim))
		}
		if active, err := pair.Peer.HasActiveConcurrency(ctx, "solo-owner"); err != nil || !active {
			t.Fatalf("the solo key must report active while its job runs, got %v err %v", active, err)
		}
		mustComplete(t, pair.Primary, completionOf(isolatedClaim, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded))
		if active, err := pair.Peer.HasActiveConcurrency(ctx, "solo-owner"); err != nil || active {
			t.Fatalf("the solo key must be free after its job completes, got %v err %v", active, err)
		}
		// Releasing the running hold makes the blocked job claimable, even
		// though its own pending record keeps the key reported active.
		mustComplete(t, pair.Primary, completionOf(claimed, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded))
		released := mustClaim(t, pair.Peer, queueMain, kindAlpha)
		if released.ID != blocked.ID {
			t.Fatalf("the blocked job must be claimable after the hold ends, got %s", winnerID(&released))
		}
	})
	t.Run("renew-extends-lease", func(t *testing.T) {
		pair := factory(t)
		job := newJob(t, now, kindAlpha, queueMain, "renew", 1)
		mustEnqueue(t, pair.Primary, job)
		claimed := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		before := claimed.LeaseExpiresAt
		if err := pair.Peer.Renew(ctx, claimed.ID, claimed.Fence, 2*leaseLong); err != nil {
			t.Fatalf("renew with the matching fence must succeed, got %v", err)
		}
		after, err := pair.Primary.Get(ctx, claimed.ID)
		if err != nil {
			t.Fatalf("get after renew: %v", err)
		}
		if !after.LeaseExpiresAt.After(before) {
			t.Fatalf("renew must extend the lease, before %v after %v", before, after.LeaseExpiresAt)
		}
		if err := pair.Primary.Renew(ctx, claimed.ID, claimed.Fence-1, leaseLong); !errors.Is(err, jobmodel.ErrFenceConflict) {
			t.Fatalf("renew with a stale fence must conflict, got %v", err)
		}
	})
	t.Run("effect-started", func(t *testing.T) {
		pair := factory(t)
		job := newJob(t, now, kindOnce, queueMain, "effect", 1)
		job.EffectSafety = jobmodel.EffectOnceOnly
		mustEnqueue(t, pair.Primary, job)
		claimed := mustClaim(t, pair.Primary, queueMain, kindOnce)
		if err := pair.Peer.MarkEffectStarted(ctx, claimed.ID, claimed.Fence); err != nil {
			t.Fatalf("effect start with the matching fence must succeed, got %v", err)
		}
		if err := pair.Peer.MarkEffectStarted(ctx, claimed.ID, claimed.Fence); err != nil {
			t.Fatalf("effect start must be idempotent, got %v", err)
		}
		marked, err := pair.Primary.Get(ctx, claimed.ID)
		if err != nil {
			t.Fatalf("get after effect start: %v", err)
		}
		if !marked.EffectStarted {
			t.Fatal("the effect-started flag must be visible through Get")
		}
		if err := pair.Primary.MarkEffectStarted(ctx, claimed.ID, claimed.Fence-1); !errors.Is(err, jobmodel.ErrFenceConflict) {
			t.Fatalf("effect start with a stale fence must conflict, got %v", err)
		}
		absent := jobmodel.JobID{}
		if err := pair.Primary.MarkEffectStarted(ctx, absent, 0); !errors.Is(err, jobmodel.ErrNotFound) {
			t.Fatalf("effect start on an absent job must be not-found, got %v", err)
		}
	})
	t.Run("complete-outcomes-and-attempts", func(t *testing.T) {
		pair := factory(t)
		succeeded := newJob(t, now, kindAlpha, queueMain, "done", 1)
		mustEnqueue(t, pair.Primary, succeeded)
		claimed := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		mustComplete(t, pair.Primary, completionOf(claimed, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded))
		assertJobState(t, pair.Peer, claimed.ID, jobmodel.StateSucceeded, func(job jobmodel.Job) string {
			if job.Snoozes != 0 {
				return "snoozes must reset on a non-snooze completion"
			}
			return ""
		})
		assertAttempts(t, pair.Primary, claimed.ID, 1, jobmodel.AttemptSucceeded)

		snoozed := newJob(t, now, kindAlpha, queueMain, "snooze", 1)
		mustEnqueue(t, pair.Primary, snoozed)
		snoozeClaim := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		// The next run time stays in the past so the re-claim below is due
		// for both store clocks; the stores judge run times, not snoozes.
		nextRun := now().Add(-30 * time.Second).Truncate(time.Microsecond)
		mustComplete(t, pair.Primary, jobmodel.Completion{
			JobID:            snoozeClaim.ID,
			Fence:            snoozeClaim.Fence,
			Outcome:          jobmodel.StatePending,
			NextRunAt:        nextRun,
			RefundAttempt:    true,
			Attempt:          attemptNumber(snoozeClaim),
			AttemptStartedAt: now(),
			AttemptEndedAt:   now(),
			AttemptOutcome:   jobmodel.AttemptSnoozed,
			AttemptWorker:    workerOne,
		})
		assertJobState(t, pair.Peer, snoozeClaim.ID, jobmodel.StatePending, func(job jobmodel.Job) string {
			if !job.RunAt.Equal(nextRun) {
				return "snooze must move the run time to the requested next run"
			}
			if job.Attempts != 0 || job.Refunds != 1 {
				return "snooze must refund the attempt"
			}
			if job.Snoozes != 1 {
				return "snooze must count the snooze"
			}
			return ""
		})
		assertAttempts(t, pair.Primary, snoozeClaim.ID, 1, jobmodel.AttemptSnoozed)

		// Re-claim the snoozed job: the next attempt number must differ from
		// the refunded one, and reusing it must be an integrity error in
		// every store.
		reclaimed := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		if reclaimed.ID != snoozeClaim.ID {
			t.Fatalf("the snoozed job must be the next claim, got %s", winnerID(&reclaimed))
		}
		if attemptNumber(reclaimed) != 2 {
			t.Fatalf("refunded claims must not reuse an attempt number, got %d", attemptNumber(reclaimed))
		}
		reused := completionOf(reclaimed, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded)
		reused.Attempt = 1
		if err := pair.Primary.Complete(ctx, reused); err == nil {
			t.Fatal("completing with an already-recorded attempt number must fail")
		}

		expired := newJob(t, now, kindAlpha, queueMain, "expired", 1)
		mustEnqueue(t, pair.Primary, expired)
		expiredClaim := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		expiredCompletion := completionOf(expiredClaim, jobmodel.StateExpired, jobmodel.AttemptCancelled)
		expiredCompletion.FaultCode = testFaultCode
		mustComplete(t, pair.Primary, expiredCompletion)
		assertJobState(t, pair.Peer, expiredClaim.ID, jobmodel.StateExpired, func(job jobmodel.Job) string {
			if job.FaultCode != testFaultCode {
				return "the completion must persist the fault code"
			}
			return ""
		})

		failed := newJob(t, now, kindAlpha, queueMain, "failed", 1)
		mustEnqueue(t, pair.Primary, failed)
		failedClaim := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		failedCompletion := completionOf(failedClaim, jobmodel.StateFailed, jobmodel.AttemptFailed)
		failedCompletion.FaultCode = testFaultCode
		mustComplete(t, pair.Primary, failedCompletion)
		assertJobState(t, pair.Peer, failedClaim.ID, jobmodel.StateFailed, nil)

		cancelled := newJob(t, now, kindAlpha, queueMain, "cancelled", 1)
		mustEnqueue(t, pair.Primary, cancelled)
		cancelClaim := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		mustComplete(t, pair.Primary, completionOf(cancelClaim, jobmodel.StateCancelled, jobmodel.AttemptCancelled))
		assertJobState(t, pair.Peer, cancelClaim.ID, jobmodel.StateCancelled, nil)

		stale := newJob(t, now, kindAlpha, queueMain, "stale", 1)
		mustEnqueue(t, pair.Primary, stale)
		staleClaim := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		staleCompletion := completionOf(staleClaim, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded)
		staleCompletion.Fence = staleClaim.Fence + 5
		if err := pair.Primary.Complete(ctx, staleCompletion); !errors.Is(err, jobmodel.ErrFenceConflict) {
			t.Fatalf("completing with a stale fence must conflict, got %v", err)
		}
	})
	t.Run("request-cancel", func(t *testing.T) {
		pair := factory(t)
		claimed := newJob(t, now, kindAlpha, queueMain, "cancel", 1)
		mustEnqueue(t, pair.Primary, claimed)
		running := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		if err := pair.Peer.RequestCancel(ctx, running.ID); err != nil {
			t.Fatalf("request cancel on a running job must succeed, got %v", err)
		}
		if err := pair.Peer.RequestCancel(ctx, running.ID); err != nil {
			t.Fatalf("request cancel must be idempotent, got %v", err)
		}
		observed, err := pair.Primary.Get(ctx, running.ID)
		if err != nil {
			t.Fatalf("get after cancel request: %v", err)
		}
		if !observed.CancelRequested {
			t.Fatal("the cancel-requested flag must be visible through Get")
		}
		pending := newJob(t, now, kindAlpha, queueMain, "cancel-pending", 1)
		mustEnqueue(t, pair.Primary, pending)
		if err := pair.Peer.RequestCancel(ctx, pending.ID); err != nil {
			t.Fatalf("request cancel must be state-agnostic on pending jobs, got %v", err)
		}
		mustComplete(t, pair.Primary, completionOf(running, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded))
		if err := pair.Peer.RequestCancel(ctx, running.ID); err != nil {
			t.Fatalf("request cancel must be state-agnostic on final states, got %v", err)
		}
		absent := jobmodel.JobID{}
		if err := pair.Primary.RequestCancel(ctx, absent); !errors.Is(err, jobmodel.ErrNotFound) {
			t.Fatalf("request cancel on an absent job must be not-found, got %v", err)
		}
	})
	t.Run("requeue", func(t *testing.T) {
		pair := factory(t)
		failed := newJob(t, now, kindAlpha, queueMain, "requeue-failed", 1)
		failed.Priority = 3
		mustEnqueue(t, pair.Primary, failed)
		failedClaim := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		failedCompletion := completionOf(failedClaim, jobmodel.StateFailed, jobmodel.AttemptFailed)
		failedCompletion.FaultCode = testFaultCode
		mustComplete(t, pair.Primary, failedCompletion)

		uncertain := newJob(t, now, kindOnce, queueMain, "requeue-uncertain", 1)
		uncertain.EffectSafety = jobmodel.EffectOnceOnly
		mustEnqueue(t, pair.Primary, uncertain)
		uncertainClaim := mustClaimWithLease(t, pair.Primary, queueMain, kindOnce, leaseLapsed)
		if uncertainClaim.ID != uncertain.ID {
			t.Fatalf("expected the once-only job claimed, got %s", winnerID(&uncertainClaim))
		}
		if err := pair.Primary.MarkEffectStarted(ctx, uncertainClaim.ID, uncertainClaim.Fence); err != nil {
			t.Fatalf("effect start: %v", err)
		}
		if _, uncertainCount, err := pair.Primary.RecoverLapsed(ctx, jobmodel.RecoverRequest{Now: now(), Limit: 10}); err != nil {
			t.Fatalf("recover lapsed: %v", err)
		} else if uncertainCount != 1 {
			t.Fatalf("expected one uncertain recovery, got %d", uncertainCount)
		}

		succeeded := newJob(t, now, kindAlpha, queueMain, "requeue-done", 1)
		succeeded.Priority = 1
		mustEnqueue(t, pair.Primary, succeeded)
		succeededClaim := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		mustComplete(t, pair.Primary, completionOf(succeededClaim, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded))

		before, err := pair.Primary.Get(ctx, failedClaim.ID)
		if err != nil {
			t.Fatalf("get before requeue: %v", err)
		}
		if err := pair.Peer.Requeue(ctx, failedClaim.ID, testFaultCode); err != nil {
			t.Fatalf("requeue of a failed job must succeed, got %v", err)
		}
		assertJobState(t, pair.Primary, failedClaim.ID, jobmodel.StatePending, func(job jobmodel.Job) string {
			if job.Fence != before.Fence+1 {
				return "requeue must raise the fence exactly once"
			}
			if job.LeaseOwner != "" {
				return "requeue must clear the lease owner"
			}
			return ""
		})
		if err := pair.Peer.Requeue(ctx, uncertainClaim.ID, testFaultCode); err != nil {
			t.Fatalf("requeue of an uncertain job must succeed, got %v", err)
		}
		assertJobState(t, pair.Primary, uncertainClaim.ID, jobmodel.StatePending, nil)
		if err := pair.Peer.Requeue(ctx, succeededClaim.ID, testFaultCode); !errors.Is(err, jobmodel.ErrAlreadyFinal) {
			t.Fatalf("requeue of a succeeded job must be already-final, got %v", err)
		}
		absent := jobmodel.JobID{}
		if err := pair.Primary.Requeue(ctx, absent, testFaultCode); !errors.Is(err, jobmodel.ErrNotFound) {
			t.Fatalf("requeue of an absent job must be not-found, got %v", err)
		}
	})
	t.Run("recover-lapsed-classes", func(t *testing.T) {
		pair := factory(t)
		valid := newJob(t, now, kindAlpha, queueMain, "lapse-valid", 1)
		mustEnqueue(t, pair.Primary, valid)
		validClaim := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		repeated, uncertain, err := pair.Primary.RecoverLapsed(ctx, jobmodel.RecoverRequest{Now: now(), Limit: 10})
		if err != nil {
			t.Fatalf("recover with a valid lease: %v", err)
		}
		if repeated != 0 || uncertain != 0 {
			t.Fatalf("a valid lease must be left alone, got repeated %d uncertain %d", repeated, uncertain)
		}
		assertJobState(t, pair.Peer, validClaim.ID, jobmodel.StateRunning, func(job jobmodel.Job) string {
			if job.Fence != validClaim.Fence {
				return "an untouched job must keep its fence"
			}
			return ""
		})

		safetyCases := []struct {
			kind   jobmodel.Kind
			safety jobmodel.EffectSafety
			effect bool
			want   jobmodel.State
			class  string
		}{
			{kind: kindAlpha, safety: jobmodel.EffectRepeatable, want: jobmodel.StatePending, class: "repeatable"},
			{kind: kindAlpha, safety: jobmodel.EffectKeyed, want: jobmodel.StatePending, class: "keyed"},
			{kind: kindOnce, safety: jobmodel.EffectOnceOnly, want: jobmodel.StatePending, class: "once-only not started"},
			{kind: kindOnce, safety: jobmodel.EffectOnceOnly, effect: true, want: jobmodel.StateUncertain, class: "once-only started"},
		}
		var wantRepeated, wantUncertain int
		lapsedIDs := make([]jobmodel.JobID, 0, len(safetyCases))
		for i, safetyCase := range safetyCases {
			job := newJob(t, now, safetyCase.kind, queueMain, "lapse", i+1)
			job.EffectSafety = safetyCase.safety
			mustEnqueue(t, pair.Primary, job)
			claim := mustClaimWithLease(t, pair.Primary, queueMain, safetyCase.kind, leaseLapsed)
			if claim.ID != job.ID {
				t.Fatalf("expected job %d claimed, got %s", i, winnerID(&claim))
			}
			if safetyCase.effect {
				if err := pair.Primary.MarkEffectStarted(ctx, claim.ID, claim.Fence); err != nil {
					t.Fatalf("effect start for case %q: %v", safetyCase.class, err)
				}
			}
			lapsedIDs = append(lapsedIDs, job.ID)
			if safetyCase.want == jobmodel.StateUncertain {
				wantUncertain++
			} else {
				wantRepeated++
			}
		}
		repeated, uncertain, err = pair.Primary.RecoverLapsed(ctx, jobmodel.RecoverRequest{Now: now(), Limit: 10})
		if err != nil {
			t.Fatalf("recover lapsed: %v", err)
		}
		if repeated != wantRepeated || uncertain != wantUncertain {
			t.Fatalf("recovery counts must be repeated %d uncertain %d, got repeated %d uncertain %d",
				wantRepeated, wantUncertain, repeated, uncertain)
		}
		for i, safetyCase := range safetyCases {
			id := lapsedIDs[i]
			assertJobState(t, pair.Peer, id, safetyCase.want, func(job jobmodel.Job) string {
				if job.LeaseOwner != "" {
					return "recovery must clear the lease owner"
				}
				if job.Fence != 2 {
					return "recovery must raise the fence exactly once"
				}
				return ""
			})
		}
		// A stale owner must no longer be able to complete its lapsed job.
		staleOwner := completionOf(jobmodel.Job{ID: lapsedIDs[0], Fence: 1}, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded)
		if err := pair.Primary.Complete(ctx, staleOwner); !errors.Is(err, jobmodel.ErrFenceConflict) {
			t.Fatalf("completing after recovery must conflict, got %v", err)
		}

		limitPair := factory(t)
		for i := 0; i < 3; i++ {
			job := newJob(t, now, kindAlpha, queueMain, "lapse-limit", i+1)
			mustEnqueue(t, limitPair.Primary, job)
			mustClaimWithLease(t, limitPair.Primary, queueMain, kindAlpha, leaseLapsed)
		}
		repeated, _, err = limitPair.Primary.RecoverLapsed(ctx, jobmodel.RecoverRequest{Now: now(), Limit: 2})
		if err != nil {
			t.Fatalf("recover with a limit: %v", err)
		}
		if repeated != 2 {
			t.Fatalf("the limit must bound one recovery pass, got %d", repeated)
		}
		repeated, _, err = limitPair.Primary.RecoverLapsed(ctx, jobmodel.RecoverRequest{Now: now(), Limit: 2})
		if err != nil {
			t.Fatalf("second recovery pass: %v", err)
		}
		if repeated != 1 {
			t.Fatalf("the remaining lapsed job must recover on the next pass, got %d", repeated)
		}
	})
	t.Run("aggregates", func(t *testing.T) {
		pair := factory(t)
		oldestMain := newJob(t, now, kindAlpha, queueMain, "agg-oldest", 1)
		oldestMain.RunAt = now().Add(-time.Hour).Truncate(time.Microsecond)
		mustEnqueue(t, pair.Primary, oldestMain)
		newMain := newJob(t, now, kindAlpha, queueMain, "agg-new", 1)
		newMain.RunAt = now().Add(-time.Minute).Truncate(time.Microsecond)
		mustEnqueue(t, pair.Primary, newMain)
		other := newJob(t, now, kindAlpha, queueOther, "agg-other", 1)
		other.RunAt = now().Add(-2 * time.Hour).Truncate(time.Microsecond)
		mustEnqueue(t, pair.Primary, other)

		depth := mustDepth(t, pair.Peer, jobmodel.DepthRequest{Queues: []jobmodel.Queue{queueMain}})
		if depth[queueMain] != 2 {
			t.Fatalf("queue-filtered depth must count 2, got %d", depth[queueMain])
		}
		allDepth := mustDepth(t, pair.Peer, jobmodel.DepthRequest{})
		if len(allDepth) != 2 || allDepth[queueMain] != 2 || allDepth[queueOther] != 1 {
			t.Fatalf("unfiltered depth must cover every queue, got %v", allDepth)
		}
		oldest, ok, err := pair.Peer.OldestWait(ctx, jobmodel.DepthRequest{Queues: []jobmodel.Queue{queueMain}})
		if err != nil || !ok {
			t.Fatalf("oldest wait must exist, got %v err %v", ok, err)
		}
		if !oldest.Equal(oldestMain.RunAt) {
			t.Fatalf("oldest wait must be the earliest pending run time, got %v want %v", oldest, oldestMain.RunAt)
		}
		oldestAll, ok, err := pair.Peer.OldestWait(ctx, jobmodel.DepthRequest{})
		if err != nil || !ok {
			t.Fatalf("unfiltered oldest wait must exist, got %v err %v", ok, err)
		}
		if !oldestAll.Equal(other.RunAt) {
			t.Fatalf("unfiltered oldest wait must span queues, got %v want %v", oldestAll, other.RunAt)
		}

		claimed := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		if claimed.ID != oldestMain.ID {
			t.Fatalf("the earliest pending claim must be the oldest job, got %s", winnerID(&claimed))
		}
		finished := newJob(t, now, kindAlpha, queueMain, "agg-finished", 1)
		finished.Priority = 5
		mustEnqueue(t, pair.Primary, finished)
		finishedClaim := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		if finishedClaim.ID != finished.ID {
			t.Fatalf("the higher-priority job must claim first, got %s", winnerID(&finishedClaim))
		}
		mustComplete(t, pair.Primary, completionOf(finishedClaim, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded))
		counts := mustCountByState(t, pair.Peer)
		if stateCount(counts, jobmodel.StatePending) != 2 {
			t.Fatalf("pending count must be 2, got %v", counts)
		}
		if stateCount(counts, jobmodel.StateRunning) != 1 {
			t.Fatalf("running count must be 1, got %v", counts)
		}
		if stateCount(counts, jobmodel.StateSucceeded) != 1 {
			t.Fatalf("succeeded count must be 1, got %v", counts)
		}
		empty, ok, err := pair.Peer.OldestWait(ctx, jobmodel.DepthRequest{Queues: []jobmodel.Queue{queueNonServed}})
		if err != nil || ok {
			t.Fatalf("oldest wait must report absence, got %v err %v", ok, err)
		}
		if !empty.IsZero() {
			t.Fatalf("absent oldest wait must return the zero time, got %v", empty)
		}
	})
	t.Run("prune", func(t *testing.T) {
		pair := factory(t)
		var finishedIDs []jobmodel.JobID
		for i := 0; i < 2; i++ {
			job := newJob(t, now, kindAlpha, queueMain, "prune-finished", i+1)
			mustEnqueue(t, pair.Primary, job)
			claim := mustClaim(t, pair.Primary, queueMain, kindAlpha)
			if claim.ID != job.ID {
				t.Fatalf("expected job %d claimed, got %s", i, winnerID(&claim))
			}
			mustComplete(t, pair.Primary, completionOf(claim, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded))
			finishedIDs = append(finishedIDs, job.ID)
		}
		keepRunning := newJob(t, now, kindAlpha, queueMain, "prune-running", 1)
		keepRunning.Priority = 5
		mustEnqueue(t, pair.Primary, keepRunning)
		runningClaim := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		if runningClaim.ID != keepRunning.ID {
			t.Fatalf("expected the running job claimed, got %s", winnerID(&runningClaim))
		}
		keepPending := newJob(t, now, kindAlpha, queueMain, "prune-pending", 1)
		mustEnqueue(t, pair.Primary, keepPending)

		strict, err := pair.Primary.Prune(ctx, jobmodel.PruneRequest{FinishedBefore: now().Add(-time.Hour), Limit: 100})
		if err != nil {
			t.Fatalf("prune with a past cutoff: %v", err)
		}
		if strict != 0 {
			t.Fatalf("a cutoff before the records' update times must remove nothing, got %d", strict)
		}
		if _, err := pair.Peer.Get(ctx, finishedIDs[0]); err != nil {
			t.Fatalf("records newer than the cutoff must survive: %v", err)
		}
		removed, err := pair.Primary.Prune(ctx, jobmodel.PruneRequest{FinishedBefore: now().Add(time.Hour), Limit: 100})
		if err != nil {
			t.Fatalf("prune: %v", err)
		}
		if removed != 2 {
			t.Fatalf("prune must remove exactly the finished records, got %d", removed)
		}
		for _, id := range finishedIDs {
			if _, err := pair.Peer.Get(ctx, id); !errors.Is(err, jobmodel.ErrNotFound) {
				t.Fatalf("pruned records must be gone, got %v", err)
			}
		}
		if _, err := pair.Peer.Get(ctx, keepPending.ID); err != nil {
			t.Fatalf("pending records must survive pruning: %v", err)
		}
		if _, err := pair.Peer.Get(ctx, keepRunning.ID); err != nil {
			t.Fatalf("running records must survive pruning: %v", err)
		}
		assertAttemptsRemoved(t, pair.Primary, finishedIDs[0])
	})
	t.Run("delete-all", func(t *testing.T) {
		pair := factory(t)
		const total = 3
		for i := 0; i < total; i++ {
			mustEnqueue(t, pair.Primary, newJob(t, now, kindAlpha, queueMain, "delete-all", i+1))
		}
		claimed := mustClaim(t, pair.Primary, queueMain, kindAlpha)
		mustComplete(t, pair.Primary, completionOf(claimed, jobmodel.StateFailed, jobmodel.AttemptFailed))
		removed, err := pair.Primary.DeleteAll(ctx)
		if err != nil {
			t.Fatalf("delete all: %v", err)
		}
		if removed != total {
			t.Fatalf("delete all must remove every job, got %d of %d", removed, total)
		}
		if _, err := pair.Peer.Get(ctx, claimed.ID); !errors.Is(err, jobmodel.ErrNotFound) {
			t.Fatalf("deleted records must be gone, got %v", err)
		}
		counts := mustCountByState(t, pair.Peer)
		if len(counts) != 0 {
			t.Fatalf("delete all must empty every state, got %v", counts)
		}
	})
}

// claimRace claims one due job from both stores at once and returns the
// winner and the loser's finding: exactly one claim may succeed.
func claimRace(ctx context.Context, t *testing.T, pair StorePair) (winner, loser *jobmodel.Job) {
	t.Helper()
	type result struct {
		job  *jobmodel.Job
		err  error
		side jobmodel.WorkerID
	}
	results := make(chan result, 2)
	claim := func(store jobmodel.Store, worker jobmodel.WorkerID) {
		req := claimReq(queueMain, kindAlpha)
		req.Worker = worker
		job, ok, err := store.Claim(ctx, req)
		if err != nil {
			results <- result{err: err, side: worker}
			return
		}
		if !ok {
			results <- result{side: worker}
			return
		}
		results <- result{job: &job, side: worker}
	}
	go claim(pair.Primary, workerOne)
	go claim(pair.Peer, workerTwo)
	first := <-results
	second := <-results
	if first.err != nil {
		t.Fatalf("first claim errored: %v", first.err)
	}
	if second.err != nil {
		t.Fatalf("second claim errored: %v", second.err)
	}
	if first.job != nil && second.job != nil {
		t.Fatal("two claimers must never win the same job")
	}
	if first.job != nil {
		return first.job, second.job
	}
	return second.job, first.job
}

// newJob builds a full, due, unique job record. The sequence number keeps
// idempotency keys unique per call site, and the run time is one minute in
// the past so the record is due for every store clock, including the
// database's.
func newJob(t *testing.T, now func() time.Time, kind jobmodel.Kind, queue jobmodel.Queue, key string, seq int) jobmodel.Job {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("build identifier: %v", err)
	}
	return jobmodel.Job{
		ID:             jobmodel.JobID(id),
		Kind:           kind,
		PayloadVersion: 1,
		Payload:        []byte{byte(seq), 0x7a},
		Queue:          queue,
		State:          jobmodel.StatePending,
		RunAt:          now().Add(-time.Minute).Truncate(time.Microsecond),
		MaxAttempts:    3,
		IdempotencyKey: key + "-" + strconv.Itoa(seq),
		EffectSafety:   jobmodel.EffectRepeatable,
		CreatedAt:      now().Truncate(time.Microsecond),
		UpdatedAt:      now().Truncate(time.Microsecond),
	}
}

// claimReq builds a claim request for one queue and kind; an empty kind
// claims any kind.
func claimReq(queue jobmodel.Queue, kind jobmodel.Kind) jobmodel.ClaimRequest {
	req := jobmodel.ClaimRequest{
		Worker:        workerOne,
		Queues:        []jobmodel.Queue{queue},
		LeaseDuration: leaseLong,
	}
	if kind != "" {
		req.Kinds = []jobmodel.Kind{kind}
	}
	return req
}

// mustEnqueue stores the job or fails the test.
func mustEnqueue(t *testing.T, store jobmodel.Store, job jobmodel.Job) {
	t.Helper()
	if err := store.Enqueue(context.Background(), job); err != nil {
		t.Fatalf("enqueue %s: %v", job.IdempotencyKey, err)
	}
}

// mustClaim claims exactly one job with a long lease or fails the test.
func mustClaim(t *testing.T, store jobmodel.Store, queue jobmodel.Queue, kind jobmodel.Kind) jobmodel.Job {
	t.Helper()
	return mustClaimWithLease(t, store, queue, kind, leaseLong)
}

// mustClaimWithLease claims exactly one job with the given lease duration or
// fails the test. A negative lease makes the claim already lapsed, which is
// how the suite observes recovery for both store clocks.
func mustClaimWithLease(t *testing.T, store jobmodel.Store, queue jobmodel.Queue, kind jobmodel.Kind, lease time.Duration) jobmodel.Job {
	t.Helper()
	req := claimReq(queue, kind)
	req.LeaseDuration = lease
	job, ok, err := store.Claim(context.Background(), req)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if !ok {
		t.Fatal("expected one claimable job, found none")
	}
	return job
}

// mustComplete writes the completion or fails the test.
func mustComplete(t *testing.T, store jobmodel.Store, completion jobmodel.Completion) {
	t.Helper()
	if err := store.Complete(context.Background(), completion); err != nil {
		t.Fatalf("complete: %v", err)
	}
}

// mustDepth reads the depth map or fails the test.
func mustDepth(t *testing.T, store jobmodel.Store, req jobmodel.DepthRequest) map[jobmodel.Queue]int {
	t.Helper()
	depth, err := store.Depth(context.Background(), req)
	if err != nil {
		t.Fatalf("depth: %v", err)
	}
	return depth
}

// mustCountByState reads the per-state counts or fails the test.
func mustCountByState(t *testing.T, store jobmodel.Store) map[jobmodel.State]int {
	t.Helper()
	counts, err := store.CountByState(context.Background())
	if err != nil {
		t.Fatalf("count by state: %v", err)
	}
	return counts
}

// completionOf builds the completion for a claimed run's verdict, resetting
// the snooze counter the way every non-snooze completion does.
func completionOf(claimed jobmodel.Job, outcome jobmodel.State, attemptOutcome jobmodel.AttemptOutcome) jobmodel.Completion {
	return jobmodel.Completion{
		JobID:            claimed.ID,
		Fence:            claimed.Fence,
		Outcome:          outcome,
		Attempt:          attemptNumber(claimed),
		AttemptStartedAt: claimed.UpdatedAt,
		AttemptEndedAt:   claimed.UpdatedAt,
		AttemptOutcome:   attemptOutcome,
		AttemptWorker:    claimed.LeaseOwner,
		ResetSnoozes:     true,
	}
}

// attemptNumber derives the one-based attempt number for a claimed record:
// every claim is one attempt, and refunds reverse the counter without
// renumbering history, so the number is the claim count, attempts plus
// refunds.
func attemptNumber(claimed jobmodel.Job) int {
	return claimed.Attempts + claimed.Refunds
}

// assertJobState fetches the record through the peer store, requires the
// expected state, and reports any extra defect found by the probe.
func assertJobState(t *testing.T, store jobmodel.Store, id jobmodel.JobID, want jobmodel.State, probe func(jobmodel.Job) string) {
	t.Helper()
	job, err := store.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("get %s: %v", jobIDString(id), err)
	}
	if job.State != want {
		t.Fatalf("job %s must be %q, got %q", jobIDString(id), string(want), string(job.State))
	}
	if probe != nil {
		if defect := probe(job); defect != "" {
			t.Fatalf("job %s: %s", jobIDString(id), defect)
		}
	}
}

// assertAttempts verifies the job's attempt history through the optional
// AttemptReader; stores that cannot enumerate attempts are skipped here and
// verified against their own storage by their own tests.
func assertAttempts(t *testing.T, store jobmodel.Store, id jobmodel.JobID, wantCount int, wantOutcome jobmodel.AttemptOutcome) {
	t.Helper()
	reader, ok := store.(AttemptReader)
	if !ok {
		return
	}
	attempts, err := reader.Attempts(context.Background(), id)
	if err != nil {
		t.Fatalf("attempts %s: %v", jobIDString(id), err)
	}
	if len(attempts) != wantCount {
		t.Fatalf("job %s must have %d attempt records, got %d", jobIDString(id), wantCount, len(attempts))
	}
	if wantCount > 0 && attempts[0].Outcome != wantOutcome {
		t.Fatalf("attempt outcome must be %q, got %q", string(wantOutcome), string(attempts[0].Outcome))
	}
}

// assertAttemptsRemoved verifies through the optional AttemptReader that a
// pruned job's attempt history went with it; stores that cannot enumerate
// attempts are verified against their own storage by their own tests.
func assertAttemptsRemoved(t *testing.T, store jobmodel.Store, id jobmodel.JobID) {
	t.Helper()
	reader, ok := store.(AttemptReader)
	if !ok {
		return
	}
	if _, err := reader.Attempts(context.Background(), id); !errors.Is(err, jobmodel.ErrNotFound) {
		t.Fatalf("pruning must remove the attempt history with the job, got %v", err)
	}
}

// stateCount reads a state's count, treating an absent state as zero, the
// same way a GROUP BY reports only present rows.
func stateCount(counts map[jobmodel.State]int, state jobmodel.State) int {
	return counts[state]
}

// compareJobs asserts every field round-trips: bytes by content, times by
// instant (stores keep microsecond precision), everything else by value.
func compareJobs(t *testing.T, want, got jobmodel.Job) {
	t.Helper()
	if want.ID != got.ID {
		t.Fatalf("id: want %s got %s", jobIDString(want.ID), jobIDString(got.ID))
	}
	if want.Kind != got.Kind {
		t.Fatalf("kind: want %q got %q", string(want.Kind), string(got.Kind))
	}
	if want.PayloadVersion != got.PayloadVersion {
		t.Fatalf("payload version: want %d got %d", want.PayloadVersion, got.PayloadVersion)
	}
	if !bytes.Equal(want.Payload, got.Payload) {
		t.Fatal("payload bytes must round-trip")
	}
	if want.Queue != got.Queue {
		t.Fatalf("queue: want %q got %q", string(want.Queue), string(got.Queue))
	}
	if want.Priority != got.Priority {
		t.Fatalf("priority: want %d got %d", want.Priority, got.Priority)
	}
	if want.State != got.State {
		t.Fatalf("state: want %q got %q", string(want.State), string(got.State))
	}
	if !want.RunAt.Equal(got.RunAt) {
		t.Fatalf("run at: want %v got %v", want.RunAt, got.RunAt)
	}
	if !want.Deadline.Equal(got.Deadline) {
		t.Fatalf("deadline: want %v got %v", want.Deadline, got.Deadline)
	}
	if want.MaxAttempts != got.MaxAttempts {
		t.Fatalf("max attempts: want %d got %d", want.MaxAttempts, got.MaxAttempts)
	}
	if want.Attempts != got.Attempts {
		t.Fatalf("attempts: want %d got %d", want.Attempts, got.Attempts)
	}
	if want.Snoozes != got.Snoozes {
		t.Fatalf("snoozes: want %d got %d", want.Snoozes, got.Snoozes)
	}
	if want.Refunds != got.Refunds {
		t.Fatalf("refunds: want %d got %d", want.Refunds, got.Refunds)
	}
	if want.Fence != got.Fence {
		t.Fatalf("fence: want %d got %d", want.Fence, got.Fence)
	}
	if want.LeaseOwner != got.LeaseOwner {
		t.Fatalf("lease owner: want %q got %q", string(want.LeaseOwner), string(got.LeaseOwner))
	}
	if !want.LeaseExpiresAt.Equal(got.LeaseExpiresAt) {
		t.Fatalf("lease expiry: want %v got %v", want.LeaseExpiresAt, got.LeaseExpiresAt)
	}
	if want.IdempotencyKey != got.IdempotencyKey {
		t.Fatalf("idempotency key: want %q got %q", want.IdempotencyKey, got.IdempotencyKey)
	}
	if want.ConcurrencyKey != got.ConcurrencyKey {
		t.Fatalf("concurrency key: want %q got %q", want.ConcurrencyKey, got.ConcurrencyKey)
	}
	if want.EffectSafety != got.EffectSafety {
		t.Fatalf("effect safety: want %q got %q", string(want.EffectSafety), string(got.EffectSafety))
	}
	if want.EffectStarted != got.EffectStarted {
		t.Fatalf("effect started: want %v got %v", want.EffectStarted, got.EffectStarted)
	}
	if want.CancelRequested != got.CancelRequested {
		t.Fatalf("cancel requested: want %v got %v", want.CancelRequested, got.CancelRequested)
	}
	if want.FaultCode != got.FaultCode {
		t.Fatalf("fault code: want %q got %q", want.FaultCode, got.FaultCode)
	}
	if want.TraceParent != got.TraceParent {
		t.Fatalf("trace parent: want %q got %q", want.TraceParent, got.TraceParent)
	}
	if !want.CreatedAt.Equal(got.CreatedAt) {
		t.Fatalf("created at: want %v got %v", want.CreatedAt, got.CreatedAt)
	}
	if !want.UpdatedAt.Equal(got.UpdatedAt) {
		t.Fatalf("updated at: want %v got %v", want.UpdatedAt, got.UpdatedAt)
	}
}

// winnerID renders a claimed job's identifier for failure messages.
func winnerID(job *jobmodel.Job) string {
	return jobIDString(job.ID)
}

// jobIDString renders an identifier for failure messages; identifiers are
// technical values and never content.
func jobIDString(id jobmodel.JobID) string {
	value := uuid.UUID(id)
	return value.String()
}
