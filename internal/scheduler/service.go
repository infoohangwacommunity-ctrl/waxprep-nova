package scheduler

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	otelmetric "go.opentelemetry.io/otel/metric"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/runtime"
)

// TurnKind is the job kind a dispatched turn is enqueued under; the
// composition root registers the turn handler under this exact kind.
const TurnKind = "scheduler-turn"

// componentName is the fixed component identifier the runtime tracks.
const componentName = "scheduler"

// serviceOptions carries the constructor's optional injections.
type serviceOptions struct {
	now    func() time.Time
	spread func(cap time.Duration) time.Duration
}

// Option customizes the service's injected behavior.
type Option func(*serviceOptions)

// WithNow replaces the service's clock. The default is time.Now in UTC.
func WithNow(fn func() time.Time) Option {
	return func(o *serviceOptions) { o.now = fn }
}

// WithSpread replaces the recovery pass's stagger randomness. The default
// draws uniformly from [0, cap).
func WithSpread(fn func(cap time.Duration) time.Duration) Option {
	return func(o *serviceOptions) { o.spread = fn }
}

// Service is the scheduling loop: it fires due schedules, applies the
// missed-run, usefulness and overlap policies, hands each occurrence to
// background execution through the dispatcher and recovers handoffs a
// previous process left unfinished.
//
// The zero value is not usable; NewService constructs it, Start runs its
// single loop goroutine on a context the service owns, and Stop cancels that
// context and joins the goroutine within the caller's budget. It is safe for
// concurrent use once constructed.
type Service struct {
	settings   Settings
	store      Store
	dispatcher Dispatcher
	logger     *logging.Logger
	telemetry  *instruments
	now        func() time.Time
	spread     func(cap time.Duration) time.Duration

	// mu guards the lifecycle fields.
	mu         sync.Mutex
	started    bool
	stopping   bool
	stopped    bool
	root       context.Context
	cancelRoot context.CancelFunc
	loopDone   chan struct{}

	// storeHealthy records the outcome of the loops' last store interaction:
	// a failed one withdraws readiness, never liveness.
	storeHealthy atomic.Bool
}

// NewService constructs the scheduler service. The store owns the schedules;
// the dispatch target is the consumer-owned adapter. The logger and meter must
// be present; nil ones are construction faults. The settings are validated,
// the telemetry instruments are created from the injected meter, and the clock
// and the recovery spread take their defaults unless the options replace them.
// Nothing runs until Start.
func NewService(s Settings, store Store, dispatcher Dispatcher,
	logger *logging.Logger, meter otelmetric.Meter, opts ...Option) (*Service, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	if store == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilStore, detailNilStore)
	}
	if dispatcher == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilDispatcher, detailNilDispatcher)
	}
	if logger == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilLogger, detailNilLogger)
	}
	if meter == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilMeter, detailNilMeter)
	}
	options := serviceOptions{
		now:    defaultNow,
		spread: defaultSpread,
	}
	for _, opt := range opts {
		opt(&options)
	}
	if options.now == nil || options.spread == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailInvalidOption)
	}
	telemetry, err := newInstruments(meter)
	if err != nil {
		return nil, err
	}
	return &Service{
		settings:   s,
		store:      store,
		dispatcher: dispatcher,
		logger:     logger,
		telemetry:  telemetry,
		now:        options.now,
		spread:     options.spread,
	}, nil
}

// Name reports the component name the runtime tracks.
func (s *Service) Name() string { return componentName }

// Start runs the firing and recovery loops on their own context; the given
// context only gates the startup. The loops' context is a fresh child of the
// background — never the startup context — so a cancelled or expiring startup
// can never stop a running scheduler. Start returns once the loop is running;
// firing begins on the loop's first poll tick, while the startup recovery pass
// runs immediately to finish the handoffs a previous process left behind.
func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started || s.stopping || s.stopped {
		s.mu.Unlock()
		return faults.New(faults.CategoryInternal, codeStartState, detailStartState)
	}
	root, cancel := context.WithCancel(context.Background())
	s.root = root
	s.cancelRoot = cancel
	s.loopDone = make(chan struct{})
	s.storeHealthy.Store(true)
	s.started = true
	s.mu.Unlock()

	// The loop goroutine is owned by the service: it exits on the cancelled
	// root, and Stop joins it through loopDone.
	go s.loop(root)

	s.logger.Info(ctx, eventServiceStarted,
		slog.Int64(attrCount, int64(s.settings.RecoveryBatch)))
	return nil
}

// Report tells the runtime whether the loops are alive and the store
// reachable. A failed store interaction withdraws readiness, never liveness:
// the health service keeps the process alive and reports the scheduler as not
// ready until a later interaction succeeds.
func (s *Service) Report(ctx context.Context) runtime.Report {
	s.mu.Lock()
	started, stopping := s.started, s.stopping
	s.mu.Unlock()
	if !started {
		return runtime.Report{Ready: false, Detail: detailReportNotStarted}
	}
	if stopping {
		return runtime.Report{Ready: false, Detail: detailReportStopping}
	}
	select {
	case <-s.loopDone:
		// The loop exited without Stop: an honest not-ready until the
		// operator restarts the service.
		return runtime.Report{Ready: false, Detail: detailReportLoopStopped}
	default:
	}
	if !s.storeHealthy.Load() {
		return runtime.Report{Ready: false, Detail: detailReportStoreFailed}
	}
	return runtime.Report{Ready: true, Detail: detailReportReady}
}

// Stop stops firing at once, abandons nothing it can finish inside the
// context's budget, and returns by that deadline. The loop's context is
// cancelled first, so the in-flight store calls and dispatches see the
// cancellation; a dispatcher that ignores its context can outlast the join,
// and its goroutine is abandoned the way the engine abandons a stubborn
// handler — the recorded occurrences it leaves behind are exactly what the
// next process's recovery pass owns.
func (s *Service) Stop(ctx context.Context) error {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return nil
	}
	if s.stopping || s.stopped {
		// The stop in flight owns the shutdown; a second Stop must not
		// interfere with it and must never block on a stubborn dispatcher.
		s.mu.Unlock()
		return nil
	}
	s.stopping = true
	s.mu.Unlock()

	s.cancelRoot()

	// Join the loop until the caller's deadline. Without a deadline a short
	// floor bounds the wait: the loop notices the cancelled root immediately,
	// so only a dispatcher that ignores its context can outlast it.
	if _, ok := ctx.Deadline(); ok {
		select {
		case <-s.loopDone:
		case <-ctx.Done():
			s.logger.Warn(ctx, eventStopAbandoned)
		}
	} else {
		timer := time.NewTimer(stopWaitFloor)
		select {
		case <-s.loopDone:
		case <-timer.C:
			s.logger.Warn(ctx, eventStopAbandoned)
		}
		timer.Stop()
	}

	s.mu.Lock()
	s.started = false
	s.stopped = true
	s.mu.Unlock()
	s.logger.Info(ctx, eventServiceStopped)
	return nil
}

// PreviewResult is a preview's answer: the next run times and the next due
// instant the schedule would carry.
type PreviewResult struct {
	// Times are the next PreviewCount run times, ascending.
	Times []time.Time
	// NextDue is the first of them, the instant the schedule would wait
	// for.
	NextDue time.Time
}

// Preview validates a proposed schedule exactly like Create and answers
// with the next runs, writing nothing. A grammar that cannot express the
// request, an unknown zone and a proposal with no future occurrence get the
// same faults Create would raise, so the tutor confirms what a commit would
// actually store.
func (s *Service) Preview(ctx context.Context, req CreateRequest) (PreviewResult, error) {
	validated, err := s.validateProposal(req.Rules, req.Instruction, RevisionPolicies{
		Missed:           req.MissedPolicy,
		Overlap:          req.OverlapPolicy,
		UsefulnessWindow: req.UsefulnessWindow,
	})
	if err != nil {
		return PreviewResult{}, err
	}
	return PreviewResult{Times: validated.preview, NextDue: validated.nextDue}, nil
}

// CreateResult reports a created schedule's identifiers and first preview.
type CreateResult struct {
	// ScheduleID identifies the stored schedule.
	ScheduleID ScheduleID
	// RevisionNumber is the schedule's first revision's number.
	RevisionNumber int
	// Preview holds the first upcoming run times.
	Preview []time.Time
}

// Create stores a new schedule with its first revision and derives its next
// due time from the grammar. The owner's active-schedule cap bounds the
// creation; the revision carries the resolved policies.
func (s *Service) Create(ctx context.Context, req CreateRequest) (CreateResult, error) {
	validated, err := s.validateProposal(req.Rules, req.Instruction, RevisionPolicies{
		Missed:           req.MissedPolicy,
		Overlap:          req.OverlapPolicy,
		UsefulnessWindow: req.UsefulnessWindow,
	})
	if err != nil {
		return CreateResult{}, err
	}
	active, err := s.store.CountActiveByOwner(ctx, req.Owner)
	if err != nil {
		return CreateResult{}, err
	}
	if active >= s.settings.MaxSchedulesPerOwner {
		return CreateResult{}, faults.New(faults.CategoryValidation,
			codeLimitOwnerSchedules, detailLimitOwnerSchedules)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return CreateResult{}, faults.Wrap(err, faults.CategoryInternal, codeIdentifier, detailIdentifier)
	}
	now := s.now()
	schedule := Schedule{
		ID:             ScheduleID(id),
		Owner:          req.Owner,
		State:          ScheduleActive,
		RevisionNumber: 1,
		NextDue:        validated.nextDue,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	revision := Revision{
		ScheduleID:       schedule.ID,
		Number:           1,
		Rules:            req.Rules,
		Instruction:      req.Instruction,
		MissedPolicy:     validated.missed,
		OverlapPolicy:    validated.overlap,
		UsefulnessWindow: validated.window,
	}
	if err := s.store.Create(ctx, schedule, revision); err != nil {
		return CreateResult{}, err
	}
	return CreateResult{
		ScheduleID:     schedule.ID,
		RevisionNumber: revision.Number,
		Preview:        validated.preview,
	}, nil
}

// List returns the owner's schedules, newest first.
func (s *Service) List(ctx context.Context, owner OwnerID) ([]Schedule, error) {
	// The per-owner caps bound what one owner can accumulate in practice, so
	// the unbounded owner listing stays an owner-scoped read.
	return s.store.ListByOwner(ctx, OwnerQuery{Owner: owner})
}

// RevisionPolicies is the run policies one revision carries: zero values
// select the defaults (run once late, skip, the settings' usefulness
// window).
type RevisionPolicies struct {
	// MissedPolicy decides what happens to runs missed while the process
	// was down.
	Missed MissedPolicy
	// OverlapPolicy decides what happens when the previous turn is still
	// active.
	Overlap OverlapPolicy
	// UsefulnessWindow bounds how late an occurrence is still worth
	// running; zero selects the settings' default.
	UsefulnessWindow time.Duration
}

// ChangeRules appends an immutable revision with new rules and instruction
// and recalculates the next due time. A wrong owner is indistinguishable
// from a missing schedule, and the owner's rolling-day change cap bounds the
// self-service churn.
func (s *Service) ChangeRules(ctx context.Context, id ScheduleID, owner OwnerID,
	rules RuleSet, instruction provenance.ModelInterpretation,
	policies RevisionPolicies) (PreviewResult, error) {
	schedule, err := s.store.GetOwned(ctx, id, owner)
	if err != nil {
		return PreviewResult{}, err
	}
	// The change cap is judged before the heavier grammar work: a capped
	// owner learns the limit without paying for a validation the cap already
	// refuses.
	changes, err := s.store.CountRevisionsSince(ctx, owner, s.now().Add(-ownerChangeWindow))
	if err != nil {
		return PreviewResult{}, err
	}
	if changes >= s.settings.MaxOwnerChangesPerDay {
		return PreviewResult{}, faults.New(faults.CategoryValidation,
			codeLimitOwnerChanges, detailLimitOwnerChanges)
	}
	validated, err := s.validateProposal(rules, instruction, policies)
	if err != nil {
		return PreviewResult{}, err
	}
	revision := Revision{
		ScheduleID:       id,
		Number:           schedule.RevisionNumber + 1,
		Rules:            rules,
		Instruction:      instruction,
		MissedPolicy:     validated.missed,
		OverlapPolicy:    validated.overlap,
		UsefulnessWindow: validated.window,
	}
	if err := s.store.AppendRevision(ctx, id, revision, validated.nextDue); err != nil {
		return PreviewResult{}, err
	}
	return PreviewResult{Times: validated.preview, NextDue: validated.nextDue}, nil
}

// Pause stops an active schedule from firing.
func (s *Service) Pause(ctx context.Context, id ScheduleID, owner OwnerID) error {
	return s.store.Pause(ctx, id, owner)
}

// Resume returns a paused schedule to active; the paused gap is skipped, so
// the next due time is recalculated from now. A schedule whose rules ran out
// while paused is left paused: resuming it would store a schedule that can
// never fire, and the no-future-runs fault is the honest answer.
func (s *Service) Resume(ctx context.Context, id ScheduleID, owner OwnerID) error {
	schedule, err := s.store.GetOwned(ctx, id, owner)
	if err != nil {
		return err
	}
	revision, err := s.store.GetRevision(ctx, id, schedule.RevisionNumber)
	if err != nil {
		return err
	}
	next, ok, err := revision.Rules.NextAfter(s.now(), s.grammarLimits())
	if err != nil {
		return err
	}
	if !ok {
		return faults.New(faults.CategoryValidation, codeNoFutureRuns, detailNoFutureRuns)
	}
	return s.store.Resume(ctx, id, owner, next)
}

// Cancel ends an active or paused schedule; its still-recorded occurrences
// are skipped, never run.
func (s *Service) Cancel(ctx context.Context, id ScheduleID, owner OwnerID) error {
	return s.store.Cancel(ctx, id, owner)
}

// DeleteAllByOwner removes every schedule, revision and occurrence of the
// owner; the Stage 08 data lifecycle calls it.
func (s *Service) DeleteAllByOwner(ctx context.Context, owner OwnerID) (int64, error) {
	return s.store.DeleteAllByOwner(ctx, owner)
}

// RecalculateDueTimes recomputes every active schedule's next due time from
// its stored rules and moves the stored values that changed. This is the
// timezone-data-change recovery: local intent is authoritative, derived
// instants are not. The enumeration rides the store's due collection with a
// due bound of one horizon past now — every active schedule's stored instant
// was derived inside a horizon of its own reference, so the bound reaches
// them all, and an instant beyond it would re-derive to itself anyway. A
// schedule whose rules ran out is left untouched: its last due is still
// claimable by the firing loop, which completes the schedule through the
// normal firing transaction instead of this pass stranding it.
func (s *Service) RecalculateDueTimes(ctx context.Context) (int, error) {
	now := s.now()
	active, err := s.store.FindDue(ctx, now.Add(s.settings.Horizon), 0)
	if err != nil {
		return 0, err
	}
	limits := s.grammarLimits()
	moved := make(map[ScheduleID]time.Time)
	for i := range active {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		revision, err := s.store.GetRevision(ctx, active[i].ID, active[i].RevisionNumber)
		if err != nil {
			// One unreadable revision must not block the recovery of the
			// rest; the store interaction is logged once and the schedule
			// keeps its stored instant.
			s.storeFailed(ctx, eventRevisionFetchFailed, err)
			continue
		}
		next, ok, err := revision.Rules.NextAfter(now, limits)
		if err != nil {
			s.rulesFailed(ctx, err)
			continue
		}
		if !ok || next.Equal(active[i].NextDue) {
			continue
		}
		moved[active[i].ID] = next
	}
	if len(moved) == 0 {
		return 0, nil
	}
	return s.store.RecalculateDue(ctx, moved)
}

// PruneOccurrences deletes occurrence records older than the cutoff and
// returns how many were removed. One pass is bounded by the recovery batch,
// the same batch discipline the rest of the service runs on, so the
// housekeeping job's runtime stays predictable.
func (s *Service) PruneOccurrences(ctx context.Context, before time.Time) (int64, error) {
	return s.store.PruneOccurrences(ctx, before, s.settings.RecoveryBatch)
}

// PruneEnded removes schedules that ended before the cutoff through the
// owner-provided operation; the Stage 08 data lifecycle's technical-record
// retention sweep is its caller. One pass is bounded by the recovery batch,
// the same batch discipline the rest of the service runs on.
func (s *Service) PruneEnded(ctx context.Context, before time.Time) (int64, error) {
	return s.store.PruneEnded(ctx, before, s.settings.RecoveryBatch)
}

// defaultNow is the service's default clock: time is UTC inside the service,
// so the injected default normalizes every reading to UTC the moment it is
// taken.
func defaultNow() time.Time {
	return time.Now().UTC()
}

// defaultSpread draws the recovery pass's stagger uniformly from [0, cap):
// the spread is load spreading between recovering servers, not a
// cryptographic choice, so the fast non-crypto generator is the right tool.
func defaultSpread(cap time.Duration) time.Duration {
	if cap <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(cap)))
}
