package jobs

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/runtime"
)

// EnqueueRequest describes one job the caller wants enqueued. The payload is
// technical: identifiers and encoded values, never student content — the
// registry's payload-shape check enforced that at registration.
type EnqueueRequest struct {
	// Kind selects the registered handler contract.
	Kind jobmodel.Kind
	// PayloadVersion selects the decoder for Payload.
	PayloadVersion int
	// Payload is the encoded, versioned job payload.
	Payload []byte
	// RunAt is the earliest time the job may be claimed; the zero value is
	// rejected, because a job that never runs cannot be enqueued honestly.
	RunAt time.Time
	// Deadline is the latest time a run can still be useful; the zero value
	// means no deadline.
	Deadline time.Time
	// IdempotencyKey is unique per kind: reusing it with the same payload is
	// absorbed, reusing it with a different payload is a conflict. An empty
	// key gets a fresh unique key, so unkeyed jobs stay independent.
	IdempotencyKey string
	// ConcurrencyKey groups jobs that may not run at the same time; empty
	// means unconstrained.
	ConcurrencyKey string
}

// engineOptions carries the engine's injected collaborators. The defaults are
// set in New; the options adjust them before validation.
type engineOptions struct {
	now        func() time.Time
	jitter     func(cap time.Duration) time.Duration
	workerID   jobmodel.WorkerID
	propagator propagation.TextMapPropagator
}

// Option adjusts one injected engine dependency.
type Option func(*engineOptions)

// WithNow injects the engine's clock. Time-dependent behaviour (record
// timestamps, expiry and retry decisions) reads this clock, so tests can run
// the engine under a synthetic clock; the default is time.Now.
func WithNow(fn func() time.Time) Option {
	return func(o *engineOptions) { o.now = fn }
}

// WithJitter injects the retry-jitter source: it returns a duration in
// [0, cap) for a requested ceiling. The default is a uniform random draw;
// tests inject a deterministic one to make backoff assertions exact.
func WithJitter(fn func(cap time.Duration) time.Duration) Option {
	return func(o *engineOptions) { o.jitter = fn }
}

// WithWorkerID names the engine instance in the leases it holds. The default
// is a fresh time-ordered identifier, so two engines never share a lease
// owner by accident.
func WithWorkerID(id jobmodel.WorkerID) Option {
	return func(o *engineOptions) { o.workerID = id }
}

// WithPropagator injects the trace-context propagator used to capture the
// parent span at enqueue and extract it before a handler runs. The default is
// the W3C trace-context propagator.
func WithPropagator(p propagation.TextMapPropagator) Option {
	return func(o *engineOptions) { o.propagator = p }
}

// runHandle is the engine's registration of one running job: the
// cause-bearing cancel of that run's context, guarded by the engine mutex.
type runHandle struct {
	cancel context.CancelCauseFunc
}

// idemKey is the composite under which the engine remembers which record an
// idempotency key resolved to, so an absorbed re-enqueue can answer with the
// record's identifier.
type idemKey struct {
	kind jobmodel.Kind
	key  string
}

// Engine is the background-execution engine: the claimer and its workers,
// leases and heartbeats, the retry state machine, the reaper and the
// maintenance loop, all running on an internal context the engine owns. The
// zero value is not usable; New constructs it, Start acquires its loops and
// Stop drains them within the caller's budget. It is safe for concurrent use
// once constructed.
type Engine struct {
	settings   Settings
	store      jobmodel.Store
	registry   *Registry
	logger     *logging.Logger
	now        func() time.Time
	jitter     func(cap time.Duration) time.Duration
	workerID   jobmodel.WorkerID
	propagator propagation.TextMapPropagator
	telemetry  *instruments

	// mu guards the lifecycle fields, the running-run registry and the
	// enqueue memory.
	mu         sync.Mutex
	started    bool
	stopping   bool
	stopped    bool
	root       context.Context
	cancelRoot context.CancelCauseFunc
	running    map[jobmodel.JobID]*runHandle
	enqueued   map[idemKey]jobmodel.JobID

	// storeHealthy records the last store interaction's outcome: a failed
	// interaction withdraws readiness, never liveness.
	storeHealthy atomic.Bool
	// loopExits counts the claimer, reaper and maintenance loops that
	// exited; workerExits counts the workers.
	loopExits   atomic.Int32
	workerExits atomic.Int32

	// The loop lifetimes and the worker handoff, rebuilt by every Start.
	claimStop       chan struct{}
	claimerDone     chan struct{}
	reaperDone      chan struct{}
	maintenanceDone chan struct{}
	workersDone     chan struct{}
	slots           chan jobmodel.Job
}

// New constructs the engine. It validates the settings, freezes the registry
// and creates the telemetry instruments; it starts nothing. The engine's
// loops are started by Start and only then begin claiming.
func New(s Settings, store Store, registry *Registry, logger *logging.Logger,
	meter otelmetric.Meter, opts ...Option) (*Engine, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	if store == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilStore, detailNilStore)
	}
	if registry == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilRegistry, detailNilRegistry)
	}
	if logger == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilLogger, detailNilLogger)
	}
	if meter == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilMeter, detailNilMeter)
	}
	options := engineOptions{
		now:        time.Now,
		jitter:     defaultJitter,
		propagator: defaultPropagator,
	}
	for _, opt := range opts {
		opt(&options)
	}
	if options.now == nil || options.jitter == nil || options.propagator == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeInvalidOption, detailInvalidOption)
	}
	if options.workerID == "" {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, faults.Wrap(err, faults.CategoryInternal, codeInvalidOption, detailInvalidOption)
		}
		options.workerID = jobmodel.WorkerID(id.String())
	}
	telemetry, err := newInstruments(meter)
	if err != nil {
		return nil, err
	}
	registry.freeze()
	return &Engine{
		settings:   s,
		store:      store,
		registry:   registry,
		logger:     logger,
		now:        options.now,
		jitter:     options.jitter,
		workerID:   options.workerID,
		propagator: options.propagator,
		telemetry:  telemetry,
		running:    make(map[jobmodel.JobID]*runHandle),
		enqueued:   make(map[idemKey]jobmodel.JobID),
	}, nil
}

// Name returns the component's stable diagnostic name.
func (e *Engine) Name() string { return "jobs" }

// Start starts the claimer, the workers, the reaper and the maintenance loop
// on a fresh internal context — never the startup context, so a cancelled or
// expiring startup context can never stop a running engine. It returns once
// the loops are running; claiming begins on the claimer's first poll tick.
func (e *Engine) Start(ctx context.Context) error {
	e.mu.Lock()
	if e.started || e.stopping || e.stopped {
		e.mu.Unlock()
		return faults.New(faults.CategoryInternal, codeStartState, detailStartState)
	}
	root, cancelRoot := context.WithCancelCause(context.Background())
	e.root = root
	e.cancelRoot = cancelRoot
	e.claimStop = make(chan struct{})
	e.claimerDone = make(chan struct{})
	e.reaperDone = make(chan struct{})
	e.maintenanceDone = make(chan struct{})
	e.workersDone = make(chan struct{})
	e.slots = make(chan jobmodel.Job, e.settings.Slots)
	e.running = make(map[jobmodel.JobID]*runHandle)
	e.workerExits.Store(0)
	e.loopExits.Store(0)
	e.storeHealthy.Store(true)
	e.started = true
	e.mu.Unlock()

	go e.claimerLoop()
	for i := 0; i < e.settings.Slots; i++ {
		go e.workerLoop()
	}
	go e.reaperLoop()
	go e.maintenanceLoop()

	e.logger.Info(ctx, eventEngineStarted,
		slog.Int64(attrSlots, int64(e.settings.Slots)),
		slog.Int64(attrQueues, int64(len(e.settings.Queues))),
		slog.String(attrWorker, string(e.workerID)),
	)
	return nil
}

// Report describes current readiness: the engine is ready when it has
// started, is not stopping, its loops are alive and the last store
// interaction succeeded. A failed store interaction withdraws readiness,
// never liveness; the health service keeps the process alive and reports the
// engine as not ready until a store interaction succeeds again.
func (e *Engine) Report(ctx context.Context) runtime.Report {
	e.mu.Lock()
	started, stopping := e.started, e.stopping
	e.mu.Unlock()
	if !started {
		return runtime.Report{Ready: false, Detail: detailReportNotStarted}
	}
	if stopping {
		return runtime.Report{Ready: false, Detail: detailReportStopping}
	}
	if e.loopExits.Load() > 0 {
		return runtime.Report{Ready: false, Detail: detailReportLoopsStopped}
	}
	if !e.storeHealthy.Load() {
		return runtime.Report{Ready: false, Detail: detailReportStoreFailed}
	}
	return runtime.Report{Ready: true, Detail: detailReportReady}
}

// Stop stops the engine within the caller's budget. Claiming stops at once.
// Workers keep draining until the budget's remaining time minus the drain
// reserve; at the drain deadline every still-running handler is cancelled
// with the shutdown cause, and its attempt is refunded and the job returned
// to pending. After the reserve, a stubborn handler is abandoned: its
// goroutine is left to finish harmlessly when it returns, parented on the
// internal root, and its lease recovers the job. Stop always cancels the
// internal root, waits for the non-stubborn goroutines until the caller's
// deadline, and returns by that deadline.
func (e *Engine) Stop(ctx context.Context) error {
	e.mu.Lock()
	if !e.started {
		e.mu.Unlock()
		return nil
	}
	if e.stopping || e.stopped {
		// The stop in flight owns the shutdown; a second Stop must not
		// interfere with it, and must never block on an abandoned handler.
		e.mu.Unlock()
		return nil
	}
	e.stopping = true
	e.mu.Unlock()

	// Claiming stops at once: the claimer's stop channel halts it before its
	// next claim and aborts an in-flight handoff mid-batch.
	close(e.claimStop)

	// The drain window is the caller's deadline minus the reserve; without a
	// deadline there is no budget to give, so the drain ends immediately.
	drainEnd := time.Now()
	if deadline, ok := ctx.Deadline(); ok {
		drainEnd = deadline.Add(-e.settings.DrainReserve)
	}
	if drainEnd.Before(time.Now()) {
		drainEnd = time.Now()
	}
	drainTimer := time.NewTimer(time.Until(drainEnd))
	defer drainTimer.Stop()
	select {
	case <-e.workersDone:
	case <-drainTimer.C:
	case <-ctx.Done():
	}

	// The drain window closed: every still-running handler is cancelled with
	// the shutdown cause, the loops see the cancelled root, and claims that
	// never reached a worker are released back to pending.
	e.cancelRoot(stopCause{jobmodel.CancelShutdown})
	e.releaseQueuedClaims()

	// Wait for the loops and the non-stubborn workers until the caller's
	// deadline. Without a deadline, the bounded floor gives the loops a
	// heartbeat tick to settle; anything still stuck after it is the stubborn
	// handler this design deliberately abandons.
	waitCtx := ctx
	var waitCancel context.CancelFunc
	if _, ok := ctx.Deadline(); !ok {
		budget := e.settings.Heartbeat + e.settings.DrainReserve
		if budget < stopWaitFloor {
			budget = stopWaitFloor
		}
		waitCtx, waitCancel = context.WithTimeout(ctx, budget)
	}
	abandoned := false
	for _, done := range []chan struct{}{e.claimerDone, e.reaperDone, e.maintenanceDone, e.workersDone} {
		select {
		case <-done:
		case <-waitCtx.Done():
			abandoned = true
		}
		if abandoned {
			break
		}
	}
	if waitCancel != nil {
		waitCancel()
	}
	if abandoned {
		select {
		case <-e.workersDone:
		default:
			if stuck := e.settings.Slots - int(e.workerExits.Load()); stuck > 0 {
				e.logger.Warn(ctx, eventStopAbandoned, slog.Int64(attrCount, int64(stuck)))
			}
		}
	}

	e.mu.Lock()
	e.started = false
	e.stopped = true
	e.mu.Unlock()
	e.logger.Info(ctx, eventEngineStopped)
	return nil
}

// Enqueue stores one job. The kind must be registered; the run time must be
// set. The record is built from the kind's policy and the injected clock, the
// parent trace context is captured through the propagator, and the store
// absorbs a re-enqueue of the same (kind, idempotency key) with an identical
// payload — returning the identifier of the record already holding the key.
// Reusing the key with a different payload surfaces ErrIdempotencyConflict.
func (e *Engine) Enqueue(ctx context.Context, req EnqueueRequest) (jobmodel.JobID, error) {
	reg, ok := e.registry.lookup(req.Kind)
	if !ok {
		return jobmodel.JobID{}, faults.New(faults.CategoryValidation, codeUnknownKind, detailUnknownKind)
	}
	if req.RunAt.IsZero() {
		return jobmodel.JobID{}, faults.New(faults.CategoryValidation, codeEnqueueInvalid, detailEnqueueInvalid)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return jobmodel.JobID{}, faults.Wrap(err, faults.CategoryInternal, codeEnqueueInvalid, detailEnqueueInvalid)
	}
	key := req.IdempotencyKey
	if key == "" {
		// An unkeyed job must stay independent of every other unkeyed job of
		// the kind; a fresh unique key dedupes it against nothing but
		// itself, which is the honest meaning of "no idempotency key".
		generated, genErr := uuid.NewV7()
		if genErr != nil {
			return jobmodel.JobID{}, faults.Wrap(genErr, faults.CategoryInternal, codeEnqueueInvalid, detailEnqueueInvalid)
		}
		key = generated.String()
	}
	now := e.now()
	job := jobmodel.Job{
		ID:             jobmodel.JobID(id),
		Kind:           req.Kind,
		PayloadVersion: req.PayloadVersion,
		Payload:        append([]byte(nil), req.Payload...),
		Queue:          reg.Policy.Queue,
		Priority:       reg.Policy.Priority,
		State:          jobmodel.StatePending,
		RunAt:          req.RunAt,
		Deadline:       req.Deadline,
		MaxAttempts:    reg.Policy.MaxAttempts,
		EffectSafety:   reg.Policy.Effect,
		IdempotencyKey: key,
		ConcurrencyKey: req.ConcurrencyKey,
		TraceParent:    e.captureTraceParent(ctx),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := e.store.Enqueue(ctx, job); err != nil {
		// The idempotency sentinel travels unchanged so callers can branch
		// with errors.Is; the store already speaks the shared vocabulary.
		return jobmodel.JobID{}, err
	}
	return e.resolveEnqueuedID(ctx, req.Kind, key, job.ID)
}

// resolveEnqueuedID answers the identifier the idempotency key resolved to.
// The store absorbs a duplicate silently, so the engine probes its own
// record: a fresh insert answers with the built identifier, an absorbed
// re-enqueue answers with the identifier this engine remembers for the key.
// An absorption by a record only a foreign engine knows is answered with the
// built identifier; the store contract offers no lookup by key, and the
// caller's own record is unchanged either way.
func (e *Engine) resolveEnqueuedID(ctx context.Context, kind jobmodel.Kind, key string, built jobmodel.JobID) (jobmodel.JobID, error) {
	composite := idemKey{kind: kind, key: key}
	if _, err := e.store.Get(ctx, built); err == nil {
		e.mu.Lock()
		e.enqueued[composite] = built
		e.mu.Unlock()
		return built, nil
	}
	e.mu.Lock()
	remembered := e.enqueued[composite]
	e.mu.Unlock()
	if !remembered.IsZero() {
		if _, err := e.store.Get(ctx, remembered); err == nil {
			return remembered, nil
		}
	}
	e.mu.Lock()
	e.enqueued[composite] = built
	e.mu.Unlock()
	return built, nil
}

// Cancel asks a job to stop. It sets the cooperative stop flag on the record
// (idempotent, any state) and, when that job is running on this engine,
// cancels the running attempt with the requested cause so the handler can
// yield and the attempt is recorded as cancelled.
func (e *Engine) Cancel(ctx context.Context, id jobmodel.JobID) error {
	if err := e.store.RequestCancel(ctx, id); err != nil {
		return err
	}
	e.mu.Lock()
	handle := e.running[id]
	e.mu.Unlock()
	if handle != nil {
		handle.cancel(stopCause{jobmodel.CancelRequested})
	}
	return nil
}

// Requeue deliberately moves a failed or uncertain job back to pending with a
// raised fence, carrying the supplied fault code for diagnosis. It is the
// operator's decision, not a retry: no attempt is spent.
func (e *Engine) Requeue(ctx context.Context, id jobmodel.JobID, faultCode string) error {
	return e.store.Requeue(ctx, id, faultCode)
}

// Prune removes finished records older than the retention window, with their
// attempt history, and returns how many jobs were deleted. It is the
// retention housekeeping pass the maintenance job runs on schedule.
func (e *Engine) Prune(ctx context.Context) (int64, error) {
	return e.store.Prune(ctx, jobmodel.PruneRequest{
		FinishedBefore: e.now().Add(-e.settings.Retention),
		Limit:          e.settings.BatchSize,
	})
}

// Store exposes the engine's store for tests and wiring only. The engine
// remains the only production caller of the store through its own loops.
func (e *Engine) Store() Store {
	return e.store
}

// defaultJitter draws a uniform random delay in [0, cap): retry jitter is
// load spreading, not a cryptographic choice, so the fast non-crypto
// generator is the right tool.
func defaultJitter(cap time.Duration) time.Duration {
	if cap <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(cap)))
}

// defaultPropagator is the W3C trace-context propagator: the engine captures
// and restores exactly the traceparent token the repository's tracing
// convention carries. It is a read-only singleton with no state.
var defaultPropagator = propagation.TraceContext{}

// captureTraceParent injects the caller's trace context into a carrier and
// reads the W3C trace-context token back out. An inactive span captures the
// empty token, and no payload data ever flows through this path.
func (e *Engine) captureTraceParent(ctx context.Context) string {
	carrier := make(propagation.MapCarrier)
	e.propagator.Inject(ctx, carrier)
	return carrier[traceParentHeader]
}

// runContext restores the stored trace context for one run: the parent is the
// run's context, and the stored token, when present, re-attaches the span the
// enqueue captured.
func (e *Engine) runContext(parent context.Context, traceParent string) context.Context {
	if traceParent == "" {
		return parent
	}
	carrier := make(propagation.MapCarrier)
	carrier.Set(traceParentHeader, traceParent)
	return e.propagator.Extract(parent, carrier)
}

// withdrawStoreHealth records a failed store interaction: readiness is
// withdrawn until a later interaction succeeds.
func (e *Engine) withdrawStoreHealth() {
	e.storeHealthy.Store(false)
}

// restoreStoreHealth records a successful store interaction.
func (e *Engine) restoreStoreHealth() {
	e.storeHealthy.Store(true)
}

// stopCause is the typed reason the engine — not the handler — stopped a
// run. Because it is a distinct error type rather than a string, the engine
// branches on typed causes through context.Cause and errors.As, never by
// matching message text.
type stopCause struct {
	cause jobmodel.CancelCause
}

// Error renders the typed cause as its fixed technical identifier.
func (c stopCause) Error() string {
	return "jobs: run stopped with cause " + string(c.cause)
}

// stopCauseOf extracts the typed stop cause from a context cause, reporting
// whether the engine itself stopped the run.
func stopCauseOf(err error) (stopCause, bool) {
	if err == nil {
		return stopCause{}, false
	}
	var cause stopCause
	if errors.As(err, &cause) {
		return cause, true
	}
	return stopCause{}, false
}
