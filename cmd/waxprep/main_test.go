package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/config"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/observability"
)

// Test vocabulary: fixed budgets, environment keys, endpoint paths and the
// stable fault code the tests assert on, declared once as named constants.
// The environment keys are duplicated from the configuration's private
// vocabulary deliberately — the executable's tests drive the real process
// environment, which the configuration package deliberately does not expose
// by setting name.
const (
	testChildDeadline     = 10 * time.Second
	testRequestTimeout    = 2 * time.Second
	testPollStep          = 25 * time.Millisecond
	testForcedSignalGap   = 50 * time.Millisecond
	testTelemetryDisabled = "telemetry=disabled"

	testEnvLogLevel      = "WAXPREP_LOG_LEVEL"
	testEnvHealthAddress = "WAXPREP_HEALTH_ADDRESS"
	testBadLogLevel      = "not-a-level"

	testEnvEnvironment          = "WAXPREP_ENV"
	testEnvironmentDevelopment  = "development"
	codeMissingRequiredSetting  = "CFG-MISSING-REQUIRED"
	testEnvTelemetryInsecure    = "WAXPREP_TELEMETRY_INSECURE"
	testTelemetryIntervalFast   = "100ms"
	testTelemetryTimeoutShort   = "2s"
	testTraceProbeName          = "waxprep/test/endpoint-contract"
	testTraceProbeSpan          = "telemetry contract probe"
	testMetricProbeName         = "waxprep/test/endpoint-contract"
	testMetricProbeCounter      = "waxprep.test.endpoint_contract_requests"
	collectorTracesPath         = "/v1/traces"
	collectorMetricsPath        = "/v1/metrics"
	collectorContentTypeHeader  = "Content-Type"
	collectorContentTypePayload = "application/x-protobuf"

	testHealthLivePath = "/health/live"
	schemeHTTPLocal    = "http://"
	networkTCPTest     = "tcp"
	loopbackZeroAddr   = "127.0.0.1:0"
	envPairSeparator   = "="

	testEnvTelemetryEnabled       = "WAXPREP_TELEMETRY_ENABLED"
	testTelemetryOn               = "true"
	testEnvTelemetryEndpoint      = "WAXPREP_TELEMETRY_ENDPOINT"
	testEnvTelemetryExportTimeout = "WAXPREP_TELEMETRY_EXPORT_TIMEOUT"
	testEnvStopTimeout            = "WAXPREP_STOP_TIMEOUT"
	deadEndpointURL               = "http://127.0.0.1:9"
	eventTelemetryFlushFailedText = "telemetry flush failed"

	codeInvalidLogValue = "CFG-INVALID-VALUE"
	codePortBindFailed  = "PORT-BIND-FAILED"

	testEventStartupComplete   = "startup complete"
	testEventShutdownBeginning = "shutdown beginning"
)

// TestToolchain asserts the pinned toolchain family so a toolchain drift is
// caught by the test suite, not by a surprising build cache. The go.mod pins
// the exact patch version; this check verifies the major.minor family.
func TestToolchain(t *testing.T) {
	version := runtime.Version()
	if !strings.HasPrefix(version, "go1.27") {
		t.Fatalf("toolchain is %s; the module pins the Go 1.27 family", version)
	}
}

// TestMain lets the test binary become the real application: when the
// intercept variable is set by a parent test, this process skips the test
// suite and runs the executable's own startup sequence instead, so the
// subprocess tests exercise the real code — this same binary — and its
// coverage counts. The intercept variable is unset before run because
// config.Load fails closed on any WAXPREP_-prefixed key it does not
// recognise; that fail-closed parsing is what makes the unset mandatory.
func TestMain(m *testing.M) {
	if os.Getenv(envWaxprepInternal) == envWaxprepInternalOn {
		os.Unsetenv(envWaxprepInternal)
		os.Exit(run())
	}
	os.Exit(m.Run())
}

// childEnv builds the child's environment: every parent pair except the
// WAXPREP_-prefixed ones, then the intended settings. The parent's own
// WAXPREP_ configuration never leaks into the child, and telemetry stays
// disabled because no test enables it.
func childEnv(settings map[string]string) []string {
	pairs := make([]string, 0, 16)
	for _, pair := range os.Environ() {
		key, _, ok := strings.Cut(pair, envPairSeparator)
		if !ok || strings.HasPrefix(key, config.Prefix) {
			continue
		}
		pairs = append(pairs, pair)
	}
	for key, value := range settings {
		pairs = append(pairs, key+envPairSeparator+value)
	}
	return pairs
}

// startChild launches the test binary as the real application with the given
// WAXPREP_ settings and captures its stderr. A cleanup kill guards against
// a child that outlives a failed test.
func startChild(t *testing.T, settings map[string]string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("test binary path could not be discovered: %v", err)
	}
	cmd := exec.Command(executable)
	cmd.Env = childEnv(settings)
	stderr := new(bytes.Buffer)
	cmd.Stderr = stderr
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("child could not be started: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	return cmd, stderr
}

// waitResult waits for the child to end within the budget and returns the
// Wait error: nil for a clean exit, an *exec.ExitError carrying the exit
// code or the terminating signal otherwise. A child that outlives the
// budget is killed and fails the test with its stderr.
func waitResult(t *testing.T, cmd *exec.Cmd, stderr *bytes.Buffer, within time.Duration) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(within):
		_ = cmd.Process.Kill()
		t.Fatalf("child did not end within %s; stderr:\n%s", within, stderr.String())
		return nil
	}
}

// waitChild waits for the child to end within the budget and returns its
// exit code.
func waitChild(t *testing.T, cmd *exec.Cmd, stderr *bytes.Buffer, within time.Duration) int {
	t.Helper()
	waitErr := waitResult(t, cmd, stderr, within)
	if waitErr == nil {
		return exitClean
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		return exitErr.ExitCode()
	}
	t.Fatalf("child wait failed: %v", waitErr)
	return exitFailed
}

// freePort reserves an ephemeral loopback listener, closes it and returns
// its address, giving the child a port nothing else is using.
func freePort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen(networkTCPTest, loopbackZeroAddr)
	if err != nil {
		t.Fatalf("ephemeral listener could not be opened: %v", err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("ephemeral listener could not be closed: %v", err)
	}
	return address
}

// pollHealthLive polls the child's liveness endpoint until it answers 200,
// failing the test when the deadline passes first.
func pollHealthLive(t *testing.T, address string, within time.Duration) {
	t.Helper()
	client := &http.Client{Timeout: testRequestTimeout}
	liveURL := schemeHTTPLocal + address + testHealthLivePath
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		response, err := client.Get(liveURL)
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(testPollStep)
	}
	t.Fatalf("liveness endpoint at %s never answered 200 within %s", liveURL, within)
}

// TestInvalidConfigurationExitsFailed runs the child with an unparsable log
// level: the configuration must fault with its stable code, exit 1, and
// never reach the runtime.
func TestInvalidConfigurationExitsFailed(t *testing.T) {
	cmd, stderr := startChild(t, map[string]string{
		envWaxprepInternal: envWaxprepInternalOn,
		testEnvLogLevel:    testBadLogLevel,
	})
	if code := waitChild(t, cmd, stderr, testChildDeadline); code != exitFailed {
		t.Fatalf("child exited %d, want %d; stderr:\n%s", code, exitFailed, stderr.String())
	}
	if !strings.Contains(stderr.String(), codeInvalidLogValue) {
		t.Fatalf("child stderr must carry the stable code %s; stderr:\n%s",
			codeInvalidLogValue, stderr.String())
	}
	if strings.Contains(stderr.String(), testEventStartupComplete) {
		t.Fatalf("child must never report startup complete on a failed startup; stderr:\n%s",
			stderr.String())
	}
}

// TestRunRejectsInvalidConfigurationInProcess drives the same failure in
// process, which covers run's configuration-failure branch deterministically.
func TestRunRejectsInvalidConfigurationInProcess(t *testing.T) {
	t.Setenv(testEnvLogLevel, testBadLogLevel)
	if code := run(); code != exitFailed {
		t.Fatalf("run() returned %d, want %d", code, exitFailed)
	}
}

// TestGracefulLifecycleExitsClean starts the child, waits for its liveness
// endpoint, sends SIGTERM and asserts the clean exit code and the startup
// and shutdown events. Telemetry is the disabled default: no collector runs
// anywhere in this test.
func TestGracefulLifecycleExitsClean(t *testing.T) {
	address := freePort(t)
	cmd, stderr := startChild(t, map[string]string{
		envWaxprepInternal:   envWaxprepInternalOn,
		testEnvEnvironment:   testEnvironmentDevelopment,
		testEnvHealthAddress: address,
	})
	pollHealthLive(t, address, testChildDeadline)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM could not be delivered: %v", err)
	}
	if code := waitChild(t, cmd, stderr, testChildDeadline); code != exitClean {
		t.Fatalf("child exited %d, want %d; stderr:\n%s", code, exitClean, stderr.String())
	}
	reported := stderr.String()
	if !strings.Contains(reported, testEventStartupComplete) {
		t.Fatalf("child stderr must contain the startup-complete event; stderr:\n%s", reported)
	}
	if !strings.Contains(reported, testEventShutdownBeginning) {
		t.Fatalf("child stderr must contain the shutdown event; stderr:\n%s", reported)
	}
	if !strings.Contains(reported, testTelemetryDisabled) {
		t.Fatalf("child stderr must record the disabled telemetry default; stderr:\n%s", reported)
	}
}

// TestOccupiedHealthPortFailsStartupAndExitsOne holds a port open and runs
// the child against it: the health bind fails inside Run, the startup fault
// surfaces, and the executable exits 1 with the stable code in its record.
// This is also the executable's startup-fault branch of step 7.
func TestOccupiedHealthPortFailsStartupAndExitsOne(t *testing.T) {
	listener, err := net.Listen(networkTCPTest, loopbackZeroAddr)
	if err != nil {
		t.Fatalf("port could not be reserved: %v", err)
	}
	defer listener.Close()
	cmd, stderr := startChild(t, map[string]string{
		envWaxprepInternal:   envWaxprepInternalOn,
		testEnvEnvironment:   testEnvironmentDevelopment,
		testEnvHealthAddress: listener.Addr().String(),
	})
	if code := waitChild(t, cmd, stderr, testChildDeadline); code != exitFailed {
		t.Fatalf("child exited %d, want %d; stderr:\n%s", code, exitFailed, stderr.String())
	}
	if !strings.Contains(stderr.String(), codePortBindFailed) {
		t.Fatalf("child stderr must carry the stable code %s; stderr:\n%s",
			codePortBindFailed, stderr.String())
	}
}

// TestWatchSignalsEndsWithRun covers the signal watcher's owned-exit paths
// in process: it ends when run ends without any signal, and it cancels the
// parent context on the first signal and then ends with run. The forced-exit
// branch needs a mid-shutdown second signal, which the double-signal
// subprocess test exercises opportunistically; no in-process test may call
// it, because the forced exit terminates the calling process.
func TestWatchSignalsEndsWithRun(t *testing.T) {
	// No signal at all: the watcher ends with run.
	signals := make(chan os.Signal, signalChanCapacity)
	runDone := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		watchSignals(signals, func() { t.Error("the parent context was cancelled without a signal") }, runDone)
	}()
	close(runDone)
	select {
	case <-watcherDone:
	case <-time.After(testChildDeadline):
		t.Fatal("watchSignals did not end with run")
	}

	// One signal, then run ends: the parent context is cancelled exactly
	// once and the watcher ends with run.
	signalled := make(chan os.Signal, signalChanCapacity)
	cancelled := make(chan struct{})
	runDoneTwo := make(chan struct{})
	watcherDoneTwo := make(chan struct{})
	go func() {
		defer close(watcherDoneTwo)
		watchSignals(signalled, func() { close(cancelled) }, runDoneTwo)
	}()
	signalled <- syscall.SIGINT
	select {
	case <-cancelled:
	case <-time.After(testChildDeadline):
		t.Fatal("the first signal must cancel the parent context")
	}
	close(runDoneTwo)
	select {
	case <-watcherDoneTwo:
	case <-time.After(testChildDeadline):
		t.Fatal("watchSignals did not end with run after the first signal")
	}
}

// TestTelemetryFlushFailureIsLoggedNotFatal runs the child with telemetry
// enabled against an endpoint nothing serves: the flush at shutdown fails,
// the failure is logged, and the process still exits 0 — the flush is never
// fatal. No collector runs: the endpoint is a closed port.
func TestTelemetryFlushFailureIsLoggedNotFatal(t *testing.T) {
	address := freePort(t)
	cmd, stderr := startChild(t, map[string]string{
		envWaxprepInternal:            envWaxprepInternalOn,
		testEnvEnvironment:            testEnvironmentDevelopment,
		testEnvHealthAddress:          address,
		testEnvTelemetryEnabled:       testTelemetryOn,
		testEnvTelemetryEndpoint:      deadEndpointURL,
		testEnvTelemetryInsecure:      testTelemetryOn,
		testEnvTelemetryExportTimeout: "1s",
		testEnvStopTimeout:            "5s",
	})
	pollHealthLive(t, address, testChildDeadline)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM could not be delivered: %v", err)
	}
	if code := waitChild(t, cmd, stderr, testChildDeadline); code != exitClean {
		t.Fatalf("child exited %d, want %d (a flush failure is not fatal); stderr:\n%s",
			code, exitClean, stderr.String())
	}
	if !strings.Contains(stderr.String(), eventTelemetryFlushFailedText) {
		t.Fatalf("child stderr must contain the flush-failure event; stderr:\n%s", stderr.String())
	}
	if !strings.Contains(stderr.String(), testEventStartupComplete) {
		t.Fatalf("child stderr must contain the startup-complete event; stderr:\n%s", stderr.String())
	}
}

// TestDoubleSignalExitsForcedOrClean sends SIGTERM twice 50ms apart. The
// second signal races the normal shutdown, so either exit code is correct:
// the forced 143 when the second signal lands mid-shutdown, or 0 when the
// process already ended. A code of 1 — a fault — is wrong in both cases.
func TestDoubleSignalExitsForcedOrClean(t *testing.T) {
	address := freePort(t)
	cmd, stderr := startChild(t, map[string]string{
		envWaxprepInternal:   envWaxprepInternalOn,
		testEnvEnvironment:   testEnvironmentDevelopment,
		testEnvHealthAddress: address,
	})
	pollHealthLive(t, address, testChildDeadline)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("first SIGTERM could not be delivered: %v", err)
	}
	time.Sleep(testForcedSignalGap)
	// The second signal races the shutdown: the child may already have
	// ended, and a refused delivery is as acceptable as a delivered one.
	_ = cmd.Process.Signal(syscall.SIGTERM)
	waitErr := waitResult(t, cmd, stderr, testChildDeadline)
	if waitErr == nil {
		// The graceful shutdown finished first: exit code 0.
		return
	}
	var exitErr *exec.ExitError
	if !errors.As(waitErr, &exitErr) {
		t.Fatalf("child wait failed: %v; stderr:\n%s", waitErr, stderr.String())
	}
	if exitErr.ExitCode() == exitForced {
		// The watcher caught the second signal and forced the exit.
		return
	}
	if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() && status.Signal() == syscall.SIGTERM {
		// The kernel delivered the second signal before the watcher could:
		// the process died of SIGTERM, which a caller renders as the forced
		// exit code (128 + 15).
		return
	}
	t.Fatalf("child exited %v, want a clean exit, the forced code %d or a SIGTERM death, not a fault; stderr:\n%s",
		exitErr, exitForced, stderr.String())
}

// TestMissingEnvironmentExitsFailed runs the child with no WAXPREP_ENV at
// all: the environment identity has no default now, so the configuration
// must fault with the missing-required code naming the key, exit 1, and
// never reach the runtime — a production deployment that forgets the
// selection can never silently run as development.
func TestMissingEnvironmentExitsFailed(t *testing.T) {
	address := freePort(t)
	cmd, stderr := startChild(t, map[string]string{
		envWaxprepInternal:   envWaxprepInternalOn,
		testEnvHealthAddress: address,
	})
	if code := waitChild(t, cmd, stderr, testChildDeadline); code != exitFailed {
		t.Fatalf("child exited %d, want %d; stderr:\n%s", code, exitFailed, stderr.String())
	}
	if !strings.Contains(stderr.String(), codeMissingRequiredSetting) {
		t.Fatalf("child stderr must carry the stable code %s; stderr:\n%s",
			codeMissingRequiredSetting, stderr.String())
	}
	if !strings.Contains(stderr.String(), testEnvEnvironment) {
		t.Fatalf("child stderr must name the missing setting key %s; stderr:\n%s",
			testEnvEnvironment, stderr.String())
	}
	if strings.Contains(stderr.String(), testEventStartupComplete) {
		t.Fatalf("child must never report startup complete on a failed startup; stderr:\n%s",
			stderr.String())
	}
}

// TestConfiguredTelemetryReachesCollectorSignalPaths is the two owners'
// integration test: the endpoint is produced by the real configuration
// loader, mapped onto the observability system by the executable's own
// telemetrySettings, and exported to a live test collector. The collector
// must receive the trace and metric exports at exactly the base address
// plus the standard signal paths, which is the one contract both sides
// claim — and the http base address carries the explicit insecure
// permission the configuration now demands.
func TestConfiguredTelemetryReachesCollectorSignalPaths(t *testing.T) {
	var requestsMu sync.Mutex
	signalHits := make(map[string]int)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestsMu.Lock()
		signalHits[r.URL.Path]++
		requestsMu.Unlock()
		w.Header().Set(collectorContentTypeHeader, collectorContentTypePayload)
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	cfg, err := config.Load(context.Background(), config.Map{
		testEnvEnvironment:            testEnvironmentDevelopment,
		testEnvTelemetryEnabled:       testTelemetryOn,
		testEnvTelemetryEndpoint:      collector.URL,
		testEnvTelemetryInsecure:      testTelemetryOn,
		testEnvTelemetryExportTimeout: testTelemetryTimeoutShort,
	})
	if err != nil {
		t.Fatalf("configuration with a base-address endpoint must load: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), testChildDeadline)
	defer cancel()
	system, err := observability.New(ctx, telemetrySettings(cfg.Telemetry()))
	if err != nil {
		t.Fatalf("the configured telemetry settings must build a system: %v", err)
	}
	defer func() { _ = system.Shutdown(context.Background()) }()

	tracer := system.Tracer(testTraceProbeName)
	_, span := tracer.Start(ctx, testTraceProbeSpan)
	span.End()
	meter := system.Meter(testMetricProbeName)
	counter, err := meter.Int64Counter(testMetricProbeCounter)
	if err != nil {
		t.Fatalf("probe instrument could not be created: %v", err)
	}
	counter.Add(ctx, 1)
	if err := system.ForceFlush(ctx); err != nil {
		t.Fatalf("flush to the live collector must succeed: %v", err)
	}

	requestsMu.Lock()
	defer requestsMu.Unlock()
	if signalHits[collectorTracesPath] == 0 {
		t.Fatalf("collector received no trace export at %s; saw %v", collectorTracesPath, signalHits)
	}
	if signalHits[collectorMetricsPath] == 0 {
		t.Fatalf("collector received no metric export at %s; saw %v", collectorMetricsPath, signalHits)
	}
	for path := range signalHits {
		if path != collectorTracesPath && path != collectorMetricsPath {
			t.Fatalf("collector received an export on %q, outside the two standard signal paths; saw %v",
				path, signalHits)
		}
	}
}
