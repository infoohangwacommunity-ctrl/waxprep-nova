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
//
// Stage 05 extends the graph with the background subsystem, and only when
// the validated configuration enables it: the credential vault, the shared
// connection pool, the job and schedule stores, the job engine and the
// scheduler, plus the two job-kind registrations and the dispatcher adapter
// that connect them. When background execution is disabled the process keeps
// the exact Stage 04 graph — the construction plan below still names every
// builder either way, so a plan defect fails closed even on the skipped
// path.
package composition

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	otelmetric "go.opentelemetry.io/otel/metric"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/config"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/observability"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/runtime"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// Composition fault codes, fixed technical identifiers.
const (
	codeContextExpired       = "COMPOSITION-CONTEXT-EXPIRED"
	codeContextCancelled     = "COMPOSITION-CONTEXT-CANCELLED"
	codeNilConfig            = "COMPOSITION-NIL-CONFIG"
	codeNilWriter            = "COMPOSITION-NIL-WRITER"
	codeNilLogger            = "COMPOSITION-NIL-LOGGER"
	codeNilSystem            = "COMPOSITION-NIL-SYSTEM"
	codeNilRuntime           = "COMPOSITION-NIL-RUNTIME"
	codeNilHealth            = "COMPOSITION-NIL-HEALTH"
	codeNilVault             = "COMPOSITION-NIL-VAULT"
	codeNilPersistence       = "COMPOSITION-NIL-PERSISTENCE"
	codeNilJobsStore         = "COMPOSITION-NIL-JOBS-STORE"
	codeNilScheduler         = "COMPOSITION-NIL-SCHEDULER-STORE"
	codeNilIdentity          = "COMPOSITION-NIL-IDENTITY"
	codeNilObjectStore       = "COMPOSITION-NILOBJECTSTORE"
	codeMissingDataLifecycle = "COMPOSITION-MISSING-DATALIFECYCLE"
	codeSweepPayload         = "COMPOSITION-SWEEP-PAYLOAD"
	detailSweepPayload       = "the sweep payload does not carry the declared contract's shape"
	codeNilDataLifecycle     = "COMPOSITION-NILDATALIFECYCLE"
	codeNilJobs              = "COMPOSITION-NIL-JOBS"
	codeNilService           = "COMPOSITION-NIL-SCHEDULER"
	codeMissingLogger        = "COMPOSITION-MISSING-LOGGER"
	codeMissingSystem        = "COMPOSITION-MISSING-SYSTEM"
	codeMissingRuntime       = "COMPOSITION-MISSING-RUNTIME"
	codeMissingHealth        = "COMPOSITION-MISSING-HEALTH"
	codeMissingVault         = "COMPOSITION-MISSING-VAULT"
	codeMissingPool          = "COMPOSITION-MISSING-PERSISTENCE"
	codeMissingSchedStr      = "COMPOSITION-MISSING-SCHEDULER-STORE"
	codeMissingIdentity      = "COMPOSITION-MISSING-IDENTITY"
	codeMissingObjectStr     = "COMPOSITION-MISSING-OBJECTSTORE"
	codeMissingJobsStr       = "COMPOSITION-MISSING-JOBS-STORE"
	codeMissingJobs          = "COMPOSITION-MISSING-JOBS"
	codeMissingService       = "COMPOSITION-MISSING-SCHEDULER"
	codeProvenanceAccess     = "COMPOSITION-PROVENANCE-ACCESS"
	codeMaintenanceBody      = "COMPOSITION-MAINTENANCE-PAYLOAD"
	codeMaintenanceWired     = "COMPOSITION-MAINTENANCE-UNWIRED"
	codeTurnPayloadBody      = "COMPOSITION-TURN-PAYLOAD"
	// codeTurnPayloadVersion mirrors the scheduler's own payload-version
	// code on purpose: the handoff payload's serialized contract belongs to
	// the scheduler taxonomy, and the adapter only bridges jobs.Decoder
	// semantics onto it — inventing a second code for the same defect would
	// split one vocabulary in two.
	codeTurnPayloadVersion = "SCHED-PAYLOAD-VERSION"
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
	detailMissingVault     = "the vault construction step names no constructor; an incomplete plan is never executed"
	detailMissingPool      = "the pool construction step names no constructor; an incomplete plan is never executed"
	detailMissingSchedStr  = "the schedule store construction step names no constructor; an incomplete plan is never executed"
	detailMissingJobsStr   = "the job store construction step names no constructor; an incomplete plan is never executed"
	detailMissingJobs      = "the job engine construction step names no constructor; an incomplete plan is never executed"
	detailMissingService   = "the scheduler construction step names no constructor; an incomplete plan is never executed"
	detailProvenanceAccess = "the owner-governed reveal allow list could not be loaded; the schedule store is not constructed without it"
	detailMaintenanceWired = "the housekeeping handler ran before the construction root assigned its targets; a partially constructed handler never runs"
	detailTurnPayloadBody  = "the scheduled-turn handler received a payload that is not a decoded turn"

	// detailMaintenanceVersion and detailMaintenanceShape name the two
	// defects the housekeeping decoder rejects, under its one stable code.
	detailMaintenanceVersion = "the housekeeping payload's version is not supported"
	detailMaintenanceShape   = "the housekeeping payload must be exactly the empty JSON object"

	// detailTurnPayloadVersion carries the scheduler's own fixed detail for
	// the version defect, so code and detail stay one vocabulary.
	detailTurnPayloadVersion = "the handoff payload's version is not supported"
)

// Telemetry scopes, fixed technical identifiers: the runtime's meter scope
// stays identical to the Stage 03 executable wiring so instrument continuity
// survives the move, and the two background components each own their own
// scope the same way.
const (
	scopeRuntime       = "waxprep/runtime"
	scopeJobs          = "waxprep/jobs"
	scopeScheduler     = "waxprep/scheduler"
	scopeObjectStore   = "waxprep/objectstore"
	scopeDataLifecycle = "waxprep/datalifecycle"
)

// The background subsystem's fixed wiring vocabulary: the shared queue both
// Stage 05 job kinds run in, the claim priorities that keep housekeeping
// below scheduled turns, and the run budgets of the two kinds. The run
// budgets are policy, not deployment tuning: a housekeeping pass is bounded
// and never retried beyond its single attempt, while a scheduled turn may
// retry within a wider ceiling because its effect converges through the
// occurrence's idempotency key.
const (
	queueBackgroundDefault = jobs.Queue("default")
	priorityMaintenance    = jobs.Priority(-100)
	priorityTurn           = jobs.Priority(0)

	maintenanceRunTimeout  = 30 * time.Second
	maintenanceAttempts    = 1
	maintenanceBackoff     = 30 * time.Second
	maintenanceBackoffCeil = time.Minute

	turnRunTimeout  = 30 * time.Second
	turnAttempts    = 5
	turnBackoff     = 30 * time.Second
	turnBackoffCeil = 10 * time.Minute
)

// The serialized payload contracts' version gates and shapes, named once so
// the encoder, the decoder and the enqueue agree with the job engine's own
// maintenance envelope.
const (
	maintenancePayloadVersion = 1
	maintenancePayloadEmpty   = "{}"
	turnPayloadVersion        = 1
	turnIDKeyPrefix           = "turn-"
	sweepIDKeyPrefix          = "sweep-"
	eventTurnHandedOff        = "scheduled turn handed off"
	attrJobID                 = "job_id"
	attrOccurrenceID          = "occurrence_id"
)

// The pool's fixed budgets. The configuration owns the worker slot count
// and derives the connection ceiling from it; the connect timeout and the
// connection lifetimes are infrastructure policy the deployment has no knobs
// for, so they are named constants instead of hidden literals.
const (
	poolMinConns         = 1
	poolConnsPerSlot     = 2
	poolConnsHeadroom    = 1
	poolConnectTimeout   = 5 * time.Second
	poolConnLifetime     = 30 * time.Minute
	poolConnIdleLifetime = 5 * time.Minute
)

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
	// vault is the resolved credential snapshot the background block
	// constructed; it is nil when background execution is disabled. It
	// outlives the runtime's stop sequence — the pool consumes its
	// credential at Start, not at construction — so Shutdown wipes it.
	vault *secrets.Vault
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

// Shutdown releases the resources that outlive the runtime's stop sequence:
// the credential vault is wiped once the runtime has stopped the pool that
// consumed its credential, and telemetry is flushed once within the
// caller's budget, the result of that one attempt returned to every later
// caller. Call it after Run returns, with a fresh budget — never derived
// from the cancelled parent context.
func (a *App) Shutdown(ctx context.Context) error {
	if a.vault != nil {
		// The pool that read the connection URL through this vault has
		// already stopped inside Run, so wiping the material now cannot
		// pull a credential out from under a live consumer. Close is
		// idempotent and always answers nil, so a repeated Shutdown
		// observes the first wipe's result.
		if err := a.vault.Close(); err != nil {
			return err
		}
	}
	return a.system.Shutdown(ctx)
}

// builders names the concrete constructors the root calls, so the cleanup
// contract can be tested against hostile constructors instead of the happy
// path alone. Production always uses the real constructors; nothing outside
// this package can influence the selection.
type builders struct {
	newLogger         func(slog.Level, io.Writer) (*logging.Logger, error)
	newSystem         func(context.Context, observability.Settings) (*observability.System, error)
	newRuntime        func(runtime.Options, ...runtime.Component) (*runtime.Runtime, error)
	newHealth         func(string) (*runtime.HealthService, error)
	newVault          func(context.Context, secrets.Source, secrets.Policy, ...secrets.Requirement) (*secrets.Vault, error)
	newPersistence    func(persistence.Settings, *secrets.Scope, *logging.Logger, []persistence.Migration) (*persistence.Pool, error)
	newSchedulerStore func(*persistence.Pool, *provenance.Access, persistence.Stamp) (scheduler.Store, error)
	newJobsStore      func(*persistence.Pool) (jobs.Store, error)
	newIdentity       func(identity.Settings, *secrets.Scope, *logging.Logger, *persistence.Pool, identity.PrincipalID) (*identity.Service, error)
	newObjectStore    func(objectstore.Settings, *secrets.Scope, *logging.Logger, *persistence.Pool, objectstore.Decider, otelmetric.Meter, func() time.Time) (*objectstore.Service, error)
	newDataLifecycle  func(datalifecycle.Settings, *logging.Logger, *persistence.Pool, datalifecycle.Store, datalifecycle.Decider, *objectstore.Service, otelmetric.Meter, func() time.Time) (*datalifecycle.Service, error)
	newJobs           func(jobs.Settings, jobs.Store, *jobs.Registry, *logging.Logger, otelmetric.Meter, ...jobs.Option) (*jobs.Engine, error)
	newScheduler      func(scheduler.Settings, scheduler.Store, scheduler.Dispatcher, *logging.Logger, otelmetric.Meter, ...scheduler.Option) (*scheduler.Service, error)
}

// defaultBuilders is the approved construction plan: the concrete
// constructors of the packages that own each responsibility.
func defaultBuilders() builders {
	return builders{
		newLogger:         logging.New,
		newSystem:         observability.New,
		newRuntime:        runtime.New,
		newHealth:         runtime.NewHealthService,
		newVault:          secrets.Resolve,
		newPersistence:    persistence.New,
		newSchedulerStore: scheduler.NewPostgresStore,
		newJobsStore:      jobs.NewPostgresStore,
		newIdentity:       identity.New,
		newObjectStore:    objectstore.New,
		newDataLifecycle:  datalifecycle.New,
		newJobs:           jobs.New,
		newScheduler:      scheduler.NewService,
	}
}

// validate proves the construction plan is complete before any step runs.
// A missing constructor is a defect of the plan itself — never of the
// configuration, never of the environment — and calling a nil function
// would turn that defect into a panic mid-construction, so the plan fails
// closed with the stable fault of the first missing step in construction
// order. Every step is named even when the background block is skipped, so
// a plan defect fails closed on the disabled path too. Production cannot
// reach this fault because defaultBuilders always names every constructor;
// the check is the fail-closed guarantee the architecture promises for any
// future plan that selects implementations.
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
	case b.newVault == nil:
		return faults.New(faults.CategoryInternal, codeMissingVault, detailMissingVault)
	case b.newPersistence == nil:
		return faults.New(faults.CategoryInternal, codeMissingPool, detailMissingPool)
	case b.newSchedulerStore == nil:
		return faults.New(faults.CategoryInternal, codeMissingSchedStr, detailMissingSchedStr)
	case b.newIdentity == nil:
		return faults.New(faults.CategoryInternal, codeMissingIdentity, detailNilPart)
	case b.newObjectStore == nil:
		return faults.New(faults.CategoryInternal, codeMissingObjectStr, detailNilPart)
	case b.newJobsStore == nil:
		return faults.New(faults.CategoryInternal, codeMissingJobsStr, detailMissingJobsStr)
	case b.newJobs == nil:
		return faults.New(faults.CategoryInternal, codeMissingJobs, detailMissingJobs)
	case b.newScheduler == nil:
		return faults.New(faults.CategoryInternal, codeMissingService, detailMissingService)
	}
	return nil
}

// Compose constructs the application graph from the validated
// configuration: the configured logger, the telemetry system, the runtime
// with its lifecycle budgets and meter, and the health service bound to the
// runtime as its prober and attached as its component. When the
// configuration enables background execution, the graph additionally
// carries the credential vault, the shared pool, the job and schedule
// stores, the job engine and the scheduler, in that construction order.
// Construction acquires resources in order and releases them in reverse
// order on any failure, so a partially constructed application is never
// handed out.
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
// The job and schedule stores hold no goroutines and own no resources of
// their own — they borrow the pool's connections — so they too register
// nothing; releasing the pool releases them. A component attached to the
// runtime leaves the stack: the runtime owns its lifecycle, and a
// component that never started owns nothing for a later failure path to
// release.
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
	// as its component.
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

	// The constructed graph. The vault field is assigned by the
	// background block below — the only step that resolves one — and
	// Shutdown wipes it after the runtime stopped the pool that consumed
	// its credential.
	app := &App{logger: logger, system: system, runtime: rt}

	// 5. Background execution: the vault, the shared pool, the schedule
	// and job stores, the registry with its two kinds, the engine, the
	// dispatcher adapter and the scheduler. The whole block is skipped
	// when the configuration disabled background execution: no vault is
	// resolved, no pool exists, no store or engine is constructed and
	// the provenance allow list is never even loaded — the process keeps
	// the exact Stage 04 graph. The construction plan still names every
	// builder either way (validate checks them all before anything
	// runs), so the skipped path fails closed on a plan defect too.
	if !cfg.Background().Enabled {
		return app, nil
	}

	// 5a. Vault: the resolved credential snapshot the pool consumes at
	// Start. The acquisition policy comes from the validated environment;
	// the source matches the policy — the process environment where the
	// policy allows it, the configured file root where it does not — and
	// the pool's requirement is completed with its file location so one
	// requirement value serves both policies. A non-nil vault is
	// registered before the error is inspected; Close is idempotent and
	// always answers nil, so the registration is safe exactly when the
	// constructor also reported an error.
	acquisitionPolicy := secrets.PolicyFor(cfg.Env())
	vault, err := b.newVault(ctx, secretsSource(cfg.SecretFileRoot(), acquisitionPolicy),
		acquisitionPolicy, databaseRequirement(), identityKERequirement(), identityPepperRequirement(),
		objectstoreCredentialsRequirement(), objectstoreKERequirement())
	if vault != nil {
		releases.push("vault", func(context.Context) error { return vault.Close() })
	}
	if err != nil {
		return fail(err)
	}
	if vault == nil {
		return fail(faults.New(faults.CategoryInternal, codeNilVault, detailNilPart))
	}
	app.vault = vault

	// The pool's consumer scope: the vault hands out exactly the
	// requirements the consumer owns, so the scope claim can only fail
	// when the vault was resolved without the pool's requirement — a
	// wiring defect the vault's own fault names.
	scope, err := vault.For(persistence.Consumer)
	if err != nil {
		return fail(err)
	}

	// 5b. Pool: the shared connection pool, with the approved migration
	// list — the job store's schema first, the schedule store's second,
	// in the ascending version order the migration runner enforces. A
	// non-nil pool is registered before the error is inspected; Stop of
	// an unstarted pool is defined to succeed.
	pool, err := b.newPersistence(persistenceSettings(cfg.Background(), cfg.Database(), cfg.Env()), scope, logger,
		Migrations())
	if pool != nil {
		releases.push("persistence", pool.Stop)
	}
	if err != nil {
		return fail(err)
	}
	if pool == nil {
		return fail(faults.New(faults.CategoryInternal, codeNilPersistence, detailNilPart))
	}
	if err := rt.Attach(pool); err != nil {
		return fail(err)
	}
	// Attachment succeeded: the runtime owns the pool's lifecycle now, so
	// the root's failure path must not stop it. A pool that never
	// started owns no connections, so a later failure leaves nothing
	// behind.
	releases.pop()

	// 5b-bis. Identity: the Stage 07 component that resolves the identity
	// key material at Start, constructs the identity store and exposes
	// resolution, the owner bridge, sessions, decisions and the break-glass
	// context. The composition mints the identity service's principal — a
	// construction-time identity, exactly the way the migrator credential
	// is a deployment identity — and the identity scope holds exactly the
	// two key requirements the vault resolved with the pool's credential.
	// The service is registered before the error is inspected; Stop of a
	// never-started service is defined to succeed.
	identityScope, err := vault.For(identity.Consumer)
	if err != nil {
		return fail(err)
	}
	identityService, err := b.newIdentity(identitySettings(cfg), identityScope, logger, pool,
		identity.NewPrincipalID())
	if identityService != nil {
		releases.push("identity", identityService.Stop)
	}
	if err != nil {
		return fail(err)
	}
	if identityService == nil {
		return fail(faults.New(faults.CategoryInternal, codeNilIdentity, detailNilPart))
	}
	if err := rt.Attach(identityService); err != nil {
		return fail(err)
	}
	releases.pop()

	// 5b-bis. The objectstore service: the storage provider, the envelope
	// encryption, the transfer protocol and the verified read paths. The
	// vault must carry this consumer's two requirements — the KEK and the
	// provider credential — or the scope claim fails the whole construction
	// (the honest-selection rule: the storage layer is never constructed
	// against a vault that does not hold its keys). The service starts
	// after the identity service, which supplies the decision surface its
	// authorization path consumes; the reveal access is wired as soon as
	// the governed allow list loads below.
	objectstoreScope, err := vault.For(objectstore.Consumer)
	if err != nil {
		return fail(err)
	}
	objectstoreService, err := b.newObjectStore(objectstoreSettings(cfg), objectstoreScope, logger, pool,
		identityService, system.Meter(scopeObjectStore), time.Now)
	if objectstoreService != nil {
		releases.push("objectstore", objectstoreService.Stop)
	}
	if err != nil {
		return fail(err)
	}
	if objectstoreService == nil {
		return fail(faults.New(faults.CategoryInternal, codeNilObjectStore, detailNilPart))
	}
	if err := rt.Attach(objectstoreService); err != nil {
		return fail(err)
	}
	releases.pop()

	// 5c. Provenance access: the schedule store persists a revision's
	// instruction only behind the owner-governed reveal, so the allow
	// list loads before the store is built and a failed load fails the
	// whole construction — an unguarded schedule store is never handed
	// out.
	access, err := provenance.GovernedAccess(ctx, cfg.ProvenanceAccessFile())
	if err != nil {
		return fail(faults.Wrap(err, faults.CategoryConfiguration, codeProvenanceAccess, detailProvenanceAccess))
	}
	// The objectstore is the governed allow list's second production entry:
	// its streaming upload is the one reveal site in the storage substrate.
	objectstoreService.SetAccess(access)

	// 5c-bis. The data lifecycle service: policies, states, events, lineage
	// and the sweeps. It consumes the objectstore's public surface and its
	// commit seam; the seam wiring makes every commit enter lifecycle
	// governance in the same transaction.
	dlStore, err := datalifecycle.NewPostgresStore(pool)
	if err != nil {
		return fail(err)
	}
	datalifecycleService, err := b.newDataLifecycle(datalifecycleSettings(cfg), logger, pool, dlStore,
		identityService, objectstoreService, system.Meter(scopeDataLifecycle), time.Now)
	if datalifecycleService != nil {
		releases.push("datalifecycle", datalifecycleService.Stop)
	}
	if err != nil {
		return fail(err)
	}
	if datalifecycleService == nil {
		return fail(faults.New(faults.CategoryInternal, codeNilDataLifecycle, detailNilPart))
	}
	objectstoreService.SetSink(datalifecycleService)
	if err := rt.Attach(datalifecycleService); err != nil {
		return fail(err)
	}
	releases.pop()

	// 5d. Schedule store: the scheduler's persistence over the shared
	// pool. Stores hold no goroutines and own no resources of their own
	// — they borrow the pool's connections — so there is nothing to
	// register with the release stack; the ownership rule still
	// governs the handed-over value: it is never used after an error,
	// and releasing the pool releases the store.
	// The scheduler's service stamp: the schedule store's row-level-security
	// identity. The principal is minted at composition — construction-time
	// identity, the pattern the migrator credential established — and the
	// grants that authorize it key on the principal kind, never on a
	// per-boot identifier.
	schedulerStamp := persistence.Stamp{
		TenantID:    identity.PlatformTenantID.String(),
		PrincipalID: identity.NewPrincipalID().String(),
		ActorKind:   string(identity.KindService),
	}
	scheduleStore, err := b.newSchedulerStore(pool, access, schedulerStamp)
	if err != nil {
		return fail(err)
	}
	if scheduleStore == nil {
		return fail(faults.New(faults.CategoryInternal, codeNilScheduler, detailNilPart))
	}

	// 5e. Job store: the engine's persistence over the same pool, with
	// the same nothing-to-release reasoning as the schedule store.
	jobStore, err := b.newJobsStore(pool)
	if err != nil {
		return fail(err)
	}
	if jobStore == nil {
		return fail(faults.New(faults.CategoryInternal, codeNilJobsStore, detailNilPart))
	}

	// 5f. Registry: both Stage 05 kinds register before the engine is
	// constructed, because the engine's constructor freezes the
	// registry. The housekeeping handler reads its engine and scheduler
	// references through the local holder below: neither exists at
	// registration time, both are assigned before construction returns,
	// and the handler can only run after Start — which the runtime
	// calls strictly after composition succeeded — so the indirection
	// is safe by lifecycle order, not by hope.
	var housekeeping maintenanceTargets
	registry := jobs.NewRegistry()
	if err := registerStage05Kinds(registry, logger, &housekeeping); err != nil {
		return fail(err)
	}

	// Stage 08 sweep kinds: the objectstore's audit and reconcile passes,
	// the lifecycle sweep and the restore drill, registered before the
	// engine freezes the registry. The registration reads the lifecycle
	// settings' batch through the holder, so the holder's lifecycle
	// configuration is assigned here — once, before any goroutine that
	// could read it exists — and the write-once holder rule holds exactly
	// as it did for the Stage 05 targets.
	housekeeping.lifecycleCfg = datalifecycleSettings(cfg)
	if err := registerStage08Kinds(registry, &housekeeping); err != nil {
		return fail(err)
	}

	// 5g. Job engine: the claimer, workers, reaper and maintenance loop
	// over the job store, with its own fixed meter scope. The engine is
	// constructed owning nothing — its goroutines begin at Start — so
	// Stop of a never-started engine is defined to succeed, which is
	// what makes the registration below safe exactly when the
	// constructor also reported an error.
	engine, err := b.newJobs(backgroundJobsSettings(cfg.Background()), jobStore, registry, logger,
		system.Meter(scopeJobs))
	if engine != nil {
		releases.push("jobs", engine.Stop)
	}
	if err != nil {
		return fail(err)
	}
	if engine == nil {
		return fail(faults.New(faults.CategoryInternal, codeNilJobs, detailNilPart))
	}

	// 5h. Dispatcher adapter: the engine-backed implementation of the
	// scheduler's dispatch contract. It is assembled here — after the
	// engine exists, because it dispatches through it, and before the
	// scheduler is constructed, because the scheduler consumes it —
	// because it is the one boundary the architecture keeps between the
	// two packages: the scheduler never imports the job engine.
	dispatcher := turnDispatcher{engine: engine}

	// 5i. Scheduler: the firing loop over the schedule store, with its
	// own fixed meter scope. A non-nil service is registered before the
	// error is inspected, exactly like every lifecycle-owning component
	// above.
	service, err := b.newScheduler(schedulerSettings(cfg), scheduleStore, dispatcher, logger,
		system.Meter(scopeScheduler))
	if service != nil {
		releases.push("scheduler", service.Stop)
	}
	if err != nil {
		return fail(err)
	}
	if service == nil {
		return fail(faults.New(faults.CategoryInternal, codeNilService, detailNilPart))
	}

	// Both targets the housekeeping handler reads exist now; nothing has
	// run yet, so this assignment is the last write the holder ever
	// sees, and every goroutine that could read it is created strictly
	// later, at Start.
	housekeeping.engine = engine
	housekeeping.service = service
	housekeeping.retention = cfg.Background().Retention
	// Stage 08 targets: the storage and lifecycle surfaces the maintenance
	// pass drives, assigned once both services exist (the write-once
	// holder pattern). The identity security-event prune and the scheduler's
	// ended-schedule prune are the owner-provided operations the retention
	// sweep calls under its grant (decision D4).
	housekeeping.objects = objectstoreService
	housekeeping.lifecycle = datalifecycleService
	housekeeping.securityPrune = func(ctx context.Context, before time.Time) (int64, error) {
		return identityService.PruneSecurityEvents(ctx, before)
	}
	housekeeping.endedPrune = func(ctx context.Context, before time.Time) (int64, error) {
		return service.PruneEnded(ctx, before)
	}
	housekeeping.securityBudget = cfg.Identity().EventRetention
	housekeeping.storageCfg = objectstoreSettings(cfg)

	// 5j. Attach order matches the runtime's Start order — health,
	// persistence, identity, objectstore, jobs, scheduler; the pool was
	// attached at 5b, the identity service and the objectstore at their
	// own steps — and the runtime stops in reverse. Each attachment
	// moves lifecycle ownership to the runtime, so the root's failure
	// path pops the release in turn; a component that never started owns
	// nothing for a later failure to release.
	if err := rt.Attach(engine); err != nil {
		return fail(err)
	}
	releases.pop()
	if err := rt.Attach(service); err != nil {
		return fail(err)
	}
	releases.pop()

	return app, nil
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

// secretsSource builds the acquisition source the validated environment's
// policy demands. Development and test may read credentials from the
// process environment — the environment source's documented production
// wiring is the process environment itself, handed over here as the
// source's medium, not read as a setting — while production runs closed on
// the file source rooted at the configured directory, so every credential
// is provisioned as an owner-readable file. The source and the policy are
// derived from one validated environment, so they can never disagree.
func secretsSource(root string, policy secrets.Policy) secrets.Source {
	if policy.AllowEnvironmentSource {
		return secrets.NewEnvSource(os.Environ)
	}
	return secrets.FileSourceFor(root, policy)
}

// databaseRequirement completes the pool's credential requirement with its
// file location. The requirement the pool declares is environment-shaped —
// no file — which the permissive development policy serves; the production
// policy forbids the environment source and Resolve fails closed on a
// file-less requirement, so the root names the file the credential is
// provisioned under: the credential's own name below the configured root.
// The environment source ignores the file location, so one requirement
// value serves both policies, and an operator provisioning
// <secrets root>/database-url is following the credential's own name, not
// a second convention to remember.
func databaseRequirement() secrets.Requirement {
	requirement := persistence.Requirement()
	requirement.File = persistence.DatabaseRequirementName
	return requirement
}

// persistenceSettings maps the background and database configurations onto
// the pool's settings. MinConns stays the fixed warm-connection floor;
// MaxConns grows with the worker slot count — every slot can hold one claim
// connection while the loops keep a little headroom (slots*2+1) — and the
// connect timeout and connection lifetimes are the fixed conservative
// budgets declared above: infrastructure policy, not deployment tuning. The
// Stage 06 statement, lock-wait, idle-transaction and migration budgets come
// from the database section, and the transport rule follows the
// environment: production requires a connection that verifies the server's
// identity, development does not.
// migrateModeToken mirrors the configuration's verified migration token
// onto the pool's mode type; the token is already validated by the
// configuration, so this mapping is total by construction.
const migrateModeToken = "verify"

func persistenceSettings(bg config.Background, db config.Database, env config.Environment) persistence.Settings {
	mode := persistence.MigrationModeAuto
	if db.Migrations == migrateModeToken {
		mode = persistence.MigrationModeVerify
	}
	return persistence.Settings{
		MinConns:                  poolMinConns,
		MaxConns:                  int32(bg.Slots)*poolConnsPerSlot + poolConnsHeadroom,
		ConnectTimeout:            poolConnectTimeout,
		MaxConnLifetime:           poolConnLifetime,
		MaxConnIdleTime:           poolConnIdleLifetime,
		StatementTimeout:          db.StatementTimeout,
		LockTimeout:               db.LockTimeout,
		IdleTxTimeout:             db.IdleTxTimeout,
		MigrationStatementTimeout: db.MigrationStatementTimeout,
		MigrationLockTimeout:      db.MigrationLockTimeout,
		RequireVerifiedTLS:        env == config.EnvironmentProduction,
		MigrationMode:             mode,
	}
}

// identityKERequirement completes the identity service's key-encryption-key
// requirement with its file location, mirroring the application pool's
// requirement: the production file source resolves it under the configured
// secrets root by the credential's own name, and the development environment
// source ignores the location, so one requirement value serves both policies.
func identityKERequirement() secrets.Requirement {
	requirement := identity.KERequirement()
	requirement.File = identity.KERequirementName
	return requirement
}

// identityPepperRequirement completes the blind-index pepper requirement the
// same way.
func identityPepperRequirement() secrets.Requirement {
	requirement := identity.PepperRequirement()
	requirement.File = identity.PepperRequirementName
	return requirement
}

// identitySettings maps the identity configuration onto the identity
// service's settings. The two budgets are the whole section; the key
// material never passes through the configuration, only through the vault.
func identitySettings(cfg *config.Config) identity.Settings {
	return identity.Settings{
		SessionTTL:     cfg.Identity().SessionTTL,
		EventRetention: cfg.Identity().EventRetention,
	}
}

// objectstoreCredentialsRequirement completes the storage provider's
// credential requirement with its file location, mirroring the application
// pool's requirement: the production file source resolves it under the
// configured secrets root by the credential's own name, and the
// development environment source ignores the location, so one requirement
// value serves both policies.
func objectstoreCredentialsRequirement() secrets.Requirement {
	requirement := objectstore.CredentialsRequirement()
	requirement.File = objectstore.CredentialsRequirementName
	return requirement
}

// objectstoreKERequirement completes the objectstore key-encryption-key
// requirement the same way.
func objectstoreKERequirement() secrets.Requirement {
	requirement := objectstore.KERequirement()
	requirement.File = objectstore.KERequirementName
	return requirement
}

// objectstoreSettings maps the validated storage configuration onto the
// objectstore service's settings, field by field. The credential
// requirement name has no counterpart here: the service receives its
// credential through the vault scope, never through settings, and the
// configuration's cross-rule already pinned the name to the requirement
// the scope grants. RequireVersioning follows the environment — production
// refuses to run against a bucket whose versioning cannot be verified,
// development and test do not care — and the quotas cross unchanged,
// because the objectstore's own bounds are the configuration's bounds.
func objectstoreSettings(cfg *config.Config) objectstore.Settings {
	storage := cfg.Storage()
	return objectstore.Settings{
		Provider:       objectstore.ProviderSelection(storage.Provider),
		FilesystemRoot: storage.FilesystemRoot,
		S3: objectstore.S3Settings{
			Endpoint:       storage.S3Endpoint,
			Region:         storage.S3Region,
			Bucket:         storage.S3Bucket,
			ForcePathStyle: storage.S3ForcePathStyle,
		},
		RequireVersioning:      cfg.Env() == config.EnvironmentProduction,
		MaxObjectBytes:         storage.MaxObjectBytes,
		MultipartThresholdByte: storage.MultipartThresholdBytes,
		MultipartPartBytes:     storage.MultipartPartBytes,
		PresignTTL:             storage.PresignTTL,
		StagingTTL:             storage.StagingTTL,
		Quotas: objectstore.QuotaSettings{
			MaxBytes:             storage.QuotaMaxBytes,
			MaxObjects:           storage.QuotaMaxObjects,
			MaxVersionsPerObject: storage.QuotaMaxVersionsPerObject,
		},
		AuditSampleRate: storage.AuditSampleRate,
	}
}

// migratorRequirement completes the release step's credential requirement
// with its file location, mirroring the application pool's requirement: the
// production file source resolves it under the configured secrets root by
// the credential's own name, and the development environment source ignores
// the location, so one requirement value serves both policies.
func migratorRequirement() secrets.Requirement {
	requirement := persistence.MigratorRequirement()
	requirement.File = persistence.MigratorRequirementName
	return requirement
}

// Migrations returns the approved migration list: every owner's declared
// steps merged into one version-ascending history, which the migration
// runner then validates — strictly ascending, no duplicates — so two owners
// that pick the same version fail construction loudly instead of
// interleaving their history. The application pool and the migration
// release step consume this one list, so the two can never disagree about
// what the database should look like.
func Migrations() []persistence.Migration {
	merged := append(jobs.Migrations(), scheduler.Migrations()...)
	merged = append(merged, identity.Migrations()...)
	merged = append(merged, objectstore.Migrations()...)
	merged = append(merged, datalifecycle.Migrations()...)
	slices.SortFunc(merged, func(a, b persistence.Migration) int {
		return cmp.Compare(a.Version, b.Version)
	})
	return merged
}

// migrateBuilders names the concrete constructors the migration release
// step calls, following the root's builders precedent: production always
// uses the real constructors, and the test path substitutes hostile ones.
type migrateBuilders struct {
	newLogger      func(slog.Level, io.Writer) (*logging.Logger, error)
	newVault       func(context.Context, secrets.Source, secrets.Policy, ...secrets.Requirement) (*secrets.Vault, error)
	newPersistence func(persistence.Settings, *secrets.Scope, *logging.Logger, []persistence.Migration) (*persistence.Pool, error)
}

// defaultMigrateBuilders is the release step's approved construction plan.
func defaultMigrateBuilders() migrateBuilders {
	return migrateBuilders{
		newLogger:      logging.New,
		newVault:       secrets.Resolve,
		newPersistence: persistence.New,
	}
}

// validate proves the release step's plan is complete before any step runs.
func (b migrateBuilders) validate() error {
	switch {
	case b.newLogger == nil:
		return faults.New(faults.CategoryInternal, codeMissingLogger, detailMissingLogger)
	case b.newVault == nil:
		return faults.New(faults.CategoryInternal, codeMissingVault, detailMissingVault)
	case b.newPersistence == nil:
		return faults.New(faults.CategoryInternal, codeMissingPool, detailMissingPool)
	default:
		return nil
	}
}

// MigrateSettings is the migration release step's input: the validated
// configuration and the log destination, the same shape as Settings so the
// step's ownership of inputs stays identical to the application root's.
type MigrateSettings struct {
	// Config is the validated configuration.
	Config *config.Config
	// LogWriter is the diagnostics destination, owned by the executable.
	LogWriter io.Writer
}

// migratorSettings maps the configuration onto the release step's pool:
// always the applying mode — applying is the step's entire job — with the
// migration budgets, the small fixed connection shape a release step needs,
// and the environment's transport rule.
func migratorSettings(db config.Database, env config.Environment) persistence.Settings {
	return persistence.Settings{
		MinConns:                  poolMinConns,
		MaxConns:                  poolConnsHeadroom,
		ConnectTimeout:            poolConnectTimeout,
		MaxConnLifetime:           poolConnLifetime,
		MaxConnIdleTime:           poolConnIdleLifetime,
		StatementTimeout:          db.StatementTimeout,
		LockTimeout:               db.LockTimeout,
		IdleTxTimeout:             db.IdleTxTimeout,
		MigrationStatementTimeout: db.MigrationStatementTimeout,
		MigrationLockTimeout:      db.MigrationLockTimeout,
		RequireVerifiedTLS:        env == config.EnvironmentProduction,
		MigrationMode:             persistence.MigrationModeAuto,
		CredentialName:            persistence.MigratorRequirementName,
	}
}

// RunMigrations is the migration release step the waxprep migrate command
// runs: it resolves the migrator credential — its own database user, whose
// permission to change table design is the whole point of being separate —
// applies the approved migration list, and closes the pool within the
// stop budget. It constructs nothing else: no engine, no scheduler, no
// runtime, because the release step owns schema changes and nothing else.
func RunMigrations(ctx context.Context, s MigrateSettings) error {
	return runMigrationsStep(ctx, s, defaultMigrateBuilders())
}

// runMigrationsStep is the release step's construction path, shared by
// production and the hostile constructor tests.
func runMigrationsStep(ctx context.Context, s MigrateSettings, b migrateBuilders) error {
	if err := b.validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return contextFault(err)
	}
	if s.Config == nil {
		return faults.New(faults.CategoryConfiguration, codeNilConfig, detailNilConfig)
	}
	if s.LogWriter == nil {
		return faults.New(faults.CategoryConfiguration, codeNilWriter, detailNilWriter)
	}
	cfg := s.Config

	logger, err := b.newLoggerForStep(s.LogWriter)
	if err != nil {
		return err
	}

	acquisitionPolicy := secrets.PolicyFor(cfg.Env())
	vault, err := b.newVault(ctx, secretsSource(cfg.SecretFileRoot(), acquisitionPolicy), acquisitionPolicy, migratorRequirement())
	if vault != nil {
		defer vault.Close()
	}
	if err != nil {
		return err
	}
	if vault == nil {
		return faults.New(faults.CategoryInternal, codeMissingVault, detailMissingVault)
	}
	scope, err := vault.For(persistence.MigratorConsumer)
	if err != nil {
		return err
	}

	pool, err := b.newPersistence(migratorSettings(cfg.Database(), cfg.Env()), scope, logger, Migrations())
	if pool != nil {
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), cfg.Lifecycle().StopTimeout)
			defer cancel()
			if err := pool.Stop(ctx); err != nil {
				logger.Warn(ctx, eventMigrateStopExceeded, slog.Any("fault", err))
			}
		}()
	}
	if err != nil {
		return err
	}
	if pool == nil {
		return faults.New(faults.CategoryInternal, codeMissingPool, detailMissingPool)
	}
	if err := pool.Start(ctx); err != nil {
		return err
	}
	logger.Info(ctx, eventMigrationsApplied)
	return nil
}

// newLoggerForStep builds the release step's logger over the executable's
// destination.
func (b migrateBuilders) newLoggerForStep(w io.Writer) (*logging.Logger, error) {
	return b.newLogger(slog.LevelInfo, w)
}

// Event names for the release step's log records, fixed technical
// identifiers.
const (
	eventMigrationsApplied   = "migrations applied"
	eventMigrateStopExceeded = "migration step pool close exceeded the stop budget"
)

// backgroundJobsSettings maps the background configuration onto the
// engine's settings, converting the configured queue names into the
// engine's named queue type. The backoff knobs have no counterpart here:
// retry backoff is per-kind policy, declared where each kind registers.
func backgroundJobsSettings(bg config.Background) jobs.Settings {
	queues := make([]jobs.Queue, len(bg.Queues))
	for i, name := range bg.Queues {
		queues[i] = jobs.Queue(name)
	}
	return jobs.Settings{
		Slots:               bg.Slots,
		Queues:              queues,
		Lease:               bg.Lease,
		Heartbeat:           bg.Heartbeat,
		Poll:                bg.Poll,
		BatchSize:           bg.Batch,
		DrainReserve:        bg.DrainReserve,
		SnoozeLimit:         bg.SnoozeLimit,
		MaintenanceInterval: bg.MaintenanceInterval,
		Retention:           bg.Retention,
	}
}

// schedulerSettings maps the validated configuration onto the scheduler's
// settings. The firing loop shares the background section's poll cadence —
// the configuration owns one polling knob for the whole background
// subsystem by design — and the usefulness window becomes the default the
// service applies when a revision declares none of its own.
func schedulerSettings(cfg *config.Config) scheduler.Settings {
	return scheduler.Settings{
		Poll:                    cfg.Background().Poll,
		RecoveryGrace:           cfg.Scheduler().RecoveryGrace,
		RecoverySpread:          cfg.Scheduler().RecoverySpread,
		RecoveryBatch:           cfg.Scheduler().RecoveryBatch,
		MaxSchedulesPerOwner:    cfg.Scheduler().MaxSchedulesPerOwner,
		MaxRulesPerRevision:     cfg.Scheduler().MaxRulesPerRevision,
		MaxOwnerChangesPerDay:   cfg.Scheduler().MaxOwnerChangesPerDay,
		MinGap:                  cfg.Scheduler().MinGap,
		Horizon:                 cfg.Scheduler().Horizon,
		UsefulnessWindowDefault: cfg.Scheduler().UsefulnessWindow,
		PreviewCount:            cfg.Scheduler().PreviewCount,
	}
}

// sweepPayload is the typed payload of the Stage 08 sweep kinds:
// identifiers and technical values only — the content detector rejects
// anything content-shaped at registration.
type sweepPayload struct {
	Version int `json:"v"`
	Batch   int `json:"batch"`
}

// sweepPayloadVersion is the one sweep payload format version.
const sweepPayloadVersion = 1

// sweep kinds: the registered vocabularies the maintenance pass enqueues on
// their configured cadences (research Parts 6-8 and 12).
const (
	kindAuditSweep   = jobs.Kind("objectstore-audit")
	kindReconcile    = jobs.Kind("objectstore-reconcile")
	kindLifecycle    = jobs.Kind("lifecycle-sweep")
	kindRestoreDrill = jobs.Kind("restore-drill")
)

// decodeSweepPayload strictly decodes one sweep payload.
func decodeSweepPayload(version int, payload []byte) (any, error) {
	if version != sweepPayloadVersion {
		return nil, faults.New(faults.CategoryValidation, codeSweepPayload, detailSweepPayload)
	}
	var decoded sweepPayload
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&decoded); err != nil || dec.More() {
		return nil, faults.New(faults.CategoryValidation, codeSweepPayload, detailSweepPayload)
	}
	if decoded.Version != sweepPayloadVersion {
		return nil, faults.New(faults.CategoryValidation, codeSweepPayload, detailSweepPayload)
	}
	return decoded, nil
}

// registerStage08Kinds registers the four Stage 08 sweep kinds: the
// objectstore's audit and reconcile passes, the lifecycle sweep and the
// restore drill — all EffectRepeatable (a repeated pass is harmless), all
// on the default queue below the turn priority.
func registerStage08Kinds(registry *jobs.Registry, housekeeping *maintenanceTargets) error {
	register := func(kind jobs.Kind, batch int, handle func(ctx context.Context, run jobs.Run) jobs.Result) error {
		return registry.Register(jobs.Registration{
			Kind: kind,
			Policy: jobs.Policy{
				Queue: queueBackgroundDefault, Priority: priorityMaintenance,
				Timeout: 10 * time.Minute, MaxAttempts: 3,
				BackoffBase: 30 * time.Second, BackoffCap: 10 * time.Minute,
				Effect: jobs.EffectRepeatable,
			},
			PayloadType: func() any { return sweepPayload{} },
			Decode:      decodeSweepPayload,
			Handle:      handle,
		})
	}
	if err := register(kindAuditSweep, housekeeping.lifecycleCfg.SweepBatch, func(ctx context.Context, run jobs.Run) jobs.Result {
		if housekeeping.objects == nil {
			return jobs.Result{Outcome: jobs.OutcomeDone}
		}
		stampCtx := stage08StampCtx(ctx)
		if _, err := housekeeping.objects.RunAuditPass(stampCtx, identity.PlatformTenantID, batchOf(run)); err != nil {
			return jobs.Result{Outcome: jobs.OutcomeDone, Fault: err}
		}
		return jobs.Result{Outcome: jobs.OutcomeDone}
	}); err != nil {
		return err
	}
	if err := register(kindReconcile, housekeeping.lifecycleCfg.SweepBatch, func(ctx context.Context, run jobs.Run) jobs.Result {
		if housekeeping.objects == nil {
			return jobs.Result{Outcome: jobs.OutcomeDone}
		}
		if _, err := housekeeping.objects.RunReconcilePass(stage08StampCtx(ctx), identity.PlatformTenantID, batchOf(run)); err != nil {
			return jobs.Result{Outcome: jobs.OutcomeDone, Fault: err}
		}
		return jobs.Result{Outcome: jobs.OutcomeDone}
	}); err != nil {
		return err
	}
	if err := register(kindLifecycle, housekeeping.lifecycleCfg.SweepBatch, func(ctx context.Context, run jobs.Run) jobs.Result {
		if housekeeping.lifecycle == nil {
			return jobs.Result{Outcome: jobs.OutcomeDone}
		}
		if _, err := housekeeping.lifecycle.RunSweep(stage08StampCtx(ctx), identity.PlatformTenantID, batchOf(run)); err != nil {
			return jobs.Result{Outcome: jobs.OutcomeDone, Fault: err}
		}
		if _, err := housekeeping.lifecycle.RunRetentionSweep(stage08StampCtx(ctx), datalifecycle.RetentionTargets{
			PruneSecurityEvents:    housekeeping.securityPrune,
			PruneEnded:             housekeeping.endedPrune,
			SecurityEventRetention: housekeeping.securityBudget,
			ScheduleRetention:      housekeeping.retention,
		}); err != nil {
			return jobs.Result{Outcome: jobs.OutcomeDone, Fault: err}
		}
		return jobs.Result{Outcome: jobs.OutcomeDone}
	}); err != nil {
		return err
	}
	return register(kindRestoreDrill, housekeeping.lifecycleCfg.SweepBatch, func(ctx context.Context, run jobs.Run) jobs.Result {
		if housekeeping.lifecycle == nil {
			return jobs.Result{Outcome: jobs.OutcomeDone}
		}
		if _, err := housekeeping.lifecycle.RunRestoreDrill(stage08StampCtx(ctx), identity.PlatformTenantID, batchOf(run)); err != nil {
			return jobs.Result{Outcome: jobs.OutcomeDone, Fault: err}
		}
		return jobs.Result{Outcome: jobs.OutcomeDone}
	})
}

// stage08StampCtx attaches the platform service stamp the sweep surfaces
// require: the sweeps run as the platform's service principal, and the
// store walls refuse anything less.
func stage08StampCtx(ctx context.Context) context.Context {
	sec, _ := identity.NewServiceContext(identity.NewPrincipalID(), identity.PlatformTenantID)
	return identity.WithContext(ctx, sec)
}

// batchOf reads the decoded sweep payload's batch size.
func batchOf(run jobs.Run) int {
	if payload, ok := run.Payload.(sweepPayload); ok && payload.Batch > 0 {
		return payload.Batch
	}
	return 100
}

// sweepCadence pairs one registered sweep kind with the configured
// cadence its period rides on.
type sweepCadence struct {
	kind     jobs.Kind
	interval time.Duration
}

// sweepCadences maps the four registered sweep kinds to the cadences the
// configuration owns: the three storage-and-lifecycle sweeps ride the
// lifecycle sweep interval — the one sweep cadence the
// WAXPREP_LIFECYCLE_* section defines, the objectstore owning no separate
// audit or reconcile knob — and the restore drill rides its own drill
// interval. An interval of zero or less schedules nothing: an unconfigured
// sweep never runs.
func sweepCadences(cfg datalifecycle.Settings) []sweepCadence {
	return []sweepCadence{
		{kind: kindAuditSweep, interval: cfg.SweepInterval},
		{kind: kindReconcile, interval: cfg.SweepInterval},
		{kind: kindLifecycle, interval: cfg.SweepInterval},
		{kind: kindRestoreDrill, interval: cfg.DrillInterval},
	}
}

// enqueueDueSweeps enqueues each sweep kind for the period its cadence
// falls in. The idempotency key names the kind, the tenant and the period
// boundary — the interval-truncated wall clock — so repeats inside one
// period are absorbed, the next boundary mints the next job, and a
// payload change mid-period is the engine's idempotency conflict,
// answered as dispatched, the turn dispatcher's own rule. The effective
// cadence is the maintenance interval coarsened to each kind's period,
// which is the design the Stage 08 record names: the maintenance pass
// carries the sweeps on their configured cadences.
func enqueueDueSweeps(ctx context.Context, engine *jobs.Engine, cfg datalifecycle.Settings,
	tenant identity.TenantID, now time.Time) error {
	payload, err := json.Marshal(sweepPayload{Version: sweepPayloadVersion, Batch: cfg.SweepBatch})
	if err != nil {
		return err
	}
	for _, cadence := range sweepCadences(cfg) {
		if cadence.interval <= 0 {
			continue
		}
		period := now.UTC().Truncate(cadence.interval)
		_, err := engine.Enqueue(ctx, jobs.EnqueueRequest{
			Kind:           cadence.kind,
			PayloadVersion: sweepPayloadVersion,
			Payload:        payload,
			RunAt:          period,
			IdempotencyKey: sweepIDKeyPrefix + string(cadence.kind) + "-" +
				tenant.String() + "-" + strconv.FormatInt(period.Unix(), 10),
		})
		if errors.Is(err, jobs.ErrIdempotencyConflict) {
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// maintenancePayload is the typed, deliberately empty payload of the
// housekeeping job: the engine self-enqueues the record on a schedule and
// the handler derives everything it does from its own wiring, so the
// payload is a fixed empty JSON object and nothing else — a distinct type
// so the payload contract is declared, not implied by struct{}.
type maintenancePayload struct{}

// maintenanceTargets is the local holder the housekeeping handler reads its
// references through. The registry must freeze before the engine exists
// and the scheduler is constructed after the engine, so the handler
// closes over the holder and reads its fields only when a run actually
// executes — which the runtime guarantees happens after Start, and Start
// happens strictly after composition assigned both targets. The holder is
// written exactly once, before any goroutine that could read it exists.
type maintenanceTargets struct {
	engine    *jobs.Engine
	service   *scheduler.Service
	retention time.Duration
	// Stage 08 surfaces: the objectstore's integrity passes and the data
	// lifecycle's sweeps, driven through the registered kinds below under
	// the platform service stamp; the targets are assigned once both
	// services exist (the write-once holder pattern).
	objects        *objectstore.Service
	lifecycle      *datalifecycle.Service
	securityPrune  func(ctx context.Context, before time.Time) (int64, error)
	endedPrune     func(ctx context.Context, before time.Time) (int64, error)
	securityBudget time.Duration
	storageCfg     objectstore.Settings
	lifecycleCfg   datalifecycle.Settings
}

// registerStage05Kinds registers the two Stage 05 job kinds on a fresh
// registry: the engine's own housekeeping kind, whose handler prunes the
// finished job records, prunes the occurrence records older than the
// retention window and recalculates every active schedule's due time (the
// timezone-data-change recovery), and the scheduled-turn kind the
// scheduler's dispatches are enqueued as. The registry freezes when the
// engine is constructed, so both registrations happen before it; the
// caller owns the housekeeping holder and assigns its targets once both
// components exist.
func registerStage05Kinds(registry *jobs.Registry, logger *logging.Logger, housekeeping *maintenanceTargets) error {
	if err := registry.Register(jobs.Registration{
		Kind: jobs.KindMaintenance,
		Policy: jobs.Policy{
			Queue:       queueBackgroundDefault,
			Priority:    priorityMaintenance,
			Timeout:     maintenanceRunTimeout,
			MaxAttempts: maintenanceAttempts,
			BackoffBase: maintenanceBackoff,
			BackoffCap:  maintenanceBackoffCeil,
			Effect:      jobs.EffectRepeatable,
		},
		PayloadType: func() any { return maintenancePayload{} },
		Decode:      decodeMaintenancePayload,
		Handle: func(ctx context.Context, run jobs.Run) jobs.Result {
			return runMaintenance(ctx, *housekeeping)
		},
	}); err != nil {
		return err
	}
	return registry.Register(jobs.Registration{
		Kind: jobs.Kind(scheduler.TurnKind),
		Policy: jobs.Policy{
			Queue:       queueBackgroundDefault,
			Priority:    priorityTurn,
			Timeout:     turnRunTimeout,
			MaxAttempts: turnAttempts,
			BackoffBase: turnBackoff,
			BackoffCap:  turnBackoffCeil,
			Effect:      jobs.EffectKeyed,
		},
		PayloadType: func() any { return scheduler.TurnPayload{} },
		Decode:      decodeTurnPayload,
		Handle:      handleScheduledTurn(logger),
	})
}

// decodeMaintenancePayload is the housekeeping job's decoder: version 1
// only, and the payload must be exactly the empty JSON object the engine
// self-enqueues — anything else is a contract defect between the engine's
// maintenance envelope and this registration, and a permanent fault
// because no later attempt could decode it either.
func decodeMaintenancePayload(version int, payload []byte) (any, error) {
	if version != maintenancePayloadVersion {
		return nil, faults.New(faults.CategoryValidation, codeMaintenanceBody, detailMaintenanceVersion)
	}
	if !bytes.Equal(payload, []byte(maintenancePayloadEmpty)) {
		return nil, faults.New(faults.CategoryValidation, codeMaintenanceBody, detailMaintenanceShape)
	}
	return maintenancePayload{}, nil
}

// runMaintenance is the housekeeping handler: prune the finished job
// records through the engine (which applies the same retention window with
// its own injected clock), prune the schedule occurrence records older than
// the retention window — the cutoff is the wall clock at run time,
// because the handler is a thin assembly pass over the two components, and
// both components keep their own injected clocks for their internal
// decisions — and recalculate every active schedule's due time, the
// timezone-data-change recovery. The first fault wins; the engine
// classifies it and follows its retry advice, which for a single-attempt
// housekeeping kind means the fault is recorded and the next interval
// starts clean.
func runMaintenance(ctx context.Context, targets maintenanceTargets) jobs.Result {
	if targets.engine == nil || targets.service == nil {
		return jobs.Result{Fault: faults.New(faults.CategoryInternal, codeMaintenanceWired, detailMaintenanceWired)}
	}
	if _, err := targets.engine.Prune(ctx); err != nil {
		return jobs.Result{Fault: err}
	}
	if _, err := targets.service.PruneOccurrences(ctx, time.Now().UTC().Add(-targets.retention)); err != nil {
		return jobs.Result{Fault: err}
	}
	if _, err := targets.service.RecalculateDueTimes(ctx); err != nil {
		return jobs.Result{Fault: err}
	}
	// The Stage 08 sweep rides the maintenance pass: each configured kind
	// is enqueued for the period the wall clock falls in, with the
	// kind-tenant-period idempotency key absorbing the repeats. The
	// wall-clock choice matches the prune-cutoff rule above.
	if err := enqueueDueSweeps(ctx, targets.engine, targets.lifecycleCfg,
		identity.PlatformTenantID, time.Now().UTC()); err != nil {
		return jobs.Result{Fault: err}
	}
	return jobs.Result{Outcome: jobs.OutcomeDone}
}

// decodeTurnPayload bridges the scheduler's version 1 handoff payload onto
// the job engine's decoder contract: the version gate runs first with the
// payload contract's own fault, then the scheduler's decoder decides the
// body's validity. The handler receives the decoded turn.
func decodeTurnPayload(version int, payload []byte) (any, error) {
	if version != turnPayloadVersion {
		return nil, faults.New(faults.CategoryValidation, codeTurnPayloadVersion, detailTurnPayloadVersion)
	}
	turn, err := scheduler.DecodeTurnPayloadV1(payload)
	if err != nil {
		return nil, err
	}
	return turn, nil
}

// handleScheduledTurn returns the Stage 05 scheduled-turn handler: the
// no-op proof that the whole scheduled path — recurrence grammar, firing
// loop, dispatch adapter, enqueue, claim, decode — runs end to end. It
// logs the handoff with the job and occurrence identifiers only, never
// owner content: the turn's identifiers are technical, and the instruction
// the turn's revision carries never entered the job payload at all. The
// real tutoring turn arrives with Stage 14's messaging orchestration,
// which replaces this handler's body, not its registration shape.
func handleScheduledTurn(logger *logging.Logger) jobs.Handler {
	return func(ctx context.Context, run jobs.Run) jobs.Result {
		turn, ok := run.Payload.(scheduler.Turn)
		if !ok {
			return jobs.Result{Fault: faults.New(faults.CategoryInternal, codeTurnPayloadBody, detailTurnPayloadBody)}
		}
		logger.Info(ctx, eventTurnHandedOff,
			slog.String(attrJobID, uuid.UUID(run.Job.ID).String()),
			slog.String(attrOccurrenceID, uuid.UUID(turn.OccurrenceID).String()))
		return jobs.Result{Outcome: jobs.OutcomeDone}
	}
}

// turnDispatcher adapts the job engine to the scheduler's dispatch
// contract: one scheduled occurrence becomes one idempotent job enqueue,
// and the engine's concurrency accounting answers the overlap policy's
// active-turn question. The composition root is the only constructor site,
// because this adapter is the one boundary the architecture keeps between
// the two packages — the scheduler never imports the job engine.
type turnDispatcher struct {
	engine *jobs.Engine
}

// DispatchTurn hands one scheduled turn to background execution as a job.
// The enqueue is idempotent on the occurrence — the occurrence's
// identifier is the idempotency key — so the firing loop and the recovery
// pass may repeat the same dispatch freely. The job carries no deadline:
// the usefulness window is the scheduler's own policy, decided before
// dispatch, and duplicating it as a jobs deadline would give the same
// decision two owners. The concurrency key travels verbatim from the turn:
// the overlap policy already decided it. An idempotency conflict maps to
// success: the occurrence was dispatched, which is the only outcome the
// contract asks for.
func (d turnDispatcher) DispatchTurn(ctx context.Context, turn scheduler.Turn) error {
	payload, err := scheduler.EncodeTurnPayloadV1(turn)
	if err != nil {
		return err
	}
	_, err = d.engine.Enqueue(ctx, jobs.EnqueueRequest{
		Kind:           jobs.Kind(scheduler.TurnKind),
		PayloadVersion: turnPayloadVersion,
		Payload:        payload,
		RunAt:          turn.Due,
		IdempotencyKey: turnIDKeyPrefix + uuid.UUID(turn.OccurrenceID).String(),
		ConcurrencyKey: string(turn.ConcurrencyKey),
	})
	if errors.Is(err, jobs.ErrIdempotencyConflict) {
		return nil
	}
	return err
}

// ActiveTurn reports whether a job carrying the concurrency key is still
// pending or running, which is the scheduler's overlap question. The
// engine's store answers it; an unavailable answer is returned, never
// turned into a silent no.
func (d turnDispatcher) ActiveTurn(ctx context.Context, key scheduler.ConcurrencyKey) (bool, error) {
	return d.engine.Store().HasActiveConcurrency(ctx, string(key))
}

// datalifecycleSettings maps the validated lifecycle configuration onto
// the datalifecycle service's settings, field by field.
func datalifecycleSettings(cfg *config.Config) datalifecycle.Settings {
	lc := cfg.DataLifecycle()
	return datalifecycle.Settings{
		SweepInterval:         lc.SweepInterval,
		SweepBatch:            lc.SweepBatch,
		ArchivalThresholdDays: lc.ArchivalThresholdDays,
		EventLogFloorDays:     lc.EventLogFloorDays,
		StagingGrace:          lc.StagingGrace,
		DrillInterval:         lc.DrillInterval,
	}
}
