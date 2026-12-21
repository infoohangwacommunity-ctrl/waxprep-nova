// Package runtime owns the process lifecycle coordination: it starts the
// registered components in order, tracks the readiness and liveness the
// health endpoints report, and stops every component in reverse order within
// the configured budgets when the application is told to terminate. It
// implements the Stage 03 operational-infrastructure responsibility "startup,
// readiness, shutdown and health" (docs/ROADMAP.md, Stage 03), and carries
// the health Component the executable registers.
//
// It does not own: configuration parsing (internal/config), log rendering
// and redaction (internal/logging), telemetry export (internal/observability
// owns the meters this package merely consumes), the fault vocabulary
// (internal/faults, which this package speaks but does not define), or the
// operating-system boundary — signals and exit codes belong to the
// executable in cmd/waxprep alone, which is the only caller allowed to
// control process behaviour.
//
// Stage 03 wires no secret requirements: no component in this package
// consumes credentials, and the runtime resolves none. When a credential
// consumer appears in a later stage, the runtime grows that resolution step
// without moving any boundary defined here.
package runtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"

	otelattribute "go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

// Phase is the runtime's lifecycle state, a distinct type so an unvalidated
// string can never stand in for a declared phase. The set is closed; Valid
// rejects everything outside the four constants.
type Phase string

// The declared runtime phases, in lifecycle order.
const (
	// PhaseStarting is the state while components are starting: live but not
	// yet ready.
	PhaseStarting Phase = "starting"
	// PhaseReady is the serving state: every component started and reported
	// ready.
	PhaseReady Phase = "ready"
	// PhaseDraining is the shutdown state: readiness is withdrawn at once and
	// components stop in reverse order.
	PhaseDraining Phase = "draining"
	// PhaseStopped is the terminal state: every component has been stopped.
	PhaseStopped Phase = "stopped"
)

// Valid reports whether p is one of the declared phases.
func (p Phase) Valid() bool {
	switch p {
	case PhaseStarting, PhaseReady, PhaseDraining, PhaseStopped:
		return true
	default:
		return false
	}
}

// Report describes one component's current readiness contribution.
// Detail is operational text only: no configuration values, no credentials
// and nothing derived from student work.
type Report struct {
	// Ready is the component's readiness verdict for this report.
	Ready bool
	// Detail is operational context for the verdict, fit for logs and
	// diagnostics.
	Detail string
}

// Component is one lifecycle-owned unit of the application. The runtime is
// the only caller of these methods; a component never starts or stops
// itself.
//
// Contract every implementation must honour:
//
//	Start must acquire all of the component's resources or fail; when it
//	fails, it must release everything it already acquired before
//	returning — the runtime never calls Stop on a component whose Start
//	failed, so a failed Start owns its own partial cleanup. Starts that
//	succeed are rolled back by the runtime, which calls Stop on every
//	component that started. Report describes the component's CURRENT
//	readiness contribution, not its eventual one. Stop must, in order:
//	(1) immediately stop admitting new work; (2) let active work finish
//	within ctx's remaining budget; (3) when ctx expires, abort active work
//	and close resources; (4) return by its ctx deadline at the latest. A
//	Stop that never returns violates the contract, and the runtime's
//	watchdog abandons it — the component, not the runtime, then owns the
//	stranded work.
type Component interface {
	// Name returns the component's stable diagnostic name, unique within
	// one runtime.
	Name() string
	// Start acquires the component's resources or fails; see the interface
	// contract above.
	Start(ctx context.Context) error
	// Report returns the component's current readiness contribution.
	Report(ctx context.Context) Report
	// Stop releases the component within ctx; see the interface contract
	// above.
	Stop(ctx context.Context) error
}

// Lifecycle holds the three process budgets. All must be positive; New
// rejects anything else because a non-positive budget cannot bound anything.
type Lifecycle struct {
	// StartupTimeout bounds how long the whole startup sequence may take.
	StartupTimeout time.Duration
	// DrainTimeout is the context budget handed to each component during
	// shutdown draining.
	DrainTimeout time.Duration
	// StopTimeout is the overall watchdog budget over the whole stop
	// sequence; a stop sequence that has not returned by then is a breach.
	StopTimeout time.Duration
}

// validate reports the first non-positive budget as a configuration fault
// that names the offending budget, never its value.
func (l Lifecycle) validate() error {
	if l.StartupTimeout <= 0 {
		return faults.New(faults.CategoryConfiguration, codeInvalidLifecycle, detailBudgetPositive+"startup timeout")
	}
	if l.DrainTimeout <= 0 {
		return faults.New(faults.CategoryConfiguration, codeInvalidLifecycle, detailBudgetPositive+"drain timeout")
	}
	if l.StopTimeout <= 0 {
		return faults.New(faults.CategoryConfiguration, codeInvalidLifecycle, detailBudgetPositive+"stop timeout")
	}
	return nil
}

// Options configures one Runtime. The zero value is not usable: New
// validates every field because an unconfigured runtime cannot coordinate
// anything safely.
type Options struct {
	// Lifecycle carries the three process budgets; all must be positive.
	Lifecycle Lifecycle
	// Logger renders the runtime's operational events. Nil is rejected.
	Logger *logging.Logger
	// Meter is the OpenTelemetry meter the runtime's own instruments are
	// created from (go.opentelemetry.io/otel/metric, an approved
	// dependency). Nil is rejected: telemetry wiring is not optional.
	Meter otelmetric.Meter
}

// Runtime owns the application's component lifecycle: ordered startup,
// readiness, liveness and reverse-order shutdown, with every budget coming
// from Options. It implements Prober, so a HealthService bound to it
// reports the runtime's own phases. A Runtime is safe for concurrent use
// once constructed; the zero value is not usable and must be built with
// New.
type Runtime struct {
	// stateMu guards the component registry. Attach writes it only before
	// Run starts; Run snapshots the registry under it once.
	stateMu sync.Mutex
	// components is the registered component set, in registration order.
	components []Component
	// names indexes the registered component names for duplicate checks.
	names map[string]bool

	// phase is the current lifecycle phase; read atomically, written by
	// setPhase from Run only.
	phase atomic.Value
	// runStarted flips once, on the first Run call, and never resets.
	runStarted atomic.Bool

	// readinessMu guards the readiness map below.
	readinessMu sync.Mutex
	// readiness holds every component's latest readiness contribution,
	// seeded from the startup Report pass and updated through SetReadiness.
	// An absent entry means the startup pass has not run yet; Ready consults
	// the map only while the phase is ready.
	readiness map[string]Report

	// lifecycle holds the validated process budgets.
	lifecycle Lifecycle
	// logger renders the runtime's operational events.
	logger *logging.Logger
	// instruments are the runtime's own metrics, created from Options.Meter.
	instruments instruments
	// now is the injected clock; New installs the wall clock and tests may
	// substitute their own.
	now func() time.Time
}

// instruments are the runtime's own OpenTelemetry instruments: the two
// duration histograms and the operation counter with its fixed label
// vocabulary.
type instruments struct {
	// startupDuration records seconds the startup phase took.
	startupDuration otelmetric.Float64Histogram
	// shutdownDuration records seconds the shutdown phase took.
	shutdownDuration otelmetric.Float64Histogram
	// operations counts completed lifecycle operations, labelled with the
	// operation and outcome vocabularies.
	operations otelmetric.Int64Counter
}

// New validates the options and the component set and returns a runtime in
// PhaseStarting. Every component must be non-nil and carry a non-empty,
// unique name; a wiring defect — a nil component, an empty or duplicated
// name, a missing logger or meter, a non-positive budget — is a
// configuration fault. The components are owned by the returned runtime from
// here on; the caller must not start or stop them directly.
func New(opts Options, components ...Component) (*Runtime, error) {
	if err := opts.Lifecycle.validate(); err != nil {
		return nil, err
	}
	if opts.Logger == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilLogger, detailNilLogger)
	}
	if opts.Meter == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilMeter, detailNilMeter)
	}
	owned := make([]Component, 0, len(components))
	names := make(map[string]bool, len(components))
	for _, component := range components {
		if component == nil {
			return nil, faults.New(faults.CategoryConfiguration, codeNilComponent, detailNilComponent)
		}
		name := component.Name()
		if name == "" {
			return nil, faults.New(faults.CategoryConfiguration, codeEmptyName, detailEmptyName)
		}
		if names[name] {
			return nil, faults.New(faults.CategoryConfiguration, codeDuplicateComponent, duplicateComponentDetail(name))
		}
		names[name] = true
		owned = append(owned, component)
	}
	instrumentSet, err := newInstruments(opts.Meter)
	if err != nil {
		return nil, err
	}
	r := &Runtime{
		components:  owned,
		names:       names,
		lifecycle:   opts.Lifecycle,
		logger:      opts.Logger,
		instruments: instrumentSet,
		now:         time.Now,
	}
	r.phase.Store(PhaseStarting)
	return r, nil
}

// newInstruments creates the runtime's own instruments from the configured
// meter. A meter that cannot produce the instruments is an internal fault:
// the metric names and units are fixed code-level facts, so a failure here
// is a programming defect, not an operational condition.
func newInstruments(meter otelmetric.Meter) (instruments, error) {
	var failures []error
	startupDuration, err := meter.Float64Histogram(metricNameStartupDuration,
		otelmetric.WithUnit(metricUnitSeconds), otelmetric.WithDescription(descStartupDuration))
	if err != nil {
		failures = append(failures, err)
	}
	shutdownDuration, err := meter.Float64Histogram(metricNameShutdownDuration,
		otelmetric.WithUnit(metricUnitSeconds), otelmetric.WithDescription(descShutdownDuration))
	if err != nil {
		failures = append(failures, err)
	}
	operations, err := meter.Int64Counter(metricNameOperations,
		otelmetric.WithDescription(descOperations))
	if err != nil {
		failures = append(failures, err)
	}
	if len(failures) > 0 {
		return instruments{}, faults.Wrap(faults.Join(failures...), faults.CategoryInternal,
			codeInstrumentInit, detailInstrumentInit)
	}
	return instruments{
		startupDuration:  startupDuration,
		shutdownDuration: shutdownDuration,
		operations:       operations,
	}, nil
}

// Attach registers one more component. It is allowed only before Run starts;
// afterwards it is a RUNTIME-LATE-ATTACH fault, because a component that
// joined mid-flight would never have been started. A nil component, an
// empty name or a duplicated name is a configuration fault, the same wiring
// defects New rejects.
func (r *Runtime) Attach(component Component) error {
	if component == nil {
		return faults.New(faults.CategoryConfiguration, codeNilComponent, detailNilComponent)
	}
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	if r.runStarted.Load() {
		return faults.New(faults.CategoryInternal, codeLateAttach, detailLateAttach)
	}
	name := component.Name()
	if name == "" {
		return faults.New(faults.CategoryConfiguration, codeEmptyName, detailEmptyName)
	}
	if r.names[name] {
		return faults.New(faults.CategoryConfiguration, codeDuplicateComponent, duplicateComponentDetail(name))
	}
	r.names[name] = true
	r.components = append(r.components, component)
	return nil
}

// Phase returns the current lifecycle phase, atomically.
func (r *Runtime) Phase() Phase {
	return r.phase.Load().(Phase)
}

// Live reports whether the process is worth leaving alive for a supervisor:
// true in starting, ready and draining, false once stopped. Liveness says
// nothing about readiness.
func (r *Runtime) Live() bool {
	switch r.Phase() {
	case PhaseStarting, PhaseReady, PhaseDraining:
		return true
	default:
		return false
	}
}

// Ready reports whether the process is currently serving: true only while
// the phase is ready AND every registered component's latest readiness
// contribution still says ready. Readiness is therefore re-evaluated on
// every question, not remembered from startup: a component that withdraws
// its contribution after startup (through SetReadiness) withdraws the
// process's readiness immediately, so the health endpoint stops admitting
// work, while liveness is untouched — a supervisor keeps the process
// alive and redirects work instead of restarting it. An ordinary
// dependency failure is exactly this shape: stop accepting work, keep the
// process. Only a draining or stopped process is not ready AND not live.
func (r *Runtime) Ready() bool {
	if r.Phase() != PhaseReady {
		return false
	}
	r.readinessMu.Lock()
	defer r.readinessMu.Unlock()
	for _, report := range r.readiness {
		if !report.Ready {
			return false
		}
	}
	return true
}

// SetReadiness records one registered component's current readiness
// contribution, replacing the contribution its startup Report seeded. It is
// the explicit readiness-update channel the health answer is built from: a
// component that can no longer accept work withdraws its contribution, and
// a component that recovers restores it, without either event touching the
// process's phase or liveness. Updates arrive from the owning component
// itself (or its test double); an update naming a component that is not
// registered is a wiring fault, because readiness from nobody is fiction.
// Updates before the startup pass are stored and then superseded by the
// component's startup Report; updates after Run has ended are stored and
// have no effect, because Ready consults the map only in PhaseReady.
func (r *Runtime) SetReadiness(ctx context.Context, name string, report Report) error {
	if name == "" {
		return faults.New(faults.CategoryConfiguration, codeEmptyName, detailEmptyName)
	}
	r.stateMu.Lock()
	known := r.names[name]
	r.stateMu.Unlock()
	if !known {
		return faults.New(faults.CategoryConfiguration, codeUnknownComponent, unknownComponentDetail(name))
	}
	r.readinessMu.Lock()
	if r.readiness == nil {
		r.readiness = make(map[string]Report)
	}
	previous := r.readiness[name]
	r.readiness[name] = report
	r.readinessMu.Unlock()
	if previous.Ready != report.Ready {
		// Only the verdict's change is an operational event; repeated
		// updates of the same verdict are suppressed so a chatty component
		// cannot flood the log.
		r.logger.Info(ctx, eventReadinessChanged,
			slog.String(attrComponent, name),
			slog.Bool(attrReady, report.Ready))
	}
	return nil
}

// Components returns the registered component names in sorted order, for
// diagnostics. The returned slice is a copy the caller may keep.
func (r *Runtime) Components() []string {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	names := make([]string, 0, len(r.components))
	for _, component := range r.components {
		names = append(names, component.Name())
	}
	sort.Strings(names)
	return names
}

// Run executes the whole lifecycle and returns when the process has drained.
//
// Algorithm, step by step:
//
//  1. A second Run on one runtime is a RUNTIME-ALREADY-RUN internal fault;
//     the lifecycle is single-shot and cannot be re-entered.
//  2. The phase is starting, and the startup budget is
//     context.WithTimeout(ctx, StartupTimeout). Each component is started in
//     registration order. On the first failure the runtime rolls back: every
//     already-started component is stopped in reverse order under ONE
//     overall StopTimeout budget guarded by the same watchdog as a normal
//     shutdown — not a fresh budget per component — so a failed startup can
//     never stretch into several stop budgets or hang on a stuck Stop. A
//     component whose Start failed is NOT stopped: the contract above makes
//     a failed Start own its own partial cleanup, and the code, the tests and
//     this comment all say the same thing. Every stop is attempted, and
//     failures are logged (the returned fault is the start fault). The phase
//     becomes stopped and the start failure is returned, wrapped with the
//     component's name unless it is already a fault.
//  3. After every component started, each one's Report must say Ready; a
//     component that started but is not ready is a startup failure and takes
//     the same rollback path. The reports also seed the runtime's readiness
//     map, which later SetReadiness updates keep current; Ready consults it
//     on every question while the phase is ready.
//  4. The phase becomes ready and "startup complete" is logged with the
//     startup duration and the component count.
//  5. Run waits for ctx.Done() — the executable's termination decision.
//  6. The phase becomes draining, which withdraws readiness immediately, and
//     "shutdown beginning" is logged. The drain budget is
//     context.WithTimeout(context.Background(), DrainTimeout), deliberately
//     not derived from the cancelled parent. Every started component is
//     stopped in reverse order under that budget, every stop attempted and
//     every failure collected. The whole stop sequence is guarded by the
//     StopTimeout watchdog: the sequence runs in one goroutine owned by Run,
//     and a timer races its completion. When the timer wins, the breach is
//     logged, the drain budget is cancelled — the abandoned sequence's stop
//     mechanism — and Run returns the collected errors joined with a
//     RUNTIME-STOP-DEADLINE shutdown fault. The watchdog and the stop
//     sequence both return before Run in every case a component honours its
//     Stop contract; the only goroutine that can outlive Run is one stranded
//     inside a Stop call that broke the contract, and the runtime does not
//     wait for it.
//  7. The phase becomes stopped. Startup and shutdown durations are
//     recorded, operation counters are incremented with the fixed outcome
//     vocabulary, and Run returns faults.Join of the collected stop failures
//     — nil on a clean shutdown.
func (r *Runtime) Run(ctx context.Context) error {
	if !r.runStarted.CompareAndSwap(false, true) {
		return faults.New(faults.CategoryInternal, codeAlreadyRun, detailAlreadyRun)
	}
	r.setPhase(PhaseStarting)

	// Snapshot the registry once: Attach is refused from here on, so the
	// sequence sees a stable set.
	r.stateMu.Lock()
	components := append([]Component(nil), r.components...)
	r.stateMu.Unlock()

	startupBegin := r.now()
	startupCtx, cancelStartup := context.WithTimeout(ctx, r.lifecycle.StartupTimeout)
	defer cancelStartup()

	started := make([]Component, 0, len(components))
	for _, component := range components {
		if err := component.Start(startupCtx); err != nil {
			r.rollback(ctx, started)
			r.setPhase(PhaseStopped)
			r.countOperation(metricOpStartup, metricOutcomeFailure)
			return componentStartFault(component.Name(), err)
		}
		started = append(started, component)
	}
	reports := make(map[string]Report, len(components))
	for _, component := range components {
		report := component.Report(startupCtx)
		reports[component.Name()] = report
		if !report.Ready {
			r.rollback(ctx, started)
			r.setPhase(PhaseStopped)
			r.countOperation(metricOpStartup, metricOutcomeFailure)
			return faults.New(faults.CategoryDependency, codeComponentNotReady,
				componentNotReadyDetail(component.Name(), report.Detail))
		}
	}
	r.readinessMu.Lock()
	r.readiness = reports
	r.readinessMu.Unlock()

	startupDuration := r.now().Sub(startupBegin)
	r.setPhase(PhaseReady)
	r.instruments.startupDuration.Record(startupCtx, startupDuration.Seconds())
	r.countOperation(metricOpStartup, metricOutcomeSuccess)
	r.logger.Info(ctx, eventStartupComplete,
		slog.Duration(attrStartupDuration, startupDuration),
		slog.Int(attrComponentCount, len(components)))

	<-ctx.Done()

	shutdownBegin := r.now()
	r.setPhase(PhaseDraining)
	r.logger.Info(ctx, eventShutdownBeginning,
		slog.String(attrPhase, string(PhaseDraining)),
		slog.Duration(attrDrainTimeout, r.lifecycle.DrainTimeout))

	drainCtx, cancelDrain := context.WithTimeout(context.Background(), r.lifecycle.DrainTimeout)
	defer cancelDrain()
	stopFailures, breached := r.stopWithinWatchdog(drainCtx, cancelDrain, len(started), func(stopCtx context.Context) []error {
		return r.stopAll(stopCtx, started)
	})

	r.setPhase(PhaseStopped)
	r.instruments.shutdownDuration.Record(drainCtx, r.now().Sub(shutdownBegin).Seconds())
	if breached {
		r.countOperation(metricOpShutdown, metricOutcomeFailure)
		return faults.Join(append(stopFailures,
			faults.New(faults.CategoryShutdown, codeStopDeadline, stopDeadlineDetail(r.lifecycle.StopTimeout)))...)
	}
	outcome := metricOutcomeSuccess
	if len(stopFailures) > 0 {
		outcome = metricOutcomeFailure
	}
	r.countOperation(metricOpShutdown, outcome)
	return faults.Join(stopFailures...)
}

// stopWithinWatchdog runs one reverse-order stop sequence in a goroutine
// owned by Run and races it against the StopTimeout watchdog timer. It
// returns the stop failures collected so far and whether the watchdog
// breached. The sequence's stop mechanism is its context budget, which the
// breach path cancels; its completion channel is buffered so a late
// completion never blocks it, and it always finishes once the stuck Stop
// call it is stranded in returns.
func (r *Runtime) stopWithinWatchdog(ctx context.Context, cancelBudget context.CancelFunc, stopping int, sequence func(context.Context) []error) ([]error, bool) {
	var collectedMu sync.Mutex
	var collected []error
	stopped := make(chan struct{}, 1)
	go func() {
		failures := sequence(ctx)
		collectedMu.Lock()
		collected = append(collected, failures...)
		collectedMu.Unlock()
		stopped <- struct{}{}
	}()
	watchdog := time.NewTimer(r.lifecycle.StopTimeout)
	defer watchdog.Stop()
	select {
	case <-stopped:
		collectedMu.Lock()
		defer collectedMu.Unlock()
		return append([]error(nil), collected...), false
	case <-watchdog.C:
		cancelBudget()
		collectedMu.Lock()
		defer collectedMu.Unlock()
		r.logger.Warn(ctx, eventStopDeadline,
			slog.Duration(attrStopTimeout, r.lifecycle.StopTimeout),
			slog.Int(attrComponentCount, stopping))
		return append([]error(nil), collected...), true
	}
}

// stopAll stops every started component in reverse order under the drain
// budget, attempting every stop and collecting every failure. A component
// error that is not already a fault is wrapped as a shutdown fault with the
// component's name in the detail.
func (r *Runtime) stopAll(ctx context.Context, started []Component) []error {
	failures := make([]error, 0, len(started))
	for i := len(started) - 1; i >= 0; i-- {
		component := started[i]
		if err := component.Stop(ctx); err != nil {
			failures = append(failures, componentStopFault(component.Name(), err))
		}
	}
	return failures
}

// rollback stops the already-started components in reverse order after a
// failed startup, under ONE overall stop budget guarded by the same
// watchdog as a normal shutdown: the rollback gets a single StopTimeout for
// the whole sequence, not one StopTimeout per component, so five components
// cannot stretch a failed startup into five stop budgets and a stuck Stop
// is abandoned at the deadline instead of hanging Run. Stop failures are
// logged here and not returned: the caller returns the startup fault, and
// these are secondary cleanup results, so logging is their report, not a
// duplicate of a returned error.
func (r *Runtime) rollback(ctx context.Context, started []Component) {
	rollbackCtx, cancelRollback := context.WithTimeout(context.Background(), r.lifecycle.StopTimeout)
	defer cancelRollback()
	_, _ = r.stopWithinWatchdog(rollbackCtx, cancelRollback, len(started), func(stopCtx context.Context) []error {
		return r.rollbackStops(stopCtx, ctx, started)
	})
}

// rollbackStops is the rollback's stop sequence: like stopAll it stops in
// reverse order and attempts every stop, but each failure is also logged
// with the component's name, because rollback results ride on no returned
// error — the log is their report. The sequence runs under its own stop
// budget; reportCtx is the logging context the caller handed rollback.
func (r *Runtime) rollbackStops(stopCtx, reportCtx context.Context, started []Component) []error {
	failures := make([]error, 0, len(started))
	for i := len(started) - 1; i >= 0; i-- {
		component := started[i]
		if err := component.Stop(stopCtx); err != nil {
			failure := componentStopFault(component.Name(), err)
			failures = append(failures, failure)
			r.logger.Warn(reportCtx, eventComponentStopFailed,
				slog.String(attrComponent, component.Name()),
				slog.Any(attrFault, failure))
		}
	}
	return failures
}

// unknownComponentDetail renders the unregistered-readiness fault detail
// with the offending component name.
func unknownComponentDetail(name string) string {
	return fmt.Sprintf(detailUnknownComponentTemplate, name)
}

// duplicateComponentDetail renders the duplicate-registration fault detail
// with the offending component name.
func duplicateComponentDetail(name string) string {
	return fmt.Sprintf(detailDuplicateComponentTemplate, name)
}

// componentNotReadyDetail composes the not-ready startup fault detail from
// the component name and its report's operational detail, when the report
// supplied one.
func componentNotReadyDetail(name, reportDetail string) string {
	detail := fmt.Sprintf(detailComponentNotReadyTemplate, name)
	if reportDetail == "" {
		return detail
	}
	return detail + detailSeparator + reportDetail
}

// stopDeadlineDetail renders the watchdog-breach fault detail with the stop
// timeout that was exceeded.
func stopDeadlineDetail(stopTimeout time.Duration) string {
	return fmt.Sprintf(detailStopDeadlineTemplate, stopTimeout.String())
}

// setPhase writes the current lifecycle phase.
func (r *Runtime) setPhase(p Phase) {
	r.phase.Store(p)
}

// countOperation increments the operation counter with the fixed operation
// and outcome label vocabulary.
func (r *Runtime) countOperation(operation, outcome string) {
	r.instruments.operations.Add(context.Background(), 1,
		otelmetric.WithAttributes(
			otelattribute.String(metricAttrOperation, operation),
			otelattribute.String(metricAttrOutcome, outcome),
		))
}

// componentStartFault classifies a failed component start: an error that is
// already a fault is returned unchanged, anything else is wrapped as a
// dependency fault whose detail names the component.
func componentStartFault(name string, err error) error {
	var fault *faults.Fault
	if errors.As(err, &fault) {
		return err
	}
	return faults.Wrap(err, faults.CategoryDependency, codeComponentStart,
		fmt.Sprintf(detailComponentStartFailedTemplate, name))
}

// componentStopFault classifies a failed component stop: an error that is
// already a fault is returned unchanged, anything else is wrapped as a
// shutdown fault whose detail names the component.
func componentStopFault(name string, err error) error {
	var fault *faults.Fault
	if errors.As(err, &fault) {
		return err
	}
	return faults.Wrap(err, faults.CategoryShutdown, codeComponentStop,
		fmt.Sprintf(detailComponentStopFailedTemplate, name))
}
