// The recovery tests prove the at-least-once handoff: the startup pass
// finishes what a previous process left recorded, a dispatch that failed at
// fire time is re-dispatched once the grace has passed, the pass settles a
// stale due the way the fire path would when it reaches one the fire path has
// not decided yet, the pass staggers full batches with the injected spread, a
// dispatcher that refuses everything ends the pass instead of looping, and a
// cancelled context ends it at once.

package scheduler

import (
	"context"
	"testing"
	"time"
)

// seedBacklog claims recorded occurrences straight through the store's firing
// transaction, the way a previous process would, each old enough to be
// recoverable at the frozen clock.
func seedBacklog(t *testing.T, h *harness, schedule Schedule, count int) {
	t.Helper()
	createdAt := h.now().Add(-2 * h.service.settings.RecoveryGrace)
	for i := 1; i <= count; i++ {
		h.seedRecorded(t, schedule, h.now().Add(-time.Duration(i)*time.Minute), createdAt)
	}
}

// TestRecoveryStartupPassFinishesHandoffs proves the startup pass: a recorded
// occurrence left by a previous process is re-dispatched before any tick, once,
// without consulting the active-turn probe, and later passes find nothing left.
func TestRecoveryStartupPassFinishesHandoffs(t *testing.T) {
	h := buildService(t, harnessParts{})
	schedule := h.seedSchedule(t, testOwnerAna, hourlyRules(), h.now().Add(time.Hour),
		RevisionPolicies{})
	createdAt := h.now().Add(-2 * h.service.settings.RecoveryGrace)
	recorded := h.seedRecorded(t, schedule, h.now().Add(-time.Minute), createdAt)
	h.mustStart(t)
	waitFor(t, "the startup pass re-dispatched the handoff", waitBudget, func() bool {
		return h.store.markedDispatches() == 1
	})
	turns := h.fake.dispatchedTurns()
	if len(turns) != 1 {
		t.Fatalf("the startup pass dispatched %d turns, want exactly one", len(turns))
	}
	if turns[0].OccurrenceID != recorded.ID {
		t.Fatalf("recovered turn occurrence = %v, want the recorded one %v",
			turns[0].OccurrenceID, recorded.ID)
	}
	if turns[0].ConcurrencyKey != OwnerConcurrencyKey(testOwnerAna) {
		t.Fatalf("recovered turn key = %q, want the owner key %q", turns[0].ConcurrencyKey,
			OwnerConcurrencyKey(testOwnerAna))
	}
	if got := h.fake.probeCount(); got != 0 {
		t.Fatalf("the recovery pass probed the dispatcher %d times, want the documented none", got)
	}
	if got := h.getSchedule(t, schedule.ID).FiredCount; got != 1 {
		t.Fatalf("fired count after recovery = %d, want 1", got)
	}
	// The dispatch is idempotent on the occurrence: a whole grace later, no
	// pass touches it again.
	h.clock.Advance(2 * h.service.settings.RecoveryGrace)
	time.Sleep(100 * time.Millisecond)
	if got := len(h.fake.dispatchedTurns()); got != 1 {
		t.Fatalf("later passes dispatched %d turns, want the single idempotent recovery", got)
	}
	if states := h.occurrenceStates(t, schedule.ID); states[OccurrenceDispatched] != 1 {
		t.Fatalf("occurrence states = %v, want one dispatched", states)
	}
}

// TestRecoveryAppliesTheUsefulnessWindow proves the pass cannot dispatch a due
// the window has already expired. A recorded occurrence is not evidence the
// fire path admitted it, because the fire path records before it decides, so a
// pass that reaches the occurrence first has to settle it the way the fire path
// would. Without that, a fire tick delayed past the grace — a slow host, a
// loaded runner — hands a stale due to the dispatcher that the window exists to
// refuse, and the two paths disagree on the same occurrence.
func TestRecoveryAppliesTheUsefulnessWindow(t *testing.T) {
	h := buildService(t, harnessParts{})
	schedule := h.seedSchedule(t, testOwnerAna, hourlyRules(), h.now().Add(time.Hour),
		RevisionPolicies{})
	createdAt := h.now().Add(-2 * h.service.settings.RecoveryGrace)
	staleDue := h.now().Add(-2 * time.Hour)
	recorded := h.seedRecorded(t, schedule, staleDue, createdAt)
	h.mustStart(t)
	waitFor(t, "the pass settled the stale recorded occurrence", waitBudget, func() bool {
		return len(h.store.skipMarks()) == 1
	})
	if turns := h.fake.dispatchedTurns(); len(turns) != 0 {
		t.Fatalf("the recovery pass dispatched %d turns for a due %v old against a %v window, "+
			"want none", len(turns), h.now().Sub(staleDue),
			h.service.settings.UsefulnessWindowDefault)
	}
	// The mark is matched on the occurrence rather than through the harness's
	// due index: the seeded occurrence entered the store directly, the way a
	// previous process's would, so it never passed the recording store's fire.
	marks := h.store.skipMarks()
	if len(marks) != 1 || marks[0].id != recorded.ID || marks[0].reason != SkipUsefulness {
		t.Fatalf("skip marks = %+v, want the seeded occurrence %v skipped for usefulness",
			marks, recorded.ID)
	}
	if states := h.occurrenceStates(t, schedule.ID); states[OccurrenceSkipped] != 1 {
		t.Fatalf("occurrence states = %v, want the recovered occurrence skipped", states)
	}
	if got := h.getSchedule(t, schedule.ID).FiredCount; got != 0 {
		t.Fatalf("fired count after the window's skip = %d, want 0", got)
	}
}

// TestDispatcherFailureRecoveredAfterGrace proves the loop's own failure path:
// a dispatch that fails at fire time leaves the occurrence recorded, and once
// the grace has passed the recovery pass re-dispatches it exactly once.
func TestDispatcherFailureRecoveredAfterGrace(t *testing.T) {
	h := buildService(t, harnessParts{})
	due := h.now().Add(-time.Minute)
	schedule := h.seedSchedule(t, testOwnerAna, hourlyRules(), due, RevisionPolicies{})
	h.fake.refuseDispatches()
	h.mustStart(t)
	waitFor(t, "the failed handoff recorded", waitBudget, func() bool {
		return len(h.store.firedOccurrences()) == 1 && len(h.fake.dispatchedTurns()) == 1 &&
			contains(h.log.String(), eventDispatchFailed)
	})
	if states := h.occurrenceStates(t, schedule.ID); states[OccurrenceRecorded] != 1 {
		t.Fatalf("occurrence states behind the refusing dispatcher = %v, want it recorded", states)
	}
	if got := h.getSchedule(t, schedule.ID).FiredCount; got != 0 {
		t.Fatalf("fired count behind the refusing dispatcher = %d, want the mark not landed", got)
	}
	// The dispatcher heals; one grace later the recovery pass retries the
	// handoff and confirms it.
	h.fake.acceptDispatches()
	h.clock.Advance(h.service.settings.RecoveryGrace + 10*time.Millisecond)
	waitFor(t, "the recovery pass retried the handoff", waitBudget, func() bool {
		return h.store.markedDispatches() == 1
	})
	if turns := h.fake.dispatchedTurns(); len(turns) != 2 {
		t.Fatalf("dispatch attempts = %d, want the failed one and the single recovery", len(turns))
	}
	if states := h.occurrenceStates(t, schedule.ID); states[OccurrenceDispatched] != 1 {
		t.Fatalf("occurrence states after recovery = %v, want one dispatched", states)
	}
	if got := h.getSchedule(t, schedule.ID).FiredCount; got != 1 {
		t.Fatalf("fired count after recovery = %d, want 1", got)
	}
	if !h.getSchedule(t, schedule.ID).NextDue.Equal(h.expectedAfter(t, hourlyRules(), due)) {
		t.Fatalf("next due moved during recovery, want the firing pass's advance")
	}
}

// TestRecoverySpreadSleepsBetweenBatches proves the spread discipline on a
// full backlog: with a batch smaller than the backlog the pass walks rounds
// separated by the injected spread and terminates with every handoff
// finished — both under a fixed spread and under the service's default draw.
func TestRecoverySpreadSleepsBetweenBatches(t *testing.T) {
	// A fixed spread: the sleep between rounds is exercised and the pass
	// still terminates.
	h := buildService(t, harnessParts{
		settings: batchSettings(2, 20*time.Millisecond),
		spread:   func(cap time.Duration) time.Duration { return cap },
	})
	schedule := h.seedSchedule(t, testOwnerAna, hourlyRules(), h.now().Add(time.Hour),
		RevisionPolicies{})
	seedBacklog(t, h, schedule, 5)
	h.service.recoveryPass(context.Background())
	if marked := h.store.markedDispatches(); marked != 5 {
		t.Fatalf("dispatch confirmations after the spread pass = %d, want the whole backlog", marked)
	}
	if got := h.getSchedule(t, schedule.ID).FiredCount; got != 5 {
		t.Fatalf("fired count after the spread pass = %d, want 5", got)
	}

	// The service's default draw: a stagger inside the settings' window
	// still ends the pass with the backlog finished.
	h2 := buildService(t, harnessParts{settings: batchSettings(2, 50*time.Millisecond)})
	backlog := h2.seedSchedule(t, testOwnerBen, hourlyRules(), h2.now().Add(time.Hour),
		RevisionPolicies{})
	seedBacklog(t, h2, backlog, 5)
	h2.service.recoveryPass(context.Background())
	if marked := h2.store.markedDispatches(); marked != 5 {
		t.Fatalf("dispatch confirmations after the default spread = %d, want the whole backlog", marked)
	}
}

// TestRecoveryRefusingDispatcherEndsPass proves the pass's bound: a full
// batch that recovered nothing ends the pass instead of repeating the same
// failures, and once the dispatcher heals, a later pass walks every round.
func TestRecoveryRefusingDispatcherEndsPass(t *testing.T) {
	h := buildService(t, harnessParts{settings: batchSettings(2, 0)})
	schedule := h.seedSchedule(t, testOwnerAna, hourlyRules(), h.now().Add(time.Hour),
		RevisionPolicies{})
	seedBacklog(t, h, schedule, 4)
	h.fake.refuseDispatches()

	h.service.recoveryPass(context.Background())
	if attempts := len(h.fake.dispatchedTurns()); attempts != 2 {
		t.Fatalf("a refusing dispatcher drew %d attempts, want the single refused batch", attempts)
	}
	if states := h.occurrenceStates(t, schedule.ID); states[OccurrenceRecorded] != 4 {
		t.Fatalf("occurrence states after the refused pass = %v, want all four recorded", states)
	}
	h.service.recoveryPass(context.Background())
	if attempts := len(h.fake.dispatchedTurns()); attempts != 4 {
		t.Fatalf("the second refused pass drew %d attempts, want one batch per pass", attempts)
	}

	h.fake.acceptDispatches()
	h.service.recoveryPass(context.Background())
	if marked := h.store.markedDispatches(); marked != 4 {
		t.Fatalf("dispatch confirmations after healing = %d, want the whole backlog", marked)
	}
	if states := h.occurrenceStates(t, schedule.ID); states[OccurrenceDispatched] != 4 {
		t.Fatalf("occurrence states after healing = %v, want all four dispatched", states)
	}
	if attempts := len(h.fake.dispatchedTurns()); attempts != 8 {
		t.Fatalf("total dispatch attempts = %d, want two refused batches and four recoveries", attempts)
	}
}

// TestRecoveryPassStopsOnContextEnd proves the pass's three context checks: a
// dead context ends the pass before any batch, a cancellation inside a batch
// ends it after the in-flight handoff, and a cancellation during the spread
// sleep ends it before the next round.
func TestRecoveryPassStopsOnContextEnd(t *testing.T) {
	h := buildService(t, harnessParts{settings: batchSettings(2, 0)})
	schedule := h.seedSchedule(t, testOwnerAna, hourlyRules(), h.now().Add(time.Hour),
		RevisionPolicies{})
	seedBacklog(t, h, schedule, 2)

	// A dead context ends the pass before any interaction.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h.service.recoveryPass(ctx)
	if attempts := len(h.fake.dispatchedTurns()); attempts != 0 {
		t.Fatalf("a dead context drew %d attempts, want none", attempts)
	}

	// A cancellation inside the batch ends the pass after the in-flight
	// handoff: the blocked dispatch is ctx-aware, the next iteration stops.
	releases := make(chan struct{})
	fake := &fakeDispatcher{block: releases}
	h2 := buildService(t, harnessParts{dispatcher: fake, settings: batchSettings(8, 0)})
	t.Cleanup(fake.releaseDispatch)
	blocked := h2.seedSchedule(t, testOwnerAna, hourlyRules(), h2.now().Add(time.Hour),
		RevisionPolicies{})
	seedBacklog(t, h2, blocked, 4)
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h2.service.recoveryPass(ctx2)
	}()
	waitFor(t, "the blocked handoff attempted", waitBudget, func() bool {
		return len(fake.dispatchedTurns()) == 1
	})
	cancel2()
	select {
	case <-done:
	case <-time.After(waitBudget):
		t.Fatal("the recovery pass did not end after its context died")
	}
	if attempts := len(fake.dispatchedTurns()); attempts != 1 {
		t.Fatalf("attempts after the cancellation = %d, want only the in-flight handoff", attempts)
	}
	fake.releaseDispatch()

	// A cancellation during the spread sleep ends the pass before the next
	// round.
	h3 := buildService(t, harnessParts{
		settings: batchSettings(2, 0),
		spread:   func(cap time.Duration) time.Duration { return 10 * time.Second },
	})
	slow := h3.seedSchedule(t, testOwnerAna, hourlyRules(), h3.now().Add(time.Hour),
		RevisionPolicies{})
	seedBacklog(t, h3, slow, 4)
	ctx3, cancel3 := context.WithCancel(context.Background())
	defer cancel3()
	done3 := make(chan struct{})
	go func() {
		defer close(done3)
		h3.service.recoveryPass(ctx3)
	}()
	waitFor(t, "the first round dispatched", waitBudget, func() bool {
		return len(h3.fake.dispatchedTurns()) == 2
	})
	cancel3()
	select {
	case <-done3:
	case <-time.After(waitBudget):
		t.Fatal("the recovery pass never returned from its spread sleep")
	}
	if attempts := len(h3.fake.dispatchedTurns()); attempts != 2 {
		t.Fatalf("attempts after the spread cancellation = %d, want the first round only", attempts)
	}
	if marked := h3.store.markedDispatches(); marked != 2 {
		t.Fatalf("confirmations after the spread cancellation = %d, want the first round", marked)
	}
}

// batchSettings returns the standard test settings with the recovery batch
// and spread overridden.
func batchSettings(batch int, spread time.Duration) Settings {
	settings := testSettings()
	settings.RecoveryBatch = batch
	settings.RecoverySpread = spread
	return settings
}
