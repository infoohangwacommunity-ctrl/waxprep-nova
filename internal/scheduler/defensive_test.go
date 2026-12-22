// The defensive tests prove the failure branches the loop must survive
// without withdrawing honesty: a stored revision this build cannot interpret
// is a rules failure — logged, left due and never a store failure — while
// every vanished record answers the not-found sentinel quietly, and the
// store's own refusals withdraw readiness without losing the handoffs.

package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestRulesFailureIsNotAStoreFailure proves a stored revision whose rules
// this build cannot calculate is logged as a rules failure on both paths —
// the fresh-due firing chain and the overdue missed walk — and never
// withdraws readiness or moves the schedule.
func TestRulesFailureIsNotAStoreFailure(t *testing.T) {
	h := buildService(t, harnessParts{})
	h.service.storeHealthy.Store(true)
	freshDue := h.now().Add(-time.Minute)
	fresh := h.seedSchedule(t, testOwnerAna, invalidZoneRules(), freshDue, RevisionPolicies{})
	overdue := h.now().Add(-35 * time.Minute)
	stranded := h.seedSchedule(t, testOwnerBen, invalidZoneRules(), overdue, RevisionPolicies{})

	h.service.fireTick(context.Background())
	if fired := len(h.store.firedOccurrences()); fired != 0 {
		t.Fatalf("a rules failure claimed %d occurrences, want none", fired)
	}
	if turns := h.fake.dispatchedTurns(); len(turns) != 0 {
		t.Fatalf("a rules failure dispatched %d turns, want none", len(turns))
	}
	if !h.service.storeHealthy.Load() {
		t.Fatal("a rules failure must not withdraw readiness")
	}
	if !contains(h.log.String(), eventRulesFailed) {
		t.Fatal("the rules failure was not logged")
	}
	if got := h.getSchedule(t, fresh.ID).NextDue; !got.Equal(freshDue) {
		t.Fatalf("the fresh schedule's due moved to %v, want it left due", got)
	}
	if got := h.getSchedule(t, stranded.ID).NextDue; !got.Equal(overdue) {
		t.Fatalf("the stranded schedule's due moved to %v, want it left due", got)
	}
	// The next pass retries the same schedules and answers the same way.
	h.service.fireTick(context.Background())
	if fired := len(h.store.firedOccurrences()); fired != 0 {
		t.Fatalf("the retried rules failure claimed %d occurrences, want none", fired)
	}
}

// TestDefensiveNotFoundBranches proves the quiet not-found branches directly:
// a schedule whose revision vanished, marks on occurrences that no longer
// exist and a completion for a deleted schedule all answer the sentinel
// without panicking, without store failures and without new handoffs.
func TestDefensiveNotFoundBranches(t *testing.T) {
	h := buildService(t, harnessParts{})
	h.service.storeHealthy.Store(true)
	fresh, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("mint identifier: %v", err)
	}
	missing := Schedule{ID: ScheduleID(fresh), Owner: testOwnerAna, State: ScheduleActive,
		RevisionNumber: 1, NextDue: h.now().Add(-time.Minute)}

	// A due schedule whose revision was deleted between the collection and
	// the read.
	h.service.fireSchedule(context.Background(), missing, h.now())
	if fired := len(h.store.firedOccurrences()); fired != 0 {
		t.Fatalf("the vanished revision claimed %d occurrences, want none", fired)
	}

	// Marks on occurrences that no longer exist.
	h.service.skipOccurrence(context.Background(), OccurrenceID(fresh), SkipDowntime)
	occurrence, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("mint identifier: %v", err)
	}
	h.service.dispatchTurn(context.Background(), missing, Revision{}, Occurrence{
		ID: OccurrenceID(occurrence), ScheduleID: missing.ID,
	}, h.now(), OwnerConcurrencyKey(testOwnerAna))
	attempts := h.fake.dispatchedTurns()
	if len(attempts) != 1 || attempts[0].OccurrenceID != OccurrenceID(occurrence) {
		t.Fatalf("the dispatch attempts = %v, want the one unconfirmable turn", attempts)
	}
	h.service.completeSchedule(context.Background(), missing)

	// Recovery of a handoff whose schedule or revision vanished.
	if h.service.recoverOccurrence(context.Background(), Occurrence{
		ID: OccurrenceID(fresh), ScheduleID: missing.ID, RevisionNumber: 1,
	}, h.now()) {
		t.Fatal("recovering a vanished schedule must report no progress")
	}
	schedule := h.seedSchedule(t, testOwnerAna, hourlyRules(), h.now().Add(time.Hour),
		RevisionPolicies{})
	if h.service.recoverOccurrence(context.Background(), Occurrence{
		ID: OccurrenceID(occurrence), ScheduleID: schedule.ID, RevisionNumber: 99,
	}, h.now()) {
		t.Fatal("recovering a vanished revision must report no progress")
	}
	if turns := h.fake.dispatchedTurns(); len(turns) != 1 {
		t.Fatalf("the vanished recovery drew %d attempts, want the one direct dispatch", len(turns))
	}
	if !h.service.storeHealthy.Load() {
		t.Fatal("a not-found answer must never withdraw readiness")
	}
	if h.store.markedDispatches() != 0 {
		t.Fatal("no not-found branch may confirm a dispatch")
	}
}

// TestStoreRefusalsWithdrawReadinessAndKeepHandoffs proves each store refusal
// withdraws readiness, logs under its stable event and leaves the handoff
// recoverable: the firing transaction, the skip mark, the dispatch
// confirmation and the completing write each heal on the next pass.
func TestStoreRefusalsWithdrawReadinessAndKeepHandoffs(t *testing.T) {
	h := buildService(t, harnessParts{})
	h.service.storeHealthy.Store(true)

	// The firing transaction's refusal.
	due := h.now().Add(-time.Minute)
	h.seedSchedule(t, testOwnerAna, hourlyRules(), due, RevisionPolicies{})
	h.store.failFire.Store(true)
	h.service.fireTick(context.Background())
	if h.service.storeHealthy.Load() {
		t.Fatal("the refused firing transaction must withdraw readiness")
	}
	if !contains(h.log.String(), eventFireTransactionFailed) {
		t.Fatal("the refused firing transaction was not logged")
	}
	h.store.failFire.Store(false)
	h.service.fireTick(context.Background())
	if !h.service.storeHealthy.Load() {
		t.Fatal("a passing pass must restore readiness")
	}
	if fired := len(h.store.firedOccurrences()); fired != 1 {
		t.Fatalf("the healed pass claimed %d occurrences, want the due one", fired)
	}

	// The skip mark's refusal: the occurrence stays recorded for recovery.
	skipSchedule := h.seedSchedule(t, testOwnerBen, hourlyRules(), h.now().Add(time.Hour),
		RevisionPolicies{})
	skipTarget := h.seedRecorded(t, skipSchedule, h.now().Add(-30*time.Minute), h.now())
	h.store.failSkip.Store(true)
	h.service.skipOccurrence(context.Background(), skipTarget.ID, SkipDowntime)
	if h.service.storeHealthy.Load() {
		t.Fatal("the refused skip mark must withdraw readiness")
	}
	if !contains(h.log.String(), eventOccurrenceMarkFailed) {
		t.Fatal("the refused skip mark was not logged")
	}
	if states := h.occurrenceStates(t, skipSchedule.ID); states[OccurrenceRecorded] != 1 {
		t.Fatalf("occurrence states behind the refused skip = %v, want it recorded", states)
	}
	h.store.failSkip.Store(false)
	h.service.skipOccurrence(context.Background(), skipTarget.ID, SkipDowntime)
	if marks := h.store.skipMarks(); len(marks) != 1 || marks[0].reason != SkipDowntime {
		t.Fatalf("skip marks after healing = %v, want the single downtime skip", marks)
	}

	// The dispatch confirmation's refusal: the handoff stands, the mark
	// waits for recovery.
	confirmation := h.seedSchedule(t, testOwnerBen, hourlyRules(), h.now().Add(-time.Minute),
		RevisionPolicies{})
	claimed := h.seedRecorded(t, confirmation, h.now().Add(-time.Minute), h.now())
	revision, err := h.mem.GetRevision(context.Background(), confirmation.ID, 1)
	if err != nil {
		t.Fatalf("read revision: %v", err)
	}
	h.store.failMark.Store(true)
	h.service.dispatchTurn(context.Background(), confirmation, revision, claimed,
		h.now(), OwnerConcurrencyKey(testOwnerBen))
	if h.service.storeHealthy.Load() {
		t.Fatal("the refused dispatch confirmation must withdraw readiness")
	}
	if states := h.occurrenceStates(t, confirmation.ID); states[OccurrenceRecorded] != 1 {
		t.Fatalf("occurrence states behind the refused confirmation = %v, want it recorded", states)
	}
	baseline := h.store.markedDispatches()
	h.store.failMark.Store(false)
	h.service.dispatchTurn(context.Background(), confirmation, revision, claimed,
		h.now(), OwnerConcurrencyKey(testOwnerBen))
	if marked := h.store.markedDispatches() - baseline; marked != 1 {
		t.Fatalf("dispatch confirmations after healing = %d, want the repeated one", marked)
	}
	if states := h.occurrenceStates(t, confirmation.ID); states[OccurrenceDispatched] != 1 {
		t.Fatalf("occurrence states after the healed confirmation = %v, want it dispatched", states)
	}

	// The completing write's refusal: the schedule stays active with a zero
	// due until the next pass's honest repair.
	lastDue := h.now().Add(-time.Minute)
	ending := h.seedSchedule(t, testOwnerAna, oneShotRules(localAt(lastDue)), lastDue,
		RevisionPolicies{})
	h.store.failComplete.Store(true)
	h.service.fireTick(context.Background())
	if h.service.storeHealthy.Load() {
		t.Fatal("the refused completing write must withdraw readiness")
	}
	if got := h.getSchedule(t, ending.ID).State; got != ScheduleActive {
		t.Fatalf("state behind the refused completion = %q, want it still active", got)
	}
	if got := h.getSchedule(t, ending.ID).NextDue; !got.IsZero() {
		t.Fatalf("next due behind the refused completion = %v, want the zero instant", got)
	}
	h.store.failComplete.Store(false)
	h.service.fireTick(context.Background())
	if got := h.getSchedule(t, ending.ID).State; got != ScheduleCompleted {
		t.Fatalf("state after the completing repair = %q, want completed", got)
	}
}
