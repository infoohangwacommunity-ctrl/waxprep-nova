// Command waxprep is the WaxPrep application executable. It owns the
// operating-system boundary — signals, process exit codes — and starts the
// Stage 03 operational runtime. It does not own component responsibilities.
//
// Startup sequence, seven steps, and nothing else:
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
//  4. Configured logger: replaces the bootstrap channel; one "configuration
//     loaded" event carries the safe configuration summary.
//  5. Observability: the telemetry system built from the configuration's
//     telemetry settings; a fault is logged and the process exits 1.
//  6. Runtime assembly: the runtime with the configured lifecycle budgets
//     and its own meter scope, plus the health service on the configured
//     address, bound to the runtime as its prober and attached as its only
//     Stage 03 component. Stage 03 registers no secret requirements: no
//     credential consumer exists yet, so the runtime wires none.
//  7. Run: the runtime owns startup, readiness and shutdown. Afterwards
//     telemetry is flushed with its own stop-timeout budget — a flush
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

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/config"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/observability"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/runtime"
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

	attrConfigSummary = "config_summary"
	attrFault         = "fault"
)

// Remaining fixed technical strings of the executable boundary: the runtime
// meter scope, the signal channel's budget, the forced-exit and bootstrap
// diagnostics, and the fallback code for an unclassified failure.
const (
	scopeRuntime              = "waxprep/runtime"
	signalChanCapacity        = 2
	forcedExitDiagnostic      = "waxprep: second termination signal received, exiting immediately"
	bootstrapLoggerDiagnostic = "waxprep: bootstrap logger construction failed"
	codeUnclassifiedFailure   = "APP-UNCLASSIFIED-FAILURE"
)

// main is the executable boundary: process entry and the exit code.
func main() {
	os.Exit(run())
}

// run executes the seven-step startup sequence and returns the exit code.
// It is the only place besides main that decides process behaviour; every
// component below it communicates through returned faults and the parent
// context.
func run() int {
	// 1. Bootstrap logger: the pre-configuration diagnostics channel.
	bootstrap, err := logging.New(slog.LevelInfo, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, bootstrapLoggerDiagnostic)
		return exitFailed
	}

	// 2. Signal boundary: the parent context ends on the first signal; the
	// second signal is the operator's override.
	signalCtx, cancelSignalCtx := context.WithCancel(context.Background())
	defer cancelSignalCtx()
	signals := make(chan os.Signal, signalChanCapacity)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	runDone := make(chan struct{})
	defer close(runDone)
	go watchSignals(signals, cancelSignalCtx, runDone)

	// 3. Configuration.
	cfg, err := config.Load(signalCtx, config.OS{})
	if err != nil {
		logFault(signalCtx, bootstrap, err)
		return exitFailed
	}

	// 4. Configured logger: replaces the bootstrap channel from here on.
	logger, err := logging.New(cfg.Logging().Level, os.Stderr)
	if err != nil {
		logFault(signalCtx, bootstrap, err)
		return exitFailed
	}
	logger.Info(signalCtx, eventConfigurationLoaded,
		slog.String(attrConfigSummary, cfg.Summary()))

	// 5. Observability system.
	system, err := observability.New(signalCtx, telemetrySettings(cfg.Telemetry()))
	if err != nil {
		logFault(signalCtx, logger, err)
		return exitFailed
	}

	// 6. Runtime assembly. Stage 03 wires no secret requirements: no
	// credential consumer exists yet.
	lifecycleCfg := cfg.Lifecycle()
	rt, err := runtime.New(runtime.Options{
		Lifecycle: runtime.Lifecycle{
			StartupTimeout: lifecycleCfg.StartupTimeout,
			DrainTimeout:   lifecycleCfg.DrainTimeout,
			StopTimeout:    lifecycleCfg.StopTimeout,
		},
		Logger: logger,
		Meter:  system.Meter(scopeRuntime),
	})
	if err != nil {
		logFault(signalCtx, logger, err)
		return exitFailed
	}
	health, err := runtime.NewHealthService(cfg.Health().Address)
	if err != nil {
		logFault(signalCtx, logger, err)
		return exitFailed
	}
	health.Bind(rt)
	if err := rt.Attach(health); err != nil {
		logFault(signalCtx, logger, err)
		return exitFailed
	}

	// 7. Run, then flush telemetry within its own budget.
	runErr := rt.Run(signalCtx)

	flushCtx, cancelFlush := context.WithTimeout(context.Background(), lifecycleCfg.StopTimeout)
	defer cancelFlush()
	if err := system.Shutdown(flushCtx); err != nil {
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
