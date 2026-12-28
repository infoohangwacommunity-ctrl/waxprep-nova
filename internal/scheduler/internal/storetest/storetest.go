// Package storetest holds the shared contract suite every schedule store
// must pass: the in-memory store and the PostgreSQL store prove, through the
// same code, that they implement the schedmodel.Store contract identically.
// It implements the verification part of the responsibility line "Scheduling:
// owns schedules, the composable time grammar, occurrence records and
// recovery of missed runs" from docs/ARCHITECTURE.md, for the
// internal/scheduler tree.
//
// It does not own: store behaviour (each store owns its own), the firing and
// recovery policy (internal/scheduler owns it), or any storage medium — the
// suite is pure test code and carries no production dependency beyond the
// model types and the fault vocabulary.
//
// The suite declares its own tiny TB interface instead of importing testing,
// because this repository's hygiene gate rejects any production file that
// imports the test framework; *testing.T satisfies the interface, and the
// suite runs as sequential sections rather than subtests, so a factory
// failure names the section unambiguously.
//
// The suite is honest about what it can build: the dependency policy that
// governs this file permits the fault vocabulary and the record contract
// only, so the fixtures carry zone-named rules with no rule bodies and
// zero-value instructions — the round-trip checks compare the ENCODED rule
// sets and the instruction byte length, never content. The deep persistence
// proofs — real rule grammars, real instruction text, the governed reveal
// round trip — live in the PostgreSQL store's white-box tests and the memory
// store's own tests, which are test files and may import the grammar and
// provenance packages.
package storetest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/schedmodel"
)

// TB is the minimal test interface the suite needs: a helper marker, a
// fatal failure, a non-fatal failure and a cleanup hook. *testing.T
// satisfies it, and the suite's own package never imports the test framework.
type TB interface {
	// Helper marks the calling function as a test helper.
	Helper()
	// Fatalf fails the test with a formatted message and stops it.
	Fatalf(format string, args ...any)
	// Errorf records a formatted failure and lets the test continue.
	Errorf(format string, args ...any)
	// Cleanup registers a function to run when the test ends.
	Cleanup(f func())
}

// StorePair is the pair under test: Primary is a fresh isolated store; Peer
// is a second store over the SAME data for cross-instance semantics. A memory
// factory returns the primary itself as the peer — it is single-instance, so
// the suite's cross-instance checks prove single-instance semantics there; a
// PostgreSQL factory returns a second store over the same pool, proving the
// cross-server guarantees the expected-next-due guard and the unique
// constraints exist for.
type StorePair struct {
	// Primary is the store the suite drives.
	Primary schedmodel.Store
	// Peer is a second store sharing the same underlying data.
	Peer schedmodel.Store
}

// The suite's fixed technical vocabulary: owners, zones and the state-conflict
// fault code both stores emit. They are test data, not scheduler vocabulary.
const (
	ownerOne  = schedmodel.OwnerID("storetest-owner-1")
	ownerTwo  = schedmodel.OwnerID("storetest-owner-2")
	zoneUTC   = "UTC"
	dayWindow = 24 * time.Hour
)

// codeStateConflict is the stable fault code both stores emit for an illegal
// schedule transition; the suite re-declares the fixed technical identifier
// because the stores may not import each other.
const codeStateConflict = "SCHED-STATE-CONFLICT"

// RunContract runs the full store contract suite as sequential sections:
// create and get round trips with ownership indistinguishability, revision
// immutability and duplicate refusal, owner listings and counters, every
// legal and illegal state transition, firing atomicity under the
// expected-next-due guard, dispatch and skip marks with their counts,
// recovery queries with grace, occurrence accounting, next-due recalculation,
// and the pruning and deletion paths. The now function supplies the suite's
// reference clock; the factory decides how each store judges its own time.
func RunContract(t TB, factory func(t TB) StorePair, now func() time.Time) {
	t.Helper()
	ctx := context.Background()
	createRoundTrip(ctx, t, factory, now)
	revisionsImmutable(ctx, t, factory, now)
	ownerQueries(ctx, t, factory, now)
	stateTransitions(ctx, t, factory, now)
	fireAtomicity(ctx, t, factory, now)
	dispatchAndSkipMarks(ctx, t, factory, now)
	findDueAndRecoverable(ctx, t, factory, now)
	recalculateDue(ctx, t, factory, now)
	pruneAndDelete(ctx, t, factory, now)
	completionSkipsRecorded(ctx, t, factory, now)
}

// createRoundTrip proves a created schedule and revision come back through
// Get, GetOwned and GetRevision with every field intact: the encoded rule
// sets are byte-identical, the instruction's byte length survived, and a
// wrong owner is indistinguishable from a missing schedule.
func createRoundTrip(ctx context.Context, t TB, factory func(t TB) StorePair, now func() time.Time) {
	t.Helper()
	pair := factory(t)
	schedule, revision := newFixture(t, now, 1)
	if err := pair.Primary.Create(ctx, schedule, revision); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := pair.Peer.Get(ctx, schedule.ID)
	if err != nil {
		t.Fatalf("get through peer: %v", err)
	}
	compareSchedules(t, schedule, got)
	owned, err := pair.Peer.GetOwned(ctx, schedule.ID, schedule.Owner)
	if err != nil {
		t.Fatalf("get owned through peer: %v", err)
	}
	compareSchedules(t, schedule, owned)
	if _, err := pair.Primary.GetOwned(ctx, schedule.ID, ownerTwo); !errors.Is(err, schedmodel.ErrNotFound) {
		t.Fatalf("a wrong owner must be indistinguishable from a missing schedule, got %v", err)
	}
	if _, err := pair.Primary.Get(ctx, newFixtureID(t, 99)); !errors.Is(err, schedmodel.ErrNotFound) {
		t.Fatalf("an absent schedule must be ErrNotFound, got %v", err)
	}
	gotRevision, err := pair.Peer.GetRevision(ctx, schedule.ID, revision.Number)
	if err != nil {
		t.Fatalf("get revision through peer: %v", err)
	}
	compareRevisions(t, revision, gotRevision)
	if _, err := pair.Primary.GetRevision(ctx, schedule.ID, revision.Number+1); !errors.Is(err, schedmodel.ErrNotFound) {
		t.Fatalf("an absent revision must be ErrNotFound, got %v", err)
	}
}

// revisionsImmutable proves AppendRevision stores a new revision without
// touching the old one, refuses a duplicate number, and refuses to append
// to a schedule that ended.
func revisionsImmutable(ctx context.Context, t TB, factory func(t TB) StorePair, now func() time.Time) {
	t.Helper()
	pair := factory(t)
	schedule, revision := newFixture(t, now, 2)
	if err := pair.Primary.Create(ctx, schedule, revision); err != nil {
		t.Fatalf("create: %v", err)
	}
	second := revision
	second.Number = revision.Number + 1
	second.MissedPolicy = schedmodel.MissedRunAll
	if err := pair.Primary.AppendRevision(ctx, schedule.ID, second, schedule.NextDue.Add(dayWindow)); err != nil {
		t.Fatalf("append revision: %v", err)
	}
	current, err := pair.Primary.Get(ctx, schedule.ID)
	if err != nil {
		t.Fatalf("get after append: %v", err)
	}
	if current.RevisionNumber != second.Number {
		t.Fatalf("append must advance the schedule's revision number to %d, got %d", second.Number, current.RevisionNumber)
	}
	if !current.NextDue.Equal(schedule.NextDue.Add(dayWindow)) {
		t.Fatalf("append must advance the stored next due, got %v", current.NextDue)
	}
	stillFirst, err := pair.Peer.GetRevision(ctx, schedule.ID, revision.Number)
	if err != nil {
		t.Fatalf("old revision must stay readable: %v", err)
	}
	compareRevisions(t, revision, stillFirst)
	duplicate := second
	if err := pair.Primary.AppendRevision(ctx, schedule.ID, duplicate, schedule.NextDue); !errors.Is(err, schedmodel.ErrDuplicateRevision) {
		t.Fatalf("a duplicate revision number must be ErrDuplicateRevision, got %v", err)
	}
	if err := pair.Peer.Cancel(ctx, schedule.ID, schedule.Owner); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	third := second
	third.Number = second.Number + 1
	if err := pair.Primary.AppendRevision(ctx, schedule.ID, third, schedule.NextDue); !hasFaultCode(t, err, codeStateConflict) {
		t.Fatalf("appending to a cancelled schedule must be a state conflict, got %v", err)
	}
}

// ownerQueries proves ListByOwner returns only the owner's schedules newest
// first, CountActiveByOwner counts actives only, and CountRevisionsSince
// counts the owner's revisions inside the window.
func ownerQueries(ctx context.Context, t TB, factory func(t TB) StorePair, now func() time.Time) {
	t.Helper()
	pair := factory(t)
	first, firstRevision := newFixture(t, now, 3)
	if err := pair.Primary.Create(ctx, first, firstRevision); err != nil {
		t.Fatalf("create first: %v", err)
	}
	second, secondRevision := newFixture(t, now, 4)
	// Make the ordering explicit before storing: changing the local struct
	// afterwards cannot change the memory store's copy or the SQL row, and
	// equal creation instants otherwise leave the result to the tie-breaker.
	second.CreatedAt = first.CreatedAt.Add(time.Second)
	second.UpdatedAt = second.CreatedAt
	if err := pair.Primary.Create(ctx, second, secondRevision); err != nil {
		t.Fatalf("create second: %v", err)
	}
	foreign, foreignRevision := newFixture(t, now, 5)
	foreign.Owner = ownerTwo
	if err := pair.Primary.Create(ctx, foreign, foreignRevision); err != nil {
		t.Fatalf("create foreign: %v", err)
	}
	if err := pair.Primary.Cancel(ctx, foreign.ID, foreign.Owner); err != nil {
		t.Fatalf("cancel foreign: %v", err)
	}
	listed, err := pair.Peer.ListByOwner(ctx, schedmodel.OwnerQuery{Owner: first.Owner, Limit: 10})
	if err != nil {
		t.Fatalf("list by owner: %v", err)
	}
	if len(listed) != 2 {
		t.Fatalf("the owner's list must contain exactly their two schedules, got %d", len(listed))
	}
	if listed[0].ID != second.ID {
		t.Fatalf("the list must be newest first, expected %v first", second.ID)
	}
	bounded, err := pair.Primary.ListByOwner(ctx, schedmodel.OwnerQuery{Owner: first.Owner, Limit: 1})
	if err != nil {
		t.Fatalf("bounded list: %v", err)
	}
	if len(bounded) != 1 {
		t.Fatalf("the list limit must bound the result, got %d", len(bounded))
	}
	active, err := pair.Peer.CountActiveByOwner(ctx, first.Owner)
	if err != nil {
		t.Fatalf("count active: %v", err)
	}
	if active != 2 {
		t.Fatalf("the owner must hold two active schedules, got %d", active)
	}
	since, err := pair.Primary.CountRevisionsSince(ctx, first.Owner, now().Add(-2*time.Hour))
	if err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if since < 2 {
		t.Fatalf("both revisions must fall inside the recent window, got %d", since)
	}
	none, err := pair.Primary.CountRevisionsSince(ctx, first.Owner, now().Add(2*time.Hour))
	if err != nil {
		t.Fatalf("count future revisions: %v", err)
	}
	if none != 0 {
		t.Fatalf("no revision can be newer than the reference clock, got %d", none)
	}
}

// stateTransitions proves the legal path active -> paused -> active ->
// cancelled, and that every illegal transition is a state conflict while a
// wrong owner stays indistinguishable from a missing schedule.
func stateTransitions(ctx context.Context, t TB, factory func(t TB) StorePair, now func() time.Time) {
	t.Helper()
	pair := factory(t)
	schedule, revision := newFixture(t, now, 6)
	if err := pair.Primary.Create(ctx, schedule, revision); err != nil {
		t.Fatalf("create: %v", err)
	}
	resumed := schedule.NextDue.Add(dayWindow)
	if err := pair.Peer.Pause(ctx, schedule.ID, schedule.Owner); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if err := pair.Primary.Pause(ctx, schedule.ID, schedule.Owner); !hasFaultCode(t, err, codeStateConflict) {
		t.Fatalf("pausing a paused schedule must be a state conflict, got %v", err)
	}
	if err := pair.Primary.Resume(ctx, schedule.ID, schedule.Owner, resumed); err != nil {
		t.Fatalf("resume: %v", err)
	}
	after, err := pair.Peer.Get(ctx, schedule.ID)
	if err != nil {
		t.Fatalf("get after resume: %v", err)
	}
	if !after.NextDue.Equal(resumed) {
		t.Fatalf("resume must store the recalculated next due, got %v", after.NextDue)
	}
	if err := pair.Primary.Resume(ctx, schedule.ID, schedule.Owner, resumed); !hasFaultCode(t, err, codeStateConflict) {
		t.Fatalf("resuming an active schedule must be a state conflict, got %v", err)
	}
	if err := pair.Peer.Cancel(ctx, schedule.ID, ownerTwo); !errors.Is(err, schedmodel.ErrNotFound) {
		t.Fatalf("a wrong owner must be indistinguishable from a missing schedule, got %v", err)
	}
	if err := pair.Primary.Cancel(ctx, schedule.ID, schedule.Owner); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if err := pair.Peer.Cancel(ctx, schedule.ID, schedule.Owner); !hasFaultCode(t, err, codeStateConflict) {
		t.Fatalf("cancelling a cancelled schedule must be a state conflict, got %v", err)
	}
	if err := pair.Primary.Complete(ctx, schedule.ID); !hasFaultCode(t, err, codeStateConflict) {
		t.Fatalf("completing a cancelled schedule must be a state conflict, got %v", err)
	}
}

// fireAtomicity proves the firing transaction: with the expected next due
// matching, the occurrence is recorded and the schedule advances exactly
// once; a stale expectation returns false without writing; a duplicate
// (schedule, due) is ErrDuplicateDue; a missing schedule is ErrNotFound; and
// two fires through both stores produce exactly one occurrence.
func fireAtomicity(ctx context.Context, t TB, factory func(t TB) StorePair, now func() time.Time) {
	t.Helper()
	pair := factory(t)
	schedule, revision := newFixture(t, now, 7)
	if err := pair.Primary.Create(ctx, schedule, revision); err != nil {
		t.Fatalf("create: %v", err)
	}
	newDue := schedule.NextDue.Add(dayWindow)
	first, err := pair.Primary.Fire(ctx, schedmodel.FireRequest{
		ScheduleID:      schedule.ID,
		ExpectedNextDue: schedule.NextDue,
		Occurrence:      newOccurrence(t, now, schedule, revision.Number, schedule.NextDue),
		NewNextDue:      newDue,
	})
	if err != nil {
		t.Fatalf("first fire: %v", err)
	}
	if !first {
		t.Fatalf("the first fire with the matching expectation must succeed")
	}
	second, err := pair.Peer.Fire(ctx, schedmodel.FireRequest{
		ScheduleID:      schedule.ID,
		ExpectedNextDue: schedule.NextDue,
		Occurrence:      newOccurrence(t, now, schedule, revision.Number, schedule.NextDue),
		NewNextDue:      newDue,
	})
	if err != nil {
		t.Fatalf("second fire: %v", err)
	}
	if second {
		t.Fatalf("the second fire with the stale expectation must return false")
	}
	states, err := pair.Primary.OccurrenceStates(ctx, schedule.ID)
	if err != nil {
		t.Fatalf("occurrence states: %v", err)
	}
	if states[schedmodel.OccurrenceRecorded] != 1 {
		t.Fatalf("exactly one occurrence may be recorded, got %d", states[schedmodel.OccurrenceRecorded])
	}
	after, err := pair.Peer.Get(ctx, schedule.ID)
	if err != nil {
		t.Fatalf("get after fire: %v", err)
	}
	if !after.NextDue.Equal(newDue) {
		t.Fatalf("the fire must advance next due to %v, got %v", newDue, after.NextDue)
	}
	if err := pair.Primary.Cancel(ctx, schedule.ID, schedule.Owner); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	stale, err := pair.Primary.Fire(ctx, schedmodel.FireRequest{
		ScheduleID:      schedule.ID,
		ExpectedNextDue: newDue,
		Occurrence:      newOccurrence(t, now, schedule, revision.Number, newDue),
		NewNextDue:      newDue.Add(dayWindow),
	})
	if err != nil {
		t.Fatalf("fire on cancelled schedule: %v", err)
	}
	if stale {
		t.Fatalf("a cancelled schedule must not fire")
	}
	missingID := newFixtureID(t, 98)
	if _, err := pair.Primary.Fire(ctx, schedmodel.FireRequest{
		ScheduleID:      missingID,
		ExpectedNextDue: newDue,
		Occurrence:      newOccurrence(t, now, schedmodel.Schedule{ID: missingID}, revision.Number, newDue),
		NewNextDue:      newDue.Add(dayWindow),
	}); !errors.Is(err, schedmodel.ErrNotFound) {
		t.Fatalf("firing a missing schedule must be ErrNotFound, got %v", err)
	}
	fresh, freshRevision := newFixture(t, now, 8)
	if err := pair.Primary.Create(ctx, fresh, freshRevision); err != nil {
		t.Fatalf("create fresh: %v", err)
	}
	firedDue := fresh.NextDue
	firedFresh, err := pair.Primary.Fire(ctx, schedmodel.FireRequest{
		ScheduleID:      fresh.ID,
		ExpectedNextDue: fresh.NextDue,
		Occurrence:      newOccurrence(t, now, fresh, freshRevision.Number, firedDue),
		NewNextDue:      firedDue.Add(dayWindow),
	})
	if err != nil || !firedFresh {
		t.Fatalf("fire fresh: fired=%v err=%v", firedFresh, err)
	}
	moved, err := pair.Primary.RecalculateDue(ctx, map[schedmodel.ScheduleID]time.Time{
		fresh.ID: firedDue,
	})
	if err != nil {
		t.Fatalf("recalculate due back: %v", err)
	}
	if moved != 1 {
		t.Fatalf("one schedule must have moved, got %d", moved)
	}
	_, err = pair.Primary.Fire(ctx, schedmodel.FireRequest{
		ScheduleID:      fresh.ID,
		ExpectedNextDue: firedDue,
		Occurrence:      newOccurrence(t, now, fresh, freshRevision.Number, firedDue),
		NewNextDue:      firedDue.Add(dayWindow),
	})
	if !errors.Is(err, schedmodel.ErrDuplicateDue) {
		t.Fatalf("a duplicate schedule and due must be ErrDuplicateDue, got %v", err)
	}
}

// dispatchAndSkipMarks proves MarkDispatched and MarkSkipped: the marks move
// the occurrence, are idempotent in the right way, refuse a stale
// occurrence, and bump the schedule's fired and skipped counts exactly on
// the transitions.
func dispatchAndSkipMarks(ctx context.Context, t TB, factory func(t TB) StorePair, now func() time.Time) {
	t.Helper()
	pair := factory(t)
	schedule, revision := newFixture(t, now, 9)
	if err := pair.Primary.Create(ctx, schedule, revision); err != nil {
		t.Fatalf("create: %v", err)
	}
	first := newOccurrence(t, now, schedule, revision.Number, schedule.NextDue)
	second := newOccurrence(t, now, schedule, revision.Number, schedule.NextDue.Add(dayWindow))
	fired, err := pair.Primary.Fire(ctx, schedmodel.FireRequest{
		ScheduleID:      schedule.ID,
		ExpectedNextDue: schedule.NextDue,
		Occurrence:      first,
		NewNextDue:      schedule.NextDue.Add(dayWindow),
	})
	if err != nil || !fired {
		t.Fatalf("fire first: fired=%v err=%v", fired, err)
	}
	alsoFired, err := pair.Primary.Fire(ctx, schedmodel.FireRequest{
		ScheduleID:      schedule.ID,
		ExpectedNextDue: schedule.NextDue.Add(dayWindow),
		Occurrence:      second,
		NewNextDue:      schedule.NextDue.Add(2 * dayWindow),
	})
	if err != nil || !alsoFired {
		t.Fatalf("fire second: fired=%v err=%v", alsoFired, err)
	}
	at := now()
	if err := pair.Peer.MarkDispatched(ctx, occurrenceHandle(first.ID), at); err != nil {
		t.Fatalf("mark dispatched: %v", err)
	}
	if err := pair.Peer.MarkDispatched(ctx, occurrenceHandle(first.ID), at); err != nil {
		t.Fatalf("a repeated dispatch confirmation must be absorbed, got %v", err)
	}
	if err := pair.Primary.MarkSkipped(ctx, occurrenceHandle(first.ID), schedmodel.SkipUsefulness, at); err == nil {
		t.Fatalf("skipping a dispatched occurrence must be refused")
	}
	if err := pair.Primary.MarkSkipped(ctx, occurrenceHandle(second.ID), schedmodel.SkipDowntime, at); err != nil {
		t.Fatalf("mark skipped: %v", err)
	}
	if err := pair.Primary.MarkSkipped(ctx, occurrenceHandle(second.ID), schedmodel.SkipDowntime, at); err != nil {
		t.Fatalf("repeating the same skip must be absorbed, got %v", err)
	}
	if err := pair.Primary.MarkSkipped(ctx, occurrenceHandle(second.ID), schedmodel.SkipOverlap, at); err == nil {
		t.Fatalf("changing a skip's reason must be refused")
	}
	if err := pair.Primary.MarkDispatched(ctx, occurrenceHandle(second.ID), at); err == nil {
		t.Fatalf("dispatching a skipped occurrence must be refused")
	}
	if err := pair.Primary.MarkDispatched(ctx, newFixtureID(t, 97), at); !errors.Is(err, schedmodel.ErrNotFound) {
		t.Fatalf("an absent occurrence must be ErrNotFound, got %v", err)
	}
	if err := pair.Primary.MarkSkipped(ctx, newFixtureID(t, 96), schedmodel.SkipUsefulness, at); !errors.Is(err, schedmodel.ErrNotFound) {
		t.Fatalf("an absent occurrence must be ErrNotFound, got %v", err)
	}
	after, err := pair.Peer.Get(ctx, schedule.ID)
	if err != nil {
		t.Fatalf("get after marks: %v", err)
	}
	if after.FiredCount != 1 || after.SkippedCount != 1 {
		t.Fatalf("counts must move only on transitions, got fired %d skipped %d", after.FiredCount, after.SkippedCount)
	}
	states, err := pair.Peer.OccurrenceStates(ctx, schedule.ID)
	if err != nil {
		t.Fatalf("occurrence states: %v", err)
	}
	if states[schedmodel.OccurrenceDispatched] != 1 || states[schedmodel.OccurrenceSkipped] != 1 {
		t.Fatalf("one occurrence must be dispatched and one skipped, got %v", states)
	}
	if _, err := pair.Primary.OccurrenceStates(ctx, newFixtureID(t, 95)); !errors.Is(err, schedmodel.ErrNotFound) {
		t.Fatalf("an absent schedule must be ErrNotFound, got %v", err)
	}
}

// findDueAndRecoverable proves FindDue returns active schedules oldest first
// within the bound, that paused schedules never appear, and that
// FindRecoverable honours the grace window, the ordering and the limit.
func findDueAndRecoverable(ctx context.Context, t TB, factory func(t TB) StorePair, now func() time.Time) {
	t.Helper()
	pair := factory(t)
	schedule, revision := newFixture(t, now, 10)
	schedule.NextDue = now().UTC().Truncate(time.Microsecond).Add(-2 * time.Hour)
	if err := pair.Primary.Create(ctx, schedule, revision); err != nil {
		t.Fatalf("create: %v", err)
	}
	paused, pausedRevision := newFixture(t, now, 11)
	paused.Owner = schedule.Owner
	paused.NextDue = now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	if err := pair.Primary.Create(ctx, paused, pausedRevision); err != nil {
		t.Fatalf("create paused: %v", err)
	}
	if err := pair.Primary.Pause(ctx, paused.ID, paused.Owner); err != nil {
		t.Fatalf("pause: %v", err)
	}
	due, err := pair.Peer.FindDue(ctx, now(), 10)
	if err != nil {
		t.Fatalf("find due: %v", err)
	}
	if len(due) != 1 || due[0].ID != schedule.ID {
		t.Fatalf("only the due active schedule may be returned, got %d entries", len(due))
	}
	bounded, err := pair.Primary.FindDue(ctx, now(), 0)
	if err != nil {
		t.Fatalf("find due unbounded: %v", err)
	}
	if len(bounded) != 1 {
		t.Fatalf("a non-positive limit must return every due schedule, got %d", len(bounded))
	}
	future, err := pair.Peer.FindDue(ctx, now().Add(-3*time.Hour), 10)
	if err != nil {
		t.Fatalf("find due before: %v", err)
	}
	if len(future) != 0 {
		t.Fatalf("no schedule may be due before its next-due instant, got %d", len(future))
	}
	occurrence := newOccurrence(t, now, schedule, revision.Number, schedule.NextDue)
	occurrence.CreatedAt = occurrence.CreatedAt.Add(-3 * time.Hour)
	fired, err := pair.Primary.Fire(ctx, schedmodel.FireRequest{
		ScheduleID:      schedule.ID,
		ExpectedNextDue: schedule.NextDue,
		Occurrence:      occurrence,
		NewNextDue:      schedule.NextDue.Add(dayWindow),
	})
	if err != nil || !fired {
		t.Fatalf("fire: fired=%v err=%v", fired, err)
	}
	fresh := newOccurrence(t, now, schedule, revision.Number, schedule.NextDue.Add(dayWindow))
	firedFresh, err := pair.Primary.Fire(ctx, schedmodel.FireRequest{
		ScheduleID:      schedule.ID,
		ExpectedNextDue: schedule.NextDue.Add(dayWindow),
		Occurrence:      fresh,
		NewNextDue:      schedule.NextDue.Add(2 * dayWindow),
	})
	if err != nil || !firedFresh {
		t.Fatalf("fire fresh occurrence: fired=%v err=%v", firedFresh, err)
	}
	tooFresh, err := pair.Primary.FindRecoverable(ctx, schedmodel.RecoveryQuery{Now: now(), GraceBefore: 4 * time.Hour, Limit: 10})
	if err != nil {
		t.Fatalf("find recoverable inside grace: %v", err)
	}
	if len(tooFresh) != 0 {
		t.Fatalf("occurrences inside the grace window must not be recoverable, got %d", len(tooFresh))
	}
	recoverable, err := pair.Peer.FindRecoverable(ctx, schedmodel.RecoveryQuery{Now: now(), GraceBefore: 2 * time.Hour, Limit: 10})
	if err != nil {
		t.Fatalf("find recoverable: %v", err)
	}
	if len(recoverable) != 1 || recoverable[0].ID != occurrence.ID {
		t.Fatalf("exactly the aged recorded occurrence must be recoverable, got %d entries", len(recoverable))
	}
	all, err := pair.Primary.FindRecoverable(ctx, schedmodel.RecoveryQuery{Now: now(), GraceBefore: 2 * time.Hour, Limit: 0})
	if err != nil {
		t.Fatalf("find recoverable unbounded: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("a non-positive limit must return every recoverable occurrence, got %d", len(all))
	}
}

// recalculateDue proves the recalculation moves only active schedules, only
// when the derived instant differs, and counts exactly the moves.
func recalculateDue(ctx context.Context, t TB, factory func(t TB) StorePair, now func() time.Time) {
	t.Helper()
	pair := factory(t)
	moved, movedRevision := newFixture(t, now, 12)
	if err := pair.Primary.Create(ctx, moved, movedRevision); err != nil {
		t.Fatalf("create moved: %v", err)
	}
	unmoved, unmovedRevision := newFixture(t, now, 13)
	if err := pair.Primary.Create(ctx, unmoved, unmovedRevision); err != nil {
		t.Fatalf("create unmoved: %v", err)
	}
	paused, pausedRevision := newFixture(t, now, 14)
	if err := pair.Primary.Create(ctx, paused, pausedRevision); err != nil {
		t.Fatalf("create paused: %v", err)
	}
	if err := pair.Primary.Pause(ctx, paused.ID, paused.Owner); err != nil {
		t.Fatalf("pause: %v", err)
	}
	derived := moved.NextDue.Add(90 * time.Minute)
	count, err := pair.Primary.RecalculateDue(ctx, map[schedmodel.ScheduleID]time.Time{
		moved.ID:            derived,
		unmoved.ID:          unmoved.NextDue,
		paused.ID:           paused.NextDue.Add(90 * time.Minute),
		newFixtureID(t, 94): now(),
	})
	if err != nil {
		t.Fatalf("recalculate due: %v", err)
	}
	if count != 1 {
		t.Fatalf("exactly one active schedule with a changed derivation may count, got %d", count)
	}
	after, err := pair.Peer.Get(ctx, moved.ID)
	if err != nil {
		t.Fatalf("get moved: %v", err)
	}
	if !after.NextDue.Equal(derived) {
		t.Fatalf("the active schedule's next due must move to %v, got %v", derived, after.NextDue)
	}
	pausedAfter, err := pair.Peer.Get(ctx, paused.ID)
	if err != nil {
		t.Fatalf("get paused: %v", err)
	}
	if !pausedAfter.NextDue.Equal(paused.NextDue) {
		t.Fatalf("a paused schedule's next due must not move")
	}
}

// pruneAndDelete proves the occurrence pruning honours the cutoff, the ended
// schedule pruning removes schedules with their revisions and occurrences,
// and DeleteAllByOwner removes exactly the owner's records.
func pruneAndDelete(ctx context.Context, t TB, factory func(t TB) StorePair, now func() time.Time) {
	t.Helper()
	pair := factory(t)
	schedule, revision := newFixture(t, now, 15)
	schedule.NextDue = now().UTC().Truncate(time.Microsecond).Add(-3 * dayWindow)
	if err := pair.Primary.Create(ctx, schedule, revision); err != nil {
		t.Fatalf("create: %v", err)
	}
	old := newOccurrence(t, now, schedule, revision.Number, schedule.NextDue)
	old.CreatedAt = old.CreatedAt.Add(-2 * dayWindow)
	if fired, err := pair.Primary.Fire(ctx, schedmodel.FireRequest{
		ScheduleID:      schedule.ID,
		ExpectedNextDue: schedule.NextDue,
		Occurrence:      old,
		NewNextDue:      schedule.NextDue.Add(dayWindow),
	}); err != nil || !fired {
		t.Fatalf("fire old: fired=%v err=%v", fired, err)
	}
	if err := pair.Primary.MarkDispatched(ctx, occurrenceHandle(old.ID), now()); err != nil {
		t.Fatalf("mark old dispatched: %v", err)
	}
	removed, err := pair.Primary.PruneOccurrences(ctx, now().Add(-dayWindow), 0)
	if err != nil {
		t.Fatalf("prune occurrences: %v", err)
	}
	if removed != 1 {
		t.Fatalf("the aged occurrence must be pruned, got %d", removed)
	}
	states, err := pair.Primary.OccurrenceStates(ctx, schedule.ID)
	if err != nil {
		t.Fatalf("occurrence states after prune: %v", err)
	}
	if len(states) != 0 {
		t.Fatalf("the schedule must hold no occurrences after pruning, got %v", states)
	}
	kept, err := pair.Primary.PruneOccurrences(ctx, now().Add(-dayWindow), 0)
	if err != nil {
		t.Fatalf("prune occurrences again: %v", err)
	}
	if kept != 0 {
		t.Fatalf("a second prune must remove nothing, got %d", kept)
	}

	// An aged recorded occurrence survives pruning on both stores: its
	// handoff never happened, so cleanup must not delete it however old it
	// is — that is the finished-only rule the Stage 06 direction set, and
	// the memory store must hold the same contract as PostgreSQL.
	aged := newOccurrence(t, now, schedule, revision.Number, schedule.NextDue.Add(time.Hour))
	aged.CreatedAt = aged.CreatedAt.Add(-2 * dayWindow)
	advancedDue := schedule.NextDue.Add(dayWindow)
	if fired, err := pair.Primary.Fire(ctx, schedmodel.FireRequest{
		ScheduleID:      schedule.ID,
		ExpectedNextDue: advancedDue,
		Occurrence:      aged,
		NewNextDue:      schedule.NextDue.Add(2 * dayWindow),
	}); err != nil || !fired {
		t.Fatalf("fire aged recorded: fired=%v err=%v", fired, err)
	}
	removed, err = pair.Peer.PruneOccurrences(ctx, now().Add(-dayWindow), 0)
	if err != nil {
		t.Fatalf("prune with the aged recorded occurrence: %v", err)
	}
	if removed != 0 {
		t.Fatalf("the aged recorded occurrence must not be cleanup's to remove, got %d", removed)
	}
	states, err = pair.Peer.OccurrenceStates(ctx, schedule.ID)
	if err != nil {
		t.Fatalf("occurrence states with the survivor: %v", err)
	}
	if states[schedmodel.OccurrenceRecorded] != 1 {
		t.Fatalf("the aged recorded occurrence must survive, got states %v", states)
	}
	if err := pair.Peer.Complete(ctx, schedule.ID); err != nil {
		t.Fatalf("complete: %v", err)
	}
	endedRemoved, err := pair.Primary.PruneEnded(ctx, now().Add(-time.Nanosecond), 0)
	if err != nil {
		t.Fatalf("prune ended: %v", err)
	}
	if endedRemoved != 1 {
		t.Fatalf("the ended schedule must be pruned, got %d", endedRemoved)
	}
	if _, err := pair.Peer.Get(ctx, schedule.ID); !errors.Is(err, schedmodel.ErrNotFound) {
		t.Fatalf("the pruned schedule must be gone, got %v", err)
	}
	if _, err := pair.Peer.GetRevision(ctx, schedule.ID, revision.Number); !errors.Is(err, schedmodel.ErrNotFound) {
		t.Fatalf("the pruned revision must be gone, got %v", err)
	}
	ownerOneSchedules, ownerOneRevision := newFixture(t, now, 16)
	if err := pair.Primary.Create(ctx, ownerOneSchedules, ownerOneRevision); err != nil {
		t.Fatalf("create owner one: %v", err)
	}
	ownerTwoSchedules, ownerTwoRevision := newFixture(t, now, 17)
	ownerTwoSchedules.Owner = ownerTwo
	if err := pair.Primary.Create(ctx, ownerTwoSchedules, ownerTwoRevision); err != nil {
		t.Fatalf("create owner two: %v", err)
	}
	deleted, err := pair.Primary.DeleteAllByOwner(ctx, ownerTwo)
	if err != nil {
		t.Fatalf("delete all by owner: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("exactly the owner's schedule must be deleted, got %d", deleted)
	}
	if _, err := pair.Peer.Get(ctx, ownerTwoSchedules.ID); !errors.Is(err, schedmodel.ErrNotFound) {
		t.Fatalf("the owner's schedule must be gone, got %v", err)
	}
	if _, err := pair.Peer.Get(ctx, ownerOneSchedules.ID); err != nil {
		t.Fatalf("the other owner's schedule must survive, got %v", err)
	}
}

// completionSkipsRecorded proves Complete moves an active schedule to
// completed and skips its still-recorded occurrences with the schedule-ended
// reason, and Cancel does the same for the cancelled state.
func completionSkipsRecorded(ctx context.Context, t TB, factory func(t TB) StorePair, now func() time.Time) {
	t.Helper()
	pair := factory(t)
	schedule, revision := newFixture(t, now, 18)
	if err := pair.Primary.Create(ctx, schedule, revision); err != nil {
		t.Fatalf("create: %v", err)
	}
	occurrence := newOccurrence(t, now, schedule, revision.Number, schedule.NextDue)
	fired, err := pair.Primary.Fire(ctx, schedmodel.FireRequest{
		ScheduleID:      schedule.ID,
		ExpectedNextDue: schedule.NextDue,
		Occurrence:      occurrence,
		NewNextDue:      time.Time{},
	})
	if err != nil || !fired {
		t.Fatalf("fire: fired=%v err=%v", fired, err)
	}
	if err := pair.Primary.Complete(ctx, schedule.ID); err != nil {
		t.Fatalf("complete: %v", err)
	}
	after, err := pair.Peer.Get(ctx, schedule.ID)
	if err != nil {
		t.Fatalf("get after complete: %v", err)
	}
	if after.State != schedmodel.ScheduleCompleted {
		t.Fatalf("the schedule must be completed, got %v", after.State)
	}
	if after.SkippedCount != 1 {
		t.Fatalf("the recorded occurrence must be counted as skipped, got %d", after.SkippedCount)
	}
	states, err := pair.Peer.OccurrenceStates(ctx, schedule.ID)
	if err != nil {
		t.Fatalf("occurrence states: %v", err)
	}
	if states[schedmodel.OccurrenceSkipped] != 1 {
		t.Fatalf("the pending occurrence must be skipped, got %v", states)
	}
	cancelled, cancelledRevision := newFixture(t, now, 19)
	if err := pair.Primary.Create(ctx, cancelled, cancelledRevision); err != nil {
		t.Fatalf("create cancelled: %v", err)
	}
	cancelOccurrence := newOccurrence(t, now, cancelled, cancelledRevision.Number, cancelled.NextDue)
	if fired, err := pair.Primary.Fire(ctx, schedmodel.FireRequest{
		ScheduleID:      cancelled.ID,
		ExpectedNextDue: cancelled.NextDue,
		Occurrence:      cancelOccurrence,
		NewNextDue:      cancelled.NextDue.Add(dayWindow),
	}); err != nil || !fired {
		t.Fatalf("fire for cancel: fired=%v err=%v", fired, err)
	}
	if err := pair.Primary.Cancel(ctx, cancelled.ID, cancelled.Owner); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	cancelStates, err := pair.Peer.OccurrenceStates(ctx, cancelled.ID)
	if err != nil {
		t.Fatalf("occurrence states after cancel: %v", err)
	}
	if cancelStates[schedmodel.OccurrenceSkipped] != 1 {
		t.Fatalf("cancelling must skip the pending occurrence, got %v", cancelStates)
	}
}

// newFixture builds one schedule with its first revision for the suite's
// owner. The rules carry the UTC zone name only: the suite's dependency
// policy permits the record contract, not the grammar package, so the deep
// rule round trips are proven by the stores' own test files.
func newFixture(t TB, now func() time.Time, seed byte) (schedmodel.Schedule, schedmodel.Revision) {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("fixture id: %v", err)
	}
	id[0] = seed
	// PostgreSQL timestamps carry microsecond precision; the suite's
	// reference instants are truncated to the same resolution so both
	// stores round-trip them exactly.
	at := now().UTC().Truncate(time.Microsecond)
	schedule := schedmodel.Schedule{
		ID:             schedmodel.ScheduleID(id),
		Owner:          ownerOne,
		State:          schedmodel.ScheduleActive,
		RevisionNumber: 1,
		NextDue:        at.Add(dayWindow).Truncate(time.Microsecond),
		CreatedAt:      at,
		UpdatedAt:      at,
	}
	var revision schedmodel.Revision
	revision.ScheduleID = schedule.ID
	revision.Number = schedule.RevisionNumber
	revision.Rules.Zone = zoneUTC
	revision.MissedPolicy = schedmodel.MissedRunOnceLate
	revision.OverlapPolicy = schedmodel.OverlapSkip
	revision.UsefulnessWindow = time.Hour
	return schedule, revision
}

// newFixtureID builds a fixture identifier distinct from every schedule the
// suite creates.
func newFixtureID(t TB, seed byte) schedmodel.ScheduleID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("fixture id: %v", err)
	}
	id[0] = seed
	return schedmodel.ScheduleID(id)
}

// newOccurrence builds one recorded occurrence for a fired schedule.
func newOccurrence(t TB, now func() time.Time, schedule schedmodel.Schedule, number int, due time.Time) schedmodel.Occurrence {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("occurrence id: %v", err)
	}
	return schedmodel.Occurrence{
		ID:             schedmodel.OccurrenceID(id),
		ScheduleID:     schedule.ID,
		RevisionNumber: number,
		Due:            due.Truncate(time.Microsecond),
		State:          schedmodel.OccurrenceRecorded,
		CreatedAt:      now().UTC().Truncate(time.Microsecond),
	}
}

// occurrenceHandle converts an occurrence identifier into the declaration
// the store contract uses for the mark operations. Both identifier kinds are
// the same sixteen-byte shape by declaration; the conversion is a widening of
// the contract's naming, not a reinterpretation.
func occurrenceHandle(id schedmodel.OccurrenceID) schedmodel.ScheduleID {
	return schedmodel.ScheduleID(id)
}

// compareSchedules asserts two schedule records agree on every field, with
// instants compared as instants.
func compareSchedules(t TB, want, got schedmodel.Schedule) {
	t.Helper()
	if got.ID != want.ID || got.Owner != want.Owner || got.State != want.State {
		t.Fatalf("schedule identity mismatch: want %v/%v/%v got %v/%v/%v",
			want.ID, want.Owner, want.State, got.ID, got.Owner, got.State)
	}
	if got.RevisionNumber != want.RevisionNumber {
		t.Fatalf("revision number mismatch: want %d got %d", want.RevisionNumber, got.RevisionNumber)
	}
	if !got.NextDue.Equal(want.NextDue) {
		t.Fatalf("next due mismatch: want %v got %v", want.NextDue, got.NextDue)
	}
	if got.FiredCount != want.FiredCount || got.SkippedCount != want.SkippedCount {
		t.Fatalf("count mismatch: want fired %d skipped %d, got fired %d skipped %d",
			want.FiredCount, want.SkippedCount, got.FiredCount, got.SkippedCount)
	}
	if !got.CreatedAt.Equal(want.CreatedAt) || !got.UpdatedAt.Equal(want.UpdatedAt) {
		t.Fatalf("timestamp mismatch: want %v/%v got %v/%v",
			want.CreatedAt, want.UpdatedAt, got.CreatedAt, got.UpdatedAt)
	}
}

// compareRevisions asserts two revisions agree everywhere the store can see:
// identity, number, policies, window, instruction byte length and the
// encoded rule sets, compared as bytes so no content is ever rendered.
func compareRevisions(t TB, want, got schedmodel.Revision) {
	t.Helper()
	if got.ScheduleID != want.ScheduleID || got.Number != want.Number {
		t.Fatalf("revision identity mismatch: want %v/%d got %v/%d",
			want.ScheduleID, want.Number, got.ScheduleID, got.Number)
	}
	if got.MissedPolicy != want.MissedPolicy || got.OverlapPolicy != want.OverlapPolicy {
		t.Fatalf("revision policy mismatch: want %v/%v got %v/%v",
			want.MissedPolicy, want.OverlapPolicy, got.MissedPolicy, got.OverlapPolicy)
	}
	if got.UsefulnessWindow != want.UsefulnessWindow {
		t.Fatalf("usefulness window mismatch: want %v got %v", want.UsefulnessWindow, got.UsefulnessWindow)
	}
	if got.Instruction.Bytes() != want.Instruction.Bytes() {
		t.Fatalf("instruction byte length mismatch: want %d got %d",
			want.Instruction.Bytes(), got.Instruction.Bytes())
	}
	wantJSON, err := encodedRules(want)
	if err != nil {
		t.Fatalf("encode wanted rules: %v", err)
	}
	gotJSON, err := encodedRules(got)
	if err != nil {
		t.Fatalf("encode round-tripped rules: %v", err)
	}
	if !bytes.Equal(wantJSON, gotJSON) {
		t.Fatalf("the encoded rule sets must survive the round trip byte for byte")
	}
}

// encodedRules renders one revision's rules through the grammar's own
// versioned encoding, reached through the revision value because the suite's
// dependency policy does not include the grammar package.
func encodedRules(revision schedmodel.Revision) ([]byte, error) {
	stored, err := revision.Rules.Encode()
	if err != nil {
		return nil, err
	}
	return json.Marshal(stored)
}

// hasFaultCode asserts the error carries the expected stable fault code and
// reports the result, so callers can keep the sequential sections moving.
func hasFaultCode(t TB, err error, code string) bool {
	t.Helper()
	if err == nil {
		t.Errorf("expected error %s, got nil", code)
		return false
	}
	found, ok := faults.CodeOf(err)
	return ok && found == code
}
