// The guard tests cover the store's refusal branches: every entry point
// answers the caller's cancelled context before any statement reaches the
// pool, a revision that names another schedule is rejected before the
// transaction, and raw store errors surface under the store fault's stable
// code so callers never see an unclassified database error.

package pgstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/schedmodel"
)

// TestCancelledContextRefusesEveryOperation proves the context guard runs
// first in every store operation: a caller whose context is already gone
// gets the context error back from every entry point, before the pool is
// touched at all.
func TestCancelledContextRefusesEveryOperation(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool, testAccess(), testStamp())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	schedule, revision := fixtureSchedule(t)
	owner := schedmodel.OwnerID("guard-owner")

	if err := store.Create(ctx, schedule, revision); !errors.Is(err, context.Canceled) {
		t.Fatalf("create must refuse the cancelled context, got %v", err)
	}
	if _, err := store.Get(ctx, schedule.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("get must refuse the cancelled context, got %v", err)
	}
	if _, err := store.GetOwned(ctx, schedule.ID, owner); !errors.Is(err, context.Canceled) {
		t.Fatalf("get owned must refuse the cancelled context, got %v", err)
	}
	if _, err := store.GetRevision(ctx, schedule.ID, revision.Number); !errors.Is(err, context.Canceled) {
		t.Fatalf("get revision must refuse the cancelled context, got %v", err)
	}
	if _, err := store.ListByOwner(ctx, schedmodel.OwnerQuery{Owner: owner}); !errors.Is(err, context.Canceled) {
		t.Fatalf("list by owner must refuse the cancelled context, got %v", err)
	}
	if _, err := store.CountActiveByOwner(ctx, owner); !errors.Is(err, context.Canceled) {
		t.Fatalf("count active must refuse the cancelled context, got %v", err)
	}
	if _, err := store.CountRevisionsSince(ctx, owner, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("count revisions must refuse the cancelled context, got %v", err)
	}
	if err := store.AppendRevision(ctx, schedule.ID, revision, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("append revision must refuse the cancelled context, got %v", err)
	}
	if err := store.Pause(ctx, schedule.ID, owner); !errors.Is(err, context.Canceled) {
		t.Fatalf("pause must refuse the cancelled context, got %v", err)
	}
	if err := store.Resume(ctx, schedule.ID, owner, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("resume must refuse the cancelled context, got %v", err)
	}
	if err := store.Cancel(ctx, schedule.ID, owner); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel must refuse the cancelled context, got %v", err)
	}
	if err := store.Complete(ctx, schedule.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("complete must refuse the cancelled context, got %v", err)
	}
	if _, err := store.Fire(ctx, schedmodel.FireRequest{ScheduleID: schedule.ID}); !errors.Is(err, context.Canceled) {
		t.Fatalf("fire must refuse the cancelled context, got %v", err)
	}
	if _, err := store.FindDue(ctx, time.Now(), 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("find due must refuse the cancelled context, got %v", err)
	}
	if err := store.MarkDispatched(ctx, schedmodel.ScheduleID(schedule.ID), time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("mark dispatched must refuse the cancelled context, got %v", err)
	}
	if err := store.MarkSkipped(ctx, schedmodel.ScheduleID(schedule.ID), schedmodel.SkipUsefulness, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("mark skipped must refuse the cancelled context, got %v", err)
	}
	if _, err := store.FindRecoverable(ctx, schedmodel.RecoveryQuery{Now: time.Now(), GraceBefore: time.Second, Limit: 1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("find recoverable must refuse the cancelled context, got %v", err)
	}
	if _, err := store.OccurrenceStates(ctx, schedule.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("occurrence states must refuse the cancelled context, got %v", err)
	}
	if _, err := store.RecalculateDue(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("recalculate due must refuse the cancelled context, got %v", err)
	}
	if _, err := store.PruneOccurrences(ctx, time.Now(), 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("prune occurrences must refuse the cancelled context, got %v", err)
	}
	if _, err := store.PruneEnded(ctx, time.Now(), 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("prune ended must refuse the cancelled context, got %v", err)
	}
	if _, err := store.DeleteAllByOwner(ctx, owner); !errors.Is(err, context.Canceled) {
		t.Fatalf("delete all must refuse the cancelled context, got %v", err)
	}
}

// TestCreateRejectsRevisionMismatch proves the pair check runs before the
// transaction: a revision that names another schedule can never write into
// the record it does not belong to.
func TestCreateRejectsRevisionMismatch(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool, testAccess(), testStamp())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	schedule, revision := fixtureSchedule(t)
	revision.ScheduleID = schedmodel.ScheduleID([16]byte{9})
	err = store.Create(context.Background(), schedule, revision)
	if err == nil {
		t.Fatal("a revision naming another schedule must be rejected")
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != codeRevisionMismatch {
		t.Fatalf("the revision mismatch must carry %s, got %q (%v)",
			codeRevisionMismatch, code, err)
	}
}

// TestWrapStoreClassifiesRawErrors proves raw store errors surface under the
// store fault's stable code: a caller never sees an unclassified database
// error, and the cause stays attached for the fault chain.
func TestWrapStoreClassifiesRawErrors(t *testing.T) {
	raw := errors.New("raw store failure")
	wrapped := wrapStore(raw)
	if wrapped == nil {
		t.Fatal("a raw error must wrap, not vanish")
	}
	code, ok := faults.CodeOf(wrapped)
	if !ok || code != codeStoreFault {
		t.Fatalf("a raw store error must carry %s, got %q (%v)", codeStoreFault, code, wrapped)
	}
	if !errors.Is(wrapped, raw) {
		t.Fatalf("the cause must stay attached, got %v", wrapped)
	}
	if wrapStore(nil) != nil {
		t.Fatal("wrapping nil must answer nil so checked errors stay quiet")
	}
}
