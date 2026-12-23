// Command waxprep is the WaxPrep application executable. It owns the
// operating-system boundary — signals, process entry, process exit codes —
// and hands construction of the application graph to the composition root
// (internal/composition), which builds the approved Stage 03 components from
// the validated configuration. It does not own component responsibilities
// and assembles nothing itself.
//
// One subcommand exists: `waxprep migrate` runs the Stage 06 migration
// release step — the composition root's RunMigrations over the migrator
// credential — instead of the application. In production the running
// application never changes table design (it verifies the database's
// history and compatibility at start); this step is the only thing that
// applies migrations, run as its own release action with its own database
// user. With no argument the executable runs the application.
//
// Startup sequence, five steps, and nothing else:
//
//  1. Bootstrap logger: a diagnostics channel at the fixed info level to
//     process stderr, used only until the configured logger exists and for
//     the failures that happen before it does.
//  2. Signal boundary: a manual signal channel (capacity 2) for SIGINT and
//     SIGTERM. The parent context is cancelled on the first signal, which
//     is the graceful-shutdown decision; a second signal writes one fixed
//     diagnostic line and hard-exits with the forced exit code, so an
//     operator can always end a stuck shutdown.
//  3. Configuration: config.Load reads the process environment. A fault is
//     logged once, on the bootstrap logger, carrying the fault's stable
//     code, and the process exits 1 — never more than the fault summary.
//  4. Composition: composition.Compose receives the validated configuration
//     and the log destination and constructs the whole approved graph — the
//     configured logger, the telemetry system, the runtime with its
//     lifecycle budgets and meter scope, and the health service bound to
//     the runtime as its prober and attached as its only Stage 03
//     component, releasing every resource it acquired when construction
//     fails partway. A construction fault is logged and the process exits
//     1; one "configuration loaded" event carries the safe configuration
//     summary on the configured logger.
//  5. Run: the runtime owns startup, readiness and shutdown. Afterwards
//     telemetry is released with its own stop-timeout budget — a flush
//     failure is logged, not fatal — and the process exits 0 on a clean
//     shutdown, 1 on a startup or shutdown fault.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/composition"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/config"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
)

// Exit codes, named constants: the executable's contract with its caller.
const (
	// exitClean is a controlled, complete shutdown.
	exitClean = 0
	// exitFailed is a startup or shutdown fault.
	exitFailed = 1
	// exitForced is the forced exit on a second termination signal, 128
	// plus the conventional SIGTERM value.
	exitForced = 143
)

// envWaxprepInternal is the test-binary intercept: when it holds
// envWaxprepInternalOn, TestMain turns this process into the real
// application instead of the test suite. It is WAXPREP_-prefixed on purpose
// — it belongs to the executable — and the intercept unsets it before run
// so the configuration's fail-closed parsing, which rejects unknown
// WAXPREP_ keys, never sees it.
const (
	envWaxprepInternal   = "WAXPREP_INTERNAL_PROCESS"
	envWaxprepInternalOn = "1"
)

// Event names and log-attribute keys, fixed technical identifiers.
const (
	eventConfigurationLoaded  = "configuration loaded"
	eventTelemetryFlushFailed = "telemetry flush failed"
	eventRunFailed            = "run failed"
)

const (
	attrConfigSummary = "config_summary"
	attrFault         = "fault"
)

// Remaining fixed technical strings of the executable boundary: the signal
// channel's budget, the forced-exit and bootstrap diagnostics, and the
// fallback code for an unclassified failure.
const (
	signalChanCapacity        = 2
	forcedExitDiagnostic      = "waxprep: second termination signal received, exiting immediately"
	bootstrapLoggerDiagnostic = "waxprep: bootstrap logger construction failed"
	codeUnclassifiedFailure   = "APP-UNCLASSIFIED-FAILURE"
)

// argMigrate is the migration release step's subcommand token.
const argMigrate = "migrate"

// main is the executable boundary: process entry and the exit code.
func main() {
	os.Exit(run())
}

// run executes the five-step startup sequence and returns the exit code.
// It is the only place besides main that decides process behaviour; every
// component below it communicates through returned faults and the parent
// context. The one argument the process boundary understands selects the
// migration release step instead of the application.
func run() int {
	if len(os.Args) > 1 && os.Args[1] == argMigrate {
		return runMigrate()
	}

	// 1. Bootstrap logger: the pre-configuration diagnostics channel.
	bootstrap, err := logging.New(slog.LevelInfo, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, bootstrapLoggerDiagnostic)
		return exitFailed
	}

	// 2. Signal boundary: the parent context ends on the first signal; the
	// second signal is the operator's override. The watcher's done channel
	// closes when run returns, so the watcher goroutine never outlives its
	// owner.
	signalCtx, cancelSignals, watchDone := signalBoundary()
	defer close(watchDone)
	defer cancelSignals()

	// 3. Configuration.
	cfg, err := config.Load(signalCtx, config.OS{})
	if err != nil {
		logFault(signalCtx, bootstrap, err)
		return exitFailed
	}

	// 4. Composition: the root builds the approved graph from the
	// validated configuration and releases what it acquired when
	// construction fails partway. The executable owns the log
	// destination; the root owns construction.
	app, err := composition.Compose(signalCtx, composition.Settings{
		Config:    cfg,
		LogWriter: os.Stderr,
	})
	if err != nil {
		logFault(signalCtx, bootstrap, err)
		return exitFailed
	}
	logger := app.Logger()
	logger.Info(signalCtx, eventConfigurationLoaded,
		slog.String(attrConfigSummary, cfg.Summary()))

	// 5. Run, then release telemetry within its own budget.
	runErr := app.Run(signalCtx)

	flushCtx, cancelFlush := context.WithTimeout(context.Background(), cfg.Lifecycle().StopTimeout)
	defer cancelFlush()
	if err := app.Shutdown(flushCtx); err != nil {
		logger.Warn(flushCtx, eventTelemetryFlushFailed, slog.Any(attrFault, err))
	}
	if runErr != nil {
		logFault(context.Background(), logger, runErr)
		return exitFailed
	}
	return exitClean
}

// watchSignals owns the executable's signal decisions for one run. The
// first signal cancels the parent context, beginning the graceful shutdown;
// a second signal writes one fixed diagnostic line and hard-exits with the
// forced exit code. The goroutine ends when run returns (runDone closes) or
// on that forced exit, so it is never left without an owner.
func watchSignals(signals <-chan os.Signal, cancelSignalCtx context.CancelFunc, runDone <-chan struct{}) {
	select {
	case <-signals:
		cancelSignalCtx()
		select {
		case <-signals:
			fmt.Fprintln(os.Stderr, forcedExitDiagnostic)
			os.Exit(exitForced)
		case <-runDone:
		}
	case <-runDone:
	}
}

// logFault reports one startup or shutdown failure exactly once: the
// fault's stable code in the event slot and the fault itself as the only
// attribute, whose rendering never carries more than the fault's summary.
// An unclassified error still gets a stable fallback code, so the event
// slot is never empty.
func logFault(ctx context.Context, logger *logging.Logger, err error) {
	code, ok := faults.CodeOf(err)
	if !ok {
		code = codeUnclassifiedFailure
	}
	logger.Error(ctx, code, slog.Any(attrFault, err))
}

// signalBoundary installs the executable's signal decision for one run:
// the parent context ends on the first signal, beginning a graceful
// shutdown, and a second signal writes one fixed diagnostic line and
// hard-exits with the forced exit code. It returns the parent context, its
// cancel function, and the watcher's done channel, which the caller must
// close (typically with defer) so the watcher goroutine always ends with
// an owner.
func signalBoundary() (context.Context, context.CancelFunc, chan struct{}) {
	signalCtx, cancelSignalCtx := context.WithCancel(context.Background())
	signals := make(chan os.Signal, signalChanCapacity)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	runDone := make(chan struct{})
	go watchSignals(signals, cancelSignalCtx, runDone)
	return signalCtx, cancelSignalCtx, runDone
}

// runMigrate is the migration release step's process boundary: bootstrap
// logger, signal boundary, configuration, then the composition root's
// RunMigrations, which resolves the migrator credential, applies the
// approved migration list and closes its pool within the stop budget. The
// step logs one event on success and the fault on failure, exactly the
// application's own startup contract.
func runMigrate() int {
	bootstrap, err := logging.New(slog.LevelInfo, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, bootstrapLoggerDiagnostic)
		return exitFailed
	}
	signalCtx, cancelSignals, watchDone := signalBoundary()
	defer close(watchDone)
	defer cancelSignals()

	cfg, err := config.Load(signalCtx, config.OS{})
	if err != nil {
		logFault(signalCtx, bootstrap, err)
		return exitFailed
	}
	if err := composition.RunMigrations(signalCtx, composition.MigrateSettings{
		Config:    cfg,
		LogWriter: os.Stderr,
	}); err != nil {
		logFault(signalCtx, bootstrap, err)
		return exitFailed
	}
	return exitClean
}
