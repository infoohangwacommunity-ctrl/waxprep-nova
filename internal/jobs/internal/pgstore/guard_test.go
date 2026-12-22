// The guard and diagnosis tests cover the store's refusal branches and its
// own white-box helper: every entry point answers the caller's cancelled
// context before any statement reaches the pool, and the attempt-count
// diagnosis reads the attempt table the completions write.

package pgstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
)

// TestCancelledContextRefusesEveryOperation proves the context guard runs
// first in every store operation: a caller whose context is already gone
// gets the context error back from every entry point, before the pool is
// touched at all.
func TestCancelledContextRefusesEveryOperation(t *testing.T) {
	store := newTestStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := store.Enqueue(ctx, jobmodel.Job{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("enqueue must refuse the cancelled context, got %v", err)
	}
	if _, _, err := store.Claim(ctx, jobmodel.ClaimRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("claim must refuse the cancelled context, got %v", err)
	}
	if err := store.Renew(ctx, jobmodel.JobID{}, 1, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("renew must refuse the cancelled context, got %v", err)
	}
	if err := store.MarkEffectStarted(ctx, jobmodel.JobID{}, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("mark effect started must refuse the cancelled context, got %v", err)
	}
	if err := store.Complete(ctx, jobmodel.Completion{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("complete must refuse the cancelled context, got %v", err)
	}
	if _, err := store.Get(ctx, jobmodel.JobID{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("get must refuse the cancelled context, got %v", err)
	}
	if err := store.RequestCancel(ctx, jobmodel.JobID{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("request cancel must refuse the cancelled context, got %v", err)
	}
	if err := store.Requeue(ctx, jobmodel.JobID{}, "diagnosis-fault-code"); !errors.Is(err, context.Canceled) {
		t.Fatalf("requeue must refuse the cancelled context, got %v", err)
	}
	if _, _, err := store.RecoverLapsed(ctx, jobmodel.RecoverRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("recover lapsed must refuse the cancelled context, got %v", err)
	}
	if _, err := store.Depth(ctx, jobmodel.DepthRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("depth must refuse the cancelled context, got %v", err)
	}
	if _, err := store.HasActiveConcurrency(ctx, "diagnosis-key"); !errors.Is(err, context.Canceled) {
		t.Fatalf("has active concurrency must refuse the cancelled context, got %v", err)
	}
	if _, _, err := store.OldestWait(ctx, jobmodel.DepthRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("oldest wait must refuse the cancelled context, got %v", err)
	}
	if _, err := store.CountByState(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("count by state must refuse the cancelled context, got %v", err)
	}
	if _, err := store.Prune(ctx, jobmodel.PruneRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("prune must refuse the cancelled context, got %v", err)
	}
	if _, err := store.DeleteAll(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("delete all must refuse the cancelled context, got %v", err)
	}
	if _, err := store.AttemptCount(ctx, jobmodel.JobID{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("attempt count must refuse the cancelled context, got %v", err)
	}
}

// TestAttemptCountDiagnosesAttemptRows proves the diagnosis helper the store
// exposes for its own white-box tests: a completed job carries exactly its
// attempt rows, and an absent job answers zero without inventing any.
func TestAttemptCountDiagnosesAttemptRows(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	const kind = jobmodel.Kind("attempt-diagnosis")
	const queue = jobmodel.Queue("attempt")
	job := newJob(t, kind, queue, "attempt-diagnosis", 1, "")
	if err := store.Enqueue(ctx, job); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	claimed, ok, err := store.Claim(ctx, claimRequest(jobmodel.WorkerID("diagnosis-worker"), queue, kind))
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	completion := jobmodel.Completion{
		JobID:            claimed.ID,
		Fence:            claimed.Fence,
		Outcome:          jobmodel.StateSucceeded,
		Attempt:          claimed.Attempts + claimed.Refunds,
		AttemptStartedAt: now(),
		AttemptEndedAt:   now(),
		AttemptOutcome:   jobmodel.AttemptSucceeded,
		AttemptWorker:    jobmodel.WorkerID("diagnosis-worker"),
		ResetSnoozes:     true,
	}
	if err := store.Complete(ctx, completion); err != nil {
		t.Fatalf("complete: %v", err)
	}
	counted, err := store.AttemptCount(ctx, claimed.ID)
	if err != nil {
		t.Fatalf("attempt count: %v", err)
	}
	if counted != 1 {
		t.Fatalf("exactly one attempt row must exist for the completed job, got %d", counted)
	}
	absent, err := store.AttemptCount(ctx, jobmodel.JobID([16]byte{1}))
	if err != nil {
		t.Fatalf("attempt count of an absent job: %v", err)
	}
	if absent != 0 {
		t.Fatalf("an absent job carries no attempt rows, got %d", absent)
	}
}
