// The stop tests prove the shutdown contract: Stop stops claiming at once,
// gives its budget minus the drain reserve to in-flight handlers, refunds
// their attempts as they yield with the shutdown outcome, returns by its
// deadline even when a stubborn handler will not yield — abandoning the run
// to its lease — releases claims that never reached a worker, and leaves no
// goroutine behind for well-behaved handlers.

package jobs

import (
	"context"
	"runtime"
	"testing"
	"testing/synctest"
	"time"
)

// TestStopDrainsWithinBudgetAndRefunds proves the drain: several slow
// handlers in flight, Stop returns within its budget, and every drained job
// returns to pending with its attempt refunded and recorded as a shutdown
// attempt.
func TestStopDrainsWithinBudgetAndRefunds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := buildEngine(t, engineParts{regs: []Registration{
			kindRegistration(testKind, technicalPolicy(), func(ctx context.Context, _ Run) Result {
				<-ctx.Done()
				return Result{Fault: ctx.Err()}
			}),
		}})
		ids := []JobID{
			enqueue(t, h.engine, testKind, []byte(payloadJSON)),
			enqueue(t, h.engine, testKind, []byte(payloadJSON)),
			enqueue(t, h.engine, testKind, []byte(payloadJSON)),
		}
		mustStart(t, h.engine)
		allRunning := func() bool {
			for _, id := range ids {
				if !jobStateIs(h.store, id, StateRunning)() {
					return false
				}
			}
			return true
		}
		waitFor(t, "all three jobs running", 30*time.Second, allRunning)
		stopEngine(t, h.engine, stopBudget)
		now := time.Now()
		for _, id := range ids {
			job := getJob(t, h.store, id)
			if job.State != StatePending {
				t.Fatalf("drained job state = %q, want pending", job.State)
			}
			if job.Attempts != 0 || job.Refunds != 1 {
				t.Fatalf("drained job attempts=%d refunds=%d, want the attempt refunded",
					job.Attempts, job.Refunds)
			}
			// The release must point at the stop instant, so a later start
			// claims the refunded jobs at once.
			if job.RunAt.After(now) {
				t.Fatalf("released job run time %v is in the future", job.RunAt)
			}
			assertOutcomes(t, h.store, id, AttemptShutdown)
		}
	})
}

// TestStopAbandonsStubbornHandlerAndReturnsInTime proves the abandonment
// design: with one stubborn handler that ignores its context, Stop still
// returns by its deadline, the well-behaved sibling is refunded, and the
// abandoned job stays running with a lapsed lease once the clock passes it —
// exactly the state any later start's reaper recovers. The stubborn
// handler's goroutine is left to finish harmlessly when the test releases it.
func TestStopAbandonsStubbornHandlerAndReturnsInTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		settings := testSettings()
		settings.Slots = 2
		// The stubborn handler blocks on the harness release channel,
		// which cleanup closes, so the abandoned goroutine always
		// ends before the bubble tears down.
		releases := make(chan struct{})
		h := buildEngine(t, engineParts{
			settings: settings,
			release:  releases,
			regs: []Registration{
				// The yielding kind watches its context like a
				// well-behaved handler must.
				kindRegistration(Kind("test.stop-yielding"), technicalPolicy(),
					func(ctx context.Context, _ Run) Result {
						<-ctx.Done()
						return Result{Fault: ctx.Err()}
					}),
				// The stubborn kind deliberately ignores its context: it
				// leaves only when the cleanup releases it, which is the
				// exact shape of a handler that will not yield to a drain.
				kindRegistration(Kind("test.stop-stubborn"), technicalPolicy(),
					func(context.Context, Run) Result {
						<-releases
						return Result{Outcome: OutcomeDone}
					}),
			},
		})
		yielding := enqueue(t, h.engine, Kind("test.stop-yielding"), []byte(payloadJSON))
		stubborn := enqueue(t, h.engine, Kind("test.stop-stubborn"), []byte(payloadJSON))
		mustStart(t, h.engine)
		waitFor(t, "both jobs running", 30*time.Second, func() bool {
			return jobStateIs(h.store, yielding, StateRunning)() &&
				jobStateIs(h.store, stubborn, StateRunning)()
		})
		stopEngine(t, h.engine, stopBudget)
		// The yielding job was refunded to pending; the stubborn job was
		// abandoned: nothing was written for it, so it still runs.
		job := getJob(t, h.store, yielding)
		if job.State != StatePending || job.Attempts != 0 || job.Refunds != 1 {
			t.Fatalf("yielding job after stop: state=%q attempts=%d refunds=%d, want refunded pending",
				job.State, job.Attempts, job.Refunds)
		}
		assertOutcomes(t, h.store, yielding, AttemptShutdown)
		job = getJob(t, h.store, stubborn)
		if job.State != StateRunning {
			t.Fatalf("abandoned job state = %q, want running with no completion", job.State)
		}
		if rows := attemptRows(t, h.store, stubborn); len(rows) != 0 {
			t.Fatalf("abandoned job wrote %d attempt rows, want none", len(rows))
		}
		// Once the fake clock passes the lease, the abandoned job is exactly
		// in the lapsed state a reaper recovers; this engine is stopped, so
		// nothing recovers it and the observation is stable.
		synctest.Sleep(35 * time.Second)
		job = getJob(t, h.store, stubborn)
		if job.State != StateRunning {
			t.Fatalf("abandoned job state after the lease lapsed = %q, want still running", job.State)
		}
		if !job.LeaseExpiresAt.Before(time.Now()) {
			t.Fatalf("abandoned job lease expires at %v, want it already lapsed", job.LeaseExpiresAt)
		}
	})
}

// TestStopReleasesClaimsThatNeverReachedAWorker proves claims parked in the
// worker handoff at stop time are released to pending with refunded
// attempts: a job queued behind busy workers never runs and never loses its
// budget to the shutdown.
func TestStopReleasesClaimsThatNeverReachedAWorker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		settings := testSettings()
		settings.Slots = 2
		h := buildEngine(t, engineParts{settings: settings, regs: []Registration{
			kindRegistration(testKind, technicalPolicy(), func(ctx context.Context, _ Run) Result {
				<-ctx.Done()
				return Result{Fault: ctx.Err()}
			}),
		}})
		first := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		second := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		queued := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		mustStart(t, h.engine)
		waitFor(t, "all three claims held", 30*time.Second, func() bool {
			return jobStateIs(h.store, first, StateRunning)() &&
				jobStateIs(h.store, second, StateRunning)() &&
				jobStateIs(h.store, queued, StateRunning)()
		})
		stopEngine(t, h.engine, stopBudget)
		// The queued claim was released without ever running.
		job := getJob(t, h.store, queued)
		if job.State != StatePending || job.Attempts != 0 || job.Refunds != 1 {
			t.Fatalf("queued claim after stop: state=%q attempts=%d refunds=%d, want released pending",
				job.State, job.Attempts, job.Refunds)
		}
		assertOutcomes(t, h.store, queued, AttemptShutdown)
		// The two running claims drained through the refund path too.
		for _, id := range []JobID{first, second} {
			job := getJob(t, h.store, id)
			if job.State != StatePending || job.Attempts != 0 || job.Refunds != 1 {
				t.Fatalf("drained claim after stop: state=%q attempts=%d refunds=%d",
					job.State, job.Attempts, job.Refunds)
			}
		}
	})
}

// TestStopLeavesNoGoroutinesBehind proves a full work cycle ends without
// goroutine leaks: after well-behaved jobs complete and Stop returns, the
// goroutine count returns to its pre-start baseline.
func TestStopLeavesNoGoroutinesBehind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := buildEngine(t, engineParts{regs: []Registration{
			kindRegistration(testKind, technicalPolicy(), doneHandler()),
		}})
		baseline := runtime.NumGoroutine()
		first := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		second := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		mustStart(t, h.engine)
		waitFor(t, "first job succeeded", 30*time.Second, jobStateIs(h.store, first, StateSucceeded))
		waitFor(t, "second job succeeded", 30*time.Second, jobStateIs(h.store, second, StateSucceeded))
		stopEngine(t, h.engine, stopBudget)
		// Give the exited loops a bounded settle window on the fake clock,
		// then require the count to be back at the baseline.
		for sample := 0; sample < 200; sample++ {
			if runtime.NumGoroutine() <= baseline {
				break
			}
			synctest.Sleep(10 * time.Millisecond)
		}
		if got := runtime.NumGoroutine(); got > baseline {
			t.Fatalf("goroutines after stop = %d, want the baseline %d", got, baseline)
		}
	})
}
