// The housekeeping tests prove the maintenance loop and retention pruning:
// the engine self-enqueues its maintenance job on the interval under the
// fixed idempotency key, repeats are absorbed while the record exists, the
// registered maintenance handler can drive the engine's own Prune, and Prune
// removes exactly the finished records older than the retention window.

package jobs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
)

// holdMaintenancePolicy returns a maintenance policy parked in the hold
// queue the engine does not serve, so the maintenance record stays pending
// and the test can observe it directly.
func holdMaintenancePolicy() Policy {
	policy := technicalPolicy()
	policy.Queue = holdQueue
	return policy
}

// stateCounts reads the record counts per state.
func stateCounts(t *testing.T, h *engineHarness) map[State]int {
	t.Helper()
	counts, err := h.store.CountByState(context.Background())
	if err != nil {
		t.Fatalf("count by state: %v", err)
	}
	return counts
}

// totalRecords sums the per-state counts.
func totalRecords(counts map[State]int) int {
	total := 0
	for _, count := range counts {
		total += count
	}
	return total
}

// TestMaintenanceEnqueuesPendingJobIdempotently proves the engine
// self-enqueues its housekeeping job after the maintenance interval, that
// the record carries the fixed technical envelope (kind, idempotency key,
// payload version and payload), and that the next interval's enqueue is
// absorbed while the record exists: no duplicate is ever created.
func TestMaintenanceEnqueuesPendingJobIdempotently(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		settings := testSettings()
		settings.MaintenanceInterval = 60 * time.Second
		h := buildEngine(t, engineParts{
			settings: settings,
			regs: []Registration{kindRegistration(KindMaintenance, holdMaintenancePolicy(),
				doneHandler())},
		})
		mustStart(t, h.engine)
		// After one interval exactly one pending record exists. The engine
		// does not serve the hold queue, so the claimer leaves it pending.
		synctest.Sleep(61 * time.Second)
		waitFor(t, "the pending maintenance job", 30*time.Second, func() bool {
			counts := stateCounts(t, h)
			return totalRecords(counts) == 1 && counts[StatePending] == 1
		})
		// After a second interval the record still exists, so the tick's
		// enqueue is absorbed and no duplicate appears.
		synctest.Sleep(61 * time.Second)
		counts := stateCounts(t, h)
		if totalRecords(counts) != 1 || counts[StatePending] != 1 {
			t.Fatalf("maintenance records after two intervals = %v, want exactly one pending",
				counts)
		}
		// Claim the parked record directly to inspect its envelope; only a
		// due pending job of the hold queue can be claimed, which is itself
		// the proof the record was pending and due.
		claimed, ok, err := h.store.Claim(context.Background(), ClaimRequest{
			Worker:        WorkerID("test-housekeeper"),
			Queues:        []Queue{holdQueue},
			LeaseDuration: 30 * time.Second,
		})
		if err != nil || !ok {
			t.Fatalf("claim the parked maintenance job: ok=%v err=%v", ok, err)
		}
		if claimed.Kind != KindMaintenance {
			t.Fatalf("maintenance job kind = %q, want %q", claimed.Kind, KindMaintenance)
		}
		if claimed.IdempotencyKey != maintenanceIdempotencyKey {
			t.Fatalf("maintenance idempotency key = %q, want the fixed %q",
				claimed.IdempotencyKey, maintenanceIdempotencyKey)
		}
		if claimed.PayloadVersion != maintenancePayloadVersion ||
			string(claimed.Payload) != maintenancePayloadJSON {
			t.Fatalf("maintenance payload = %q v%d, want the fixed %q v%d",
				claimed.Payload, claimed.PayloadVersion,
				maintenancePayloadJSON, maintenancePayloadVersion)
		}
		if claimed.RunAt.Before(time.Now().Add(-2 * time.Minute)) {
			t.Fatalf("maintenance run time %v is far in the past", claimed.RunAt)
		}
		counts = stateCounts(t, h)
		if totalRecords(counts) != 1 || counts[StateRunning] != 1 {
			t.Fatalf("records after claiming the maintenance job = %v, want the single record",
				counts)
		}
		stopEngine(t, h.engine, stopBudget)
	})
}

// TestMaintenanceHandlerPrunesOldFinishedRecords proves the served-path
// maintenance job: the locally registered maintenance handler runs, drives
// the engine's own Prune, and one old finished record is removed while the
// maintenance job itself completes. The next interval's enqueue is absorbed
// while the finished record exists, so the handler runs exactly once.
func TestMaintenanceHandlerPrunesOldFinishedRecords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		settings := testSettings()
		settings.MaintenanceInterval = 60 * time.Second
		settings.Retention = 30 * time.Second
		victimPolicy := technicalPolicy()
		victimPolicy.MaxAttempts = 1
		var engineRef *Engine
		var observed struct {
			mu     sync.Mutex
			calls  int
			pruned int64
		}
		maintenance := kindRegistration(KindMaintenance, technicalPolicy(),
			func(ctx context.Context, run Run) Result {
				pruned, err := engineRef.Prune(ctx)
				observed.mu.Lock()
				observed.calls++
				observed.pruned = pruned
				observed.mu.Unlock()
				if err != nil {
					return Result{Fault: faults.Wrap(err, faults.CategoryInternal,
						"TEST-PRUNE-FAULT", "the maintenance prune failed")}
				}
				return Result{Outcome: OutcomeDone}
			})
		victim := kindRegistration(Kind("test.prune-victim"), victimPolicy,
			func(context.Context, Run) Result {
				return Result{Fault: faults.New(faults.CategoryValidation,
					"TEST-VICTIM-FAULT", "the victim fails at once")}
			})
		h := buildEngine(t, engineParts{settings: settings, regs: []Registration{maintenance, victim}})
		engineRef = h.engine
		victimID := enqueue(t, h.engine, Kind("test.prune-victim"), []byte(payloadJSON))
		mustStart(t, h.engine)
		waitFor(t, "the victim job to fail", 30*time.Second, jobStateIs(h.store, victimID, StateFailed))
		// After the maintenance interval the engine self-enqueues the
		// housekeeping job, the claimer runs it, and its prune removes the
		// failed record, which is older than the retention window by then.
		synctest.Sleep(61 * time.Second)
		waitFor(t, "the maintenance handler to prune the old victim", 30*time.Second,
			func() bool {
				observed.mu.Lock()
				defer observed.mu.Unlock()
				return observed.calls == 1 && observed.pruned == 1
			})
		if _, err := h.store.Get(context.Background(), victimID); !errors.Is(err, jobmodel.ErrNotFound) {
			t.Fatalf("the pruned victim is still readable: %v", err)
		}
		// A second interval passes: the finished maintenance record still
		// holds the idempotency key, so the tick is absorbed and the handler
		// runs no second time.
		synctest.Sleep(61 * time.Second)
		counts := stateCounts(t, h)
		if totalRecords(counts) != 1 || counts[StateSucceeded] != 1 {
			t.Fatalf("records after two maintenance intervals = %v, want only the finished maintenance job",
				counts)
		}
		observed.mu.Lock()
		calls, pruned := observed.calls, observed.pruned
		observed.mu.Unlock()
		if calls != 1 {
			t.Fatalf("maintenance handler ran %d times, want the absorbed repeats to run it once", calls)
		}
		if pruned != 1 {
			t.Fatalf("maintenance prune removed %d records, want 1", pruned)
		}
		stopEngine(t, h.engine, stopBudget)
	})
}

// TestPruneRemovesOnlyOldFinishedRecords proves the engine's own retention
// housekeeping directly: finished records older than the retention window
// are deleted with their attempts, newer finished records and pending records
// survive, and the count answers honestly.
func TestPruneRemovesOnlyOldFinishedRecords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		settings := testSettings()
		settings.Retention = 30 * time.Second
		victimPolicy := technicalPolicy()
		victimPolicy.MaxAttempts = 1
		h := buildEngine(t, engineParts{
			settings: settings,
			regs: []Registration{kindRegistration(Kind("test.prune-victim"), victimPolicy,
				func(context.Context, Run) Result {
					return Result{Fault: faults.New(faults.CategoryValidation,
						"TEST-VICTIM-FAULT", "the victim fails at once")}
				})},
		})
		old := enqueue(t, h.engine, Kind("test.prune-victim"), []byte(payloadJSON))
		mustStart(t, h.engine)
		waitFor(t, "the old victim to fail", 30*time.Second, jobStateIs(h.store, old, StateFailed))
		// Let the failed record age past the retention window, then finish
		// a fresh victim and enqueue a pending survivor that is never due.
		synctest.Sleep(35 * time.Second)
		fresh := enqueue(t, h.engine, Kind("test.prune-victim"), []byte(payloadJSON))
		waitFor(t, "the fresh victim to fail", 30*time.Second, jobStateIs(h.store, fresh, StateFailed))
		pending, err := h.engine.Enqueue(context.Background(), EnqueueRequest{
			Kind:           Kind("test.prune-victim"),
			PayloadVersion: 1,
			Payload:        []byte(payloadJSON),
			RunAt:          time.Now().Add(10 * time.Minute),
		})
		if err != nil {
			t.Fatalf("enqueue the pending survivor: %v", err)
		}
		pruned, err := h.engine.Prune(context.Background())
		if err != nil {
			t.Fatalf("prune: %v", err)
		}
		if pruned != 1 {
			t.Fatalf("prune removed %d records, want exactly the aged victim", pruned)
		}
		if _, err := h.store.Get(context.Background(), old); !errors.Is(err, jobmodel.ErrNotFound) {
			t.Fatalf("the aged victim survived pruning: %v", err)
		}
		if job := getJob(t, h.store, fresh); job.State != StateFailed {
			t.Fatalf("the fresh victim state = %q, want failed and kept", job.State)
		}
		if job := getJob(t, h.store, pending); job.State != StatePending {
			t.Fatalf("the pending survivor state = %q, want pending and kept", job.State)
		}
		// A second pass finds nothing new to delete.
		pruned, err = h.engine.Prune(context.Background())
		if err != nil {
			t.Fatalf("second prune: %v", err)
		}
		if pruned != 0 {
			t.Fatalf("second prune removed %d records, want 0", pruned)
		}
		stopEngine(t, h.engine, stopBudget)
	})
}
