// The effect-safety tests prove the once-only story: BeginEffect persists
// the flag before the handler acts, a permanently faulting once-only job
// fails with the effect recorded, and a lapsed lease after the effect
// started leaves the job uncertain for a deliberate requeue, with the
// uncertain outcome counted on the reaper's own metric.

package jobs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
)

// onceOnlyPolicy returns a once-only policy for the served queue.
func onceOnlyPolicy() Policy {
	policy := technicalPolicy()
	policy.Effect = EffectOnceOnly
	return policy
}

// TestBeginEffectThenPermanentFaultFails proves the effect gate through a
// normal run: the handler calls BeginEffect, the flag is persisted before the
// verdict, and the permanent failure leaves the record failed with the effect
// started — never silently repeated. A deliberate requeue then returns the
// failed job to pending under the operator's code.
func TestBeginEffectThenPermanentFaultFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var began atomic.Bool
		var beginErr atomic.Value
		h := buildEngine(t, engineParts{regs: []Registration{
			kindRegistration(testKind, onceOnlyPolicy(), func(_ context.Context, run Run) Result {
				err := run.BeginEffect()
				// Wrap the error in a struct so a nil result stays storable.
				beginErr.Store(struct{ err error }{err})
				began.Store(true)
				return Result{Fault: faults.New(faults.CategoryValidation,
					"TEST-EFFECT-FAULT", "the irreversible effect was attempted")}
			}),
		}})
		id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		mustStart(t, h.engine)
		waitFor(t, "once-only job failed after the effect started", 30*time.Second,
			jobStateIs(h.store, id, StateFailed))
		if !began.Load() {
			t.Fatal("the handler never ran")
		}
		if stored, ok := beginErr.Load().(struct{ err error }); !ok || stored.err != nil {
			t.Fatalf("BeginEffect returned an error: %v", stored.err)
		}
		job := getJob(t, h.store, id)
		if !job.EffectStarted {
			t.Fatal("the failed once-only record does not carry the started effect flag")
		}
		if job.FaultCode != "TEST-EFFECT-FAULT" {
			t.Fatalf("fault code = %q, want the handler's code", job.FaultCode)
		}
		assertOutcomes(t, h.store, id, AttemptFailed)
		// Stop the engine first so the requeued job is not claimed again
		// before its state is inspected: the requeue is the operator's
		// decision, proved here as a pure store transition.
		stopEngine(t, h.engine, stopBudget)
		if err := h.engine.Requeue(context.Background(), id, "TEST-REQUEUE-CODE"); err != nil {
			t.Fatalf("requeue failed once-only job: %v", err)
		}
		job = getJob(t, h.store, id)
		if job.State != StatePending || job.FaultCode != "TEST-REQUEUE-CODE" {
			t.Fatalf("after requeue state=%q code=%q, want pending with the requeue code",
				job.State, job.FaultCode)
		}
		if job.Fence < 2 {
			t.Fatalf("requeued job fence = %d, want it raised by the requeue", job.Fence)
		}
	})
}

// TestOnceOnlyEffectStartedLapsedBecomesUncertain proves the crash path: a
// worker that claimed a once-only job and recorded the effect start, then
// died without renewing or completing, leaves the record for the reaper,
// which moves it to uncertain, counts it on the uncertain metric, and raises
// the fence so the dead worker's completion is rejected. A deliberate
// requeue then lets the job run again.
func TestOnceOnlyEffectStartedLapsedBecomesUncertain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parts, reader := metricEngineParts([]Registration{
			kindRegistration(testKind, onceOnlyPolicy(), func(context.Context, Run) Result {
				return Result{Outcome: OutcomeDone}
			}),
		})
		h := buildEngine(t, parts)
		id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		// Simulate the crashed worker exactly: claim the job directly with
		// the store's own clock, record the effect start through the same
		// gate the engine uses, and leave the lease to lapse. The engine's
		// claimer never sees the job because it is already running.
		claimed, ok, err := h.store.Claim(context.Background(), ClaimRequest{
			Worker:        WorkerID("test-crashed-worker"),
			Queues:        []Queue{testQueue},
			LeaseDuration: 30 * time.Second,
		})
		if err != nil || !ok {
			t.Fatalf("manual claim for the crash simulation: ok=%v err=%v", ok, err)
		}
		if claimed.ID != id {
			t.Fatalf("claim returned a different job than the enqueued one")
		}
		if err := h.store.MarkEffectStarted(context.Background(), id, claimed.Fence); err != nil {
			t.Fatalf("mark effect started: %v", err)
		}
		mustStart(t, h.engine)
		// The lease lapses on the store's clock; the reaper then faces a
		// once-only job whose effect started and must move it to uncertain.
		waitFor(t, "the reaper to move the lapsed once-only job to uncertain", 60*time.Second,
			jobStateIs(h.store, id, StateUncertain))
		job := getJob(t, h.store, id)
		if job.Fence <= claimed.Fence {
			t.Fatalf("uncertain job fence = %d, want it raised past the crashed worker's %d",
				job.Fence, claimed.Fence)
		}
		if job.LeaseOwner != "" {
			t.Fatalf("uncertain job still names a lease owner %q", job.LeaseOwner)
		}
		if counted := counterTotal(t, reader, "waxprep_jobs_uncertain_total"); counted < 1 {
			t.Fatalf("uncertain counter = %d, want the recovery recorded", counted)
		}
		// The dead worker's completion is rejected: the fence was raised.
		stale := Completion{
			JobID:          id,
			Fence:          claimed.Fence,
			Outcome:        StateSucceeded,
			Attempt:        1,
			AttemptOutcome: AttemptSucceeded,
		}
		if err := h.store.Complete(context.Background(), stale); !errors.Is(err, jobmodel.ErrFenceConflict) {
			t.Fatalf("stale completion error = %v, want ErrFenceConflict", err)
		}
		// Uncertain is terminal for the engine: only a deliberate requeue
		// leaves it, and the requeued job then runs again.
		if err := h.engine.Requeue(context.Background(), id, "TEST-UNCERTAIN-REQUEUE"); err != nil {
			t.Fatalf("requeue uncertain job: %v", err)
		}
		waitFor(t, "requeued job to complete", 60*time.Second, jobStateIs(h.store, id, StateSucceeded))
		stopEngine(t, h.engine, stopBudget)
	})
}
