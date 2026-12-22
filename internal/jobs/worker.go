package jobs

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
)

// completionSpec is the engine's verdict for one claimed run before it is
// written: the next state, the fields that depend on it, and the attempt
// record's outcome. Every verdict path in the run state machine produces one,
// so the completion write, its telemetry and its logging live in exactly one
// place.
type completionSpec struct {
	outcome      jobmodel.State
	nextRunAt    time.Time
	refund       bool
	resetSnoozes bool
	faultCode    string
	attempt      jobmodel.AttemptOutcome
}

// claimerLoop is the claimer: every poll tick it refreshes the queue-depth
// telemetry and claims up to the batch size jobs, handing each one to a free
// worker through the slot channel. It stops claiming the moment its stop
// channel closes or the engine's root is cancelled.
func (e *Engine) claimerLoop() {
	defer close(e.claimerDone)
	defer e.loopExits.Add(1)
	ticker := time.NewTicker(e.settings.Poll)
	defer ticker.Stop()
	for {
		select {
		case <-e.claimStop:
			return
		case <-e.root.Done():
			return
		case <-ticker.C:
			e.claimTick()
		}
	}
}

// claimTick runs one poll tick: the telemetry refresh, then at most BatchSize
// claims of due work in the engine's queues for the registered kinds. A worker
// only receives a job when it has a free slot: when every slot is busy the
// claimer waits on the slot channel and claims nothing further until a slot
// opens, which is the whole backpressure of the engine.
func (e *Engine) claimTick() {
	e.refreshDepth()
	kinds := e.registry.kindList()
	if len(kinds) == 0 {
		// Nothing is registered, so no claim could be served a handler; the
		// frozen registry makes this stable for the engine's lifetime.
		return
	}
	for claimed := 0; claimed < e.settings.BatchSize; claimed++ {
		select {
		case <-e.claimStop:
			return
		default:
		}
		job, ok, err := e.store.Claim(e.root, jobmodel.ClaimRequest{
			Worker:        e.workerID,
			Queues:        e.settings.Queues,
			Kinds:         kinds,
			LeaseDuration: e.settings.Lease,
		})
		if err != nil {
			e.withdrawStoreHealth()
			e.logger.Warn(e.root, eventClaimFailed, slog.Any(attrFault, err))
			return
		}
		if !ok {
			return
		}
		e.restoreStoreHealth()
		select {
		case e.slots <- job:
		case <-e.claimStop:
			e.releaseClaimedShutdown(job)
			return
		case <-e.root.Done():
			e.releaseClaimedShutdown(job)
			return
		}
	}
}

// refreshDepth reads the store's queue accounting and refreshes the
// queue-depth and oldest-wait gauges, one reading per served queue including
// an explicit zero, so a drained queue never keeps a stale reading. A failed
// reading withdraws readiness and leaves the last gauge values alone.
func (e *Engine) refreshDepth() {
	depth, err := e.store.Depth(e.root, jobmodel.DepthRequest{Queues: e.settings.Queues})
	if err != nil {
		e.withdrawStoreHealth()
		e.logger.Warn(e.root, eventDepthRefreshFailed, slog.Any(attrFault, err))
		return
	}
	e.restoreStoreHealth()
	now := e.now()
	for _, queue := range e.settings.Queues {
		e.telemetry.recordQueueDepth(e.root, queue, int64(depth[queue]))
		oldest, ok, err := e.store.OldestWait(e.root, jobmodel.DepthRequest{Queues: []jobmodel.Queue{queue}})
		if err != nil {
			e.withdrawStoreHealth()
			e.logger.Warn(e.root, eventDepthRefreshFailed, slog.Any(attrFault, err))
			continue
		}
		wait := int64(0)
		if ok {
			if elapsed := now.Sub(oldest); elapsed > 0 {
				wait = int64(elapsed.Seconds())
			}
		}
		e.telemetry.recordOldestWait(e.root, queue, wait)
	}
}

// workerLoop is one worker slot: it takes claimed jobs from the slot channel
// and runs them one at a time. It exits when the engine's root is cancelled;
// a run in progress keeps the worker busy until the handler returns, which is
// exactly the goroutine Stop waits for and, past its budget, abandons.
func (e *Engine) workerLoop() {
	for {
		select {
		case <-e.root.Done():
			e.workerExited()
			return
		case job := <-e.slots:
			if e.root.Err() != nil {
				// The engine stopped between the handoff and this worker's
				// take: the claim is released instead of run.
				e.releaseClaimedShutdown(job)
				continue
			}
			e.runJob(job)
		}
	}
}

// workerExited records the worker's exit and closes the workers-done channel
// when the last worker left, the signal Stop's drain waits for.
func (e *Engine) workerExited() {
	if e.workerExits.Add(1) == int32(e.settings.Slots) {
		close(e.workersDone)
	}
}

// renewLoop is one run's heartbeat: it renews the lease every heartbeat tick
// with the held fence. Any renewal failure — a stale fence or a store error —
// cancels the run with the lost-lease cause and stops renewing: a worker that
// cannot prove it still owns the job stops before completing it. The renewal
// runs on a detached context, so a drain can cancel the run while a renewal
// already in flight still settles.
func (e *Engine) renewLoop(runCtx context.Context, cancelRun context.CancelCauseFunc,
	job jobmodel.Job, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(e.settings.Heartbeat)
	defer ticker.Stop()
	renewCtx := context.WithoutCancel(runCtx)
	for {
		select {
		case <-stop:
			return
		case <-runCtx.Done():
			return
		case <-ticker.C:
			if err := e.store.Renew(renewCtx, job.ID, job.Fence, e.settings.Lease); err != nil {
				cancelRun(stopCause{jobmodel.CancelLostLease})
				if errors.Is(err, jobmodel.ErrFenceConflict) {
					e.logger.Debug(renewCtx, eventLostLease, slog.String(attrKind, string(job.Kind)))
				} else {
					e.withdrawStoreHealth()
					e.logger.Warn(renewCtx, eventLostLease, slog.Any(attrFault, err))
				}
				return
			}
		}
	}
}

// stopRenew stops the run's heartbeat and waits for the renewal goroutine to
// exit, so no renewal races with the completion that follows.
func stopRenew(renewStop chan struct{}, renewDone chan struct{}) {
	close(renewStop)
	<-renewDone
}

// runJob executes one claimed job: the record is already running, the attempt
// already counted and the lease held. The deadline and the cancel-requested
// flag are honoured before the handler runs; the run's context carries the
// kind's timeout, the heartbeat's lost-lease cause, the owner's requested
// cause and the shutdown cause; the result maps to the next state through the
// engine's state machine, and every completion is fenced so a worker that
// lost its lease can never speak for the job again.
func (e *Engine) runJob(claimed jobmodel.Job) {
	reg, ok := e.registry.lookup(claimed.Kind)
	if !ok {
		// The frozen registry filters the claimer's kinds, so an
		// unregistered kind here is impossible; the record still fails
		// closed instead of wedging in running forever.
		now := e.now()
		e.writeCompletion(e.root, claimed,
			completionSpec{outcome: jobmodel.StateFailed, resetSnoozes: true,
				faultCode: codeUnknownKind, attempt: jobmodel.AttemptFailed},
			false, now, now)
		return
	}
	startedAt := e.now()

	// A job claimed past its deadline never runs.
	if !claimed.Deadline.IsZero() && startedAt.After(claimed.Deadline) {
		e.writeCompletion(e.root, claimed,
			completionSpec{outcome: jobmodel.StateExpired, resetSnoozes: true,
				faultCode: codeExpired, attempt: jobmodel.AttemptCancelled},
			false, startedAt, startedAt)
		return
	}
	// A job the owner asked to stop before the claim never runs.
	if claimed.CancelRequested {
		e.writeCompletion(e.root, claimed,
			completionSpec{outcome: jobmodel.StateCancelled, resetSnoozes: true,
				attempt: jobmodel.AttemptCancelled},
			false, startedAt, startedAt)
		return
	}

	runCtx, cancelRun := context.WithCancelCause(e.root)
	defer cancelRun(nil)
	handle := &runHandle{cancel: cancelRun}
	e.mu.Lock()
	e.running[claimed.ID] = handle
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.running, claimed.ID)
		e.mu.Unlock()
	}()

	// The kind's timeout arms the run's cancellation with the typed timeout
	// cause; the timer is released when the run returns, and a fire after a
	// lost race is harmless because the first cause set wins.
	timer := time.AfterFunc(reg.Policy.Timeout, func() { cancelRun(stopCause{jobmodel.CancelTimeout}) })
	defer timer.Stop()

	renewStop := make(chan struct{})
	renewDone := make(chan struct{})
	go e.renewLoop(runCtx, cancelRun, claimed, renewStop, renewDone)

	effectStarted := false
	run := Run{
		Job: claimed,
		BeginEffect: func() error {
			if err := e.store.MarkEffectStarted(context.WithoutCancel(runCtx), claimed.ID, claimed.Fence); err != nil {
				return err
			}
			effectStarted = true
			return nil
		},
	}

	// A payload the decoder cannot read is a permanent fault: no later
	// attempt can read it either, and the handler never runs.
	payload, decodeErr := reg.Decode(claimed.PayloadVersion, claimed.Payload)
	if decodeErr != nil {
		endedAt := e.now()
		stopRenew(renewStop, renewDone)
		e.writeCompletion(runCtx, claimed,
			completionSpec{outcome: jobmodel.StateFailed, resetSnoozes: true,
				faultCode: codePayloadDecode, attempt: jobmodel.AttemptFailed},
			effectStarted, startedAt, endedAt)
		return
	}
	run.Payload = payload

	handlerCtx := e.runContext(runCtx, claimed.TraceParent)
	handlerStart := e.now()
	result := reg.Handle(handlerCtx, run)
	endedAt := e.now()
	e.telemetry.recordRunDuration(context.WithoutCancel(runCtx), endedAt.Sub(handlerStart).Seconds())
	stopRenew(renewStop, renewDone)
	e.finishRun(runCtx, claimed, reg, result, effectStarted, startedAt, endedAt)
}
