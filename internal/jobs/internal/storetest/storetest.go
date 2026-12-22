// Package storetest holds the shared contract suite every job store must
// pass: the in-memory store and the PostgreSQL store prove, through the same
// code, that they implement the jobmodel.Store contract identically. It
// implements the verification part of the responsibility line "Background
// execution: owns the job engine — registration, queues, claiming, leases,
// retries and safe repeats of at-least-once background work" in
// docs/ARCHITECTURE.md, for the internal/jobs tree.
//
// It does not own: store behaviour (each store owns its own), the engine
// (internal/jobs owns it), or any storage medium — the suite carries no
// production dependency beyond the model types, and it reports through
// its own TB interface, the exact testing surface it needs, so the
// package holds no testing import while *testing.T satisfies TB
// structurally.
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

// TB is the testing surface the suite needs from its caller: the exact
// subset of *testing.T the contract exercises, declared here so this
// package stays a plain production package with no testing import while
// *testing.T satisfies the interface structurally. Helper keeps every
// failure attributed to the line that reported it; Fatal and Fatalf fail
// the running test (the suite's broken expectations and the pair
// factories' construction faults); Errorf records a failure without
// stopping (the pool factory reports a failed teardown that way); and
// Cleanup defers a function to the end of the caller's test, which is how
// the pair factories hand the stores they build to the test's lifetime.
type TB interface {
	Helper()
	Fatal(args ...any)
	Fatalf(format string, args ...any)
	Errorf(format string, args ...any)
	Cleanup(f func())
}

// sectionTB is the TB one contract section reports through: every failure
// carries the section's name, the way the subtests this suite used to run
// carried their names into test output. Helper and Cleanup pass straight
// through, so failure attribution and test-owned cleanup stay with the
// caller's test.
type sectionTB struct {
	TB
	name string
}

// section scopes tb's failures under the section's name: the sections run
// sequentially in one test, and the prefix keeps a failure as diagnosable
// as the subtest it replaces.
func section(tb TB, name string) TB {
	return sectionTB{TB: tb, name: name}
}

// Fatal fails the test with the section's name in front of the message.
func (s sectionTB) Fatal(args ...any) {
	s.Helper()
	s.TB.Fatal(append([]any{s.name + ":"}, args...)...)
}

// Fatalf fails the test with the section's name in front of the message.
func (s sectionTB) Fatalf(format string, args ...any) {
	s.Helper()
	s.TB.Fatalf(s.name+": "+format, args...)
}

// Errorf records a failure with the section's name in front of the message.
func (s sectionTB) Errorf(format string, args ...any) {
	s.Helper()
	s.TB.Errorf(s.name+": "+format, args...)
}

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
// per-state aggregates, pruning and full deletion. The now function
// supplies the suite's reference clock; the factory decides how the
// stores judge their own time (the memory store uses the same injected
// clock, the PostgreSQL store uses the database clock). The sections run
// sequentially in one test, each under its own name: a failure names its
// section, so diagnosis stays as sharp as the subtests this suite used
// to run.
func RunContract(tb TB, factory func(TB) StorePair, now func() time.Time) {
	tb.Helper()
	ctx := context.Background()
	contractEnqueueRoundTrip(ctx, section(tb, "enqueue-round-trip"), factory, now)
	contractIdempotentEnqueue(ctx, section(tb, "idempotent-enqueue"), factory, now)
	contractClaimAtomicityOrderFilters(ctx,
		section(tb, "claim-atomicity-order-filters"), factory, now)
	contractConcurrencyKeyHoldsAcrossStores(ctx,
		section(tb, "concurrency-key-holds-across-stores"), factory, now)
	contractRenewExtendsLease(ctx, section(tb, "renew-extends-lease"), factory, now)
	contractEffectStarted(ctx, section(tb, "effect-started"), factory, now)
	contractCompleteOutcomesAndAttempts(ctx,
		section(tb, "complete-outcomes-and-attempts"), factory, now)
	contractRequestCancel(ctx, section(tb, "request-cancel"), factory, now)
	contractRequeue(ctx, section(tb, "requeue"), factory, now)
	contractRecoverLapsedClasses(ctx, section(tb, "recover-lapsed-classes"), factory, now)
	contractAggregates(ctx, section(tb, "aggregates"), factory, now)
	contractPrune(ctx, section(tb, "prune"), factory, now)
	contractDeleteAll(ctx, section(tb, "delete-all"), factory, now)
}

// contractEnqueueRoundTrip proves the enqueue round-trip: a full
// record written through the primary store reads back identically
// through the peer.
func contractEnqueueRoundTrip(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	pair := factory(tb)
	want := newJob(tb, now, kindAlpha, queueMain, "round-trip", 1)
	want.Deadline = now().Add(time.Hour).Truncate(time.Microsecond)
	want.Payload = []byte{0x01, 0x02, 0x03, 0x04}
	want.MaxAttempts = 7
	want.ConcurrencyKey = "round-trip-owner"
	want.EffectSafety = jobmodel.EffectKeyed
	want.FaultCode = testFaultCode
	want.TraceParent = "trace-parent-token"
	mustEnqueue(tb, pair.Primary, want)
	got, err := pair.Peer.Get(ctx, want.ID)
	if err != nil {
		tb.Fatalf("get through peer: %v", err)
	}
	compareJobs(tb, want, got)
}

// contractIdempotentEnqueue proves enqueue idempotency: an identical
// re-enqueue is a no-op, and a conflicting record under the same
// idempotency key is a conflict.
func contractIdempotentEnqueue(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	pair := factory(tb)
	first := newJob(tb, now, kindAlpha, queueMain, "idem", 1)
	mustEnqueue(tb, pair.Primary, first)
	duplicate := newJob(tb, now, kindAlpha, queueMain, "idem", 1)
	duplicate.Payload = append([]byte(nil), first.Payload...)
	if err := pair.Peer.Enqueue(ctx, duplicate); err != nil {
		tb.Fatalf("identical re-enqueue must be a no-op, got %v", err)
	}
	depth := mustDepth(tb, pair.Primary, jobmodel.DepthRequest{})
	if depth[queueMain] != 1 {
		tb.Fatalf("identical re-enqueue created a second record: depth %d", depth[queueMain])
	}
	conflicting := newJob(tb, now, kindAlpha, queueMain, "idem", 1)
	conflicting.Payload = []byte{0xff}
	err := pair.Primary.Enqueue(ctx, conflicting)
	if !errors.Is(err, jobmodel.ErrIdempotencyConflict) {
		tb.Fatalf("expected idempotency conflict, got %v", err)
	}
}

// contractClaimAtomicityOrderFilters proves claim atomicity (exactly
// one claimer wins the same due job across both stores), claim ordering
// by priority then run time, and the queue, kind and due-time claim
// filters.
func contractClaimAtomicityOrderFilters(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	pair := factory(tb)
	solo := newJob(tb, now, kindAlpha, queueMain, "claim-atomic", 1)
	mustEnqueue(tb, pair.Primary, solo)
	winner, loser := claimRace(ctx, tb, pair)
	if winner == nil {
		tb.Fatal("exactly one claimer must win the race")
	}
	if loser != nil {
		tb.Fatalf("the second claimer must find nothing, got job %s", winnerID(loser))
	}
	if winner.State != jobmodel.StateRunning {
		tb.Fatalf("claimed job must be running, got %q", string(winner.State))
	}
	if winner.Fence != 1 || winner.Attempts != 1 {
		tb.Fatalf("claim must set fence 1 and attempts 1, got fence %d attempts %d", winner.Fence, winner.Attempts)
	}
	if winner.LeaseOwner != workerOne && winner.LeaseOwner != workerTwo {
		tb.Fatalf("claim must set the claiming worker as lease owner, got %q", string(winner.LeaseOwner))
	}
	if !winner.LeaseExpiresAt.After(now()) {
		tb.Fatalf("claim must set a future lease from the store clock, got %v", winner.LeaseExpiresAt)
	}

	order := factory(tb)
	lowPriority := newJob(tb, now, kindAlpha, queueMain, "claim-low", 1)
	lowPriority.Priority = 1
	mustEnqueue(tb, order.Primary, lowPriority)
	highLater := newJob(tb, now, kindAlpha, queueMain, "claim-high-later", 1)
	highLater.Priority = 5
	highLater.RunAt = now().Add(-time.Minute).Truncate(time.Microsecond)
	mustEnqueue(tb, order.Primary, highLater)
	highEarlier := newJob(tb, now, kindAlpha, queueMain, "claim-high-earlier", 1)
	highEarlier.Priority = 5
	highEarlier.RunAt = now().Add(-2 * time.Minute).Truncate(time.Microsecond)
	mustEnqueue(tb, order.Primary, highEarlier)
	first := mustClaim(tb, order.Primary, queueMain, kindAlpha)
	if first.ID != highEarlier.ID {
		tb.Fatalf("highest priority, earliest run time must claim first, got %s", winnerID(&first))
	}
	second := mustClaim(tb, order.Primary, queueMain, kindAlpha)
	if second.ID != highLater.ID {
		tb.Fatalf("next claim must take the remaining high-priority job, got %s", winnerID(&second))
	}
	third := mustClaim(tb, order.Primary, queueMain, kindAlpha)
	if third.ID != lowPriority.ID {
		tb.Fatalf("last claim must take the low-priority job, got %s", winnerID(&third))
	}

	filters := factory(tb)
	otherQueue := newJob(tb, now, kindAlpha, queueOther, "claim-queue", 1)
	mustEnqueue(tb, filters.Primary, otherQueue)
	if _, ok, err := filters.Primary.Claim(ctx, claimReq(queueMain, kindAlpha)); err != nil || ok {
		tb.Fatalf("claim for another queue must find nothing, got job %v err %v", ok, err)
	}
	fromOther := mustClaim(tb, filters.Primary, queueOther, kindAlpha)
	if fromOther.ID != otherQueue.ID {
		tb.Fatalf("claim must honour the queue filter, got %s", winnerID(&fromOther))
	}
	betaKind := newJob(tb, now, kindBeta, queueMain, "claim-kind", 1)
	mustEnqueue(tb, filters.Primary, betaKind)
	if _, ok, err := filters.Primary.Claim(ctx, claimReq(queueMain, kindAlpha)); err != nil || ok {
		tb.Fatalf("claim for an unserved kind must find nothing, got job %v err %v", ok, err)
	}
	anyKind := mustClaim(tb, filters.Primary, queueMain, "")
	if anyKind.ID != betaKind.ID {
		tb.Fatalf("an empty kinds list must claim any kind, got %s", winnerID(&anyKind))
	}

	notDue := factory(tb)
	future := newJob(tb, now, kindAlpha, queueMain, "claim-future", 1)
	future.RunAt = now().Add(time.Hour).Truncate(time.Microsecond)
	mustEnqueue(tb, notDue.Primary, future)
	if _, ok, err := notDue.Primary.Claim(ctx, claimReq(queueMain, kindAlpha)); err != nil || ok {
		tb.Fatalf("a not-yet-due job must not be claimed, got job %v err %v", ok, err)
	}
}

// contractConcurrencyKeyHoldsAcrossStores proves the concurrency-key
// hold across stores: a key held by a running job blocks claims and
// reports active through the peer, and releasing the hold makes the
// blocked job claimable again.
func contractConcurrencyKeyHoldsAcrossStores(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	pair := factory(tb)
	held := newJob(tb, now, kindAlpha, queueMain, "conc-held", 1)
	held.ConcurrencyKey = "shared-owner"
	mustEnqueue(tb, pair.Primary, held)
	claimed := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	if claimed.ID != held.ID {
		tb.Fatalf("expected the first job claimed, got %s", winnerID(&claimed))
	}
	blocked := newJob(tb, now, kindAlpha, queueMain, "conc-blocked", 1)
	blocked.ConcurrencyKey = "shared-owner"
	mustEnqueue(tb, pair.Primary, blocked)
	if _, ok, err := pair.Peer.Claim(ctx, claimReq(queueMain, kindAlpha)); err != nil || ok {
		tb.Fatalf("a concurrency key held by a running job must block claims, got job %v err %v", ok, err)
	}
	if active, err := pair.Peer.HasActiveConcurrency(ctx, "shared-owner"); err != nil || !active {
		tb.Fatalf("the key must report active while the job runs, got %v err %v", active, err)
	}
	unconstrained := newJob(tb, now, kindAlpha, queueMain, "conc-free", 1)
	mustEnqueue(tb, pair.Primary, unconstrained)
	free := mustClaim(tb, pair.Peer, queueMain, kindAlpha)
	if free.ID != unconstrained.ID {
		tb.Fatalf("a job without a key must be claimable, got %s", winnerID(&free))
	}
	// A key nobody carries any more must report inactive, so the overlap
	// policy can queue behind it again.
	isolated := newJob(tb, now, kindAlpha, queueMain, "conc-solo", 1)
	isolated.ConcurrencyKey = "solo-owner"
	mustEnqueue(tb, pair.Primary, isolated)
	isolatedClaim := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	if isolatedClaim.ID != isolated.ID {
		tb.Fatalf("expected the isolated job claimed, got %s", winnerID(&isolatedClaim))
	}
	if active, err := pair.Peer.HasActiveConcurrency(ctx, "solo-owner"); err != nil || !active {
		tb.Fatalf("the solo key must report active while its job runs, got %v err %v", active, err)
	}
	mustComplete(tb, pair.Primary, completionOf(isolatedClaim, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded))
	if active, err := pair.Peer.HasActiveConcurrency(ctx, "solo-owner"); err != nil || active {
		tb.Fatalf("the solo key must be free after its job completes, got %v err %v", active, err)
	}
	// Releasing the running hold makes the blocked job claimable, even
	// though its own pending record keeps the key reported active.
	mustComplete(tb, pair.Primary, completionOf(claimed, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded))
	released := mustClaim(tb, pair.Peer, queueMain, kindAlpha)
	if released.ID != blocked.ID {
		tb.Fatalf("the blocked job must be claimable after the hold ends, got %s", winnerID(&released))
	}
}

// contractRenewExtendsLease proves lease renewal: the matching fence
// extends the lease and a stale fence conflicts.
func contractRenewExtendsLease(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	pair := factory(tb)
	job := newJob(tb, now, kindAlpha, queueMain, "renew", 1)
	mustEnqueue(tb, pair.Primary, job)
	claimed := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	before := claimed.LeaseExpiresAt
	if err := pair.Peer.Renew(ctx, claimed.ID, claimed.Fence, 2*leaseLong); err != nil {
		tb.Fatalf("renew with the matching fence must succeed, got %v", err)
	}
	after, err := pair.Primary.Get(ctx, claimed.ID)
	if err != nil {
		tb.Fatalf("get after renew: %v", err)
	}
	if !after.LeaseExpiresAt.After(before) {
		tb.Fatalf("renew must extend the lease, before %v after %v", before, after.LeaseExpiresAt)
	}
	if err := pair.Primary.Renew(ctx, claimed.ID, claimed.Fence-1, leaseLong); !errors.Is(err, jobmodel.ErrFenceConflict) {
		tb.Fatalf("renew with a stale fence must conflict, got %v", err)
	}
}

// contractEffectStarted proves effect-started marking: idempotent
// under the matching fence, visible through Get, and fenced or
// not-found on the faults.
func contractEffectStarted(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	pair := factory(tb)
	job := newJob(tb, now, kindOnce, queueMain, "effect", 1)
	job.EffectSafety = jobmodel.EffectOnceOnly
	mustEnqueue(tb, pair.Primary, job)
	claimed := mustClaim(tb, pair.Primary, queueMain, kindOnce)
	if err := pair.Peer.MarkEffectStarted(ctx, claimed.ID, claimed.Fence); err != nil {
		tb.Fatalf("effect start with the matching fence must succeed, got %v", err)
	}
	if err := pair.Peer.MarkEffectStarted(ctx, claimed.ID, claimed.Fence); err != nil {
		tb.Fatalf("effect start must be idempotent, got %v", err)
	}
	marked, err := pair.Primary.Get(ctx, claimed.ID)
	if err != nil {
		tb.Fatalf("get after effect start: %v", err)
	}
	if !marked.EffectStarted {
		tb.Fatal("the effect-started flag must be visible through Get")
	}
	if err := pair.Primary.MarkEffectStarted(ctx, claimed.ID, claimed.Fence-1); !errors.Is(err, jobmodel.ErrFenceConflict) {
		tb.Fatalf("effect start with a stale fence must conflict, got %v", err)
	}
	absent := jobmodel.JobID{}
	if err := pair.Primary.MarkEffectStarted(ctx, absent, 0); !errors.Is(err, jobmodel.ErrNotFound) {
		tb.Fatalf("effect start on an absent job must be not-found, got %v", err)
	}
}

// contractCompleteOutcomesAndAttempts proves every completion outcome
// with its attempt accounting: success, snooze with attempt refund
// and renumbering, expiry, failure, cancellation, and the stale-fence
// conflict; the attempt records completions write are verified
// through the optional AttemptReader.
func contractCompleteOutcomesAndAttempts(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	pair := factory(tb)
	succeeded := newJob(tb, now, kindAlpha, queueMain, "done", 1)
	mustEnqueue(tb, pair.Primary, succeeded)
	claimed := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	mustComplete(tb, pair.Primary, completionOf(claimed, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded))
	assertJobState(tb, pair.Peer, claimed.ID, jobmodel.StateSucceeded, func(job jobmodel.Job) string {
		if job.Snoozes != 0 {
			return "snoozes must reset on a non-snooze completion"
		}
		return ""
	})
	assertAttempts(tb, pair.Primary, claimed.ID, 1, jobmodel.AttemptSucceeded)

	snoozed := newJob(tb, now, kindAlpha, queueMain, "snooze", 1)
	mustEnqueue(tb, pair.Primary, snoozed)
	snoozeClaim := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	// The next run time stays in the past so the re-claim below is due
	// for both store clocks; the stores judge run times, not snoozes.
	nextRun := now().Add(-30 * time.Second).Truncate(time.Microsecond)
	mustComplete(tb, pair.Primary, jobmodel.Completion{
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
	assertJobState(tb, pair.Peer, snoozeClaim.ID, jobmodel.StatePending, func(job jobmodel.Job) string {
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
	assertAttempts(tb, pair.Primary, snoozeClaim.ID, 1, jobmodel.AttemptSnoozed)

	// Re-claim the snoozed job: the next attempt number must differ from
	// the refunded one, and reusing it must be an integrity error in
	// every store.
	reclaimed := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	if reclaimed.ID != snoozeClaim.ID {
		tb.Fatalf("the snoozed job must be the next claim, got %s", winnerID(&reclaimed))
	}
	if attemptNumber(reclaimed) != 2 {
		tb.Fatalf("refunded claims must not reuse an attempt number, got %d", attemptNumber(reclaimed))
	}
	reused := completionOf(reclaimed, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded)
	reused.Attempt = 1
	if err := pair.Primary.Complete(ctx, reused); err == nil {
		tb.Fatal("completing with an already-recorded attempt number must fail")
	}

	expired := newJob(tb, now, kindAlpha, queueMain, "expired", 1)
	mustEnqueue(tb, pair.Primary, expired)
	expiredClaim := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	expiredCompletion := completionOf(expiredClaim, jobmodel.StateExpired, jobmodel.AttemptCancelled)
	expiredCompletion.FaultCode = testFaultCode
	mustComplete(tb, pair.Primary, expiredCompletion)
	assertJobState(tb, pair.Peer, expiredClaim.ID, jobmodel.StateExpired, func(job jobmodel.Job) string {
		if job.FaultCode != testFaultCode {
			return "the completion must persist the fault code"
		}
		return ""
	})

	failed := newJob(tb, now, kindAlpha, queueMain, "failed", 1)
	mustEnqueue(tb, pair.Primary, failed)
	failedClaim := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	failedCompletion := completionOf(failedClaim, jobmodel.StateFailed, jobmodel.AttemptFailed)
	failedCompletion.FaultCode = testFaultCode
	mustComplete(tb, pair.Primary, failedCompletion)
	assertJobState(tb, pair.Peer, failedClaim.ID, jobmodel.StateFailed, nil)

	cancelled := newJob(tb, now, kindAlpha, queueMain, "cancelled", 1)
	mustEnqueue(tb, pair.Primary, cancelled)
	cancelClaim := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	mustComplete(tb, pair.Primary, completionOf(cancelClaim, jobmodel.StateCancelled, jobmodel.AttemptCancelled))
	assertJobState(tb, pair.Peer, cancelClaim.ID, jobmodel.StateCancelled, nil)

	stale := newJob(tb, now, kindAlpha, queueMain, "stale", 1)
	mustEnqueue(tb, pair.Primary, stale)
	staleClaim := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	staleCompletion := completionOf(staleClaim, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded)
	staleCompletion.Fence = staleClaim.Fence + 5
	if err := pair.Primary.Complete(ctx, staleCompletion); !errors.Is(err, jobmodel.ErrFenceConflict) {
		tb.Fatalf("completing with a stale fence must conflict, got %v", err)
	}
}

// contractRequestCancel proves cancellation requests: idempotent,
// state-agnostic, visible through Get, and not-found for absent jobs.
func contractRequestCancel(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	pair := factory(tb)
	claimed := newJob(tb, now, kindAlpha, queueMain, "cancel", 1)
	mustEnqueue(tb, pair.Primary, claimed)
	running := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	if err := pair.Peer.RequestCancel(ctx, running.ID); err != nil {
		tb.Fatalf("request cancel on a running job must succeed, got %v", err)
	}
	if err := pair.Peer.RequestCancel(ctx, running.ID); err != nil {
		tb.Fatalf("request cancel must be idempotent, got %v", err)
	}
	observed, err := pair.Primary.Get(ctx, running.ID)
	if err != nil {
		tb.Fatalf("get after cancel request: %v", err)
	}
	if !observed.CancelRequested {
		tb.Fatal("the cancel-requested flag must be visible through Get")
	}
	pending := newJob(tb, now, kindAlpha, queueMain, "cancel-pending", 1)
	mustEnqueue(tb, pair.Primary, pending)
	if err := pair.Peer.RequestCancel(ctx, pending.ID); err != nil {
		tb.Fatalf("request cancel must be state-agnostic on pending jobs, got %v", err)
	}
	mustComplete(tb, pair.Primary, completionOf(running, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded))
	if err := pair.Peer.RequestCancel(ctx, running.ID); err != nil {
		tb.Fatalf("request cancel must be state-agnostic on final states, got %v", err)
	}
	absent := jobmodel.JobID{}
	if err := pair.Primary.RequestCancel(ctx, absent); !errors.Is(err, jobmodel.ErrNotFound) {
		tb.Fatalf("request cancel on an absent job must be not-found, got %v", err)
	}
}

// contractRequeue proves deliberate requeue: failed and uncertain
// jobs return to pending with the fence raised exactly once, a
// succeeded job is already-final, and an absent job is not-found.
func contractRequeue(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	pair := factory(tb)
	failed := newJob(tb, now, kindAlpha, queueMain, "requeue-failed", 1)
	failed.Priority = 3
	mustEnqueue(tb, pair.Primary, failed)
	failedClaim := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	failedCompletion := completionOf(failedClaim, jobmodel.StateFailed, jobmodel.AttemptFailed)
	failedCompletion.FaultCode = testFaultCode
	mustComplete(tb, pair.Primary, failedCompletion)

	uncertain := newJob(tb, now, kindOnce, queueMain, "requeue-uncertain", 1)
	uncertain.EffectSafety = jobmodel.EffectOnceOnly
	mustEnqueue(tb, pair.Primary, uncertain)
	uncertainClaim := mustClaimWithLease(tb, pair.Primary, queueMain, kindOnce, leaseLapsed)
	if uncertainClaim.ID != uncertain.ID {
		tb.Fatalf("expected the once-only job claimed, got %s", winnerID(&uncertainClaim))
	}
	if err := pair.Primary.MarkEffectStarted(ctx, uncertainClaim.ID, uncertainClaim.Fence); err != nil {
		tb.Fatalf("effect start: %v", err)
	}
	if _, uncertainCount, err := pair.Primary.RecoverLapsed(ctx, jobmodel.RecoverRequest{Now: now(), Limit: 10}); err != nil {
		tb.Fatalf("recover lapsed: %v", err)
	} else if uncertainCount != 1 {
		tb.Fatalf("expected one uncertain recovery, got %d", uncertainCount)
	}

	succeeded := newJob(tb, now, kindAlpha, queueMain, "requeue-done", 1)
	succeeded.Priority = 1
	mustEnqueue(tb, pair.Primary, succeeded)
	succeededClaim := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	mustComplete(tb, pair.Primary, completionOf(succeededClaim, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded))

	before, err := pair.Primary.Get(ctx, failedClaim.ID)
	if err != nil {
		tb.Fatalf("get before requeue: %v", err)
	}
	if err := pair.Peer.Requeue(ctx, failedClaim.ID, testFaultCode); err != nil {
		tb.Fatalf("requeue of a failed job must succeed, got %v", err)
	}
	assertJobState(tb, pair.Primary, failedClaim.ID, jobmodel.StatePending, func(job jobmodel.Job) string {
		if job.Fence != before.Fence+1 {
			return "requeue must raise the fence exactly once"
		}
		if job.LeaseOwner != "" {
			return "requeue must clear the lease owner"
		}
		return ""
	})
	if err := pair.Peer.Requeue(ctx, uncertainClaim.ID, testFaultCode); err != nil {
		tb.Fatalf("requeue of an uncertain job must succeed, got %v", err)
	}
	assertJobState(tb, pair.Primary, uncertainClaim.ID, jobmodel.StatePending, nil)
	if err := pair.Peer.Requeue(ctx, succeededClaim.ID, testFaultCode); !errors.Is(err, jobmodel.ErrAlreadyFinal) {
		tb.Fatalf("requeue of a succeeded job must be already-final, got %v", err)
	}
	absent := jobmodel.JobID{}
	if err := pair.Primary.Requeue(ctx, absent, testFaultCode); !errors.Is(err, jobmodel.ErrNotFound) {
		tb.Fatalf("requeue of an absent job must be not-found, got %v", err)
	}
}

// safetyCase is one lapsed-lease recovery class the suite proves: the
// kind and effect safety of the record whose lease lapses, whether its
// effect was already started when it did, the state a recovery pass
// must move the record to, and the class label failure messages name.
type safetyCase struct {
	kind   jobmodel.Kind
	safety jobmodel.EffectSafety
	effect bool
	want   jobmodel.State
	class  string
}

// safetyCaseTable is the suite's fixture table of recovery classes: a
// declared technical type, the sanctioned home for a fixed technical
// vocabulary.
type safetyCaseTable []safetyCase

// contractRecoverLapsedClasses proves lapsed-lease recovery per
// effect-safety class — repeatable and keyed jobs repeat, an
// unstarted once-only job repeats too, and a started once-only job
// becomes uncertain — that a valid lease is left alone, that
// recovery raises the fence exactly once so a stale owner can no
// longer complete, and that the limit bounds one recovery pass.
func contractRecoverLapsedClasses(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	pair := factory(tb)
	valid := newJob(tb, now, kindAlpha, queueMain, "lapse-valid", 1)
	mustEnqueue(tb, pair.Primary, valid)
	validClaim := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	repeated, uncertain, err := pair.Primary.RecoverLapsed(ctx, jobmodel.RecoverRequest{Now: now(), Limit: 10})
	if err != nil {
		tb.Fatalf("recover with a valid lease: %v", err)
	}
	if repeated != 0 || uncertain != 0 {
		tb.Fatalf("a valid lease must be left alone, got repeated %d uncertain %d", repeated, uncertain)
	}
	assertJobState(tb, pair.Peer, validClaim.ID, jobmodel.StateRunning, func(job jobmodel.Job) string {
		if job.Fence != validClaim.Fence {
			return "an untouched job must keep its fence"
		}
		return ""
	})

	safetyCases := safetyCaseTable{
		{kind: kindAlpha, safety: jobmodel.EffectRepeatable, want: jobmodel.StatePending, class: "repeatable"},
		{kind: kindAlpha, safety: jobmodel.EffectKeyed, want: jobmodel.StatePending, class: "keyed"},
		{kind: kindOnce, safety: jobmodel.EffectOnceOnly, want: jobmodel.StatePending, class: "once-only not started"},
		{kind: kindOnce, safety: jobmodel.EffectOnceOnly, effect: true, want: jobmodel.StateUncertain, class: "once-only started"},
	}
	var wantRepeated, wantUncertain int
	lapsedIDs := make([]jobmodel.JobID, 0, len(safetyCases))
	for i, caseRow := range safetyCases {
		job := newJob(tb, now, caseRow.kind, queueMain, "lapse", i+1)
		job.EffectSafety = caseRow.safety
		mustEnqueue(tb, pair.Primary, job)
		claim := mustClaimWithLease(tb, pair.Primary, queueMain, caseRow.kind, leaseLapsed)
		if claim.ID != job.ID {
			tb.Fatalf("expected job %d claimed, got %s", i, winnerID(&claim))
		}
		if caseRow.effect {
			if err := pair.Primary.MarkEffectStarted(ctx, claim.ID, claim.Fence); err != nil {
				tb.Fatalf("effect start for case %q: %v", caseRow.class, err)
			}
		}
		lapsedIDs = append(lapsedIDs, job.ID)
		if caseRow.want == jobmodel.StateUncertain {
			wantUncertain++
		} else {
			wantRepeated++
		}
	}
	repeated, uncertain, err = pair.Primary.RecoverLapsed(ctx, jobmodel.RecoverRequest{Now: now(), Limit: 10})
	if err != nil {
		tb.Fatalf("recover lapsed: %v", err)
	}
	if repeated != wantRepeated || uncertain != wantUncertain {
		tb.Fatalf("recovery counts must be repeated %d uncertain %d, got repeated %d uncertain %d",
			wantRepeated, wantUncertain, repeated, uncertain)
	}
	for i, caseRow := range safetyCases {
		id := lapsedIDs[i]
		assertJobState(tb, pair.Peer, id, caseRow.want, func(job jobmodel.Job) string {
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
		tb.Fatalf("completing after recovery must conflict, got %v", err)
	}

	limitPair := factory(tb)
	for i := 0; i < 3; i++ {
		job := newJob(tb, now, kindAlpha, queueMain, "lapse-limit", i+1)
		mustEnqueue(tb, limitPair.Primary, job)
		mustClaimWithLease(tb, limitPair.Primary, queueMain, kindAlpha, leaseLapsed)
	}
	repeated, _, err = limitPair.Primary.RecoverLapsed(ctx, jobmodel.RecoverRequest{Now: now(), Limit: 2})
	if err != nil {
		tb.Fatalf("recover with a limit: %v", err)
	}
	if repeated != 2 {
		tb.Fatalf("the limit must bound one recovery pass, got %d", repeated)
	}
	repeated, _, err = limitPair.Primary.RecoverLapsed(ctx, jobmodel.RecoverRequest{Now: now(), Limit: 2})
	if err != nil {
		tb.Fatalf("second recovery pass: %v", err)
	}
	if repeated != 1 {
		tb.Fatalf("the remaining lapsed job must recover on the next pass, got %d", repeated)
	}
}

// contractAggregates proves the depth, oldest-wait and per-state
// aggregates across queue filters.
func contractAggregates(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	pair := factory(tb)
	oldestMain := newJob(tb, now, kindAlpha, queueMain, "agg-oldest", 1)
	oldestMain.RunAt = now().Add(-time.Hour).Truncate(time.Microsecond)
	mustEnqueue(tb, pair.Primary, oldestMain)
	newMain := newJob(tb, now, kindAlpha, queueMain, "agg-new", 1)
	newMain.RunAt = now().Add(-time.Minute).Truncate(time.Microsecond)
	mustEnqueue(tb, pair.Primary, newMain)
	other := newJob(tb, now, kindAlpha, queueOther, "agg-other", 1)
	other.RunAt = now().Add(-2 * time.Hour).Truncate(time.Microsecond)
	mustEnqueue(tb, pair.Primary, other)

	depth := mustDepth(tb, pair.Peer, jobmodel.DepthRequest{Queues: []jobmodel.Queue{queueMain}})
	if depth[queueMain] != 2 {
		tb.Fatalf("queue-filtered depth must count 2, got %d", depth[queueMain])
	}
	allDepth := mustDepth(tb, pair.Peer, jobmodel.DepthRequest{})
	if len(allDepth) != 2 || allDepth[queueMain] != 2 || allDepth[queueOther] != 1 {
		tb.Fatalf("unfiltered depth must cover every queue, got %v", allDepth)
	}
	oldest, ok, err := pair.Peer.OldestWait(ctx, jobmodel.DepthRequest{Queues: []jobmodel.Queue{queueMain}})
	if err != nil || !ok {
		tb.Fatalf("oldest wait must exist, got %v err %v", ok, err)
	}
	if !oldest.Equal(oldestMain.RunAt) {
		tb.Fatalf("oldest wait must be the earliest pending run time, got %v want %v", oldest, oldestMain.RunAt)
	}
	oldestAll, ok, err := pair.Peer.OldestWait(ctx, jobmodel.DepthRequest{})
	if err != nil || !ok {
		tb.Fatalf("unfiltered oldest wait must exist, got %v err %v", ok, err)
	}
	if !oldestAll.Equal(other.RunAt) {
		tb.Fatalf("unfiltered oldest wait must span queues, got %v want %v", oldestAll, other.RunAt)
	}

	claimed := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	if claimed.ID != oldestMain.ID {
		tb.Fatalf("the earliest pending claim must be the oldest job, got %s", winnerID(&claimed))
	}
	finished := newJob(tb, now, kindAlpha, queueMain, "agg-finished", 1)
	finished.Priority = 5
	mustEnqueue(tb, pair.Primary, finished)
	finishedClaim := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	if finishedClaim.ID != finished.ID {
		tb.Fatalf("the higher-priority job must claim first, got %s", winnerID(&finishedClaim))
	}
	mustComplete(tb, pair.Primary, completionOf(finishedClaim, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded))
	counts := mustCountByState(tb, pair.Peer)
	if stateCount(counts, jobmodel.StatePending) != 2 {
		tb.Fatalf("pending count must be 2, got %v", counts)
	}
	if stateCount(counts, jobmodel.StateRunning) != 1 {
		tb.Fatalf("running count must be 1, got %v", counts)
	}
	if stateCount(counts, jobmodel.StateSucceeded) != 1 {
		tb.Fatalf("succeeded count must be 1, got %v", counts)
	}
	empty, ok, err := pair.Peer.OldestWait(ctx, jobmodel.DepthRequest{Queues: []jobmodel.Queue{queueNonServed}})
	if err != nil || ok {
		tb.Fatalf("oldest wait must report absence, got %v err %v", ok, err)
	}
	if !empty.IsZero() {
		tb.Fatalf("absent oldest wait must return the zero time, got %v", empty)
	}
}

// contractPrune proves pruning: a past cutoff removes nothing, the
// finished records before the cutoff go, pending and running records
// survive, and the attempt history goes with the record.
func contractPrune(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	pair := factory(tb)
	var finishedIDs []jobmodel.JobID
	for i := 0; i < 2; i++ {
		job := newJob(tb, now, kindAlpha, queueMain, "prune-finished", i+1)
		mustEnqueue(tb, pair.Primary, job)
		claim := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
		if claim.ID != job.ID {
			tb.Fatalf("expected job %d claimed, got %s", i, winnerID(&claim))
		}
		mustComplete(tb, pair.Primary, completionOf(claim, jobmodel.StateSucceeded, jobmodel.AttemptSucceeded))
		finishedIDs = append(finishedIDs, job.ID)
	}
	keepRunning := newJob(tb, now, kindAlpha, queueMain, "prune-running", 1)
	keepRunning.Priority = 5
	mustEnqueue(tb, pair.Primary, keepRunning)
	runningClaim := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	if runningClaim.ID != keepRunning.ID {
		tb.Fatalf("expected the running job claimed, got %s", winnerID(&runningClaim))
	}
	keepPending := newJob(tb, now, kindAlpha, queueMain, "prune-pending", 1)
	mustEnqueue(tb, pair.Primary, keepPending)

	strict, err := pair.Primary.Prune(ctx, jobmodel.PruneRequest{FinishedBefore: now().Add(-time.Hour), Limit: 100})
	if err != nil {
		tb.Fatalf("prune with a past cutoff: %v", err)
	}
	if strict != 0 {
		tb.Fatalf("a cutoff before the records' update times must remove nothing, got %d", strict)
	}
	if _, err := pair.Peer.Get(ctx, finishedIDs[0]); err != nil {
		tb.Fatalf("records newer than the cutoff must survive: %v", err)
	}
	removed, err := pair.Primary.Prune(ctx, jobmodel.PruneRequest{FinishedBefore: now().Add(time.Hour), Limit: 100})
	if err != nil {
		tb.Fatalf("prune: %v", err)
	}
	if removed != 2 {
		tb.Fatalf("prune must remove exactly the finished records, got %d", removed)
	}
	for _, id := range finishedIDs {
		if _, err := pair.Peer.Get(ctx, id); !errors.Is(err, jobmodel.ErrNotFound) {
			tb.Fatalf("pruned records must be gone, got %v", err)
		}
	}
	if _, err := pair.Peer.Get(ctx, keepPending.ID); err != nil {
		tb.Fatalf("pending records must survive pruning: %v", err)
	}
	if _, err := pair.Peer.Get(ctx, keepRunning.ID); err != nil {
		tb.Fatalf("running records must survive pruning: %v", err)
	}
	assertAttemptsRemoved(tb, pair.Primary, finishedIDs[0])
}

// contractDeleteAll proves full deletion: every job goes, deleted
// records are not-found, and every state count is empty.
func contractDeleteAll(ctx context.Context, tb TB, factory func(TB) StorePair, now func() time.Time) {
	pair := factory(tb)
	const total = 3
	for i := 0; i < total; i++ {
		mustEnqueue(tb, pair.Primary, newJob(tb, now, kindAlpha, queueMain, "delete-all", i+1))
	}
	claimed := mustClaim(tb, pair.Primary, queueMain, kindAlpha)
	mustComplete(tb, pair.Primary, completionOf(claimed, jobmodel.StateFailed, jobmodel.AttemptFailed))
	removed, err := pair.Primary.DeleteAll(ctx)
	if err != nil {
		tb.Fatalf("delete all: %v", err)
	}
	if removed != total {
		tb.Fatalf("delete all must remove every job, got %d of %d", removed, total)
	}
	if _, err := pair.Peer.Get(ctx, claimed.ID); !errors.Is(err, jobmodel.ErrNotFound) {
		tb.Fatalf("deleted records must be gone, got %v", err)
	}
	counts := mustCountByState(tb, pair.Peer)
	if len(counts) != 0 {
		tb.Fatalf("delete all must empty every state, got %v", counts)
	}
}

// claimRace claims one due job from both stores at once and returns the
// winner and the loser's finding: exactly one claim may succeed.
func claimRace(ctx context.Context, tb TB, pair StorePair) (winner, loser *jobmodel.Job) {
	tb.Helper()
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
		tb.Fatalf("first claim errored: %v", first.err)
	}
	if second.err != nil {
		tb.Fatalf("second claim errored: %v", second.err)
	}
	if first.job != nil && second.job != nil {
		tb.Fatal("two claimers must never win the same job")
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
func newJob(tb TB, now func() time.Time, kind jobmodel.Kind, queue jobmodel.Queue, key string, seq int) jobmodel.Job {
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
func mustEnqueue(tb TB, store jobmodel.Store, job jobmodel.Job) {
	tb.Helper()
	if err := store.Enqueue(context.Background(), job); err != nil {
		tb.Fatalf("enqueue %s: %v", job.IdempotencyKey, err)
	}
}

// mustClaim claims exactly one job with a long lease or fails the test.
func mustClaim(tb TB, store jobmodel.Store, queue jobmodel.Queue, kind jobmodel.Kind) jobmodel.Job {
	tb.Helper()
	return mustClaimWithLease(tb, store, queue, kind, leaseLong)
}

// mustClaimWithLease claims exactly one job with the given lease duration or
// fails the test. A negative lease makes the claim already lapsed, which is
// how the suite observes recovery for both store clocks.
func mustClaimWithLease(tb TB, store jobmodel.Store, queue jobmodel.Queue, kind jobmodel.Kind, lease time.Duration) jobmodel.Job {
	tb.Helper()
	req := claimReq(queue, kind)
	req.LeaseDuration = lease
	job, ok, err := store.Claim(context.Background(), req)
	if err != nil {
		tb.Fatalf("claim: %v", err)
	}
	if !ok {
		tb.Fatal("expected one claimable job, found none")
	}
	return job
}

// mustComplete writes the completion or fails the test.
func mustComplete(tb TB, store jobmodel.Store, completion jobmodel.Completion) {
	tb.Helper()
	if err := store.Complete(context.Background(), completion); err != nil {
		tb.Fatalf("complete: %v", err)
	}
}

// mustDepth reads the depth map or fails the test.
func mustDepth(tb TB, store jobmodel.Store, req jobmodel.DepthRequest) map[jobmodel.Queue]int {
	tb.Helper()
	depth, err := store.Depth(context.Background(), req)
	if err != nil {
		tb.Fatalf("depth: %v", err)
	}
	return depth
}

// mustCountByState reads the per-state counts or fails the test.
func mustCountByState(tb TB, store jobmodel.Store) map[jobmodel.State]int {
	tb.Helper()
	counts, err := store.CountByState(context.Background())
	if err != nil {
		tb.Fatalf("count by state: %v", err)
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
func assertJobState(tb TB, store jobmodel.Store, id jobmodel.JobID, want jobmodel.State, probe func(jobmodel.Job) string) {
	tb.Helper()
	job, err := store.Get(context.Background(), id)
	if err != nil {
		tb.Fatalf("get %s: %v", jobIDString(id), err)
	}
	if job.State != want {
		tb.Fatalf("job %s must be %q, got %q", jobIDString(id), string(want), string(job.State))
	}
	if probe != nil {
		if defect := probe(job); defect != "" {
			tb.Fatalf("job %s: %s", jobIDString(id), defect)
		}
	}
}

// assertAttempts verifies the job's attempt history through the optional
// AttemptReader; stores that cannot enumerate attempts are skipped here and
// verified against their own storage by their own tests.
func assertAttempts(tb TB, store jobmodel.Store, id jobmodel.JobID, wantCount int, wantOutcome jobmodel.AttemptOutcome) {
	tb.Helper()
	reader, ok := store.(AttemptReader)
	if !ok {
		return
	}
	attempts, err := reader.Attempts(context.Background(), id)
	if err != nil {
		tb.Fatalf("attempts %s: %v", jobIDString(id), err)
	}
	if len(attempts) != wantCount {
		tb.Fatalf("job %s must have %d attempt records, got %d", jobIDString(id), wantCount, len(attempts))
	}
	if wantCount > 0 && attempts[0].Outcome != wantOutcome {
		tb.Fatalf("attempt outcome must be %q, got %q", string(wantOutcome), string(attempts[0].Outcome))
	}
}

// assertAttemptsRemoved verifies through the optional AttemptReader that a
// pruned job's attempt history went with it; stores that cannot enumerate
// attempts are verified against their own storage by their own tests.
func assertAttemptsRemoved(tb TB, store jobmodel.Store, id jobmodel.JobID) {
	tb.Helper()
	reader, ok := store.(AttemptReader)
	if !ok {
		return
	}
	if _, err := reader.Attempts(context.Background(), id); !errors.Is(err, jobmodel.ErrNotFound) {
		tb.Fatalf("pruning must remove the attempt history with the job, got %v", err)
	}
}

// stateCount reads a state's count, treating an absent state as zero, the
// same way a GROUP BY reports only present rows.
func stateCount(counts map[jobmodel.State]int, state jobmodel.State) int {
	return counts[state]
}

// compareJobs asserts every field round-trips: bytes by content, times by
// instant (stores keep microsecond precision), everything else by value.
func compareJobs(tb TB, want, got jobmodel.Job) {
	tb.Helper()
	if want.ID != got.ID {
		tb.Fatalf("id: want %s got %s", jobIDString(want.ID), jobIDString(got.ID))
	}
	if want.Kind != got.Kind {
		tb.Fatalf("kind: want %q got %q", string(want.Kind), string(got.Kind))
	}
	if want.PayloadVersion != got.PayloadVersion {
		tb.Fatalf("payload version: want %d got %d", want.PayloadVersion, got.PayloadVersion)
	}
	if !bytes.Equal(want.Payload, got.Payload) {
		tb.Fatal("payload bytes must round-trip")
	}
	if want.Queue != got.Queue {
		tb.Fatalf("queue: want %q got %q", string(want.Queue), string(got.Queue))
	}
	if want.Priority != got.Priority {
		tb.Fatalf("priority: want %d got %d", want.Priority, got.Priority)
	}
	if want.State != got.State {
		tb.Fatalf("state: want %q got %q", string(want.State), string(got.State))
	}
	if !want.RunAt.Equal(got.RunAt) {
		tb.Fatalf("run at: want %v got %v", want.RunAt, got.RunAt)
	}
	if !want.Deadline.Equal(got.Deadline) {
		tb.Fatalf("deadline: want %v got %v", want.Deadline, got.Deadline)
	}
	if want.MaxAttempts != got.MaxAttempts {
		tb.Fatalf("max attempts: want %d got %d", want.MaxAttempts, got.MaxAttempts)
	}
	if want.Attempts != got.Attempts {
		tb.Fatalf("attempts: want %d got %d", want.Attempts, got.Attempts)
	}
	if want.Snoozes != got.Snoozes {
		tb.Fatalf("snoozes: want %d got %d", want.Snoozes, got.Snoozes)
	}
	if want.Refunds != got.Refunds {
		tb.Fatalf("refunds: want %d got %d", want.Refunds, got.Refunds)
	}
	if want.Fence != got.Fence {
		tb.Fatalf("fence: want %d got %d", want.Fence, got.Fence)
	}
	if want.LeaseOwner != got.LeaseOwner {
		tb.Fatalf("lease owner: want %q got %q", string(want.LeaseOwner), string(got.LeaseOwner))
	}
	if !want.LeaseExpiresAt.Equal(got.LeaseExpiresAt) {
		tb.Fatalf("lease expiry: want %v got %v", want.LeaseExpiresAt, got.LeaseExpiresAt)
	}
	if want.IdempotencyKey != got.IdempotencyKey {
		tb.Fatalf("idempotency key: want %q got %q", want.IdempotencyKey, got.IdempotencyKey)
	}
	if want.ConcurrencyKey != got.ConcurrencyKey {
		tb.Fatalf("concurrency key: want %q got %q", want.ConcurrencyKey, got.ConcurrencyKey)
	}
	if want.EffectSafety != got.EffectSafety {
		tb.Fatalf("effect safety: want %q got %q", string(want.EffectSafety), string(got.EffectSafety))
	}
	if want.EffectStarted != got.EffectStarted {
		tb.Fatalf("effect started: want %v got %v", want.EffectStarted, got.EffectStarted)
	}
	if want.CancelRequested != got.CancelRequested {
		tb.Fatalf("cancel requested: want %v got %v", want.CancelRequested, got.CancelRequested)
	}
	if want.FaultCode != got.FaultCode {
		tb.Fatalf("fault code: want %q got %q", want.FaultCode, got.FaultCode)
	}
	if want.TraceParent != got.TraceParent {
		tb.Fatalf("trace parent: want %q got %q", want.TraceParent, got.TraceParent)
	}
	if !want.CreatedAt.Equal(got.CreatedAt) {
		tb.Fatalf("created at: want %v got %v", want.CreatedAt, got.CreatedAt)
	}
	if !want.UpdatedAt.Equal(got.UpdatedAt) {
		tb.Fatalf("updated at: want %v got %v", want.UpdatedAt, got.UpdatedAt)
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
