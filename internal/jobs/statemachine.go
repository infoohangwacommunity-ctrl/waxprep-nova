package jobs

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
)

// finishRun maps the handler's result to the engine's verdict: the typed
// engine causes decide first, the fault's retry advice decides second, the
// handler's verdict decides last. A lost lease is decided before everything:
// a worker that lost its lease never completes the job, whatever the handler
// believes — the reaper owns the record.
func (e *Engine) finishRun(runCtx context.Context, claimed jobmodel.Job, reg Registration,
	result Result, effectStarted bool, startedAt, endedAt time.Time) {
	now := e.now()
	if cause, stopped := stopCauseOf(context.Cause(runCtx)); stopped && cause.cause == jobmodel.CancelLostLease {
		ctx := context.WithoutCancel(runCtx)
		e.telemetry.recordLostLeases(ctx, 1)
		e.telemetry.recordAttempt(ctx, jobmodel.AttemptLostLease)
		e.logger.Debug(ctx, eventLostLease, slog.String(attrKind, string(claimed.Kind)))
		return
	}
	if result.Fault != nil {
		if cause, stopped := stopCauseOf(context.Cause(runCtx)); stopped {
			switch cause.cause {
			case jobmodel.CancelTimeout:
				e.finishTimedOut(runCtx, claimed, reg, effectStarted, startedAt, endedAt)
			case jobmodel.CancelShutdown:
				e.writeCompletion(runCtx, claimed,
					completionSpec{outcome: jobmodel.StatePending, nextRunAt: now,
						refund: true, resetSnoozes: true, attempt: jobmodel.AttemptShutdown},
					effectStarted, startedAt, endedAt)
			case jobmodel.CancelRequested:
				e.writeCompletion(runCtx, claimed,
					completionSpec{outcome: jobmodel.StateCancelled, resetSnoozes: true,
						attempt: jobmodel.AttemptCancelled},
					effectStarted, startedAt, endedAt)
			case jobmodel.CancelLostLease:
				// The guard above already handled the lost lease; a cause
				// re-read cannot un-lose a lease.
			}
			return
		}
		e.finishClassified(runCtx, claimed, reg, result.Fault, effectStarted, startedAt, endedAt)
		return
	}
	switch result.Outcome {
	case OutcomeDone:
		e.writeCompletion(runCtx, claimed,
			completionSpec{outcome: jobmodel.StateSucceeded, resetSnoozes: true,
				attempt: jobmodel.AttemptSucceeded},
			effectStarted, startedAt, endedAt)
	case OutcomeSnooze:
		e.finishSnooze(runCtx, claimed, result, effectStarted, startedAt, endedAt)
	default:
		// A result with no verdict and no fault cannot be judged; the record
		// fails closed instead of running forever.
		e.writeCompletion(runCtx, claimed,
			completionSpec{outcome: jobmodel.StateFailed, resetSnoozes: true,
				faultCode: codeInvalidResult, attempt: jobmodel.AttemptFailed},
			effectStarted, startedAt, endedAt)
	}
}

// finishSnooze maps the handler's snooze verdict: within the limit the job
// returns to pending at the requested delay with the attempt refunded; past
// the limit or with no delay it fails.
func (e *Engine) finishSnooze(runCtx context.Context, claimed jobmodel.Job, result Result,
	effectStarted bool, startedAt, endedAt time.Time) {
	switch {
	case result.SnoozeFor <= 0:
		e.writeCompletion(runCtx, claimed,
			completionSpec{outcome: jobmodel.StateFailed, resetSnoozes: true,
				faultCode: codeSnoozeInvalid, attempt: jobmodel.AttemptFailed},
			effectStarted, startedAt, endedAt)
	case claimed.Snoozes+1 > e.settings.SnoozeLimit:
		e.writeCompletion(runCtx, claimed,
			completionSpec{outcome: jobmodel.StateFailed, resetSnoozes: true,
				faultCode: codeSnoozeLimit, attempt: jobmodel.AttemptFailed},
			effectStarted, startedAt, endedAt)
	default:
		e.writeCompletion(runCtx, claimed,
			completionSpec{outcome: jobmodel.StatePending,
				nextRunAt: e.now().Add(result.SnoozeFor), refund: true, resetSnoozes: false,
				attempt: jobmodel.AttemptSnoozed},
			effectStarted, startedAt, endedAt)
	}
}

// finishTimedOut maps a run the engine stopped because the kind's timeout
// expired: with budget left the attempt is timed out and the job returns to
// pending with the policy's backoff, without budget it fails. The deadline
// wins over both, because a retry that could never run usefully expires.
func (e *Engine) finishTimedOut(runCtx context.Context, claimed jobmodel.Job, reg Registration,
	effectStarted bool, startedAt, endedAt time.Time) {
	now := e.now()
	if !claimed.Deadline.IsZero() && now.After(claimed.Deadline) {
		e.writeCompletion(runCtx, claimed,
			completionSpec{outcome: jobmodel.StateExpired, resetSnoozes: true,
				faultCode: codeExpired, attempt: jobmodel.AttemptTimedOut},
			effectStarted, startedAt, endedAt)
		return
	}
	spent := claimed.Attempts - claimed.Refunds
	if spent >= claimed.MaxAttempts {
		e.writeCompletion(runCtx, claimed,
			completionSpec{outcome: jobmodel.StateFailed, resetSnoozes: true,
				faultCode: codeRunTimeout, attempt: jobmodel.AttemptTimedOut},
			effectStarted, startedAt, endedAt)
		return
	}
	delay := e.jitter(backoffCeiling(reg, spent))
	e.writeCompletion(runCtx, claimed,
		completionSpec{outcome: jobmodel.StatePending, nextRunAt: now.Add(delay),
			resetSnoozes: true, faultCode: codeRunTimeout, attempt: jobmodel.AttemptTimedOut},
		effectStarted, startedAt, endedAt)
}

// finishClassified maps a handler fault through its stable retry advice: a
// recommended delay is always respected, even beyond the backoff cap; a
// possibly-transient fault backs off through the policy; and everything else
// — never-retry, cancelled, unknown or unclassified — fails, because unknown
// evidence is never an instruction to retry. Budget and deadline are checked
// before any return to pending.
func (e *Engine) finishClassified(runCtx context.Context, claimed jobmodel.Job, reg Registration,
	fault error, effectStarted bool, startedAt, endedAt time.Time) {
	now := e.now()
	_, advice, _ := faults.Classify(fault)
	code, hasCode := faults.CodeOf(fault)
	if !hasCode {
		code = codeUnclassified
	}
	switch advice {
	case faults.RetryAfter, faults.RetryPossible:
		if !claimed.Deadline.IsZero() && now.After(claimed.Deadline) {
			e.writeCompletion(runCtx, claimed,
				completionSpec{outcome: jobmodel.StateExpired, resetSnoozes: true,
					faultCode: codeExpired, attempt: jobmodel.AttemptCancelled},
				effectStarted, startedAt, endedAt)
			return
		}
		spent := claimed.Attempts - claimed.Refunds
		if spent >= claimed.MaxAttempts {
			e.writeCompletion(runCtx, claimed,
				completionSpec{outcome: jobmodel.StateFailed, resetSnoozes: true,
					faultCode: code, attempt: jobmodel.AttemptFailed},
				effectStarted, startedAt, endedAt)
			return
		}
		delay, recommended := delayOf(fault)
		if !recommended {
			delay = e.jitter(backoffCeiling(reg, spent))
		}
		e.writeCompletion(runCtx, claimed,
			completionSpec{outcome: jobmodel.StatePending, nextRunAt: now.Add(delay),
				resetSnoozes: true, faultCode: code, attempt: jobmodel.AttemptRetried},
			effectStarted, startedAt, endedAt)
	default:
		// RetryNever, RetryCancelled, RetryUnknown and unclassified faults
		// are not retried, per the shared fault contract.
		e.writeCompletion(runCtx, claimed,
			completionSpec{outcome: jobmodel.StateFailed, resetSnoozes: true,
				faultCode: code, attempt: jobmodel.AttemptFailed},
			effectStarted, startedAt, endedAt)
	}
}

// delayOf reads a recommended retry delay from the first fault in the chain.
// Only a RetryAfter fault carries one.
func delayOf(fault error) (time.Duration, bool) {
	var f *faults.Fault
	if errors.As(fault, &f) {
		return f.RetryDelay()
	}
	return 0, false
}

// backoffCeiling grows the policy's backoff base exponentially with the spent
// attempts, clamped by the cap and guarded against integer overflow: the
// ceiling is min(cap, base * 2^(spent-1)).
func backoffCeiling(reg Registration, spent int) time.Duration {
	base, ceiling := reg.Policy.BackoffBase, reg.Policy.BackoffCap
	shift := spent - 1
	if shift < 0 {
		shift = 0
	}
	if shift > backoffShiftCeiling {
		return ceiling
	}
	grown := base << uint(shift)
	// A shift that wrapped the growth past the base or into the sign bit has
	// certainly outgrown the cap, which is >= the base by validation.
	if grown < base {
		return ceiling
	}
	if grown > ceiling {
		return ceiling
	}
	return grown
}

// writeCompletion persists the verdict and its attempt record through the
// store, records the attempt outcome, and logs the run's diagnosis. The write
// is fenced: a stale fence means the lease was recovered elsewhere — debug
// level, the reaper owns the job — and any other failure is logged once
// without losing the worker.
func (e *Engine) writeCompletion(runCtx context.Context, claimed jobmodel.Job, spec completionSpec,
	effectStarted bool, startedAt, endedAt time.Time) {
	completion := jobmodel.Completion{
		JobID:            claimed.ID,
		Fence:            claimed.Fence,
		Outcome:          spec.outcome,
		NextRunAt:        spec.nextRunAt,
		RefundAttempt:    spec.refund,
		ResetSnoozes:     spec.resetSnoozes,
		EffectStarted:    effectStarted,
		FaultCode:        spec.faultCode,
		Attempt:          claimed.Attempts + claimed.Refunds,
		AttemptStartedAt: startedAt,
		AttemptEndedAt:   endedAt,
		AttemptOutcome:   spec.attempt,
		AttemptWorker:    e.workerID,
	}
	ctx := context.WithoutCancel(runCtx)
	if err := e.store.Complete(ctx, completion); err != nil {
		if errors.Is(err, jobmodel.ErrFenceConflict) {
			e.logger.Debug(ctx, eventCompletionConflicted, slog.String(attrKind, string(claimed.Kind)))
			return
		}
		e.withdrawStoreHealth()
		e.logger.Warn(ctx, eventCompletionFailed, slog.Any(attrFault, err))
		return
	}
	e.restoreStoreHealth()
	e.telemetry.recordAttempt(ctx, spec.attempt)
	switch spec.outcome {
	case jobmodel.StateFailed, jobmodel.StateExpired:
		e.logger.Info(ctx, eventRunFaulted,
			slog.String(attrKind, string(claimed.Kind)),
			slog.String(attrCode, spec.faultCode))
	case jobmodel.StateSucceeded:
		e.logger.Debug(ctx, eventRunCompleted, slog.String(attrKind, string(claimed.Kind)))
	}
}

// releaseClaimedShutdown releases a claimed job during shutdown without
// running it: the attempt is refunded, the job returns to pending, and the
// next start claims it again. A failed release leaves the lease to recover
// the job, which is the at-least-once guarantee.
func (e *Engine) releaseClaimedShutdown(job jobmodel.Job) {
	now := e.now()
	e.writeCompletion(e.root, job,
		completionSpec{outcome: jobmodel.StatePending, nextRunAt: now,
			refund: true, resetSnoozes: true, attempt: jobmodel.AttemptShutdown},
		false, now, now)
}

// releaseQueuedClaims releases claimed jobs still queued for workers after
// the engine's root was cancelled: they will never run on this start.
func (e *Engine) releaseQueuedClaims() {
	for {
		select {
		case job := <-e.slots:
			e.releaseClaimedShutdown(job)
		default:
			return
		}
	}
}
