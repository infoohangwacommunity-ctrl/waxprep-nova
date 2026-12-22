// The lost-lease tests prove the fencing story end to end: a worker whose
// renewal fails stops before completing, nothing is written for the run, the
// reaper recovers the record with a raised fence, the job runs again, and the
// stale worker's completion is rejected by the fence.

package jobs

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/memstore"
)

// renewConflictStore fails the first lease renewal with the fence sentinel,
// then delegates: the first run loses its lease, the second keeps it.
type renewConflictStore struct {
	*memstore.Store
	failFirstRenewal atomic.Bool
}

// Renew answers the injected fence conflict once, then delegates.
func (s *renewConflictStore) Renew(ctx context.Context, id JobID, fence uint64, lease time.Duration) error {
	if s.failFirstRenewal.CompareAndSwap(true, false) {
		return jobmodel.ErrFenceConflict
	}
	return s.Store.Renew(ctx, id, fence, lease)
}

// runActive reports whether the engine still counts the job as running, the
// white-box observation that a lost-lease run has fully finished.
func (h *engineHarness) runActive(id JobID) bool {
	h.engine.mu.Lock()
	defer h.engine.mu.Unlock()
	_, active := h.engine.running[id]
	return active
}

// TestLostLeaseAbandonsRunAndReaperRecovers proves the whole lost-lease
// sequence: the failed renewal cancels the handler with the lost-lease
// cause, no completion and no attempt row are written for the abandoned run,
// the lost-lease counter records it, the reaper later returns the record to
// pending with a raised fence, the job is claimed and completes again, and
// the stale worker's fence can never complete anything.
func TestLostLeaseAbandonsRunAndReaperRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var inner *renewConflictStore
		var runs atomic.Int32
		var observed struct {
			mu    sync.Mutex
			cause error
		}
		handleLostLease := func(ctx context.Context, run Run) Result {
			if runs.Add(1) == 1 {
				select {
				case <-ctx.Done():
					observed.mu.Lock()
					observed.cause = context.Cause(ctx)
					observed.mu.Unlock()
					return Result{Fault: ctx.Err()}
				case <-time.After(60 * time.Second):
					return Result{Outcome: OutcomeDone}
				}
			}
			return Result{Outcome: OutcomeDone}
		}
		parts, reader := metricEngineParts([]Registration{
			kindRegistration(testKind, technicalPolicy(), handleLostLease),
		})
		parts.wrap = func(m *memstore.Store) jobmodel.Store {
			inner = &renewConflictStore{Store: m}
			inner.failFirstRenewal.Store(true)
			return inner
		}
		h := buildEngine(t, parts)
		id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		mustStart(t, h.engine)
		// The run is claimed, the first renewal fails, and the handler is
		// cancelled with the lost-lease cause. The abandoned run writes
		// nothing: the record stays running with no attempt row.
		waitFor(t, "the claimed run to start", 30*time.Second, func() bool { return h.runActive(id) })
		waitFor(t, "the lost-lease run to end", 60*time.Second, func() bool { return !h.runActive(id) })
		job := getJob(t, h.store, id)
		if job.State != StateRunning {
			t.Fatalf("abandoned run state = %q, want the record left running", job.State)
		}
		if job.Attempts != 1 {
			t.Fatalf("abandoned run attempts = %d, want the spent claim kept", job.Attempts)
		}
		if rows := attemptRows(t, h.store, id); len(rows) != 0 {
			t.Fatalf("abandoned run wrote %d attempt rows, want none", len(rows))
		}
		observed.mu.Lock()
		cause := observed.cause
		observed.mu.Unlock()
		var typed stopCause
		if !errors.As(cause, &typed) || typed.cause != jobmodel.CancelLostLease {
			t.Fatalf("handler cancellation cause = %v, want the typed lost-lease cause", cause)
		}
		if lost := counterTotal(t, reader, "waxprep_jobs_lost_leases_total"); lost < 1 {
			t.Fatalf("lost-lease counter = %d, want at least one recorded loss", lost)
		}
		// The reaper owns the record from here: after the lease lapses it
		// returns the job to pending with a raised fence and no owner.
		waitFor(t, "the reaper to recover the lapsed lease", 60*time.Second, func() bool {
			recovered, err := h.store.Get(context.Background(), id)
			return err == nil && recovered.State == StatePending && recovered.Fence > 1
		})
		recovered := getJob(t, h.store, id)
		if recovered.LeaseOwner != "" {
			t.Fatalf("recovered job still names a lease owner %q", recovered.LeaseOwner)
		}
		// The claimer picks the recovered job up again and the second run,
		// which keeps its lease, completes.
		waitFor(t, "the recovered job to succeed on its second run", 60*time.Second,
			jobStateIs(h.store, id, StateSucceeded))
		final := getJob(t, h.store, id)
		if got := runs.Load(); got != 2 {
			t.Fatalf("handler ran %d times, want the abandoned run plus the recovery run", got)
		}
		// The stale worker's completion, carrying the first run's fence, is
		// rejected: the fence is the whole guard.
		stale := Completion{
			JobID:          id,
			Fence:          1,
			Outcome:        StateSucceeded,
			Attempt:        1,
			AttemptOutcome: AttemptSucceeded,
		}
		if err := h.store.Complete(context.Background(), stale); !errors.Is(err, jobmodel.ErrFenceConflict) {
			t.Fatalf("stale completion error = %v, want ErrFenceConflict", err)
		}
		if final.Fence < 3 {
			t.Fatalf("final fence = %d, want the recovery and re-claim raises", final.Fence)
		}
		// Only the second, successful run wrote an attempt row, numbered two:
		// the abandoned first attempt never recorded one.
		rows := attemptRows(t, h.store, id)
		if len(rows) != 1 || rows[0].Outcome != AttemptSucceeded || rows[0].Attempt != 2 {
			t.Fatalf("attempt rows after the recovery run = %+v, want the single row numbered two",
				rows)
		}
		stopEngine(t, h.engine, stopBudget)
	})
}
