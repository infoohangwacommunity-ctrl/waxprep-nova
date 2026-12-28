// The self-service schedule tests prove the validation the three proposal
// operations share, the caps that bound one owner, the immutable revision
// changes, the lifecycle transitions and the housekeeping passes — all on the
// frozen clock, so every derived instant the service stores is checked against
// the grammar's own answer.

package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

// emptyInstruction is the zero instruction a model defect would leave.
func emptyInstruction() provenance.ModelInterpretation {
	return provenance.ModelInterpretation{}
}

// invalidZoneRules carries a zone name that cannot resolve.
func invalidZoneRules() RuleSet {
	rules := hourlyRules()
	rules.Zone = "No/Such-Zone"
	return rules
}

// impossibleDateRules anchors a one-shot on the thirtieth of February, a
// calendar moment that can never exist.
func impossibleDateRules() RuleSet {
	return oneShotRules(LocalDateTime{
		Date:  LocalDate{Year: 2025, Month: time.February, Day: 30},
		Clock: LocalClock{Hour: 9},
	})
}

// oneShotWithSelectors breaks the grammar's structure rule: a one-shot has no
// period for selectors to narrow.
func oneShotWithSelectors() RuleSet {
	rules := oneShotRules(pastAnchor)
	rules.Rules[0].Selectors.Hours = []int{9}
	return rules
}

// exhaustedRules ran out long before the frozen clock: a single firing in the
// far past.
func exhaustedRules() RuleSet {
	rules := stepRules(Step{Count: 1, Unit: UnitHours}, pastAnchor)
	rules.Rules[0].Count = 1
	return rules
}

// untilledRules carries an until bound the clock has long passed.
func untilledRules() RuleSet {
	rules := hourlyRules()
	rules.Rules[0].Until = LocalDate{Year: 2024, Month: time.June, Day: 1}
	return rules
}

// tightGapRules fires two rules whose occurrences alternate every thirty
// minutes, closer than the settings' minimum gap.
func tightGapRules() RuleSet {
	late := pastAnchor
	late.Clock.Minute = 30
	return RuleSet{Zone: testZoneUTC, Rules: []Rule{
		{Start: pastAnchor, Step: Step{Count: 1, Unit: UnitHours}},
		{Start: late, Step: Step{Count: 1, Unit: UnitHours}},
	}}
}

// overCapRules carries more rules than the settings' per-revision cap.
func overCapRules() RuleSet {
	var rules []Rule
	for hour := 9; hour < 14; hour++ {
		start := pastAnchor
		start.Clock.Hour = hour
		rules = append(rules, Rule{Start: start, Step: Step{Count: 1, Unit: UnitHours}})
	}
	return RuleSet{Zone: testZoneUTC, Rules: rules}
}

// TestPreviewAnswersNextRunsAndWritesNothing proves the read-only preview:
// the upcoming times ascend, the next due is the first of them, and nothing
// reaches the store.
func TestPreviewAnswersNextRunsAndWritesNothing(t *testing.T) {
	h := buildService(t, harnessParts{})
	rules := hourlyRules()
	request := CreateRequest{Owner: testOwnerAna, Rules: rules, Instruction: testInstruction}
	result, err := h.service.Preview(context.Background(), request)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	want := h.expectedPreview(t, rules, h.now())
	if len(result.Times) != len(want) {
		t.Fatalf("preview length = %d, want %d", len(result.Times), len(want))
	}
	for i := range want {
		if !result.Times[i].Equal(want[i]) {
			t.Fatalf("preview time %d = %v, want %v", i, result.Times[i], want[i])
		}
		if i > 0 && !result.Times[i].After(result.Times[i-1]) {
			t.Fatalf("preview times must ascend: %v after %v", result.Times[i], result.Times[i-1])
		}
		if !result.Times[i].After(h.now()) {
			t.Fatalf("preview time %v must lie in the future", result.Times[i])
		}
	}
	if !result.NextDue.Equal(want[0]) {
		t.Fatalf("preview next due = %v, want the first time %v", result.NextDue, want[0])
	}
	// The preview writes nothing: the owner holds no schedule afterwards.
	for sample := 0; sample < 2; sample++ {
		count, err := h.mem.CountActiveByOwner(context.Background(), testOwnerAna)
		if err != nil {
			t.Fatalf("count active schedules: %v", err)
		}
		if count != 0 {
			t.Fatalf("preview wrote %d schedules, want none", count)
		}
	}
}

// TestPreviewValidationFaults proves every proposal fault Preview and Create
// share, under its stable code, with the checks ordered as documented: the
// instruction before the rule cap, the rule cap before the grammar, the
// grammar before the future-run and gap checks. Nothing is stored.
func TestPreviewValidationFaults(t *testing.T) {
	h := buildService(t, harnessParts{})
	cases := []struct {
		name        string
		rules       RuleSet
		instruction provenance.ModelInterpretation
		want        string
	}{
		{name: "empty-instruction", rules: hourlyRules(), want: codeInstructionEmpty},
		{name: "instruction-before-rule-cap", rules: overCapRules(),
			want: codeInstructionEmpty},
		{name: "rule-cap", rules: overCapRules(), instruction: testInstruction,
			want: codeLimitRules},
		{name: "unknown-zone", rules: invalidZoneRules(), instruction: testInstruction,
			want: grammarZoneFault},
		{name: "impossible-date", rules: impossibleDateRules(), instruction: testInstruction,
			want: grammarRuleFault},
		{name: "one-shot-with-selectors", rules: oneShotWithSelectors(),
			instruction: testInstruction, want: grammarRuleFault},
		{name: "no-future-until", rules: untilledRules(), instruction: testInstruction,
			want: codeNoFutureRuns},
		{name: "no-future-exhausted", rules: exhaustedRules(), instruction: testInstruction,
			want: codeNoFutureRuns},
		{name: "minimum-gap", rules: tightGapRules(), instruction: testInstruction,
			want: codeLimitGap},
	}
	for _, c := range cases {
		request := CreateRequest{Owner: testOwnerAna, Rules: c.rules, Instruction: c.instruction}
		_, previewErr := h.service.Preview(context.Background(), request)
		faultCodeOf(t, previewErr, c.want)
		_, createErr := h.service.Create(context.Background(), request)
		faultCodeOf(t, createErr, c.want)
	}
	count, err := h.mem.CountActiveByOwner(context.Background(), testOwnerAna)
	if err != nil {
		t.Fatalf("count active schedules: %v", err)
	}
	if count != 0 {
		t.Fatalf("refused proposals stored %d schedules, want none", count)
	}
}

// TestCreateStoresActiveSchedule proves the committed proposal: an active
// schedule with revision one, the derived next due, and the resolved default
// policies a zero request selected.
func TestCreateStoresActiveSchedule(t *testing.T) {
	h := buildService(t, harnessParts{})
	rules := hourlyRules()
	created, err := h.service.Create(context.Background(), CreateRequest{
		Owner:            testOwnerAna,
		Rules:            rules,
		Instruction:      testInstruction,
		MissedPolicy:     MissedRunOnceLate,
		OverlapPolicy:    OverlapQueueOne,
		UsefulnessWindow: 45 * time.Minute,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.ScheduleID.IsZero() {
		t.Fatal("created schedule identifier is zero")
	}
	if created.RevisionNumber != 1 {
		t.Fatalf("created revision number = %d, want 1", created.RevisionNumber)
	}
	wantPreview := h.expectedPreview(t, rules, h.now())
	if len(created.Preview) != len(wantPreview) {
		t.Fatalf("created preview length = %d, want %d", len(created.Preview), len(wantPreview))
	}
	for i := range wantPreview {
		if !created.Preview[i].Equal(wantPreview[i]) {
			t.Fatalf("created preview time %d = %v, want %v", i, created.Preview[i], wantPreview[i])
		}
	}
	schedule := h.getSchedule(t, created.ScheduleID)
	if schedule.State != ScheduleActive {
		t.Fatalf("created state = %q, want active", schedule.State)
	}
	if schedule.Owner != testOwnerAna {
		t.Fatalf("created owner = %q, want %q", schedule.Owner, testOwnerAna)
	}
	if !schedule.NextDue.Equal(wantPreview[0]) {
		t.Fatalf("created next due = %v, want %v", schedule.NextDue, wantPreview[0])
	}
	if !schedule.CreatedAt.Equal(h.now()) || !schedule.UpdatedAt.Equal(h.now()) {
		t.Fatalf("created timestamps %v/%v, want the frozen clock %v",
			schedule.CreatedAt, schedule.UpdatedAt, h.now())
	}
	revision, err := h.mem.GetRevision(context.Background(), created.ScheduleID, 1)
	if err != nil {
		t.Fatalf("read first revision: %v", err)
	}
	if revision.MissedPolicy != MissedRunOnceLate || revision.OverlapPolicy != OverlapQueueOne {
		t.Fatalf("stored policies %q/%q, want the request's", revision.MissedPolicy, revision.OverlapPolicy)
	}
	if revision.UsefulnessWindow != 45*time.Minute {
		t.Fatalf("stored window = %v, want the request's", revision.UsefulnessWindow)
	}
	if revision.Instruction.Bytes() != testInstruction.Bytes() {
		t.Fatalf("stored instruction size = %d, want %d",
			revision.Instruction.Bytes(), testInstruction.Bytes())
	}
	storedPreview := h.expectedPreview(t, revision.Rules, h.now())
	if len(storedPreview) != len(wantPreview) {
		t.Fatalf("stored rules derive %d runs, want %d", len(storedPreview), len(wantPreview))
	}

	// A second create with zero policies resolves the documented defaults.
	defaulted, err := h.service.Create(context.Background(), CreateRequest{
		Owner:       testOwnerAna,
		Rules:       dailyNineRules(),
		Instruction: testInstruction,
	})
	if err != nil {
		t.Fatalf("create with defaults: %v", err)
	}
	defaultRevision, err := h.mem.GetRevision(context.Background(), defaulted.ScheduleID, 1)
	if err != nil {
		t.Fatalf("read defaulted revision: %v", err)
	}
	if defaultRevision.MissedPolicy != MissedRunOnceLate {
		t.Fatalf("default missed policy = %q, want run-once-late", defaultRevision.MissedPolicy)
	}
	if defaultRevision.OverlapPolicy != OverlapSkip {
		t.Fatalf("default overlap policy = %q, want skip", defaultRevision.OverlapPolicy)
	}
	if defaultRevision.UsefulnessWindow != testSettings().UsefulnessWindowDefault {
		t.Fatalf("default window = %v, want the settings' default",
			defaultRevision.UsefulnessWindow)
	}
}

// TestCreateOwnerScheduleCap proves the per-owner cap: the fourth active
// schedule is refused under the stable code, a refused owner stores nothing,
// and ending one schedule frees the cap again — while a proposal that is
// invalid is judged before the cap.
func TestCreateOwnerScheduleCap(t *testing.T) {
	h := buildService(t, harnessParts{})
	for i := 0; i < 3; i++ {
		if _, err := h.service.Create(context.Background(), CreateRequest{
			Owner:       testOwnerAna,
			Rules:       hourlyRules(),
			Instruction: testInstruction,
		}); err != nil {
			t.Fatalf("create %d under the cap: %v", i+1, err)
		}
	}
	_, err := h.service.Create(context.Background(), CreateRequest{
		Owner:       testOwnerAna,
		Rules:       hourlyRules(),
		Instruction: testInstruction,
	})
	faultCodeOf(t, err, codeLimitOwnerSchedules)
	count, err := h.mem.CountActiveByOwner(context.Background(), testOwnerAna)
	if err != nil {
		t.Fatalf("count active schedules: %v", err)
	}
	if count != 3 {
		t.Fatalf("active schedules after the refusal = %d, want 3", count)
	}
	// Validation is judged before the cap: an invalid proposal names its own
	// fault even for a capped owner.
	_, err = h.service.Create(context.Background(), CreateRequest{
		Owner:       testOwnerAna,
		Rules:       hourlyRules(),
		Instruction: emptyInstruction(),
	})
	faultCodeOf(t, err, codeInstructionEmpty)
	// Ending one schedule frees the cap.
	listed, listErr := h.service.List(context.Background(), testOwnerAna)
	if listErr != nil {
		t.Fatalf("list schedules: %v", listErr)
	}
	if len(listed) != 3 {
		t.Fatalf("listed schedules = %d, want 3", len(listed))
	}
	if err := h.service.Cancel(context.Background(), listed[0].ID, testOwnerAna); err != nil {
		t.Fatalf("cancel one schedule: %v", err)
	}
	if _, err := h.service.Create(context.Background(), CreateRequest{
		Owner:       testOwnerAna,
		Rules:       hourlyRules(),
		Instruction: testInstruction,
	}); err != nil {
		t.Fatalf("create after freeing the cap: %v", err)
	}
}

// TestListReturnsOwnersSchedules proves the listing is owner-scoped.
func TestListReturnsOwnersSchedules(t *testing.T) {
	h := buildService(t, harnessParts{})
	first, err := h.service.Create(context.Background(), CreateRequest{
		Owner: testOwnerAna, Rules: hourlyRules(), Instruction: testInstruction})
	if err != nil {
		t.Fatalf("create first: %v", err)
	}
	second, err := h.service.Create(context.Background(), CreateRequest{
		Owner: testOwnerBen, Rules: hourlyRules(), Instruction: testInstruction})
	if err != nil {
		t.Fatalf("create second: %v", err)
	}
	owned, err := h.service.List(context.Background(), testOwnerAna)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(owned) != 1 || owned[0].ID != first.ScheduleID {
		t.Fatalf("owner listing = %v, want exactly the owner's schedule", owned)
	}
	other, err := h.service.List(context.Background(), testOwnerBen)
	if err != nil {
		t.Fatalf("list other owner: %v", err)
	}
	if len(other) != 1 || other[0].ID != second.ScheduleID {
		t.Fatalf("other owner's listing = %v, want exactly their schedule", other)
	}
}

// TestChangeRulesAppendsRevision proves the immutable change: a new revision
// with the new rules and policies appears, the next due is recalculated, and
// the first revision stays exactly as it was.
func TestChangeRulesAppendsRevision(t *testing.T) {
	h := buildService(t, harnessParts{})
	created, err := h.service.Create(context.Background(), CreateRequest{
		Owner: testOwnerAna, Rules: hourlyRules(), Instruction: testInstruction})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	daily := dailyNineRules()
	policies := RevisionPolicies{
		Missed:           MissedSkip,
		Overlap:          OverlapQueueOne,
		UsefulnessWindow: 45 * time.Minute,
	}
	result, err := h.service.ChangeRules(context.Background(), created.ScheduleID, testOwnerAna,
		daily, sentinelInstruction, policies)
	if err != nil {
		t.Fatalf("change rules: %v", err)
	}
	wantNext := h.expectedAfter(t, daily, h.now())
	if !result.NextDue.Equal(wantNext) {
		t.Fatalf("change recalculated next due = %v, want %v", result.NextDue, wantNext)
	}
	if len(result.Times) == 0 || !result.Times[0].Equal(wantNext) {
		t.Fatalf("change preview %v must start at the next due", result.Times)
	}
	schedule := h.getSchedule(t, created.ScheduleID)
	if schedule.RevisionNumber != 2 {
		t.Fatalf("schedule revision number = %d, want 2", schedule.RevisionNumber)
	}
	if !schedule.NextDue.Equal(wantNext) {
		t.Fatalf("stored next due = %v, want %v", schedule.NextDue, wantNext)
	}
	changed, err := h.mem.GetRevision(context.Background(), created.ScheduleID, 2)
	if err != nil {
		t.Fatalf("read second revision: %v", err)
	}
	if changed.Number != 2 || changed.ScheduleID != created.ScheduleID {
		t.Fatalf("second revision identity %d/%v is wrong", changed.Number, changed.ScheduleID)
	}
	if changed.MissedPolicy != MissedSkip || changed.OverlapPolicy != OverlapQueueOne ||
		changed.UsefulnessWindow != 45*time.Minute {
		t.Fatalf("second revision policies = %q/%q/%v, want the request's",
			changed.MissedPolicy, changed.OverlapPolicy, changed.UsefulnessWindow)
	}
	if changed.Instruction.Bytes() != sentinelInstruction.Bytes() {
		t.Fatalf("second revision instruction size = %d, want %d",
			changed.Instruction.Bytes(), sentinelInstruction.Bytes())
	}
	// The first revision is immutable: it still derives the original runs.
	first, err := h.mem.GetRevision(context.Background(), created.ScheduleID, 1)
	if err != nil {
		t.Fatalf("read first revision: %v", err)
	}
	hourlyNext := h.expectedAfter(t, hourlyRules(), h.now())
	if got := h.expectedAfter(t, first.Rules, h.now()); !got.Equal(hourlyNext) {
		t.Fatalf("first revision now derives %v, want the original %v", got, hourlyNext)
	}
}

// TestChangeRulesFaults proves the change's guard order: a wrong owner and a
// missing schedule are indistinguishable, the change cap is judged before the
// grammar, and a refused change stores no revision.
func TestChangeRulesFaults(t *testing.T) {
	h := buildService(t, harnessParts{})
	created, err := h.service.Create(context.Background(), CreateRequest{
		Owner: testOwnerAna, Rules: hourlyRules(), Instruction: testInstruction})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// A wrong owner answers exactly like a missing schedule.
	_, wrong := h.service.ChangeRules(context.Background(), created.ScheduleID, testOwnerBen,
		dailyNineRules(), testInstruction, RevisionPolicies{})
	if !errors.Is(wrong, ErrNotFound) {
		t.Fatalf("wrong owner change = %v, want ErrNotFound", wrong)
	}
	fresh, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("mint identifier: %v", err)
	}
	_, absent := h.service.ChangeRules(context.Background(), ScheduleID(fresh), testOwnerAna,
		dailyNineRules(), testInstruction, RevisionPolicies{})
	if !errors.Is(absent, ErrNotFound) {
		t.Fatalf("change of an absent schedule = %v, want ErrNotFound", absent)
	}
	// An invalid change under an uncapped owner names its own fault and
	// stores nothing either.
	_, invalid := h.service.ChangeRules(context.Background(), created.ScheduleID, testOwnerAna,
		hourlyRules(), emptyInstruction(), RevisionPolicies{})
	faultCodeOf(t, invalid, codeInstructionEmpty)
	// Two changes succeed; the cap counts every revision in the rolling
	// day, so the third is refused — before the grammar judges the rules.
	for change := 1; change <= 2; change++ {
		if _, err := h.service.ChangeRules(context.Background(), created.ScheduleID,
			testOwnerAna, dailyNineRules(), testInstruction, RevisionPolicies{}); err != nil {
			t.Fatalf("change %d: %v", change, err)
		}
	}
	_, capped := h.service.ChangeRules(context.Background(), created.ScheduleID, testOwnerAna,
		dailyNineRules(), emptyInstruction(), RevisionPolicies{})
	faultCodeOf(t, capped, codeLimitOwnerChanges)
	if _, err := h.mem.GetRevision(context.Background(), created.ScheduleID, 4); !errors.Is(err, ErrNotFound) {
		t.Fatalf("refused change must store no revision 4, got %v", err)
	}
}

// TestPauseResumeRecalculate proves the pause gap is skipped: resuming
// derives the next due from the current clock, a schedule whose rules ran out
// stays paused, and the state guards refuse the impossible transitions.
func TestPauseResumeRecalculate(t *testing.T) {
	h := buildService(t, harnessParts{})
	ongoing, err := h.service.Create(context.Background(), CreateRequest{
		Owner: testOwnerAna, Rules: hourlyRules(), Instruction: testInstruction})
	if err != nil {
		t.Fatalf("create ongoing schedule: %v", err)
	}
	ending, err := h.service.Create(context.Background(), CreateRequest{
		Owner: testOwnerAna, Rules: boundedHourlyRules(), Instruction: testInstruction})
	if err != nil {
		t.Fatalf("create ending schedule: %v", err)
	}
	if err := h.service.Pause(context.Background(), ongoing.ScheduleID, testOwnerAna); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if got := h.getSchedule(t, ongoing.ScheduleID).State; got != SchedulePaused {
		t.Fatalf("paused state = %q, want paused", got)
	}
	if err := h.service.Pause(context.Background(), ongoing.ScheduleID, testOwnerBen); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pause by the wrong owner = %v, want ErrNotFound", err)
	}
	again := h.service.Pause(context.Background(), ongoing.ScheduleID, testOwnerAna)
	faultCodeOf(t, again, storeStateConflict)
	if err := h.service.Pause(context.Background(), ending.ScheduleID, testOwnerAna); err != nil {
		t.Fatalf("pause ending schedule: %v", err)
	}
	// Three hours pass while both schedules stay paused: the ongoing
	// schedule's original next due and every firing of the ending one lie in
	// the past.
	h.clock.Advance(3 * time.Hour)
	wantNext := h.expectedAfter(t, hourlyRules(), h.now())
	if err := h.service.Resume(context.Background(), ongoing.ScheduleID, testOwnerAna); err != nil {
		t.Fatalf("resume: %v", err)
	}
	resumed := h.getSchedule(t, ongoing.ScheduleID)
	if resumed.State != ScheduleActive {
		t.Fatalf("resumed state = %q, want active", resumed.State)
	}
	if !resumed.NextDue.Equal(wantNext) {
		t.Fatalf("resumed next due = %v, want the recalculation %v", resumed.NextDue, wantNext)
	}
	if got := resumed.NextDue; !got.After(h.expectedAfter(t, hourlyRules(), clockBase)) {
		t.Fatalf("resumed next due = %v must move past the original gap's derivation", got)
	}
	renewed := h.service.Resume(context.Background(), ongoing.ScheduleID, testOwnerAna)
	faultCodeOf(t, renewed, storeStateConflict)
	// The ending schedule's rules ran out while paused: resuming it would
	// store a schedule that can never fire, so the honest answer is the
	// no-future-runs fault and the schedule stays paused.
	exhausted := h.service.Resume(context.Background(), ending.ScheduleID, testOwnerAna)
	faultCodeOf(t, exhausted, codeNoFutureRuns)
	if got := h.getSchedule(t, ending.ScheduleID).State; got != SchedulePaused {
		t.Fatalf("unresumable state = %q, want paused", got)
	}
}

// TestCancelSkipsRecordedOccurrences proves cancelling ends the schedule and
// skips its still-recorded occurrences: a cancelled schedule's turns must not
// run later.
func TestCancelSkipsRecordedOccurrences(t *testing.T) {
	h := buildService(t, harnessParts{})
	schedule := h.seedSchedule(t, testOwnerAna, hourlyRules(), h.now().Add(time.Hour),
		RevisionPolicies{})
	h.seedRecorded(t, schedule, h.now().Add(-30*time.Minute), h.now())
	if err := h.service.Cancel(context.Background(), schedule.ID, testOwnerBen); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel by the wrong owner = %v, want ErrNotFound", err)
	}
	if err := h.service.Cancel(context.Background(), schedule.ID, testOwnerAna); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	cancelled := h.getSchedule(t, schedule.ID)
	if cancelled.State != ScheduleCancelled {
		t.Fatalf("cancelled state = %q, want cancelled", cancelled.State)
	}
	states := h.occurrenceStates(t, schedule.ID)
	if states[OccurrenceSkipped] != 1 || states[OccurrenceRecorded] != 0 {
		t.Fatalf("cancelled occurrence states = %v, want the recorded one skipped", states)
	}
	if cancelled.SkippedCount != 1 || cancelled.FiredCount != 0 {
		t.Fatalf("cancelled counts fired=%d skipped=%d, want the occurrence skipped once",
			cancelled.FiredCount, cancelled.SkippedCount)
	}
	// The skip landed inside the store's completing sweep, observable as the
	// occurrence's skipped state.
	again := h.service.Cancel(context.Background(), schedule.ID, testOwnerAna)
	faultCodeOf(t, again, storeStateConflict)
}

// TestDeleteAllByOwner proves the owner's whole history is removed in one
// call and the other owners keep theirs.
func TestDeleteAllByOwner(t *testing.T) {
	h := buildService(t, harnessParts{})
	first, err := h.service.Create(context.Background(), CreateRequest{
		Owner: testOwnerAna, Rules: hourlyRules(), Instruction: testInstruction})
	if err != nil {
		t.Fatalf("create first: %v", err)
	}
	second, err := h.service.Create(context.Background(), CreateRequest{
		Owner: testOwnerAna, Rules: dailyNineRules(), Instruction: testInstruction})
	if err != nil {
		t.Fatalf("create second: %v", err)
	}
	kept, err := h.service.Create(context.Background(), CreateRequest{
		Owner: testOwnerBen, Rules: hourlyRules(), Instruction: testInstruction})
	if err != nil {
		t.Fatalf("create kept: %v", err)
	}
	removed, err := h.service.DeleteAllByOwner(context.Background(), testOwnerAna)
	if err != nil {
		t.Fatalf("delete all by owner: %v", err)
	}
	if removed != 2 {
		t.Fatalf("removed %d schedules, want 2", removed)
	}
	if _, err := h.mem.Get(context.Background(), first.ScheduleID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("first schedule survived the deletion: %v", err)
	}
	if _, err := h.mem.Get(context.Background(), second.ScheduleID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second schedule survived the deletion: %v", err)
	}
	if _, err := h.mem.Get(context.Background(), kept.ScheduleID); err != nil {
		t.Fatalf("the other owner's schedule must survive: %v", err)
	}
}

// TestRecalculateDueTimes proves the timezone-recovery pass: only the active
// schedules whose derivation changed move, a paused schedule is left alone,
// a schedule whose rules ran out is left claimable, and a store or grammar
// failure on one schedule never blocks the recovery of the rest.
func TestRecalculateDueTimes(t *testing.T) {
	h := buildService(t, harnessParts{})
	now := h.now()
	// The service's readiness is not under test here, but the store-failure
	// branch withdraws it, so the test starts from a healthy mark.
	h.service.storeHealthy.Store(true)

	moving := h.seedSchedule(t, testOwnerAna, hourlyRules(), now.Add(30*time.Minute),
		RevisionPolicies{})
	settled := h.seedSchedule(t, testOwnerAna, hourlyRules(),
		h.expectedAfter(t, hourlyRules(), now), RevisionPolicies{})
	paused := h.seedSchedule(t, testOwnerBen, hourlyRules(), now.Add(30*time.Minute),
		RevisionPolicies{})
	if err := h.mem.Pause(context.Background(), paused.ID, testOwnerBen); err != nil {
		t.Fatalf("pause the seeded schedule: %v", err)
	}
	ranOut := h.seedSchedule(t, testOwnerBen, oneShotRules(pastAnchor), now.Add(-time.Hour),
		RevisionPolicies{})
	unreadable := h.seedSchedule(t, testOwnerBen, hourlyRules(), now.Add(30*time.Minute),
		RevisionPolicies{})
	h.store.failRevision.Store(&unreadable.ID)
	badZone := h.seedSchedule(t, testOwnerBen, invalidZoneRules(), now.Add(30*time.Minute),
		RevisionPolicies{})

	moved, err := h.service.RecalculateDueTimes(context.Background())
	if err != nil {
		t.Fatalf("recalculate due times: %v", err)
	}
	if moved != 1 {
		t.Fatalf("recalculated %d schedules, want exactly the one whose derivation changed", moved)
	}
	derived := h.expectedAfter(t, hourlyRules(), now)
	if got := h.getSchedule(t, moving.ID).NextDue; !got.Equal(derived) {
		t.Fatalf("moving schedule's next due = %v, want the derivation %v", got, derived)
	}
	if got := h.getSchedule(t, settled.ID).NextDue; !got.Equal(derived) {
		t.Fatalf("settled schedule's next due = %v, want it untouched at the derivation", got)
	}
	if got := h.getSchedule(t, paused.ID).NextDue; !got.Equal(now.Add(30 * time.Minute)) {
		t.Fatalf("paused schedule's next due = %v, want it untouched", got)
	}
	if got := h.getSchedule(t, ranOut.ID).NextDue; !got.Equal(now.Add(-time.Hour)) {
		t.Fatalf("ran-out schedule's next due = %v, want it left claimable", got)
	}
	if got := h.getSchedule(t, unreadable.ID).NextDue; !got.Equal(now.Add(30 * time.Minute)) {
		t.Fatalf("unreadable schedule's next due = %v, want it untouched", got)
	}
	if got := h.getSchedule(t, badZone.ID).NextDue; !got.Equal(now.Add(30 * time.Minute)) {
		t.Fatalf("bad-zone schedule's next due = %v, want it untouched", got)
	}
	// One bad zone and one unreadable revision were logged, and the store
	// failure withdrew readiness without failing the pass.
	log := h.log.String()
	if !contains(log, eventRulesFailed) {
		t.Fatal("the rules failure was not logged")
	}
	if !contains(log, eventRevisionFetchFailed) {
		t.Fatal("the revision fetch failure was not logged")
	}
	if h.service.storeHealthy.Load() {
		t.Fatal("the failed store interaction must withdraw readiness")
	}

	// A cancelled context propagates from the store's due collection.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.service.RecalculateDueTimes(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled recalculation = %v, want context.Canceled", err)
	}
}

// TestPruneOccurrences proves the housekeeping pass removes exactly the
// records older than the cutoff, bounded by the recovery batch.
func TestPruneOccurrences(t *testing.T) {
	h := buildService(t, harnessParts{})
	schedule := h.seedSchedule(t, testOwnerAna, hourlyRules(), h.now().Add(time.Hour),
		RevisionPolicies{})
	createdAt := h.now().Add(-2 * time.Hour)
	seeded := make([]Occurrence, 0, 10)
	for i := 1; i <= 10; i++ {
		occurrence := h.seedRecorded(t, schedule, h.now().Add(-time.Duration(i)*time.Minute), createdAt)
		// Cleanup's contract is finished occurrences only: the seeded
		// records are dispatched, so the prune path under test is the
		// handoff-completed one.
		if err := h.mem.MarkDispatched(context.Background(), occurrenceHandleOf(occurrence.ID), createdAt.Add(time.Minute)); err != nil {
			t.Fatalf("seed dispatched: %v", err)
		}
		seeded = append(seeded, occurrence)
	}
	// A recorded occurrence as old as the dispatched ones survives pruning:
	// its handoff never happened, and deleting it would make stuck work
	// disappear silently — the failure the finished-only rule exists to
	// prevent.
	stuck := h.seedRecorded(t, schedule, h.now().Add(-11*time.Minute), createdAt)
	// Nothing is older than a cutoff before the records.
	none, err := h.service.PruneOccurrences(context.Background(), h.now().Add(-3*time.Hour))
	if err != nil {
		t.Fatalf("prune nothing: %v", err)
	}
	if none != 0 {
		t.Fatalf("pruned %d records before the cutoff, want none", none)
	}
	// The batch bounds the first pass: eight of the ten finished go, two
	// finished and the stuck recorded one remain.
	first, err := h.service.PruneOccurrences(context.Background(), h.now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if first != 8 {
		t.Fatalf("first prune removed %d records, want the batch bound of 8", first)
	}
	states := h.occurrenceStates(t, schedule.ID)
	if total := states[OccurrenceRecorded] + states[OccurrenceDispatched] + states[OccurrenceSkipped]; total != 3 {
		t.Fatalf("%d records survived the first prune, want 3 (two finished, one recorded)", total)
	}
	second, err := h.service.PruneOccurrences(context.Background(), h.now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("prune the remainder: %v", err)
	}
	if second != 2 {
		t.Fatalf("second prune removed %d records, want the remaining 2 finished", second)
	}
	// The stuck recorded occurrence is still there, exactly as old as it
	// was: recovery owns it, not cleanup.
	states = h.occurrenceStates(t, schedule.ID)
	if states[OccurrenceRecorded] != 1 {
		t.Fatalf("the aged recorded occurrence must survive pruning, got states %v", states)
	}
	if _, err := h.mem.OccurrenceStates(context.Background(), schedule.ID); err != nil {
		t.Fatalf("occurrence states: %v", err)
	}
	_ = stuck
	_ = seeded
}

// occurrenceHandleOf converts an occurrence identifier into the identifier
// kind the store's mark operations take.
func occurrenceHandleOf(id OccurrenceID) ScheduleID {
	return ScheduleID(id)
}

// TestPruneEnded proves the technical-record retention wrapper: only the
// schedules that ended strictly before the cutoff go, the count is returned,
// a schedule that ended exactly at the cutoff and a merely old active one
// survive, and the recovery batch bounds one pass exactly like the
// occurrence prune.
func TestPruneEnded(t *testing.T) {
	h := buildService(t, harnessParts{})
	endedOld := h.seedSchedule(t, testOwnerAna, hourlyRules(), h.now().Add(time.Hour),
		RevisionPolicies{})
	activeOld := h.seedSchedule(t, testOwnerBen, hourlyRules(), h.now().Add(time.Hour),
		RevisionPolicies{})
	if err := h.mem.Cancel(context.Background(), endedOld.ID, testOwnerAna); err != nil {
		t.Fatalf("cancel the aged schedule: %v", err)
	}
	h.clock.Advance(time.Hour)
	endedNow := h.seedSchedule(t, testOwnerAna, hourlyRules(), h.now().Add(time.Hour),
		RevisionPolicies{})
	if err := h.mem.Cancel(context.Background(), endedNow.ID, testOwnerAna); err != nil {
		t.Fatalf("cancel the fresh schedule: %v", err)
	}
	removed, err := h.service.PruneEnded(context.Background(), h.now())
	if err != nil {
		t.Fatalf("prune ended: %v", err)
	}
	if removed != 1 {
		t.Fatalf("pruned %d ended schedules, want exactly the one that ended before the cutoff", removed)
	}
	if _, err := h.mem.Get(context.Background(), endedOld.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the aged ended schedule must be gone: %v", err)
	}
	if _, err := h.mem.Get(context.Background(), endedNow.ID); err != nil {
		t.Fatalf("a schedule that ended at the cutoff must survive: %v", err)
	}
	if _, err := h.mem.Get(context.Background(), activeOld.ID); err != nil {
		t.Fatalf("an old but active schedule must survive the ended sweep: %v", err)
	}

	// The wrapper's own behaviour is the bound: one pass carries the
	// recovery batch to the store, so nine ended schedules take two passes.
	bounded := testSettings()
	bounded.MaxSchedulesPerOwner = 10
	bh := buildService(t, harnessParts{settings: bounded})
	for i := 1; i <= 9; i++ {
		schedule := bh.seedSchedule(t, testOwnerAna, hourlyRules(), bh.now().Add(time.Hour),
			RevisionPolicies{})
		if err := bh.mem.Cancel(context.Background(), schedule.ID, testOwnerAna); err != nil {
			t.Fatalf("cancel seeded schedule %d: %v", i, err)
		}
	}
	bh.clock.Advance(time.Hour)
	first, err := bh.service.PruneEnded(context.Background(), bh.now())
	if err != nil {
		t.Fatalf("bounded prune: %v", err)
	}
	if first != int64(bh.service.settings.RecoveryBatch) {
		t.Fatalf("the first pass removed %d schedules, want the batch bound of %d",
			first, bh.service.settings.RecoveryBatch)
	}
	second, err := bh.service.PruneEnded(context.Background(), bh.now())
	if err != nil {
		t.Fatalf("prune the remainder: %v", err)
	}
	if second != 1 {
		t.Fatalf("the second pass removed %d schedules, want the remaining 1", second)
	}
}

// TestCreatePropagatesCancelledContext proves a dead caller context surfaces
// from the store interaction instead of being swallowed.
func TestCreatePropagatesCancelledContext(t *testing.T) {
	h := buildService(t, harnessParts{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := h.service.Create(ctx, CreateRequest{
		Owner: testOwnerAna, Rules: hourlyRules(), Instruction: testInstruction})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("create on a cancelled context = %v, want context.Canceled", err)
	}
}
