// The firing tests prove the loop's core contract on the frozen clock: a due
// schedule is claimed by one atomic firing transaction before its dispatch,
// the missed-run policies each interpret a bounded walk their own way, the
// usefulness window and the overlap policies gate every dispatch, and a
// schedule whose rules ran out completes with its pending occurrences skipped.

package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// localAt converts a UTC instant into the local value a one-shot rule anchors
// on.
func localAt(at time.Time) LocalDateTime {
	return LocalDateTime{
		Date:  LocalDate{Year: at.Year(), Month: at.Month(), Day: at.Day()},
		Clock: LocalClock{Hour: at.Hour(), Minute: at.Minute(), Second: at.Second()},
	}
}

// TestFiringPassFiresDueSchedule proves the atomic firing chain on one due
// schedule: the occurrence is recorded and the stored due advanced before the
// dispatch starts, the turn carries exactly the identifiers and the owner's
// concurrency key, and the confirmation lands afterwards. A schedule whose due
// lies in the future never fires until the injected clock reaches it.
func TestFiringPassFiresDueSchedule(t *testing.T) {
	releases := make(chan struct{})
	fake := &fakeDispatcher{block: releases}
	h := buildService(t, harnessParts{dispatcher: fake})
	t.Cleanup(fake.releaseDispatch)
	due := h.now().Add(-time.Minute)
	schedule := h.seedSchedule(t, testOwnerAna, hourlyRules(), due, RevisionPolicies{})
	futureDue := h.now().Add(90 * time.Minute)
	future := h.seedSchedule(t, testOwnerAna, hourlyRules(), futureDue, RevisionPolicies{})
	h.mustStart(t)

	// The firing transaction lands first: the occurrence is recorded and the
	// stored due advanced while the dispatch is still parked.
	waitFor(t, "the due schedule claimed", waitBudget, func() bool {
		return len(h.store.firedOccurrences()) == 1 && len(fake.dispatchedTurns()) == 1
	})
	claimed := h.store.firedOccurrences()[0]
	if claimed.Due != due {
		t.Fatalf("claimed due = %v, want the stored due %v", claimed.Due, due)
	}
	advanced := h.getSchedule(t, schedule.ID)
	if !advanced.NextDue.Equal(h.expectedAfter(t, hourlyRules(), due)) {
		t.Fatalf("advanced next due = %v, want the derivation %v",
			advanced.NextDue, h.expectedAfter(t, hourlyRules(), due))
	}
	if advanced.FiredCount != 0 {
		t.Fatalf("fired count = %d while the dispatch is parked, want the mark not landed",
			advanced.FiredCount)
	}
	if states := h.occurrenceStates(t, schedule.ID); states[OccurrenceRecorded] != 1 {
		t.Fatalf("occurrence states while parked = %v, want exactly one recorded", states)
	}
	if len(h.turnsFor(future.ID)) != 0 {
		t.Fatal("a schedule due in the future must not be dispatched")
	}

	// The confirmation lands once the dispatch returns.
	fake.releaseDispatch()
	waitFor(t, "the dispatch confirmed", waitBudget, func() bool {
		return h.store.markedDispatches() == 1
	})
	turns := h.turnsFor(schedule.ID)
	if len(turns) != 1 {
		t.Fatalf("dispatched turns = %d, want exactly one", len(turns))
	}
	turn := turns[0]
	if turn.ScheduleID != schedule.ID || turn.OccurrenceID != claimed.ID {
		t.Fatalf("turn identity %v/%v, want the schedule's and the occurrence's",
			turn.ScheduleID, turn.OccurrenceID)
	}
	if turn.RevisionNumber != 1 {
		t.Fatalf("turn revision number = %d, want 1", turn.RevisionNumber)
	}
	if turn.Owner != testOwnerAna {
		t.Fatalf("turn owner = %q, want %q", turn.Owner, testOwnerAna)
	}
	if turn.Due != due {
		t.Fatalf("turn due = %v, want %v", turn.Due, due)
	}
	if turn.ConcurrencyKey != OwnerConcurrencyKey(testOwnerAna) {
		t.Fatalf("turn concurrency key = %q, want the owner key %q",
			turn.ConcurrencyKey, OwnerConcurrencyKey(testOwnerAna))
	}
	if states := h.occurrenceStates(t, schedule.ID); states[OccurrenceDispatched] != 1 {
		t.Fatalf("occurrence states after confirmation = %v, want one dispatched", states)
	}
	if got := h.getSchedule(t, schedule.ID).FiredCount; got != 1 {
		t.Fatalf("fired count after confirmation = %d, want 1", got)
	}

	// The future schedule stays silent until the injected clock reaches its
	// due; then it fires exactly once, on its stored instant.
	h.clock.Advance(91 * time.Minute)
	waitFor(t, "the future schedule fired after the clock advanced", waitBudget, func() bool {
		return len(h.turnsFor(future.ID)) == 1
	})
	if got := h.turnsFor(future.ID)[0].Due; !got.Equal(futureDue) {
		t.Fatalf("future schedule's turn due = %v, want its stored instant %v", got, futureDue)
	}
	if states := h.occurrenceStates(t, future.ID); states[OccurrenceDispatched] != 1 {
		t.Fatalf("future schedule's occurrence states = %v, want one dispatched", states)
	}
}

// TestMissedPolicyRunOnceLateFiresLatest proves the default missed-run
// policy: a long outage's bounded walk ends in exactly one dispatch for the
// latest missed due, and the earlier missed instants are never claimed.
func TestMissedPolicyRunOnceLateFiresLatest(t *testing.T) {
	h := buildService(t, harnessParts{})
	rules := tenMinuteRules()
	stored := h.now().Add(-35 * time.Minute)
	// The zero policy selects the documented default, run once late.
	schedule := h.seedSchedule(t, testOwnerAna, rules, stored, RevisionPolicies{})
	h.mustStart(t)
	waitFor(t, "the run-once-late pass settled", waitBudget, func() bool {
		return len(h.store.firedOccurrences()) == 1 && len(h.fake.dispatchedTurns()) == 1
	})
	walk := h.expectedMissedWalk(t, rules, stored, h.now())
	if len(walk) < 3 {
		t.Fatalf("the seed must span several missed instants, got %d", len(walk))
	}
	latest := walk[len(walk)-1]
	claimed := h.store.firedOccurrences()[0]
	if claimed.Due != latest {
		t.Fatalf("claimed due = %v, want the latest missed due %v", claimed.Due, latest)
	}
	turns := h.fake.dispatchedTurns()
	if len(turns) != 1 || turns[0].Due != latest {
		t.Fatalf("dispatched turns = %v, want exactly the latest missed due %v", turns, latest)
	}
	if marks := h.store.skipMarks(); len(marks) != 0 {
		t.Fatalf("run-once-late skipped %d occurrences, want none", len(marks))
	}
	got := h.getSchedule(t, schedule.ID)
	if got.FiredCount != 1 || got.SkippedCount != 0 {
		t.Fatalf("counts fired=%d skipped=%d, want one firing and no skips",
			got.FiredCount, got.SkippedCount)
	}
	if !got.NextDue.Equal(h.expectedAfter(t, rules, latest)) {
		t.Fatalf("next due after recovery = %v, want the derivation %v",
			got.NextDue, h.expectedAfter(t, rules, latest))
	}
}

// TestMissedPolicySkipMarksEveryMissedDue proves the skip policy: every due
// the bounded walk found is claimed and marked with the downtime reason, and
// no dispatch ever happens.
func TestMissedPolicySkipMarksEveryMissedDue(t *testing.T) {
	h := buildService(t, harnessParts{})
	rules := tenMinuteRules()
	stored := h.now().Add(-35 * time.Minute)
	schedule := h.seedSchedule(t, testOwnerAna, rules, stored,
		RevisionPolicies{Missed: MissedSkip})
	h.mustStart(t)
	walk := h.expectedMissedWalk(t, rules, stored, h.now())
	waitFor(t, "every missed due claimed and skipped", waitBudget, func() bool {
		return len(h.store.firedOccurrences()) == len(walk) && len(h.store.skipMarks()) == len(walk)
	})
	dues := h.skipDues()
	if len(dues) != len(walk) {
		t.Fatalf("distinct skipped dues = %d, want %d", len(dues), len(walk))
	}
	for _, due := range walk {
		if reason, ok := dues[due]; !ok || reason != SkipDowntime {
			t.Fatalf("missed due %v was skipped as %v (found=%v), want the downtime reason",
				due, reason, ok)
		}
	}
	if turns := h.fake.dispatchedTurns(); len(turns) != 0 {
		t.Fatalf("the skip policy dispatched %d turns, want none", len(turns))
	}
	got := h.getSchedule(t, schedule.ID)
	if got.FiredCount != 0 || got.SkippedCount != len(walk) {
		t.Fatalf("counts fired=%d skipped=%d, want every missed due skipped",
			got.FiredCount, got.SkippedCount)
	}
	if !got.NextDue.Equal(h.expectedAfter(t, rules, walk[len(walk)-1])) {
		t.Fatalf("next due after skipping = %v, want the derivation past the walk",
			got.NextDue)
	}
}

// TestMissedPolicyRunAllFiresWithinWindow proves the run-all policy: every
// due of the bounded walk goes through the normal path, so the fresh ones
// dispatch and the stale ones fall to the usefulness window's skip.
func TestMissedPolicyRunAllFiresWithinWindow(t *testing.T) {
	h := buildService(t, harnessParts{})
	rules := tenMinuteRules()
	stored := h.now().Add(-35 * time.Minute)
	schedule := h.seedSchedule(t, testOwnerAna, rules, stored,
		RevisionPolicies{Missed: MissedRunAll})
	h.mustStart(t)
	walk := h.expectedMissedWalk(t, rules, stored, h.now())
	window := h.service.settings.UsefulnessWindowDefault
	var wantDispatched, wantSkipped []time.Time
	for _, due := range walk {
		if h.now().Sub(due) > window {
			wantSkipped = append(wantSkipped, due)
		} else {
			wantDispatched = append(wantDispatched, due)
		}
	}
	if len(wantSkipped) == 0 || len(wantDispatched) == 0 {
		t.Fatalf("the seed must span dues inside and outside the window, got %d/%d",
			len(wantDispatched), len(wantSkipped))
	}
	waitFor(t, "the run-all pass settled", waitBudget, func() bool {
		return len(h.store.firedOccurrences()) == len(walk) &&
			len(h.fake.dispatchedTurns()) == len(wantDispatched) &&
			len(h.store.skipMarks()) == len(wantSkipped)
	})
	turns := h.fake.dispatchedTurns()
	for i, due := range wantDispatched {
		if turns[i].Due != due {
			t.Fatalf("dispatch %d carried due %v, want %v", i, turns[i].Due, due)
		}
	}
	skipped := h.skipDues()
	for _, due := range wantSkipped {
		if reason, ok := skipped[due]; !ok || reason != SkipUsefulness {
			t.Fatalf("stale due %v was skipped as %v (found=%v), want the usefulness reason",
				due, reason, ok)
		}
	}
	got := h.getSchedule(t, schedule.ID)
	if got.FiredCount != len(wantDispatched) || got.SkippedCount != len(wantSkipped) {
		t.Fatalf("counts fired=%d skipped=%d, want %d/%d by the window",
			got.FiredCount, got.SkippedCount, len(wantDispatched), len(wantSkipped))
	}
	if !got.NextDue.Equal(h.expectedAfter(t, rules, walk[len(walk)-1])) {
		t.Fatalf("next due after run-all = %v, want the derivation past the walk",
			got.NextDue)
	}
}

// TestMissedWalkBoundedByRecoveryBatch proves the bounded catch-up directly:
// one synchronous pass claims at most one batch of missed instants, the next
// pass continues from the advance, and once the schedule's due lies in the
// future a pass finds nothing.
func TestMissedWalkBoundedByRecoveryBatch(t *testing.T) {
	h := buildService(t, harnessParts{})
	rules := tenMinuteRules()
	stored := h.now().Add(-2 * time.Hour)
	schedule := h.seedSchedule(t, testOwnerAna, rules, stored,
		RevisionPolicies{Missed: MissedSkip})

	h.service.fireTick(context.Background())
	first := h.store.firedOccurrences()
	if len(first) != h.service.settings.RecoveryBatch {
		t.Fatalf("first pass claimed %d occurrences, want the batch bound %d",
			len(first), h.service.settings.RecoveryBatch)
	}
	if marks := h.store.skipMarks(); len(marks) != len(first) {
		t.Fatalf("first pass skipped %d, want every claimed one skipped", len(marks))
	}
	if got := h.getSchedule(t, schedule.ID).NextDue; !got.Equal(h.expectedAfter(t, rules, first[len(first)-1].Due)) {
		t.Fatalf("next due after the first pass = %v, want the derivation past the batch", got)
	}

	h.service.fireTick(context.Background())
	second := h.store.firedOccurrences()
	if len(second) != 13 {
		t.Fatalf("second pass claimed %d occurrences in total, want the full walk of 13", len(second))
	}

	// The third pass finds nothing due: the stored instant lies in the
	// future and the catch-up is complete.
	h.service.fireTick(context.Background())
	if got := len(h.store.firedOccurrences()); got != len(second) {
		t.Fatalf("third pass claimed more occurrences (%d), want the settled %d", got, len(second))
	}
	if turns := h.fake.dispatchedTurns(); len(turns) != 0 {
		t.Fatalf("the skip policy dispatched %d turns, want none", len(turns))
	}
	if got := h.getSchedule(t, schedule.ID).SkippedCount; got != len(second) {
		t.Fatalf("skipped count = %d, want every claimed occurrence %d", got, len(second))
	}
}

// TestUsefulnessWindowSkipsStaleDue proves the window's two sides on one
// clock: a due two hours old is skipped without a dispatch, while a due five
// minutes old dispatches normally.
func TestUsefulnessWindowSkipsStaleDue(t *testing.T) {
	h := buildService(t, harnessParts{})
	staleRules := dailyNineRules()
	staleDue := h.now().Add(-2 * time.Hour)
	stale := h.seedSchedule(t, testOwnerAna, staleRules, staleDue, RevisionPolicies{})
	freshRules := hourlyRules()
	freshDue := h.now().Add(-5 * time.Minute)
	fresh := h.seedSchedule(t, testOwnerAna, freshRules, freshDue, RevisionPolicies{})
	h.mustStart(t)
	waitFor(t, "both dues settled", waitBudget, func() bool {
		return len(h.store.firedOccurrences()) == 2 && len(h.fake.dispatchedTurns()) == 1 &&
			len(h.store.skipMarks()) == 1
	})
	skipped := h.skipDues()
	if reason, ok := skipped[staleDue]; !ok || reason != SkipUsefulness {
		t.Fatalf("the stale due %v was skipped as %v (found=%v), want the usefulness reason",
			staleDue, reason, ok)
	}
	turns := h.fake.dispatchedTurns()
	if len(turns) != 1 || turns[0].Due != freshDue || turns[0].ScheduleID != fresh.ID {
		t.Fatalf("dispatched turns = %v, want exactly the fresh schedule's due %v", turns, freshDue)
	}
	staleGot := h.getSchedule(t, stale.ID)
	if staleGot.FiredCount != 0 || staleGot.SkippedCount != 1 {
		t.Fatalf("stale counts fired=%d skipped=%d, want the stale occurrence skipped",
			staleGot.FiredCount, staleGot.SkippedCount)
	}
	if !staleGot.NextDue.Equal(h.expectedAfter(t, staleRules, staleDue)) {
		t.Fatalf("stale next due = %v, want the derivation %v", staleGot.NextDue,
			h.expectedAfter(t, staleRules, staleDue))
	}
	if freshGot := h.getSchedule(t, fresh.ID); freshGot.FiredCount != 1 {
		t.Fatalf("fresh fired count = %d, want 1", freshGot.FiredCount)
	}
}

// TestOverlapPolicies proves each overlap policy's decision on a fresh due:
// skip refuses to overlap, queue-one dispatches under the owner's key, allow
// dispatches alongside without consulting the probe, and the empty policy
// resolves to the documented default.
func TestOverlapPolicies(t *testing.T) {
	cases := []struct {
		name         string
		policy       OverlapPolicy
		active       bool
		wantDispatch bool
		wantProbes   int
	}{
		{name: "skip-active", policy: OverlapSkip, active: true,
			wantDispatch: false, wantProbes: 1},
		{name: "default-active", policy: "", active: true,
			wantDispatch: false, wantProbes: 1},
		{name: "unknown-active", policy: OverlapPolicy("bogus-overlap"), active: true,
			wantDispatch: false, wantProbes: 1},
		{name: "queue-one-active", policy: OverlapQueueOne, active: true,
			wantDispatch: true, wantProbes: 1},
		{name: "allow-active", policy: OverlapAllow, active: true,
			wantDispatch: true, wantProbes: 0},
		{name: "skip-idle", policy: OverlapSkip, active: false,
			wantDispatch: true, wantProbes: 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := &fakeDispatcher{}
			h := buildService(t, harnessParts{dispatcher: fake})
			fake.active.Store(c.active)
			due := h.now().Add(-time.Minute)
			schedule := h.seedSchedule(t, testOwnerAna, hourlyRules(), due,
				RevisionPolicies{Overlap: c.policy})
			h.mustStart(t)
			waitFor(t, "the occurrence settled", waitBudget, func() bool {
				return len(h.store.firedOccurrences()) == 1 &&
					(h.store.markedDispatches() == 1 || len(h.store.skipMarks()) == 1)
			})
			if got := fake.probeCount(); got != c.wantProbes {
				t.Fatalf("active-turn probes = %d, want %d", got, c.wantProbes)
			}
			got := h.getSchedule(t, schedule.ID)
			turns := h.turnsFor(schedule.ID)
			if c.wantDispatch {
				if got.FiredCount != 1 || got.SkippedCount != 0 {
					t.Fatalf("counts fired=%d skipped=%d, want one dispatch",
						got.FiredCount, got.SkippedCount)
				}
				if states := h.occurrenceStates(t, schedule.ID); states[OccurrenceDispatched] != 1 {
					t.Fatalf("occurrence states = %v, want one dispatched", states)
				}
				if len(turns) != 1 {
					t.Fatalf("dispatched turns = %d, want one", len(turns))
				}
				if c.policy == OverlapAllow {
					if turns[0].ConcurrencyKey != ConcurrencyKey("") {
						t.Fatalf("allow policy dispatched under key %q, want it empty",
							turns[0].ConcurrencyKey)
					}
				} else if turns[0].ConcurrencyKey != OwnerConcurrencyKey(testOwnerAna) {
					t.Fatalf("dispatch key = %q, want the owner key %q", turns[0].ConcurrencyKey,
						OwnerConcurrencyKey(testOwnerAna))
				}
			} else {
				if got.FiredCount != 0 || got.SkippedCount != 1 {
					t.Fatalf("counts fired=%d skipped=%d, want the occurrence skipped",
						got.FiredCount, got.SkippedCount)
				}
				if states := h.occurrenceStates(t, schedule.ID); states[OccurrenceSkipped] != 1 {
					t.Fatalf("occurrence states = %v, want one skipped", states)
				}
				if len(turns) != 0 {
					t.Fatalf("skipped occurrence dispatched %d turns, want none", len(turns))
				}
				marks := h.store.skipMarks()
				if len(marks) != 1 || marks[0].reason != SkipOverlap {
					t.Fatalf("skip marks = %v, want one overlap skip", marks)
				}
			}
		})
	}
}

// TestActiveTurnFailureLeavesOccurrenceRecorded proves an unavailable probe is
// never a silent no: the occurrence stays recorded with no skip and no
// dispatch, and once the probe heals, the recovery pass finishes the handoff
// without probing again.
func TestActiveTurnFailureLeavesOccurrenceRecorded(t *testing.T) {
	h := buildService(t, harnessParts{})
	due := h.now().Add(-time.Minute)
	schedule := h.seedSchedule(t, testOwnerAna, hourlyRules(), due, RevisionPolicies{})
	h.fake.failProbes(probeFailure())
	h.mustStart(t)
	waitFor(t, "the occurrence claimed", waitBudget, func() bool {
		return len(h.store.firedOccurrences()) == 1
	})
	// Many firing passes later the occurrence is exactly where the failed
	// probe left it: recorded, unskipped, undispatched.
	time.Sleep(100 * time.Millisecond)
	if states := h.occurrenceStates(t, schedule.ID); states[OccurrenceRecorded] != 1 {
		t.Fatalf("occurrence states after probe failures = %v, want it still recorded", states)
	}
	if turns := h.fake.dispatchedTurns(); len(turns) != 0 {
		t.Fatalf("a failed probe dispatched %d turns, want none", len(turns))
	}
	if marks := h.store.skipMarks(); len(marks) != 0 {
		t.Fatalf("a failed probe skipped %d occurrences, want none", len(marks))
	}
	if got := h.fake.probeCount(); got != 1 {
		t.Fatalf("probe count = %d, want the single failed probe", got)
	}
	if !contains(h.log.String(), eventActiveTurnFailed) {
		t.Fatal("the probe failure was not logged")
	}
	// The probe heals; after the grace the recovery pass re-dispatches the
	// recorded occurrence without consulting the probe again.
	h.fake.acceptProbes()
	h.clock.Advance(60 * time.Millisecond)
	waitFor(t, "the recovery pass finished the handoff", waitBudget, func() bool {
		return h.store.markedDispatches() == 1
	})
	if got := h.fake.probeCount(); got != 1 {
		t.Fatalf("probe count after recovery = %d, want the recovery to add none", got)
	}
	if states := h.occurrenceStates(t, schedule.ID); states[OccurrenceDispatched] != 1 {
		t.Fatalf("occurrence states after recovery = %v, want one dispatched", states)
	}
	if got := h.getSchedule(t, schedule.ID).FiredCount; got != 1 {
		t.Fatalf("fired count after recovery = %d, want 1", got)
	}
}

// TestCompletionCompletesOneShotSchedule proves the completing write after a
// successful last firing: the one-shot rule runs once, and the schedule ends
// completed with no future due.
func TestCompletionCompletesOneShotSchedule(t *testing.T) {
	h := buildService(t, harnessParts{})
	due := h.now().Add(-time.Minute)
	schedule := h.seedSchedule(t, testOwnerAna, oneShotRules(localAt(due)), due,
		RevisionPolicies{})
	h.mustStart(t)
	waitFor(t, "the one-shot completed", waitBudget, func() bool {
		return h.getSchedule(t, schedule.ID).State == ScheduleCompleted
	})
	got := h.getSchedule(t, schedule.ID)
	if got.FiredCount != 1 {
		t.Fatalf("fired count = %d, want the single one-shot firing", got.FiredCount)
	}
	if !got.NextDue.IsZero() {
		t.Fatalf("completed next due = %v, want the zero instant", got.NextDue)
	}
	if turns := h.turnsFor(schedule.ID); len(turns) != 1 || turns[0].Due != due {
		t.Fatalf("one-shot dispatches = %v, want exactly the rule's instant %v", turns, due)
	}
	if states := h.occurrenceStates(t, schedule.ID); states[OccurrenceDispatched] != 1 {
		t.Fatalf("occurrence states = %v, want one dispatched", states)
	}
}

// TestCompletionSkipsPendingOccurrencesOnFailingDispatch proves the
// completing write's sweep: when the last firing's dispatch fails, the
// occurrence stays recorded and the completing write ends the schedule with
// the recorded occurrence skipped by the store's completing sweep.
func TestCompletionSkipsPendingOccurrencesOnFailingDispatch(t *testing.T) {
	h := buildService(t, harnessParts{})
	due := h.now().Add(-time.Minute)
	schedule := h.seedSchedule(t, testOwnerAna, oneShotRules(localAt(due)), due,
		RevisionPolicies{})
	h.fake.refuseDispatches()
	h.mustStart(t)
	waitFor(t, "the one-shot completed despite the refusal", waitBudget, func() bool {
		return h.getSchedule(t, schedule.ID).State == ScheduleCompleted
	})
	got := h.getSchedule(t, schedule.ID)
	if got.FiredCount != 0 || got.SkippedCount != 1 {
		t.Fatalf("counts fired=%d skipped=%d, want the pending occurrence skipped by the sweep",
			got.FiredCount, got.SkippedCount)
	}
	if states := h.occurrenceStates(t, schedule.ID); states[OccurrenceSkipped] != 1 ||
		states[OccurrenceRecorded] != 0 {
		t.Fatalf("occurrence states = %v, want the recorded occurrence swept to skipped", states)
	}
	if marked := h.store.markedDispatches(); marked != 0 {
		t.Fatalf("dispatch confirmations = %d, want none behind the refusing dispatcher", marked)
	}
	if turns := h.turnsFor(schedule.ID); len(turns) != 1 {
		t.Fatalf("dispatch attempts = %d, want exactly the refused one", len(turns))
	}
}

// TestZeroNextDueRepairCompletes proves the honest repair: an active
// schedule whose stored due is the zero instant is completed by the next
// pass, without firing an occurrence with no due instant.
func TestZeroNextDueRepairCompletes(t *testing.T) {
	h := buildService(t, harnessParts{})
	schedule := h.seedSchedule(t, testOwnerAna, hourlyRules(), time.Time{}, RevisionPolicies{})
	h.mustStart(t)
	waitFor(t, "the stranded schedule completed", waitBudget, func() bool {
		return h.getSchedule(t, schedule.ID).State == ScheduleCompleted
	})
	if fired := len(h.store.firedOccurrences()); fired != 0 {
		t.Fatalf("the repair fired %d occurrences, want none", fired)
	}
	if turns := h.fake.dispatchedTurns(); len(turns) != 0 {
		t.Fatalf("the repair dispatched %d turns, want none", len(turns))
	}
	if states := h.occurrenceStates(t, schedule.ID); len(states) != 0 {
		t.Fatalf("occurrence states after the repair = %v, want none", states)
	}
}

// TestDuplicateDueDefersToTheOtherServer proves the uniqueness guard: a due
// instant another server already recorded is left entirely to it, with no
// second occurrence, no dispatch and no advance.
func TestDuplicateDueDefersToTheOtherServer(t *testing.T) {
	h := buildService(t, harnessParts{})
	due := h.now().Add(-time.Minute)
	schedule := h.seedSchedule(t, testOwnerAna, hourlyRules(), due, RevisionPolicies{})
	h.seedRecorded(t, schedule, due, h.now())
	h.mustStart(t)
	time.Sleep(100 * time.Millisecond)
	if fired := len(h.store.firedOccurrences()); fired != 0 {
		t.Fatalf("the pass claimed %d occurrences, want the duplicate left to its owner", fired)
	}
	if turns := h.fake.dispatchedTurns(); len(turns) != 0 {
		t.Fatalf("the duplicate dispatched %d turns, want none", len(turns))
	}
	if got := h.getSchedule(t, schedule.ID).NextDue; !got.Equal(due) {
		t.Fatalf("stored due = %v, want it untouched at %v", got, due)
	}
	if states := h.occurrenceStates(t, schedule.ID); states[OccurrenceRecorded] != 1 {
		t.Fatalf("occurrence states = %v, want the other server's single record", states)
	}
	if !contains(h.log.String(), eventFireTransactionFailed) {
		t.Fatal("the deferred duplicate was not logged")
	}
}

// TestExpectedDueMismatchDefers proves the optimistic fence: a stale due the
// store no longer holds makes the firing transaction answer false, and the
// service leaves the schedule to the server that moved it.
func TestExpectedDueMismatchDefers(t *testing.T) {
	h := buildService(t, harnessParts{})
	due := h.now().Add(-time.Minute)
	schedule := h.seedSchedule(t, testOwnerAna, hourlyRules(), due, RevisionPolicies{})
	// Another server fires first and moves the stored due out of the
	// collector's hands.
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("mint occurrence identifier: %v", err)
	}
	moved := Occurrence{
		ID:             OccurrenceID(id),
		ScheduleID:     schedule.ID,
		RevisionNumber: 1,
		Due:            due.Add(5 * time.Minute),
		State:          OccurrenceRecorded,
		CreatedAt:      h.now(),
	}
	fired, err := h.mem.Fire(context.Background(), FireRequest{
		ScheduleID:      schedule.ID,
		ExpectedNextDue: due,
		Occurrence:      moved,
		NewNextDue:      due.Add(time.Hour),
	})
	if err != nil || !fired {
		t.Fatalf("move the stored due: fired=%v err=%v", fired, err)
	}
	// The stale copy the collector would hold defers entirely.
	h.service.fireSchedule(context.Background(), schedule, h.now())
	if fired := len(h.store.firedOccurrences()); fired != 0 {
		t.Fatalf("the stale pass claimed %d occurrences, want none", fired)
	}
	if turns := h.fake.dispatchedTurns(); len(turns) != 0 {
		t.Fatalf("the stale pass dispatched %d turns, want none", len(turns))
	}
	if states := h.occurrenceStates(t, schedule.ID); states[OccurrenceRecorded] != 1 {
		t.Fatalf("occurrence states = %v, want only the moving server's record", states)
	}
	if got := h.getSchedule(t, schedule.ID).NextDue; !got.Equal(due.Add(time.Hour)) {
		t.Fatalf("stored due = %v, want the moving server's advance %v", got, due.Add(time.Hour))
	}
}
