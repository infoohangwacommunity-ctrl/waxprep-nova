// The state machine tests prove the engine's full verdict table from the
// research document: done, snooze and its limit, retry advice with bounded
// backoff and honoured recommended delays, permanent faults, exhausted
// budgets, deadlines, the run timeout, and both cancellation paths. Every
// run is driven through the real claimer, workers, leases and reaper on the
// bubble clock, so the tests prove the engine's loops, not just the verdict
// functions.

package jobs

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/memstore"
)

// jitterRecorder records the ceilings the engine hands the jitter source and
// answers a fixed fraction of each ceiling, so backoff assertions are exact.
type jitterRecorder struct {
	mu   sync.Mutex
	caps []time.Duration
}

// jitter returns a quarter of the requested ceiling: a fixed delay inside
// [0, ceiling), deterministic per ceiling.
func (j *jitterRecorder) jitter(cap time.Duration) time.Duration {
	j.mu.Lock()
	j.caps = append(j.caps, cap)
	j.mu.Unlock()
	return cap / 4
}

// ceilings returns the recorded ceilings in order.
func (j *jitterRecorder) ceilings() []time.Duration {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]time.Duration(nil), j.caps...)
}

// zeroJitter answers zero delay so retried jobs are due again at once.
func zeroJitter(time.Duration) time.Duration { return 0 }

// assertOutcomes proves the attempt history is exactly the wanted outcome
// sequence, numbered from one.
func assertOutcomes(t *testing.T, store *memstore.Store, id JobID, want ...AttemptOutcome) {
	t.Helper()
	rows, err := store.Attempts(context.Background(), id)
	if err != nil {
		t.Fatalf("read attempts: %v", err)
	}
	if len(rows) != len(want) {
		t.Fatalf("attempt row count = %d, want %d", len(rows), len(want))
	}
	for i, row := range rows {
		if row.Attempt != i+1 {
			t.Fatalf("attempt row %d is numbered %d, want %d", i+1, row.Attempt, i+1)
		}
		if row.Outcome != want[i] {
			t.Fatalf("attempt row %d outcome = %q, want %q", i+1, row.Outcome, want[i])
		}
	}
}

// dependencyFault builds the canonical possibly-transient handler fault the
// retry paths must follow.
func dependencyFault() error {
	return faults.New(faults.CategoryDependency, "TEST-DEPENDENCY", "the test dependency is unstable")
}

// TestRunDoneSucceeds proves the Done verdict: the job succeeds, the attempt
// row records the success, and no attempt was spent beyond the one run.
func TestRunDoneSucceeds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := buildEngine(t, engineParts{regs: []Registration{
			kindRegistration(testKind, technicalPolicy(), doneHandler()),
		}})
		id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		mustStart(t, h.engine)
		waitFor(t, "job succeeded", 30*time.Second, jobStateIs(h.store, id, StateSucceeded))
		job := getJob(t, h.store, id)
		if job.Attempts != 1 || job.Refunds != 0 {
			t.Fatalf("succeeded job attempts=%d refunds=%d, want 1/0", job.Attempts, job.Refunds)
		}
		if job.Snoozes != 0 {
			t.Fatalf("succeeded job snoozes = %d, want 0", job.Snoozes)
		}
		assertOutcomes(t, h.store, id, AttemptSucceeded)
		stopEngine(t, h.engine, stopBudget)
	})
}

// TestRunSnoozeRefundsDelaysAndCounts proves the snooze verdict: the attempt
// is refunded, the next run time is exactly the requested delay after the
// handler returned, the consecutive-snooze counter grows, and the job stays
// healthy within the limit.
func TestRunSnoozeRefundsDelaysAndCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const snoozeFor = 30 * time.Second
		var calls atomic.Int32
		var firstEnd atomic.Value
		h := buildEngine(t, engineParts{
			regs: []Registration{
				kindRegistration(testKind, technicalPolicy(), func(context.Context, Run) Result {
					switch calls.Add(1) {
					case 1, 2:
						firstEnd.CompareAndSwap(nil, time.Now())
						return Result{Outcome: OutcomeSnooze, SnoozeFor: snoozeFor}
					default:
						return Result{Outcome: OutcomeDone}
					}
				}),
			},
			opts: []Option{WithJitter(zeroJitter)},
		})
		id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		mustStart(t, h.engine)
		// A fresh job is pending too, so the wait condition must prove the
		// first snooze completed: pending again with one refunded attempt.
		waitFor(t, "first snooze returned to pending", 30*time.Second, func() bool {
			job, err := h.store.Get(context.Background(), id)
			return err == nil && job.State == StatePending && job.Refunds == 1
		})
		job := getJob(t, h.store, id)
		ended, ok := firstEnd.Load().(time.Time)
		if !ok {
			t.Fatal("the handler never recorded its first end time")
		}
		if job.Attempts != 0 || job.Refunds != 1 || job.Snoozes != 1 {
			t.Fatalf("after the first snooze attempts=%d refunds=%d snoozes=%d, want 0/1/1",
				job.Attempts, job.Refunds, job.Snoozes)
		}
		if !job.RunAt.Equal(ended.Add(snoozeFor)) {
			t.Fatalf("next run time = %v, want exactly %v", job.RunAt, ended.Add(snoozeFor))
		}
		// Past the snooze delay the job is claimed and snoozes again: the
		// counter grows and the budget is still not spent.
		synctest.Sleep(snoozeFor + time.Second)
		waitFor(t, "second snooze returned to pending", 30*time.Second, func() bool {
			job, err := h.store.Get(context.Background(), id)
			return err == nil && job.State == StatePending && job.Refunds == 2
		})
		job = getJob(t, h.store, id)
		if job.Attempts != 0 || job.Refunds != 2 || job.Snoozes != 2 {
			t.Fatalf("after the second snooze attempts=%d refunds=%d snoozes=%d, want 0/2/2",
				job.Attempts, job.Refunds, job.Snoozes)
		}
		synctest.Sleep(snoozeFor + time.Second)
		waitFor(t, "job succeeds after snoozing within the limit", 30*time.Second,
			jobStateIs(h.store, id, StateSucceeded))
		job = getJob(t, h.store, id)
		if job.Attempts != 1 || job.Refunds != 2 || job.Snoozes != 0 {
			t.Fatalf("succeeded job attempts=%d refunds=%d snoozes=%d, want 1/2/0",
				job.Attempts, job.Refunds, job.Snoozes)
		}
		assertOutcomes(t, h.store, id, AttemptSnoozed, AttemptSnoozed, AttemptSucceeded)
		stopEngine(t, h.engine, stopBudget)
	})
}

// TestRunSnoozeLimitFails proves a job that snoozes more times in a row than
// the limit allows fails with the snooze-limit fault instead of looping
// forever.
func TestRunSnoozeLimitFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		settings := testSettings()
		settings.SnoozeLimit = 2
		h := buildEngine(t, engineParts{
			settings: settings,
			regs: []Registration{kindRegistration(testKind, technicalPolicy(),
				func(context.Context, Run) Result {
					return Result{Outcome: OutcomeSnooze, SnoozeFor: time.Second}
				})},
		})
		id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		mustStart(t, h.engine)
		waitFor(t, "job failed after exceeding the snooze limit", 60*time.Second,
			jobStateIs(h.store, id, StateFailed))
		job := getJob(t, h.store, id)
		if job.FaultCode != "JOBS-SNOOZE-LIMIT" {
			t.Fatalf("fault code = %q, want JOBS-SNOOZE-LIMIT", job.FaultCode)
		}
		if job.Attempts != 1 || job.Refunds != 2 {
			t.Fatalf("failed job attempts=%d refunds=%d, want the final claim kept and two refunded",
				job.Attempts, job.Refunds)
		}
		if job.Snoozes != 0 {
			t.Fatalf("failed job snoozes = %d, want the counter reset by the failure", job.Snoozes)
		}
		assertOutcomes(t, h.store, id, AttemptSnoozed, AttemptSnoozed, AttemptFailed)
		stopEngine(t, h.engine, stopBudget)
	})
}

// TestRunSnoozeInvalidFails proves a snooze without a delay cannot be
// scheduled and fails the job with the invalid-snooze fault.
func TestRunSnoozeInvalidFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := buildEngine(t, engineParts{regs: []Registration{
			kindRegistration(testKind, technicalPolicy(), func(context.Context, Run) Result {
				return Result{Outcome: OutcomeSnooze}
			}),
		}})
		id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		mustStart(t, h.engine)
		waitFor(t, "job failed on the invalid snooze", 30*time.Second, jobStateIs(h.store, id, StateFailed))
		job := getJob(t, h.store, id)
		if job.FaultCode != "JOBS-SNOOZE-INVALID" {
			t.Fatalf("fault code = %q, want JOBS-SNOOZE-INVALID", job.FaultCode)
		}
		assertOutcomes(t, h.store, id, AttemptFailed)
		stopEngine(t, h.engine, stopBudget)
	})
}

// TestRunRetryPossibleBackoffBounds proves a possibly-transient handler fault
// returns the job to pending with a delay inside
// [0, min(BackoffCap, BackoffBase * 2^(spent-1))]: the ceilings handed to the
// jitter source grow exponentially from the base and clamp at the cap, and
// the written delay is the jitter answer. The retry budget then fails the
// job on the attempt that exhausts it.
func TestRunRetryPossibleBackoffBounds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		policy := technicalPolicy()
		policy.MaxAttempts = 5
		jitter := &jitterRecorder{}
		var runs atomic.Int32
		var firstEnd atomic.Value
		h := buildEngine(t, engineParts{
			regs: []Registration{kindRegistration(testKind, policy, func(context.Context, Run) Result {
				runs.Add(1)
				firstEnd.CompareAndSwap(nil, time.Now())
				return Result{Fault: dependencyFault()}
			})},
			opts: []Option{WithJitter(jitter.jitter)},
		})
		id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		mustStart(t, h.engine)
		// The first retry returns to pending with the fixed jitter answer of
		// a quarter of the first ceiling. A fresh job is pending too, so the
		// condition must prove the attempt was spent and the job returned.
		waitFor(t, "first retry returned to pending", 30*time.Second, func() bool {
			job, err := h.store.Get(context.Background(), id)
			return err == nil && job.State == StatePending && job.Attempts == 1
		})
		job := getJob(t, h.store, id)
		ended, ok := firstEnd.Load().(time.Time)
		if !ok {
			t.Fatal("the handler never recorded its end time")
		}
		if !job.RunAt.Equal(ended.Add(time.Second / 4)) {
			t.Fatalf("first retry run time = %v, want exactly a quarter of the first ceiling past the handler's end",
				job.RunAt)
		}
		if job.FaultCode != "TEST-DEPENDENCY" {
			t.Fatalf("pending retry fault code = %q, want the handler's code", job.FaultCode)
		}
		waitFor(t, "job failed once the retry budget was spent", 120*time.Second,
			jobStateIs(h.store, id, StateFailed))
		job = getJob(t, h.store, id)
		if job.FaultCode != "TEST-DEPENDENCY" {
			t.Fatalf("failed job fault code = %q, want the handler's code", job.FaultCode)
		}
		if got := runs.Load(); got != 5 {
			t.Fatalf("handler ran %d times, want 5 (the full retry budget)", got)
		}
		// The ceilings the engine requested: base, base*2, base*4, base*8 for
		// the four retried attempts; the fifth attempt fails before backoff.
		ceilings := jitter.ceilings()
		want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
		if len(ceilings) != len(want) {
			t.Fatalf("jitter ceilings = %v, want %v", ceilings, want)
		}
		for i, cap := range want {
			if ceilings[i] != cap {
				t.Fatalf("jitter ceiling %d = %s, want %s", i+1, ceilings[i], cap)
			}
		}
		assertOutcomes(t, h.store, id, AttemptRetried, AttemptRetried, AttemptRetried, AttemptRetried, AttemptFailed)
		stopEngine(t, h.engine, stopBudget)
	})
}

// TestRunRetryAfterDelayRespectedBeyondCap proves a fault carrying a
// recommended delay is honoured exactly, even beyond the policy's backoff
// cap, and without consulting the jitter source at all.
func TestRunRetryAfterDelayRespectedBeyondCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const recommended = 90 * time.Second
		policy := technicalPolicy()
		policy.BackoffCap = 60 * time.Second
		jitter := &jitterRecorder{}
		var handlerEnd atomic.Value
		h := buildEngine(t, engineParts{
			regs: []Registration{kindRegistration(testKind, policy, func(context.Context, Run) Result {
				handlerEnd.Store(time.Now())
				return Result{Fault: faults.New(faults.CategoryDependency,
					"TEST-RETRY-AFTER", "the test dependency recommends a delay",
					faults.WithDelay(recommended))}
			})},
			opts: []Option{WithJitter(jitter.jitter)},
		})
		id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		mustStart(t, h.engine)
		waitFor(t, "recommended-delay retry returned to pending", 30*time.Second, func() bool {
			job, err := h.store.Get(context.Background(), id)
			return err == nil && job.State == StatePending && job.Attempts == 1
		})
		job := getJob(t, h.store, id)
		ended, ok := handlerEnd.Load().(time.Time)
		if !ok {
			t.Fatal("the handler never recorded its end time")
		}
		if !job.RunAt.Equal(ended.Add(recommended)) {
			t.Fatalf("retry run time = %v, want exactly the recommended %v past the handler's end",
				job.RunAt, ended.Add(recommended))
		}
		if len(jitter.ceilings()) != 0 {
			t.Fatalf("jitter was consulted for a recommended delay: %v", jitter.ceilings())
		}
		assertOutcomes(t, h.store, id, AttemptRetried)
		stopEngine(t, h.engine, stopBudget)
	})
}

// TestRunPermanentFaultsNotRetried proves the never-retry advice classes all
// fail the job on the first attempt: never-retry, caller-cancelled, unknown
// evidence, and a plain unclassified error. None of them spends a second
// attempt, and the unclassified error carries the engine's own code.
func TestRunPermanentFaultsNotRetried(t *testing.T) {
	cases := []struct {
		name     string
		fault    error
		wantCode string
	}{
		{
			name:     "never-retry",
			fault:    faults.New(faults.CategoryValidation, "TEST-NEVER-FAULT", "invalid input"),
			wantCode: "TEST-NEVER-FAULT",
		},
		{
			name:     "caller-cancelled",
			fault:    faults.New(faults.CategoryCancelled, "TEST-CANCEL-FAULT", "caller gave up"),
			wantCode: "TEST-CANCEL-FAULT",
		},
		{
			name:     "unknown-evidence",
			fault:    faults.New(faults.CategoryInternal, "TEST-UNKNOWN-FAULT", "unexpected defect"),
			wantCode: "TEST-UNKNOWN-FAULT",
		},
		{
			name:     "unclassified plain error",
			fault:    errors.New("plain unclassified error"),
			wantCode: "JOBS-UNCLASSIFIED",
		},
	}
	for _, c := range cases {
		c := c
		synctest.Test(t, func(t *testing.T) {
			fault := c.fault
			var runs atomic.Int32
			h := buildEngine(t, engineParts{
				regs: []Registration{kindRegistration(testKind, technicalPolicy(),
					func(context.Context, Run) Result {
						runs.Add(1)
						return Result{Fault: fault}
					})},
				opts: []Option{WithJitter(zeroJitter)},
			})
			id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
			mustStart(t, h.engine)
			waitFor(t, "job failed on the permanent fault", 30*time.Second,
				jobStateIs(h.store, id, StateFailed))
			job := getJob(t, h.store, id)
			if job.FaultCode != c.wantCode {
				t.Fatalf("%s: fault code = %q, want %q", c.name, job.FaultCode, c.wantCode)
			}
			if job.Attempts != 1 || job.Refunds != 0 {
				t.Fatalf("%s: attempts=%d refunds=%d, want the single attempt kept",
					c.name, job.Attempts, job.Refunds)
			}
			if got := runs.Load(); got != 1 {
				t.Fatalf("%s: handler ran %d times, want no retry", c.name, got)
			}
			assertOutcomes(t, h.store, id, AttemptFailed)
			stopEngine(t, h.engine, stopBudget)
		})
	}
}

// TestRunAttemptsExhaustedFails proves the retry budget is the spent count
// Attempts minus Refunds: with three attempts and no refunds, the first two
// faulted runs retry and the third fails.
func TestRunAttemptsExhaustedFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		policy := technicalPolicy()
		policy.MaxAttempts = 3
		var runs atomic.Int32
		h := buildEngine(t, engineParts{
			regs: []Registration{kindRegistration(testKind, policy, func(context.Context, Run) Result {
				runs.Add(1)
				return Result{Fault: dependencyFault()}
			})},
			opts: []Option{WithJitter(zeroJitter)},
		})
		id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		mustStart(t, h.engine)
		waitFor(t, "job failed once the attempts were exhausted", 60*time.Second,
			jobStateIs(h.store, id, StateFailed))
		job := getJob(t, h.store, id)
		if job.Attempts != 3 || job.Refunds != 0 {
			t.Fatalf("failed job attempts=%d refunds=%d, want the full budget spent",
				job.Attempts, job.Refunds)
		}
		if got := runs.Load(); got != 3 {
			t.Fatalf("handler ran %d times, want 3", got)
		}
		assertOutcomes(t, h.store, id, AttemptRetried, AttemptRetried, AttemptFailed)
		stopEngine(t, h.engine, stopBudget)
	})
}

// TestRunDeadlinePassedAtRetryExpires proves the deadline wins over the retry
// advice: a handler that faults after the deadline expired moves the job to
// expired with the engine's expired code, and the attempt is recorded as
// cancelled.
func TestRunDeadlinePassedAtRetryExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var runs atomic.Int32
		h := buildEngine(t, engineParts{regs: []Registration{
			kindRegistration(testKind, technicalPolicy(), func(ctx context.Context, run Run) Result {
				runs.Add(1)
				// Sleep past the deadline, then ask for a retry: the retry
				// decision must notice the deadline went by.
				select {
				case <-ctx.Done():
					return Result{Fault: ctx.Err()}
				case <-time.After(4 * time.Second):
					return Result{Fault: dependencyFault()}
				}
			}),
		}})
		id, err := h.engine.Enqueue(context.Background(), EnqueueRequest{
			Kind:           testKind,
			PayloadVersion: 1,
			Payload:        []byte(payloadJSON),
			RunAt:          time.Now(),
			Deadline:       time.Now().Add(5 * time.Second),
		})
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		mustStart(t, h.engine)
		waitFor(t, "job expired at the retry decision", 30*time.Second, jobStateIs(h.store, id, StateExpired))
		job := getJob(t, h.store, id)
		if job.FaultCode != "JOBS-EXPIRED" {
			t.Fatalf("fault code = %q, want JOBS-EXPIRED", job.FaultCode)
		}
		if got := runs.Load(); got != 1 {
			t.Fatalf("handler ran %d times, want the single expired attempt", got)
		}
		assertOutcomes(t, h.store, id, AttemptCancelled)
		stopEngine(t, h.engine, stopBudget)
	})
}

// TestRunDeadlinePassedAtClaimExpiresWithoutHandler proves a job claimed
// past its deadline expires without ever running the handler: the deadline
// check at claim time fails closed first.
func TestRunDeadlinePassedAtClaimExpiresWithoutHandler(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var runs atomic.Int32
		h := buildEngine(t, engineParts{regs: []Registration{
			kindRegistration(testKind, technicalPolicy(), func(context.Context, Run) Result {
				runs.Add(1)
				return Result{Outcome: OutcomeDone}
			}),
		}})
		id, err := h.engine.Enqueue(context.Background(), EnqueueRequest{
			Kind:           testKind,
			PayloadVersion: 1,
			Payload:        []byte(payloadJSON),
			RunAt:          time.Now(),
			Deadline:       time.Now().Add(-time.Second),
		})
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		mustStart(t, h.engine)
		waitFor(t, "job expired at claim", 30*time.Second, jobStateIs(h.store, id, StateExpired))
		job := getJob(t, h.store, id)
		if job.FaultCode != "JOBS-EXPIRED" {
			t.Fatalf("fault code = %q, want JOBS-EXPIRED", job.FaultCode)
		}
		if got := runs.Load(); got != 0 {
			t.Fatalf("the handler ran %d times for a job claimed past its deadline", got)
		}
		assertOutcomes(t, h.store, id, AttemptCancelled)
		stopEngine(t, h.engine, stopBudget)
	})
}

// TestRunTimeoutRetriesThenFails proves the kind timeout: a handler that
// overruns is cancelled with the typed timeout cause, the attempt is
// recorded as timed out, the job retries within its budget, and the
// exhausted budget fails it with the timeout fault.
func TestRunTimeoutRetriesThenFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		policy := technicalPolicy()
		policy.Timeout = 2 * time.Second
		policy.MaxAttempts = 2
		var runs atomic.Int32
		var causes struct {
			mu    sync.Mutex
			cause error
		}
		h := buildEngine(t, engineParts{
			regs: []Registration{kindRegistration(testKind, policy, func(ctx context.Context, run Run) Result {
				runs.Add(1)
				select {
				case <-ctx.Done():
					causes.mu.Lock()
					causes.cause = context.Cause(ctx)
					causes.mu.Unlock()
					return Result{Fault: ctx.Err()}
				case <-time.After(30 * time.Second):
					return Result{Outcome: OutcomeDone}
				}
			})},
			opts: []Option{WithJitter(zeroJitter)},
		})
		id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		mustStart(t, h.engine)
		waitFor(t, "job failed after repeated timeouts", 60*time.Second, jobStateIs(h.store, id, StateFailed))
		job := getJob(t, h.store, id)
		if job.FaultCode != "JOBS-TIMEOUT" {
			t.Fatalf("fault code = %q, want JOBS-TIMEOUT", job.FaultCode)
		}
		if got := runs.Load(); got != 2 {
			t.Fatalf("handler ran %d times, want the retry then the exhausted failure", got)
		}
		causes.mu.Lock()
		cause := causes.cause
		causes.mu.Unlock()
		var typed stopCause
		if !errors.As(cause, &typed) || typed.cause != jobmodel.CancelTimeout {
			t.Fatalf("handler cancellation cause = %v, want the typed timeout cause", cause)
		}
		assertOutcomes(t, h.store, id, AttemptTimedOut, AttemptTimedOut)
		stopEngine(t, h.engine, stopBudget)
	})
}

// TestRunCancelRequestedOnRunningJob proves a cancel request on a running
// job stops the handler with the requested cause and records the job as
// cancelled.
func TestRunCancelRequestedOnRunningJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{}, 1)
		var causes struct {
			mu    sync.Mutex
			cause error
		}
		h := buildEngine(t, engineParts{regs: []Registration{
			kindRegistration(testKind, technicalPolicy(), func(ctx context.Context, run Run) Result {
				started <- struct{}{}
				select {
				case <-ctx.Done():
					causes.mu.Lock()
					causes.cause = context.Cause(ctx)
					causes.mu.Unlock()
					return Result{Fault: ctx.Err()}
				case <-time.After(60 * time.Second):
					return Result{Outcome: OutcomeDone}
				}
			}),
		}})
		id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		mustStart(t, h.engine)
		select {
		case <-started:
		case <-time.After(30 * time.Second):
			t.Fatal("the handler never started")
		}
		if err := h.engine.Cancel(context.Background(), id); err != nil {
			t.Fatalf("cancel: %v", err)
		}
		waitFor(t, "cancelled job", 30*time.Second, jobStateIs(h.store, id, StateCancelled))
		causes.mu.Lock()
		cause := causes.cause
		causes.mu.Unlock()
		var typed stopCause
		if !errors.As(cause, &typed) || typed.cause != jobmodel.CancelRequested {
			t.Fatalf("handler cancellation cause = %v, want the typed requested cause", cause)
		}
		job := getJob(t, h.store, id)
		if !job.CancelRequested {
			t.Fatal("the record's cooperative stop flag was not set")
		}
		if job.FaultCode != "" {
			t.Fatalf("cancelled job fault code = %q, want empty", job.FaultCode)
		}
		assertOutcomes(t, h.store, id, AttemptCancelled)
		stopEngine(t, h.engine, stopBudget)
	})
}

// TestRunCancelBeforeClaimCancels proves the pending-cancel path from the
// research table: a job whose owner asked to stop before it was claimed is
// cancelled at claim time and the handler never runs.
func TestRunCancelBeforeClaimCancels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var runs atomic.Int32
		h := buildEngine(t, engineParts{regs: []Registration{
			kindRegistration(testKind, technicalPolicy(), func(context.Context, Run) Result {
				runs.Add(1)
				return Result{Outcome: OutcomeDone}
			}),
		}})
		id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		if err := h.engine.Cancel(context.Background(), id); err != nil {
			t.Fatalf("cancel before start: %v", err)
		}
		mustStart(t, h.engine)
		waitFor(t, "pending job cancelled at claim", 30*time.Second, jobStateIs(h.store, id, StateCancelled))
		if got := runs.Load(); got != 0 {
			t.Fatalf("the handler ran %d times for a cancelled job", got)
		}
		job := getJob(t, h.store, id)
		if !job.CancelRequested {
			t.Fatal("the record's cooperative stop flag was not set")
		}
		assertOutcomes(t, h.store, id, AttemptCancelled)
		stopEngine(t, h.engine, stopBudget)
	})
}

// TestSnoozeRefundAccounting proves the budget counts spent attempts as
// Attempts minus Refunds across mixed snooze and retry cycles: one snoozed
// attempt is refunded, so the retry budget still allows three faulted
// attempts before the fourth fails, and the backoff ceilings the jitter
// source sees reflect the refunded spent count.
func TestSnoozeRefundAccounting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		policy := technicalPolicy()
		policy.MaxAttempts = 3
		jitter := &jitterRecorder{}
		var runs atomic.Int32
		h := buildEngine(t, engineParts{
			regs: []Registration{kindRegistration(testKind, policy, func(context.Context, Run) Result {
				if runs.Add(1) == 1 {
					return Result{Outcome: OutcomeSnooze, SnoozeFor: time.Second}
				}
				return Result{Fault: dependencyFault()}
			})},
			opts: []Option{WithJitter(jitter.jitter)},
		})
		id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		mustStart(t, h.engine)
		waitFor(t, "job failed once the effective spent budget was exhausted", 120*time.Second,
			jobStateIs(h.store, id, StateFailed))
		job := getJob(t, h.store, id)
		// One refunded snooze claim plus three spent faulted attempts.
		if job.Attempts != 4 || job.Refunds != 1 {
			t.Fatalf("failed job attempts=%d refunds=%d, want 4/1", job.Attempts, job.Refunds)
		}
		if got := runs.Load(); got != 5 {
			t.Fatalf("handler ran %d times, want the snooze plus four faulted attempts", got)
		}
		// Spent counts after the refund are 0, 1, 2 for the three retried
		// attempts, so the ceilings are base, base, base*2.
		ceilings := jitter.ceilings()
		want := []time.Duration{time.Second, time.Second, 2 * time.Second}
		if len(ceilings) != len(want) {
			t.Fatalf("jitter ceilings = %v, want %v", ceilings, want)
		}
		for i, cap := range want {
			if ceilings[i] != cap {
				t.Fatalf("jitter ceiling %d = %s, want %s", i+1, ceilings[i], cap)
			}
		}
		assertOutcomes(t, h.store, id, AttemptSnoozed, AttemptRetried, AttemptRetried, AttemptRetried, AttemptFailed)
		stopEngine(t, h.engine, stopBudget)
	})
}
