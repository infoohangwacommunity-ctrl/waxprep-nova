// The lifecycle tests prove the runtime contract: the readiness verdicts
// answer before start, while running, while a store interaction fails and
// while stopping; Start's state machine refuses the impossible transitions;
// and Stop returns by its caller's deadline — joining a slow dispatcher,
// abandoning a stubborn one by the deadline or by the built-in floor, and
// never blocking a second stop.

package scheduler

import (
	"context"
	"testing"
	"time"
)

// TestReportLifecycleDetails proves the honest verdicts on the service's
// default real clock: not started, ready while the loops run on a healthy
// store, and not started again after the stop.
func TestReportLifecycleDetails(t *testing.T) {
	h := buildService(t, harnessParts{clockless: true})
	report := h.service.Report(context.Background())
	if report.Ready {
		t.Fatal("the service must not report ready before start")
	}
	if report.Detail != detailReportNotStarted {
		t.Fatalf("not-started detail = %q, want %q", report.Detail, detailReportNotStarted)
	}
	h.mustStart(t)
	ready := h.service.Report(context.Background())
	if !ready.Ready {
		t.Fatalf("a running service on a healthy store must report ready, got %q", ready.Detail)
	}
	if ready.Detail != detailReportReady {
		t.Fatalf("ready detail = %q, want %q", ready.Detail, detailReportReady)
	}
	h.mustStop(t)
	stopped := h.service.Report(context.Background())
	if stopped.Ready || stopped.Detail != detailReportNotStarted {
		t.Fatalf("report after stop = %v/%q, want not ready with the not-started detail",
			stopped.Ready, stopped.Detail)
	}
}

// mustStop stops the service within the stop budget and proves Stop honoured
// it.
func (h *harness) mustStop(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), stopBudget)
	defer cancel()
	started := time.Now()
	if err := h.service.Stop(ctx); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if elapsed := time.Since(started); elapsed > stopBudget {
		t.Fatalf("stop exceeded its budget: %s > %s", elapsed, stopBudget)
	}
}

// TestReportStoreFailureWithdrawsReadiness proves a failed store interaction
// withdraws readiness — never liveness — and a later passing pass restores
// it, whichever loop's pass answers first.
func TestReportStoreFailureWithdrawsReadiness(t *testing.T) {
	h := buildService(t, harnessParts{})
	h.store.failDue.Store(true)
	h.store.failRecoverable.Store(true)
	h.mustStart(t)
	withdrawn := func() bool {
		report := h.service.Report(context.Background())
		return !report.Ready && report.Detail == detailReportStoreFailed
	}
	restored := func() bool {
		report := h.service.Report(context.Background())
		return report.Ready && report.Detail == detailReportReady
	}
	waitFor(t, "readiness withdrawn by the failing store", waitBudget, withdrawn)

	// Every pass succeeds again: readiness returns and stays.
	h.store.failDue.Store(false)
	h.store.failRecoverable.Store(false)
	waitFor(t, "readiness restored by a passing pass", waitBudget, restored)

	// The firing pass failing alone withdraws readiness in the window before
	// the recovery pass restores it.
	h.store.failDue.Store(true)
	waitFor(t, "readiness withdrawn by the firing pass", waitBudget, func() bool {
		return withdrawn() && contains(h.log.String(), eventFireFailed)
	})
	h.store.failDue.Store(false)
	waitFor(t, "readiness restored after the firing pass healed", waitBudget, restored)

	// The recovery pass failing alone withdraws it the same way.
	h.store.failRecoverable.Store(true)
	waitFor(t, "readiness withdrawn by the recovery pass", waitBudget, func() bool {
		return withdrawn() && contains(h.log.String(), eventRecoveryFailed)
	})
	h.store.failRecoverable.Store(false)
	waitFor(t, "readiness restored after the recovery pass healed", waitBudget, restored)

	// The final report must confirm the healthy state with a direct read:
	// every withdrawal in this test healed while the service still runs.
	final := h.service.Report(context.Background())
	if !final.Ready || final.Detail != detailReportReady {
		t.Fatalf("the healed report must be ready again, got ready=%v detail=%q",
			final.Ready, final.Detail)
	}
	h.mustStop(t)
}

// TestReportLoopStoppedDetail proves the honest verdict for a loop that
// exited without Stop completing its bookkeeping: the runtime keeps seeing
// not-ready under the loop-stopped detail until the operator restarts the
// service. The state is set directly because only a stopped Stop leaves it
// behind, and Stop always clears it.
func TestReportLoopStoppedDetail(t *testing.T) {
	h := buildService(t, harnessParts{})
	root, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	close(done)
	h.service.mu.Lock()
	h.service.root = root
	h.service.cancelRoot = cancel
	h.service.loopDone = done
	h.service.started = true
	h.service.mu.Unlock()
	report := h.service.Report(context.Background())
	if report.Ready {
		t.Fatal("an exited loop must not report ready")
	}
	if report.Detail != detailReportLoopStopped {
		t.Fatalf("loop-stopped detail = %q, want %q", report.Detail, detailReportLoopStopped)
	}
	// Restore the state so the harness cleanup's stop stays a no-op.
	h.service.mu.Lock()
	h.service.started = false
	h.service.mu.Unlock()
}

// TestStopStartGuards proves the state machine: stop before start is a
// no-op, a second start is refused, stop is idempotent, and a stopped service
// refuses to restart.
func TestStopStartGuards(t *testing.T) {
	h := buildService(t, harnessParts{clockless: true})
	if err := h.service.Stop(context.Background()); err != nil {
		t.Fatalf("stop before start must be a no-op, got %v", err)
	}
	h.mustStart(t)
	faultCodeOf(t, h.service.Start(context.Background()), codeStartState)
	h.mustStop(t)
	if err := h.service.Stop(context.Background()); err != nil {
		t.Fatalf("the second stop must be a no-op, got %v", err)
	}
	if err := h.service.Stop(context.Background()); err != nil {
		t.Fatalf("the third stop must be a no-op, got %v", err)
	}
	faultCodeOf(t, h.service.Start(context.Background()), codeStartState)
	if report := h.service.Report(context.Background()); report.Ready {
		t.Fatal("a stopped service must not report ready")
	}
}

// TestStopJoinsSlowDispatcherWithinDeadline proves Stop abandons nothing it
// can finish: a dispatcher that yields to its context lets the loop finish
// the in-flight dispatch, and Stop returns by the caller's deadline with the
// loop joined.
func TestStopJoinsSlowDispatcherWithinDeadline(t *testing.T) {
	releases := make(chan struct{})
	fake := &fakeDispatcher{block: releases}
	h := buildService(t, harnessParts{dispatcher: fake})
	t.Cleanup(fake.releaseDispatch)
	for i := 0; i < 3; i++ {
		h.seedSchedule(t, testOwnerAna, hourlyRules(), h.now().Add(-time.Minute),
			RevisionPolicies{})
	}
	h.mustStart(t)
	waitFor(t, "the first dispatch in flight", waitBudget, func() bool {
		return len(fake.dispatchedTurns()) >= 1
	})
	h.mustStop(t)
	select {
	case <-loopDoneOf(h.service):
	default:
		t.Fatal("stop returned without joining the loop")
	}
	// The interrupted batch is exactly what the next process's recovery
	// pass owns: at least one occurrence stays recorded.
	recorded := 0
	for _, schedule := range h.store.firedOccurrences() {
		if states := h.occurrenceStates(t, schedule.ScheduleID); states[OccurrenceRecorded] > 0 {
			recorded += states[OccurrenceRecorded]
		}
	}
	if recorded == 0 {
		t.Fatal("the interrupted batch left nothing recorded for the recovery pass")
	}
	if report := h.service.Report(context.Background()); report.Ready {
		t.Fatal("a stopped service must not report ready")
	}
}

// TestStopAbandonsStubbornDispatcherByDeadline proves the deadline's teeth: a
// dispatcher that ignores its context cannot hold Stop past the caller's
// deadline; the loop is abandoned, warned about, and joins as soon as the
// dispatcher yields.
func TestStopAbandonsStubbornDispatcherByDeadline(t *testing.T) {
	releases := make(chan struct{})
	fake := &fakeDispatcher{block: releases, stubborn: true}
	h := buildService(t, harnessParts{dispatcher: fake})
	t.Cleanup(fake.releaseDispatch)
	h.seedSchedule(t, testOwnerAna, hourlyRules(), h.now().Add(-time.Minute),
		RevisionPolicies{})
	h.mustStart(t)
	waitFor(t, "the stubborn dispatch in flight", waitBudget, func() bool {
		return len(fake.dispatchedTurns()) == 1
	})
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	started := time.Now()
	if err := h.service.Stop(ctx); err != nil {
		t.Fatalf("stop must return by its deadline, got %v", err)
	}
	elapsed := time.Since(started)
	if elapsed < 200*time.Millisecond {
		t.Fatalf("stop returned in %s, before its deadline ended the join", elapsed)
	}
	if elapsed > stopBudget {
		t.Fatalf("stop returned in %s, past the caller's budget", elapsed)
	}
	if !contains(h.log.String(), eventStopAbandoned) {
		t.Fatal("the abandoned stop was not warned about")
	}
	if report := h.service.Report(context.Background()); report.Ready {
		t.Fatal("an abandoned stop must leave the service not ready")
	}
	// The dispatcher yields: the loop joins, and the service stays honestly
	// stopped.
	fake.releaseDispatch()
	waitFor(t, "the abandoned loop joined", waitBudget, func() bool {
		select {
		case <-loopDoneOf(h.service):
			return true
		default:
			return false
		}
	})
	if report := h.service.Report(context.Background()); report.Detail != detailReportNotStarted {
		t.Fatalf("report after the abandoned loop joined = %q, want the not-started detail",
			report.Detail)
	}
}

// TestStopWithoutDeadlineWaitsTheFloor proves the caller without a deadline
// still gets a bounded stop: the built-in floor ends the join when a stubborn
// dispatcher holds the loop, and the stop warns about the abandonment.
func TestStopWithoutDeadlineWaitsTheFloor(t *testing.T) {
	releases := make(chan struct{})
	fake := &fakeDispatcher{block: releases, stubborn: true}
	h := buildService(t, harnessParts{dispatcher: fake})
	t.Cleanup(fake.releaseDispatch)
	h.seedSchedule(t, testOwnerAna, hourlyRules(), h.now().Add(-time.Minute),
		RevisionPolicies{})
	h.mustStart(t)
	waitFor(t, "the stubborn dispatch in flight", waitBudget, func() bool {
		return len(fake.dispatchedTurns()) == 1
	})
	started := time.Now()
	if err := h.service.Stop(context.Background()); err != nil {
		t.Fatalf("stop without a deadline must return by its floor, got %v", err)
	}
	elapsed := time.Since(started)
	if elapsed < stopWaitFloor-time.Second/2 {
		t.Fatalf("stop without a deadline returned in %s, before the floor elapsed", elapsed)
	}
	if elapsed > stopWaitFloor+time.Second {
		t.Fatalf("stop without a deadline returned in %s, past the floor's patience", elapsed)
	}
	if !contains(h.log.String(), eventStopAbandoned) {
		t.Fatal("the floor-bounded stop was not warned about")
	}
	fake.releaseDispatch()
	waitFor(t, "the abandoned loop joined", waitBudget, func() bool {
		select {
		case <-loopDoneOf(h.service):
			return true
		default:
			return false
		}
	})
}

// TestReportStoppingDetailDuringJoin proves the verdict a second stop's
// caller — or the health service — observes while the first stop is parked
// joining a stubborn loop: not ready, with the stopping detail.
func TestReportStoppingDetailDuringJoin(t *testing.T) {
	releases := make(chan struct{})
	fake := &fakeDispatcher{block: releases, stubborn: true}
	h := buildService(t, harnessParts{dispatcher: fake})
	t.Cleanup(fake.releaseDispatch)
	h.seedSchedule(t, testOwnerAna, hourlyRules(), h.now().Add(-time.Minute),
		RevisionPolicies{})
	h.mustStart(t)
	waitFor(t, "the stubborn dispatch in flight", waitBudget, func() bool {
		return len(fake.dispatchedTurns()) == 1
	})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	stopped := make(chan error, 1)
	go func() {
		stopped <- h.service.Stop(ctx)
	}()
	waitFor(t, "the stopping verdict while the join parks", 200*time.Millisecond, func() bool {
		report := h.service.Report(context.Background())
		return !report.Ready && report.Detail == detailReportStopping
	})
	// Releasing the dispatcher lets the loop join and the stop complete by
	// its own deadline.
	fake.releaseDispatch()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("stop after the release: %v", err)
		}
	case <-time.After(waitBudget):
		t.Fatal("stop never completed after its loop was released")
	}
	if report := h.service.Report(context.Background()); report.Ready ||
		report.Detail != detailReportNotStarted {
		t.Fatalf("report after the completed stop = %v/%q, want not ready with the not-started detail",
			report.Ready, report.Detail)
	}
}
