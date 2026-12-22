// Package composition implements the dependency-composition responsibility
// from docs/ARCHITECTURE.md: it is the one controlled construction root that
// builds the approved application graph from the validated configuration,
// supplies the shared logging and observability dependencies, connects each
// consumer capability to the concrete implementation selected for it,
// registers lifecycle-owning components with the Stage 03 runtime, and
// releases every resource it acquired when construction fails partway. It
// is assembly, not product behaviour: it owns no component responsibility,
// no business logic and no lifecycle of its own — internal/runtime remains
// the lifecycle owner, the executable keeps signals and exit codes — and it
// is not a service locator: the architecture check permits only executable
// packages to import it, and nothing may fetch components from it by name.
package composition

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/config"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/observability"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/runtime"
)

// Composition fault codes, fixed technical identifiers.
const (
	codeContextExpired   = "COMPOSITION-CONTEXT-EXPIRED"
	codeContextCancelled = "COMPOSITION-CONTEXT-CANCELLED"
	codeNilConfig        = "COMPOSITION-NIL-CONFIG"
	codeNilWriter        = "COMPOSITION-NIL-WRITER"
	codeNilLogger        = "COMPOSITION-NIL-LOGGER"
	codeNilSystem        = "COMPOSITION-NIL-SYSTEM"
	codeNilRuntime       = "COMPOSITION-NIL-RUNTIME"
	codeNilHealth        = "COMPOSITION-NIL-HEALTH"
	codeMissingLogger    = "COMPOSITION-MISSING-LOGGER"
	codeMissingSystem    = "COMPOSITION-MISSING-SYSTEM"
	codeMissingRuntime   = "COMPOSITION-MISSING-RUNTIME"
	codeMissingHealth    = "COMPOSITION-MISSING-HEALTH"
)

// Fault details, fixed technical strings that never carry values.
const (
	detailContextExpired   = "the composition context expired before construction began"
	detailContextCancelled = "the composition context was cancelled before construction began"
	detailNilConfig        = "validated configuration is required; the root reads no environment on its own"
	detailNilWriter        = "a log writer is required; the executable owns the destination and the root owns construction"
	detailNilPart          = "a constructor returned no implementation and no error; a partially constructed application is never handed out"
	detailMissingLogger    = "the logger construction step names no constructor; an incomplete plan is never executed"
	detailMissingSystem    = "the telemetry construction step names no constructor; an incomplete plan is never executed"
	detailMissingRuntime   = "the runtime construction step names no constructor; an incomplete plan is never executed"
	detailMissingHealth    = "the health construction step names no constructor; an incomplete plan is never executed"
)

// scopeRuntime is the runtime's fixed meter scope, kept identical to the
// Stage 03 executable wiring so instrument continuity survives the move.
const scopeRuntime = "waxprep/runtime"

// Settings is the composition input: the validated configuration every
// component derives from, and the log destination the executable's
// operating-system boundary owns. The root re-reads no environment.
type Settings struct {
	// Config is the validated, immutable application configuration.
	Config *config.Config
	// LogWriter is where the configured logger writes. The executable
	// owns the destination (process stderr); the root owns construction.
	LogWriter io.Writer
}

// App is the constructed application graph: one coherent object whose
// resources have explicit owners. Run hands control to the runtime, which
// owns startup, readiness and shutdown; Shutdown releases what outlives the
// runtime's own stop sequence. The zero value is not usable.
type App struct {
	logger  *logging.Logger
	system  *observability.System
	runtime *runtime.Runtime
}

// Run starts the application and blocks until the context ends, exactly as
// the runtime defines it: startup order, readiness and reverse-order
// shutdown are the runtime's contract, not the composition root's.
func (a *App) Run(ctx context.Context) error {
	return a.runtime.Run(ctx)
}

// Logger returns the configured application logger, so the executable logs
// run and flush faults through the same channel every component uses.
func (a *App) Logger() *logging.Logger {
	return a.logger
}

// Components returns the names of the components registered with the
// runtime in registration order: the audit view of the constructed graph.
func (a *App) Components() []string {
	return a.runtime.Components()
}

// Shutdown releases the resources that outlive the runtime's stop
// sequence: telemetry is flushed once within the caller's budget, and the
// result of that one attempt is returned to every later caller. Call it
// after Run returns, with a fresh budget — never derived from the cancelled
// parent context.
func (a *App) Shutdown(ctx context.Context) error {
	return a.system.Shutdown(ctx)
}

// builders names the concrete constructors the root calls, so the cleanup
// contract can be tested against hostile constructors instead of the happy
// path alone. Production always uses the real constructors; nothing outside
// this package can influence the selection.
type builders struct {
	newLogger  func(slog.Level, io.Writer) (*logging.Logger, error)
	newSystem  func(context.Context, observability.Settings) (*observability.System, error)
	newRuntime func(runtime.Options, ...runtime.Component) (*runtime.Runtime, error)
	newHealth  func(string) (*runtime.HealthService, error)
}

// defaultBuilders is the approved construction plan: the concrete
// constructors of the packages that own each responsibility.
func defaultBuilders() builders {
	return builders{
		newLogger:  logging.New,
		newSystem:  observability.New,
		newRuntime: runtime.New,
		newHealth:  runtime.NewHealthService,
	}
}

// validate proves the construction plan is complete before any step runs.
// A missing constructor is a defect of the plan itself — never of the
// configuration, never of the environment — and calling a nil function
// would turn that defect into a panic mid-construction, so the plan fails
// closed with the stable fault of the first missing step in construction
// order. Production cannot reach this fault because defaultBuilders always
// names every constructor; the check is the fail-closed guarantee the
// architecture promises for any future plan that selects implementations.
func (b builders) validate() error {
	switch {
	case b.newLogger == nil:
		return faults.New(faults.CategoryInternal, codeMissingLogger, detailMissingLogger)
	case b.newSystem == nil:
		return faults.New(faults.CategoryInternal, codeMissingSystem, detailMissingSystem)
	case b.newRuntime == nil:
		return faults.New(faults.CategoryInternal, codeMissingRuntime, detailMissingRuntime)
	case b.newHealth == nil:
		return faults.New(faults.CategoryInternal, codeMissingHealth, detailMissingHealth)
	}
	return nil
}

// Compose constructs the application graph from the validated
// configuration: the configured logger, the telemetry system, the runtime
// with its lifecycle budgets and meter, and the health service bound to the
// runtime as its prober and attached as its component. Construction
// acquires resources in order and releases them in reverse order on any
// failure, so a partially constructed application is never handed out.
func Compose(ctx context.Context, s Settings) (*App, error) {
	return compose(ctx, s, defaultBuilders())
}

// compose is the construction path shared by production and the hostile
// constructor tests.
//
// The ownership rule: a constructor that returns an implementation together
// with an error has still handed that implementation to the root — the error
// never returns ownership to the constructor. Every non-nil resource with a
// release operation is therefore registered with the release stack before
// the constructor's error is inspected, so the failure path releases
// exactly what was acquired, preserves the constructor's error as the
// primary fault, and joins any release failure to it. Nothing is released
// twice: a resource enters the release stack at most once, and leaves it
// only when ownership provably moved elsewhere (the runtime's component
// attachment). The logger and the bare runtime own nothing the root must
// release — the log destination belongs to the executable, and the runtime
// acquires nothing until Run — so they register nothing; the rule still
// governs them: their handed-over values are never used after an error.
func compose(ctx context.Context, s Settings, b builders) (*App, error) {
	// The plan is validated before anything else, so no constructor can
	// run — and no input can mask the defect — on an incomplete plan.
	if err := b.validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, contextFault(err)
	}
	if s.Config == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilConfig, detailNilConfig)
	}
	if s.LogWriter == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilWriter, detailNilWriter)
	}
	cfg := s.Config

	// releases tracks every resource this root acquired, in acquisition
	// order, exactly so a later construction failure can undo them.
	var releases releaseStack

	// fail releases what was acquired and joins every cleanup failure to
	// the construction fault: the primary fault decides the exit path, and
	// no cleanup failure is hidden.
	fail := func(err error) (*App, error) {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), cfg.Lifecycle().StopTimeout)
		defer cancel()
		cleanupErrs := releases.releaseEvery(cleanupCtx)
		return nil, faults.Join(append([]error{err}, cleanupErrs...)...)
	}

	// 1. Configured logger: replaces the executable's bootstrap channel
	// for everything below this point. The ownership rule applies here
	// too: a logger handed over together with an error owns nothing the
	// root must release — its destination belongs to the executable —
	// so there is nothing to register, and the error is never ignored.
	logger, err := b.newLogger(cfg.Logging().Level, s.LogWriter)
	if err != nil {
		return fail(err)
	}
	if logger == nil {
		return fail(faults.New(faults.CategoryInternal, codeNilLogger, detailNilPart))
	}

	// 2. Observability system: the shared telemetry owner; the first
	// resource the root must release if a later step fails.
	system, err := b.newSystem(ctx, telemetrySettings(cfg.Telemetry()))
	// Ownership rule: a non-nil system is acquired even when the
	// constructor also reported an error, so it is registered for
	// release before the error is inspected — the error never hands the
	// resource back, and a handed-over system must not leak on the
	// failure path.
	if system != nil {
		releases.push("telemetry", system.Shutdown)
	}
	if err != nil {
		return fail(err)
	}
	if system == nil {
		return fail(faults.New(faults.CategoryInternal, codeNilSystem, detailNilPart))
	}

	// 3. Runtime: the lifecycle owner, constructed with the configured
	// budgets and its own fixed meter scope. It is never run here, and
	// it is constructed bare — no component is attached yet — so it owns
	// nothing the root must release even when handed over with an
	// error: its components and goroutines begin existing only at Run.
	rt, err := b.newRuntime(runtime.Options{
		Lifecycle: runtime.Lifecycle{
			StartupTimeout: cfg.Lifecycle().StartupTimeout,
			DrainTimeout:   cfg.Lifecycle().DrainTimeout,
			StopTimeout:    cfg.Lifecycle().StopTimeout,
		},
		Logger: logger,
		Meter:  system.Meter(scopeRuntime),
	})
	if err != nil {
		return fail(err)
	}
	if rt == nil {
		return fail(faults.New(faults.CategoryInternal, codeNilRuntime, detailNilPart))
	}

	// 4. Health service: bound to the runtime as its prober and attached
	// as its component. Stage 03 wires no secret requirements: no
	// credential consumer exists yet, so the runtime resolves none.
	health, err := b.newHealth(cfg.Health().Address)
	// Ownership rule, again: a non-nil service is registered for
	// release before the error is inspected. Stop of a service that
	// never started is defined to succeed, so the registration is safe
	// exactly when the constructor also reported an error.
	if health != nil {
		releases.push("health", health.Stop)
	}
	if err != nil {
		return fail(err)
	}
	if health == nil {
		return fail(faults.New(faults.CategoryInternal, codeNilHealth, detailNilPart))
	}
	health.Bind(rt)
	if err := rt.Attach(health); err != nil {
		return fail(err)
	}
	// Attachment succeeded: the runtime owns the component's lifecycle
	// now, so the root's failure path must not stop it.
	releases.pop()

	return &App{logger: logger, system: system, runtime: rt}, nil
}

// contextFault classifies a dead composition context with the shared fault
// vocabulary: an expired context is a timeout, a cancelled one is never a
// retry instruction.
func contextFault(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return faults.Wrap(err, faults.CategoryTimeout, codeContextExpired, detailContextExpired)
	}
	return faults.Wrap(err, faults.CategoryCancelled, codeContextCancelled, detailContextCancelled)
}

// releaseStep is one acquired resource and the operation that releases it.
type releaseStep struct {
	name    string
	release func(context.Context) error
}

// releaseStack is the reverse-order cleanup of acquired resources: a
// partially constructed application must never be mistaken for a complete
// one, and the resources acquired before a construction failure must be
// released by the same root that acquired them.
type releaseStack []releaseStep

// push records one acquired resource in acquisition order.
func (s *releaseStack) push(name string, release func(context.Context) error) {
	*s = append(*s, releaseStep{name: name, release: release})
}

// pop removes the most recent record: ownership of that resource moved to
// another owner before construction finished, so a failure path must not
// release it twice.
func (s *releaseStack) pop() {
	*s = (*s)[:len(*s)-1]
}

// releaseEvery runs the recorded releases in reverse order and returns every
// failure in the order it happened: a failing release never stops the
// remaining ones, and no cleanup failure is hidden.
func (s releaseStack) releaseEvery(ctx context.Context) []error {
	var errs []error
	for i := len(s) - 1; i >= 0; i-- {
		if err := s[i].release(ctx); err != nil {
			errs = append(errs, fmt.Errorf("composition: release %s: %w", s[i].name, err))
		}
	}
	return errs
}

// telemetrySettings maps the validated configuration onto the observability
// system's settings. The insecure flag has no counterpart: the endpoint
// scheme alone decides transport security, and the configuration enforces
// its own production restriction at load time.
func telemetrySettings(tel config.Telemetry) observability.Settings {
	return observability.Settings{
		Enabled:        tel.Enabled,
		Endpoint:       tel.Endpoint,
		SampleRatio:    tel.SampleRatio,
		ExportInterval: tel.ExportInterval,
		ExportTimeout:  tel.ExportTimeout,
		QueueLimit:     tel.QueueLimit,
		BatchLimit:     tel.BatchLimit,
	}
}
