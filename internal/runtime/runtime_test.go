package runtime

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/observability"

	otelmetric "go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// Test vocabulary: fixed budgets, component names, call tokens, wire forms
// and fault codes the tests assert on, declared once as named constants.
const (
	testStartupTimeout = 500 * time.Millisecond
	testDrainTimeout   = 500 * time.Millisecond
	testStopTimeout    = 500 * time.Millisecond

	testPollStep  = 5 * time.Millisecond
	testDeadline  = 3 * time.Second
	testBreachCap = 2 * time.Second

	watchdogStopTimeout = 100 * time.Millisecond
	watchdogSlowStop    = 5 * time.Second
	watchdogDrainBudget = 30 * time.Second

	testRequestTimeout    = 2 * time.Second
	testDialTimeout       = 250 * time.Millisecond
	testStalledStopBudget = 150 * time.Millisecond
	testInflightDeadline  = 10 * time.Second

	scopeTest = "waxprep/test"

	compAlpha = "alpha"
	compBeta  = "beta"
	compGamma = "gamma"
	compDelta = "delta"

	callStart = "start"
	callStop  = "stop"

	testBodyOK          = `{"status":"ok"}`
	testBodyUnavailable = `{"status":"unavailable"}`
	schemeHTTPTest      = "http://"
	addrLoopbackZero    = "127.0.0.1:0"
	addrInvalidNoPort   = "127.0.0.1"

	errBetaStartText   = "beta start refusal"
	errBetaStopText    = "beta stop refusal"
	errInstrumentText  = "meter refused the instrument"
	detailNotReadyText = "warmup incomplete"

	codeTestBetaStart = "TEST-BETA-START"
	codeTestBetaStop  = "TEST-BETA-STOP"
)

// callLog records component lifecycle calls in one mutex-protected slice so
// tests can assert exact orders and counts across goroutines.
type callLog struct {
	mu      sync.Mutex
	entries []string
}

// record appends one call entry.
func (l *callLog) record(entry string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, entry)
}

// snapshot returns a copy of the recorded entries.
func (l *callLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.entries...)
}

// count returns how many entries equal the wanted entry.
func (l *callLog) count(entry string) int {
	n := 0
	for _, recorded := range l.snapshot() {
		if recorded == entry {
			n++
		}
	}
	return n
}

// callEntry renders one recorded call as name:action.
func callEntry(name, action string) string {
	return name + ":" + action
}

// fakeComponent records every lifecycle call into the shared log and
// answers with the configured behaviour. release, when non-nil, blocks Stop
// until the test releases it; stopDelay makes Stop ignore its context and
// sleep, which is exactly the contract violation the watchdog test needs.
type fakeComponent struct {
	name         string
	log          *callLog
	startErr     error
	stopErr      error
	ready        bool
	reportDetail string
	stopDelay    time.Duration
	release      chan struct{}
}

// Name returns the configured name.
func (f *fakeComponent) Name() string { return f.name }

// Start records the start and returns the configured failure.
func (f *fakeComponent) Start(ctx context.Context) error {
	f.log.record(callEntry(f.name, callStart))
	return f.startErr
}

// Report returns the configured readiness contribution.
func (f *fakeComponent) Report(ctx context.Context) Report {
	return Report{Ready: f.ready, Detail: f.reportDetail}
}

// Stop records the stop, then honours the configured blocking behaviour.
func (f *fakeComponent) Stop(ctx context.Context) error {
	f.log.record(callEntry(f.name, callStop))
	if f.release != nil {
		<-f.release
	}
	if f.stopDelay > 0 {
		time.Sleep(f.stopDelay)
	}
	return f.stopErr
}

// stubProber is a Prober double with atomically settable verdicts, because
// the health handlers read them from the server's goroutines.
type stubProber struct {
	live  atomic.Bool
	ready atomic.Bool
}

// Live reports the liveness verdict.
func (p *stubProber) Live() bool { return p.live.Load() }

// Ready reports the readiness verdict.
func (p *stubProber) Ready() bool { return p.ready.Load() }

// blockingProber holds one live request in flight: the first Live call
// announces itself and then blocks until the test releases it, which keeps
// an active request on the server for the drain test.
type blockingProber struct {
	entered chan struct{}
	release chan struct{}
}

// Live announces the in-flight request and waits for the release.
func (p *blockingProber) Live() bool {
	p.entered <- struct{}{}
	<-p.release
	return true
}

// Ready reports the readiness verdict.
func (p *blockingProber) Ready() bool { return true }

// testLifecycle returns the standard small test budgets.
func testLifecycle() Lifecycle {
	return Lifecycle{
		StartupTimeout: testStartupTimeout,
		DrainTimeout:   testDrainTimeout,
		StopTimeout:    testStopTimeout,
	}
}

// newTestLogger returns a logger to a discarded destination: the runtime's
// log rendering is owned by internal/logging, not by these tests.
func newTestLogger(t *testing.T) *logging.Logger {
	t.Helper()
	logger, err := logging.New(slog.LevelInfo, io.Discard)
	if err != nil {
		t.Fatalf("test logger construction failed: %v", err)
	}
	return logger
}

// noopTestMeter returns a no-op meter, so instrument wiring runs without a
// collector.
func noopTestMeter() otelmetric.Meter {
	return metricnoop.NewMeterProvider().Meter(scopeTest)
}

// flakyMeter is a no-op meter that refuses every instrument kind, so each
// of newInstruments' three failure paths is reachable in tests.
type flakyMeter struct {
	otelmetric.Meter
}

// Float64Histogram refuses, which newInstruments must surface as a fault.
func (flakyMeter) Float64Histogram(name string, opts ...otelmetric.Float64HistogramOption) (otelmetric.Float64Histogram, error) {
	return nil, errors.New(errInstrumentText)
}

// Int64Counter refuses, which newInstruments must surface as a fault.
func (flakyMeter) Int64Counter(name string, opts ...otelmetric.Int64CounterOption) (otelmetric.Int64Counter, error) {
	return nil, errors.New(errInstrumentText)
}

// newTestRuntime builds a runtime with the standard small budgets, a no-op
// meter and the given components; tests that need a failing meter build
// their own Options.
func newTestRuntime(t *testing.T, components ...Component) *Runtime {
	t.Helper()
	rt, err := New(Options{
		Lifecycle: testLifecycle(),
		Logger:    newTestLogger(t),
		Meter:     noopTestMeter(),
	}, components...)
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}
	return rt
}

// assertFault fails unless err carries exactly the wanted code and category.
func assertFault(t *testing.T, err error, wantCode string, wantCategory faults.Category) {
	t.Helper()
	if err == nil {
		t.Fatalf("wanted fault %s, got a nil error", wantCode)
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != wantCode {
		t.Fatalf("fault code is %q (found=%v), want %q; error: %v", code, ok, wantCode, err)
	}
	category, _, classified := faults.Classify(err)
	if !classified || category != wantCategory {
		t.Fatalf("fault category is %q (classified=%v), want %q; error: %v", category, classified, wantCategory, err)
	}
}

// awaitPhase polls the runtime's phase until it reaches want, failing the
// test when the deadline passes first.
func awaitPhase(t *testing.T, rt *Runtime, want Phase, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if rt.Phase() == want {
			return
		}
		time.Sleep(testPollStep)
	}
	t.Fatalf("runtime phase is %s, want %s within %s", rt.Phase(), want, within)
}

// awaitCallCount polls the call log until the entry appears the wanted
// number of times, failing the test when the deadline passes first.
func awaitCallCount(t *testing.T, log *callLog, entry string, want int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if log.count(entry) >= want {
			return
		}
		time.Sleep(testPollStep)
	}
	t.Fatalf("call %q recorded %d times, want at least %d within %s; all: %v",
		entry, log.count(entry), want, within, log.snapshot())
}

// waitRunResult waits for Run's result with a hard deadline.
func waitRunResult(t *testing.T, done <-chan error, within time.Duration) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(within):
		t.Fatalf("Run did not return within %s", within)
		return nil
	}
}

// healthResponse performs one health request and returns the status code
// and the response payload.
func healthResponse(t *testing.T, method, url string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatalf("health request could not be built: %v", err)
	}
	client := &http.Client{Timeout: testRequestTimeout}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("health request failed: %v", err)
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("health response could not be read: %v", err)
	}
	return response.StatusCode, string(payload)
}

// boundAddress reads the health service's bound address under its wiring
// lock, for tests that talk to the real listener.
func boundAddress(t *testing.T, h *HealthService) string {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.listener == nil {
		t.Fatalf("health service has no bound listener")
	}
	return h.listener.Addr().String()
}

func TestPhaseVocabularyIsClosed(t *testing.T) {
	for _, phase := range []Phase{PhaseStarting, PhaseReady, PhaseDraining, PhaseStopped} {
		if !phase.Valid() {
			t.Fatalf("declared phase %q must be valid", phase)
		}
	}
	if Phase("bogus").Valid() {
		t.Fatal("an undeclared phase must not be valid")
	}
}

func TestNewValidatesOptionsAndComponents(t *testing.T) {
	logger := newTestLogger(t)
	meter := noopTestMeter()
	lifecycle := testLifecycle()

	if _, err := New(Options{Logger: logger, Meter: meter}); err == nil {
		t.Fatal("a zero lifecycle must be rejected")
	} else {
		assertFault(t, err, codeInvalidLifecycle, faults.CategoryConfiguration)
	}
	for _, poisoned := range []Lifecycle{
		{StartupTimeout: 0, DrainTimeout: testDrainTimeout, StopTimeout: testStopTimeout},
		{StartupTimeout: testStartupTimeout, DrainTimeout: 0, StopTimeout: testStopTimeout},
		{StartupTimeout: testStartupTimeout, DrainTimeout: testDrainTimeout, StopTimeout: 0},
		{StartupTimeout: testStartupTimeout, DrainTimeout: testDrainTimeout, StopTimeout: -1},
	} {
		if _, err := New(Options{Lifecycle: poisoned, Logger: logger, Meter: meter}); err == nil {
			t.Fatalf("lifecycle %v must be rejected", poisoned)
		}
	}
	if _, err := New(Options{Lifecycle: lifecycle, Meter: meter}); err == nil {
		t.Fatal("a nil logger must be rejected")
	} else {
		assertFault(t, err, codeNilLogger, faults.CategoryConfiguration)
	}
	if _, err := New(Options{Lifecycle: lifecycle, Logger: logger}); err == nil {
		t.Fatal("a nil meter must be rejected")
	} else {
		assertFault(t, err, codeNilMeter, faults.CategoryConfiguration)
	}

	log := &callLog{}
	first := &fakeComponent{name: compAlpha, log: log, ready: true}
	if _, err := New(Options{Lifecycle: lifecycle, Logger: logger, Meter: meter}, first, nil); err == nil {
		t.Fatal("a nil component must be rejected")
	} else {
		assertFault(t, err, codeNilComponent, faults.CategoryConfiguration)
	}
	unnamed := &fakeComponent{name: "", log: log}
	if _, err := New(Options{Lifecycle: lifecycle, Logger: logger, Meter: meter}, unnamed); err == nil {
		t.Fatal("an empty component name must be rejected")
	} else {
		assertFault(t, err, codeEmptyName, faults.CategoryConfiguration)
	}
	duplicate := &fakeComponent{name: compAlpha, log: log}
	if _, err := New(Options{Lifecycle: lifecycle, Logger: logger, Meter: meter}, first, duplicate); err == nil {
		t.Fatal("a duplicated component name must be rejected")
	} else {
		assertFault(t, err, codeDuplicateComponent, faults.CategoryConfiguration)
		if !strings.Contains(err.Error(), compAlpha) {
			t.Fatalf("duplicate-name fault must name the component, got %v", err)
		}
	}
	if _, err := New(Options{Lifecycle: lifecycle, Logger: logger, Meter: flakyMeter{Meter: noopTestMeter()}}); err == nil {
		t.Fatal("a meter that refuses instruments must be rejected")
	} else {
		assertFault(t, err, codeInstrumentInit, faults.CategoryInternal)
	}
}

func TestComponentsListsSortedNames(t *testing.T) {
	log := &callLog{}
	rt := newTestRuntime(t,
		&fakeComponent{name: compGamma, log: log, ready: true},
		&fakeComponent{name: compAlpha, log: log, ready: true})
	if err := rt.Attach(&fakeComponent{name: compBeta, log: log, ready: true}); err != nil {
		t.Fatalf("attach before Run must succeed, got %v", err)
	}
	want := []string{compAlpha, compBeta, compGamma}
	got := rt.Components()
	if len(got) != len(want) {
		t.Fatalf("components are %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("components are %v, want %v", got, want)
		}
	}
}

func TestRunStartsInOrderReachesReadyAndShutsDownGracefully(t *testing.T) {
	log := &callLog{}
	rt := newTestRuntime(t,
		&fakeComponent{name: compAlpha, log: log, ready: true},
		&fakeComponent{name: compBeta, log: log, ready: true},
		&fakeComponent{name: compGamma, log: log, ready: true})

	if got := rt.Phase(); got != PhaseStarting {
		t.Fatalf("fresh runtime phase is %s, want %s", got, PhaseStarting)
	}
	if !rt.Live() {
		t.Fatal("a fresh runtime must be live")
	}
	if rt.Ready() {
		t.Fatal("a fresh runtime must not be ready")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rt.Run(ctx) }()

	awaitPhase(t, rt, PhaseReady, testDeadline)
	if !rt.Ready() {
		t.Fatal("runtime must be ready in phase ready")
	}
	if !rt.Live() {
		t.Fatal("runtime must be live in phase ready")
	}

	entries := log.snapshot()
	if len(entries) < 3 {
		t.Fatalf("startup must start every component; calls recorded: %v", entries)
	}
	for i, want := range []string{
		callEntry(compAlpha, callStart),
		callEntry(compBeta, callStart),
		callEntry(compGamma, callStart),
	} {
		if entries[i] != want {
			t.Fatalf("startup call %d is %q, want %q (all: %v)", i, entries[i], want, entries)
		}
	}

	cancel()
	if err := waitRunResult(t, done, testDeadline); err != nil {
		t.Fatalf("a clean shutdown must return nil, got %v", err)
	}
	if got := rt.Phase(); got != PhaseStopped {
		t.Fatalf("phase after shutdown is %s, want %s", got, PhaseStopped)
	}
	if rt.Live() {
		t.Fatal("a stopped runtime must not be live")
	}
	if rt.Ready() {
		t.Fatal("a stopped runtime must not be ready")
	}
	entries = log.snapshot()
	tail := entries[len(entries)-3:]
	for i, want := range []string{
		callEntry(compGamma, callStop),
		callEntry(compBeta, callStop),
		callEntry(compAlpha, callStop),
	} {
		if tail[i] != want {
			t.Fatalf("shutdown call %d is %q, want %q (all: %v)", i, tail[i], want, entries)
		}
	}
	for _, name := range []string{compAlpha, compBeta, compGamma} {
		if got := log.count(callEntry(name, callStop)); got != 1 {
			t.Fatalf("component %s stopped %d times, want exactly 1", name, got)
		}
	}
}

func TestRunFailingComponentRollsBackStartedComponents(t *testing.T) {
	log := &callLog{}
	startFailure := errors.New(errBetaStartText)
	rt, err := New(Options{
		Lifecycle: testLifecycle(),
		Logger:    newTestLogger(t),
		Meter:     noopTestMeter(),
	},
		&fakeComponent{name: compAlpha, log: log, ready: true},
		&fakeComponent{name: compBeta, log: log, startErr: startFailure},
		&fakeComponent{name: compGamma, log: log, ready: true})
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}

	runErr := rt.Run(context.Background())
	if runErr == nil {
		t.Fatal("a failed startup must return an error")
	}
	assertFault(t, runErr, codeComponentStart, faults.CategoryDependency)
	if !strings.Contains(runErr.Error(), compBeta) {
		t.Fatalf("start fault must name the failing component, got %v", runErr)
	}
	if !errors.Is(runErr, startFailure) {
		t.Fatalf("wrapped start fault must keep the cause reachable, got %v", runErr)
	}
	if got := log.count(callEntry(compAlpha, callStart)); got != 1 {
		t.Fatalf("first component started %d times, want 1", got)
	}
	if got := log.count(callEntry(compAlpha, callStop)); got != 1 {
		t.Fatalf("started component must be stopped exactly once on rollback, got %d", got)
	}
	if got := log.count(callEntry(compBeta, callStop)); got != 0 {
		t.Fatalf("a component whose start failed must never be stopped, got %d", got)
	}
	if got := log.count(callEntry(compGamma, callStart)); got != 0 {
		t.Fatalf("components after the failure must never start, got %d", got)
	}
	if got := rt.Phase(); got != PhaseStopped {
		t.Fatalf("phase after failed startup is %s, want %s", got, PhaseStopped)
	}

	// A component error that is already a fault is returned unchanged.
	faultLog := &callLog{}
	componentFault := faults.New(faults.CategoryDependency, codeTestBetaStart, errBetaStartText)
	rt2, err := New(Options{
		Lifecycle: testLifecycle(),
		Logger:    newTestLogger(t),
		Meter:     noopTestMeter(),
	},
		&fakeComponent{name: compAlpha, log: faultLog, ready: true},
		&fakeComponent{name: compBeta, log: faultLog, startErr: componentFault})
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}
	runErr2 := rt2.Run(context.Background())
	assertFault(t, runErr2, codeTestBetaStart, faults.CategoryDependency)
	if got := faultLog.count(callEntry(compAlpha, callStop)); got != 1 {
		t.Fatalf("rollback must still stop the started component, got %d", got)
	}
}

func TestRunNotReadyComponentRollsBackLikeStartFailure(t *testing.T) {
	log := &callLog{}
	rt, err := New(Options{
		Lifecycle: testLifecycle(),
		Logger:    newTestLogger(t),
		Meter:     noopTestMeter(),
	},
		&fakeComponent{name: compAlpha, log: log, ready: true},
		&fakeComponent{name: compBeta, log: log, reportDetail: detailNotReadyText},
		&fakeComponent{name: compGamma, log: log, ready: true})
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}

	runErr := rt.Run(context.Background())
	if runErr == nil {
		t.Fatal("a not-ready component must fail startup")
	}
	assertFault(t, runErr, codeComponentNotReady, faults.CategoryDependency)
	if !strings.Contains(runErr.Error(), compBeta) {
		t.Fatalf("not-ready fault must name the component, got %v", runErr)
	}
	if !strings.Contains(runErr.Error(), detailNotReadyText) {
		t.Fatalf("not-ready fault must carry the report's operational detail, got %v", runErr)
	}
	for _, name := range []string{compAlpha, compBeta, compGamma} {
		if got := log.count(callEntry(name, callStart)); got != 1 {
			t.Fatalf("component %s started %d times, want 1: all started components are checked", name, got)
		}
		if got := log.count(callEntry(name, callStop)); got != 1 {
			t.Fatalf("component %s stopped %d times, want 1 on rollback", name, got)
		}
	}
	entries := log.snapshot()
	tail := entries[len(entries)-3:]
	for i, want := range []string{
		callEntry(compGamma, callStop),
		callEntry(compBeta, callStop),
		callEntry(compAlpha, callStop),
	} {
		if tail[i] != want {
			t.Fatalf("rollback call %d is %q, want %q (all: %v)", i, tail[i], want, entries)
		}
	}
	if got := rt.Phase(); got != PhaseStopped {
		t.Fatalf("phase after not-ready startup is %s, want %s", got, PhaseStopped)
	}
}

func TestRunDrainingWithdrawsReadinessBeforeStopping(t *testing.T) {
	log := &callLog{}
	release := make(chan struct{})
	defer close(release)
	rt, err := New(Options{
		Lifecycle: testLifecycle(),
		Logger:    newTestLogger(t),
		Meter:     noopTestMeter(),
	},
		&fakeComponent{name: compAlpha, log: log, ready: true},
		&fakeComponent{name: compGamma, log: log, ready: true, release: release})
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rt.Run(ctx) }()
	awaitPhase(t, rt, PhaseReady, testDeadline)

	cancel()
	awaitPhase(t, rt, PhaseDraining, testDeadline)
	if rt.Ready() {
		t.Fatal("readiness must be withdrawn the moment draining begins")
	}
	if !rt.Live() {
		t.Fatal("a draining process is still live until it stops")
	}
	// The phase flips before the stop sequence's first call, so the recorded
	// stop is awaited rather than assumed.
	awaitCallCount(t, log, callEntry(compGamma, callStop), 1, testDeadline)
	release <- struct{}{}

	if err := waitRunResult(t, done, testDeadline); err != nil {
		t.Fatalf("a drained shutdown must return nil, got %v", err)
	}
	if got := rt.Phase(); got != PhaseStopped {
		t.Fatalf("phase after draining is %s, want %s", got, PhaseStopped)
	}
	if got := log.count(callEntry(compGamma, callStop)); got != 1 {
		t.Fatalf("gamma stopped %d times, want exactly 1", got)
	}
	if got := log.count(callEntry(compAlpha, callStop)); got != 1 {
		t.Fatalf("alpha stopped %d times, want exactly 1", got)
	}
}

func TestRunStopDeadlineWatchdogAbandonsStuckStop(t *testing.T) {
	log := &callLog{}
	rt, err := New(Options{
		Lifecycle: Lifecycle{
			StartupTimeout: testStartupTimeout,
			DrainTimeout:   watchdogDrainBudget,
			StopTimeout:    watchdogStopTimeout,
		},
		Logger: newTestLogger(t),
		Meter:  noopTestMeter(),
	},
		&fakeComponent{name: compAlpha, log: log, ready: true},
		&fakeComponent{name: compGamma, log: log, ready: true, stopDelay: watchdogSlowStop})
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rt.Run(ctx) }()
	awaitPhase(t, rt, PhaseReady, testDeadline)

	begin := time.Now()
	cancel()
	runErr := waitRunResult(t, done, testBreachCap)
	elapsed := time.Since(begin)
	if runErr == nil {
		t.Fatal("a stop-deadline breach must return an error")
	}
	assertFault(t, runErr, codeStopDeadline, faults.CategoryShutdown)
	if elapsed >= testBreachCap {
		t.Fatalf("Run returned after %s; the watchdog must fire within ~%s", elapsed, watchdogStopTimeout)
	}
	if got := rt.Phase(); got != PhaseStopped {
		t.Fatalf("phase after a watchdog breach is %s, want %s", got, PhaseStopped)
	}
	if got := log.count(callEntry(compGamma, callStop)); got != 1 {
		t.Fatalf("the stuck component's stop was recorded %d times, want 1", got)
	}
	if got := log.count(callEntry(compAlpha, callStop)); got != 0 {
		t.Fatalf("the component queued behind the stuck stop must not be stopped, got %d", got)
	}
}

func TestRunStopFailureStillStopsEveryComponent(t *testing.T) {
	log := &callLog{}
	stopFailure := errors.New(errBetaStopText)
	rt, err := New(Options{
		Lifecycle: testLifecycle(),
		Logger:    newTestLogger(t),
		Meter:     noopTestMeter(),
	},
		&fakeComponent{name: compAlpha, log: log, ready: true},
		&fakeComponent{name: compBeta, log: log, ready: true, stopErr: stopFailure},
		&fakeComponent{name: compGamma, log: log, ready: true})
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rt.Run(ctx) }()
	awaitPhase(t, rt, PhaseReady, testDeadline)

	cancel()
	runErr := waitRunResult(t, done, testDeadline)
	if runErr == nil {
		t.Fatal("a component stop failure must be returned")
	}
	assertFault(t, runErr, codeComponentStop, faults.CategoryShutdown)
	if !errors.Is(runErr, stopFailure) {
		t.Fatalf("the wrapped stop fault must keep the cause reachable, got %v", runErr)
	}
	if !strings.Contains(runErr.Error(), compBeta) {
		t.Fatalf("stop fault must name the failing component, got %v", runErr)
	}
	for _, silent := range []string{compAlpha, compGamma} {
		if strings.Contains(runErr.Error(), silent) {
			t.Fatalf("successful stops must not appear in the joined error, got %v", runErr)
		}
	}
	for _, name := range []string{compAlpha, compBeta, compGamma} {
		if got := log.count(callEntry(name, callStop)); got != 1 {
			t.Fatalf("component %s stopped %d times, want exactly 1 despite the failure", name, got)
		}
	}
	entries := log.snapshot()
	tail := entries[len(entries)-3:]
	for i, want := range []string{
		callEntry(compGamma, callStop),
		callEntry(compBeta, callStop),
		callEntry(compAlpha, callStop),
	} {
		if tail[i] != want {
			t.Fatalf("shutdown call %d is %q, want %q (all: %v)", i, tail[i], want, entries)
		}
	}

	// A stop error that is already a fault is returned unchanged.
	faultLog := &callLog{}
	componentFault := faults.New(faults.CategoryShutdown, codeTestBetaStop, errBetaStopText)
	rt2, err := New(Options{
		Lifecycle: testLifecycle(),
		Logger:    newTestLogger(t),
		Meter:     noopTestMeter(),
	},
		&fakeComponent{name: compBeta, log: faultLog, ready: true, stopErr: componentFault})
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	done2 := make(chan error, 1)
	go func() { done2 <- rt2.Run(ctx2) }()
	awaitPhase(t, rt2, PhaseReady, testDeadline)
	cancel2()
	runErr2 := waitRunResult(t, done2, testDeadline)
	if runErr2 == nil {
		t.Fatal("the faulty stop must be returned")
	}
	assertFault(t, runErr2, codeTestBetaStop, faults.CategoryShutdown)
	if got := faultLog.count(callEntry(compBeta, callStop)); got != 1 {
		t.Fatalf("the faulty component was stopped %d times, want 1", got)
	}
}

func TestAttachAndSecondRunGuards(t *testing.T) {
	log := &callLog{}
	rt := newTestRuntime(t, &fakeComponent{name: compAlpha, log: log, ready: true})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rt.Run(ctx) }()
	awaitPhase(t, rt, PhaseReady, testDeadline)

	if err := rt.Attach(&fakeComponent{name: compDelta, log: log, ready: true}); err == nil {
		t.Fatal("attaching after Run started must fail")
	} else {
		assertFault(t, err, codeLateAttach, faults.CategoryInternal)
	}

	cancel()
	if err := waitRunResult(t, done, testDeadline); err != nil {
		t.Fatalf("clean shutdown must return nil, got %v", err)
	}

	secondErr := rt.Run(context.Background())
	assertFault(t, secondErr, codeAlreadyRun, faults.CategoryInternal)
	if err := rt.Attach(&fakeComponent{name: compDelta, log: log, ready: true}); err == nil {
		t.Fatal("attaching after Run returned must fail")
	} else {
		assertFault(t, err, codeLateAttach, faults.CategoryInternal)
	}

	// Duplicate names are refused before Run too.
	rt2 := newTestRuntime(t, &fakeComponent{name: compAlpha, log: log, ready: true})
	if err := rt2.Attach(&fakeComponent{name: compAlpha, log: log, ready: true}); err == nil {
		t.Fatal("a duplicated component name must be refused")
	} else {
		assertFault(t, err, codeDuplicateComponent, faults.CategoryConfiguration)
	}
}

func TestConcurrentCancellationStopsEachComponentOnce(t *testing.T) {
	log := &callLog{}
	rt := newTestRuntime(t,
		&fakeComponent{name: compAlpha, log: log, ready: true},
		&fakeComponent{name: compBeta, log: log, ready: true})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rt.Run(ctx) }()
	awaitPhase(t, rt, PhaseReady, testDeadline)

	var cancellers sync.WaitGroup
	cancellers.Add(2)
	for i := 0; i < 2; i++ {
		go func() {
			defer cancellers.Done()
			cancel()
		}()
	}
	cancellers.Wait()

	if err := waitRunResult(t, done, testDeadline); err != nil {
		t.Fatalf("a concurrent cancellation must still shut down cleanly, got %v", err)
	}
	if got := rt.Phase(); got != PhaseStopped {
		t.Fatalf("phase after concurrent cancellation is %s, want %s", got, PhaseStopped)
	}
	for _, name := range []string{compAlpha, compBeta} {
		if got := log.count(callEntry(name, callStop)); got != 1 {
			t.Fatalf("component %s stopped %d times under concurrent cancellation, want exactly 1", name, got)
		}
	}
}

func TestHealthServiceLifecycle(t *testing.T) {
	if _, err := NewHealthService(addrInvalidNoPort); err == nil {
		t.Fatal("an address without a port must be rejected")
	} else {
		assertFault(t, err, codeInvalidAddress, faults.CategoryValidation)
	}

	hs, err := NewHealthService(addrLoopbackZero)
	if err != nil {
		t.Fatalf("valid health address rejected: %v", err)
	}
	if err := hs.Start(context.Background()); err == nil {
		t.Fatal("starting without a bound prober must fail")
	} else {
		assertFault(t, err, codeProberMissing, faults.CategoryConfiguration)
	}

	prober := &stubProber{}
	prober.live.Store(true)
	prober.ready.Store(true)
	hs.Bind(prober)
	ctx := context.Background()
	if err := hs.Start(ctx); err != nil {
		t.Fatalf("health start failed: %v", err)
	}
	address := boundAddress(t, hs)
	liveURL := schemeHTTPTest + address + healthLivePath
	readyURL := schemeHTTPTest + address + healthReadyPath

	report := hs.Report(ctx)
	if !report.Ready {
		t.Fatalf("a bound health service must report ready: %+v", report)
	}
	if !strings.Contains(report.Detail, address) {
		t.Fatalf("ready report detail %q must name the bound address", report.Detail)
	}

	code, payload := healthResponse(t, http.MethodGet, liveURL)
	if code != http.StatusOK || payload != testBodyOK {
		t.Fatalf("live endpoint answered %d %q, want %d %q", code, payload, http.StatusOK, testBodyOK)
	}
	code, payload = healthResponse(t, http.MethodGet, readyURL)
	if code != http.StatusOK || payload != testBodyOK {
		t.Fatalf("ready endpoint answered %d %q, want %d %q", code, payload, http.StatusOK, testBodyOK)
	}

	prober.ready.Store(false)
	code, payload = healthResponse(t, http.MethodGet, readyURL)
	if code != http.StatusServiceUnavailable || payload != testBodyUnavailable {
		t.Fatalf("not-ready prober must answer %d %q, got %d %q", http.StatusServiceUnavailable, testBodyUnavailable, code, payload)
	}
	prober.live.Store(false)
	code, payload = healthResponse(t, http.MethodGet, liveURL)
	if code != http.StatusServiceUnavailable || payload != testBodyUnavailable {
		t.Fatalf("not-live prober must answer %d %q, got %d %q", http.StatusServiceUnavailable, testBodyUnavailable, code, payload)
	}
	prober.live.Store(true)
	prober.ready.Store(true)

	code, _ = healthResponse(t, http.MethodPost, liveURL)
	if code != http.StatusMethodNotAllowed {
		t.Fatalf("POST on the live endpoint must answer 405, got %d", code)
	}
	code, _ = healthResponse(t, http.MethodPost, readyURL)
	if code != http.StatusMethodNotAllowed {
		t.Fatalf("POST on the ready endpoint must answer 405, got %d", code)
	}
	code, _ = healthResponse(t, http.MethodGet, schemeHTTPTest+address+"/unknown")
	if code != http.StatusNotFound {
		t.Fatalf("an unknown path must answer 404, got %d", code)
	}

	stopCtx, cancelStop := context.WithTimeout(context.Background(), testStopTimeout)
	defer cancelStop()
	if err := hs.Stop(stopCtx); err != nil {
		t.Fatalf("health stop failed: %v", err)
	}
	if report := hs.Report(ctx); report.Ready {
		t.Fatal("a stopped health service must not report ready")
	}
	if conn, dialErr := net.DialTimeout(networkTCP, address, testDialTimeout); dialErr == nil {
		conn.Close()
		t.Fatal("the health port must close after Stop")
	}
	if err := hs.Stop(context.Background()); err != nil {
		t.Fatalf("a second Stop must return nil, got %v", err)
	}
	if err := hs.Start(ctx); err == nil {
		t.Fatal("starting a service that already started must fail")
	} else {
		assertFault(t, err, codeAlreadyStarted, faults.CategoryInternal)
	}
}

func TestHealthServiceDrainsActiveRequestWithinBudget(t *testing.T) {
	hs, err := NewHealthService(addrLoopbackZero)
	if err != nil {
		t.Fatalf("valid health address rejected: %v", err)
	}
	prober := &blockingProber{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	hs.Bind(prober)
	if err := hs.Start(context.Background()); err != nil {
		t.Fatalf("health start failed: %v", err)
	}
	address := boundAddress(t, hs)
	liveURL := schemeHTTPTest + address + healthLivePath

	requestDone := make(chan struct{})
	var statusCode int
	var requestErr error
	client := &http.Client{Timeout: testInflightDeadline}
	go func() {
		defer close(requestDone)
		response, getErr := client.Get(liveURL)
		if getErr != nil {
			requestErr = getErr
			return
		}
		statusCode = response.StatusCode
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
	}()

	select {
	case <-prober.entered:
	case <-time.After(testDeadline):
		t.Fatalf("the in-flight request never reached the prober within %s", testDeadline)
	}

	// The drain runs under an unbounded context, and the request is released
	// while it waits: the graceful path finishes inside the budget, so Stop
	// returns nil and the request completes with its answer.
	stopDone := make(chan error, 1)
	go func() { stopDone <- hs.Stop(context.Background()) }()
	close(prober.release)
	select {
	case stopErr := <-stopDone:
		if stopErr != nil {
			t.Fatalf("a drain that finishes inside its budget must return nil, got %v", stopErr)
		}
	case <-time.After(testDeadline):
		t.Fatalf("Stop did not return within %s", testDeadline)
	}
	select {
	case <-requestDone:
	case <-time.After(testDeadline):
		t.Fatalf("the in-flight request never completed within %s", testDeadline)
	}
	if requestErr != nil {
		t.Fatalf("the drained request failed: %v", requestErr)
	}
	if statusCode != http.StatusOK {
		t.Fatalf("the drained request answered %d, want %d", statusCode, http.StatusOK)
	}
	// The second Stop of a clean drain observes the first's clean result.
	if err := hs.Stop(context.Background()); err != nil {
		t.Fatalf("the idempotent second Stop must observe the clean result, got %v", err)
	}
}

// TestHealthServiceForceClosesStalledRequestAtDeadline pins the escalation
// the drain contract demands: a request still in flight when the stop budget
// expires is actually terminated — its connection is force-closed, not
// merely abandoned by the graceful path — and the failed stop stays failed
// for every later caller.
func TestHealthServiceForceClosesStalledRequestAtDeadline(t *testing.T) {
	hs, err := NewHealthService(addrLoopbackZero)
	if err != nil {
		t.Fatalf("valid health address rejected: %v", err)
	}
	prober := &blockingProber{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	hs.Bind(prober)
	if err := hs.Start(context.Background()); err != nil {
		t.Fatalf("health start failed: %v", err)
	}
	address := boundAddress(t, hs)
	liveURL := schemeHTTPTest + address + healthLivePath

	requestDone := make(chan struct{})
	var requestErr error
	client := &http.Client{Timeout: testInflightDeadline}
	go func() {
		defer close(requestDone)
		response, getErr := client.Get(liveURL)
		if getErr != nil {
			requestErr = getErr
			return
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
	}()

	select {
	case <-prober.entered:
	case <-time.After(testDeadline):
		t.Fatalf("the in-flight request never reached the prober within %s", testDeadline)
	}

	// The stalled request holds the drain open past the whole budget.
	stopCtx, cancelStop := context.WithTimeout(context.Background(), testStalledStopBudget)
	defer cancelStop()
	first := hs.Stop(stopCtx)
	if first == nil {
		t.Fatal("an in-flight request holding the drain past its budget must fault the stop")
	}
	assertFault(t, first, codeHealthDrain, faults.CategoryShutdown)
	if conn, dialErr := net.DialTimeout(networkTCP, address, testDialTimeout); dialErr == nil {
		conn.Close()
		t.Fatal("the first Stop must already have closed the listener")
	}
	// The stall is terminated, not just the listener: the client's connection
	// is force-closed and the request observes it.
	select {
	case <-requestDone:
		if requestErr == nil {
			t.Fatal("the stalled request's connection must have been force-closed")
		}
	case <-time.After(testDeadline):
		t.Fatalf("the stalled request was not terminated within %s", testDeadline)
	}
	// A failed stop is never repainted as a clean success by a later call.
	second := hs.Stop(context.Background())
	if second == nil {
		t.Fatal("the second Stop of a failed drain must observe the first's fault")
	} else if second != first {
		t.Fatalf("the second Stop observed %v, want the first's result %v", second, first)
	}
	// The stopped state tells the truth for readiness.
	if report := hs.Report(context.Background()); report.Ready {
		t.Fatal("a force-stopped health service must not report ready")
	}
	// Unstick the server-side handler goroutine the stall is parked in.
	close(prober.release)
}

func TestUnboundHealthMuxAnswersUnhealthy(t *testing.T) {
	hs, err := NewHealthService(addrLoopbackZero)
	if err != nil {
		t.Fatalf("valid health address rejected: %v", err)
	}
	for _, path := range []string{healthLivePath, healthReadyPath} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		hs.newMux().ServeHTTP(recorder, request)
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("unbound service answered %d on %s, want %d", recorder.Code, path, http.StatusServiceUnavailable)
		}
		if got := recorder.Body.String(); got != testBodyUnavailable {
			t.Fatalf("unbound service answered %q, want %q", got, testBodyUnavailable)
		}
	}
}

func TestHealthEndpointsMirrorRuntimePhases(t *testing.T) {
	log := &callLog{}
	release := make(chan struct{})
	defer close(release)
	logger := newTestLogger(t)

	hs, err := NewHealthService(addrLoopbackZero)
	if err != nil {
		t.Fatalf("valid health address rejected: %v", err)
	}
	rt, err := New(Options{
		Lifecycle: testLifecycle(),
		Logger:    logger,
		Meter:     noopTestMeter(),
	}, hs)
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}
	if err := rt.Attach(&fakeComponent{name: compGamma, log: log, ready: true, release: release}); err != nil {
		t.Fatalf("attach failed: %v", err)
	}
	hs.Bind(rt)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rt.Run(ctx) }()
	awaitPhase(t, rt, PhaseReady, testDeadline)

	address := boundAddress(t, hs)
	liveURL := schemeHTTPTest + address + healthLivePath
	readyURL := schemeHTTPTest + address + healthReadyPath
	deadline := time.Now().Add(testDeadline)
	readyCode := 0
	for time.Now().Before(deadline) {
		readyCode, _ = healthResponse(t, http.MethodGet, readyURL)
		if readyCode == http.StatusOK {
			break
		}
		time.Sleep(testPollStep)
	}
	if readyCode != http.StatusOK {
		t.Fatalf("ready endpoint never answered 200 within %s", testDeadline)
	}

	cancel()
	awaitPhase(t, rt, PhaseDraining, testDeadline)
	code, payload := healthResponse(t, http.MethodGet, readyURL)
	if code != http.StatusServiceUnavailable || payload != testBodyUnavailable {
		t.Fatalf("ready endpoint during draining answered %d %q, want %d %q",
			code, payload, http.StatusServiceUnavailable, testBodyUnavailable)
	}
	code, payload = healthResponse(t, http.MethodGet, liveURL)
	if code != http.StatusOK || payload != testBodyOK {
		t.Fatalf("live endpoint during draining answered %d %q, want %d %q",
			code, payload, http.StatusOK, testBodyOK)
	}
	release <- struct{}{}

	if err := waitRunResult(t, done, testDeadline); err != nil {
		t.Fatalf("full lifecycle must shut down cleanly, got %v", err)
	}
	if got := rt.Phase(); got != PhaseStopped {
		t.Fatalf("phase after full lifecycle is %s, want %s", got, PhaseStopped)
	}
}

func TestRuntimeMetricsThroughDisabledObservability(t *testing.T) {
	system, err := observability.New(context.Background(), observability.Settings{})
	if err != nil {
		t.Fatalf("disabled observability system construction failed: %v", err)
	}
	if got := system.ExportFailures(); got != 0 {
		t.Fatalf("disabled system counted %d export failures, want 0", got)
	}
	meter := system.Meter(scopeTest)

	log := &callLog{}
	rt, err := New(Options{
		Lifecycle: testLifecycle(),
		Logger:    newTestLogger(t),
		Meter:     meter,
	}, &fakeComponent{name: compAlpha, log: log, ready: true})
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rt.Run(ctx) }()
	awaitPhase(t, rt, PhaseReady, testDeadline)
	cancel()
	if err := waitRunResult(t, done, testDeadline); err != nil {
		t.Fatalf("instrumented clean cycle failed: %v", err)
	}

	failureLog := &callLog{}
	rt2, err := New(Options{
		Lifecycle: testLifecycle(),
		Logger:    newTestLogger(t),
		Meter:     meter,
	}, &fakeComponent{name: compBeta, log: failureLog, startErr: errors.New(errBetaStartText)})
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}
	if err := rt2.Run(context.Background()); err == nil {
		t.Fatal("the failing cycle must fail")
	}
	if got := rt2.Phase(); got != PhaseStopped {
		t.Fatalf("phase after failed instrumented startup is %s, want %s", got, PhaseStopped)
	}
}

// TestRollbackRunsUnderOneWatchdogBudget pins the reviewer's lifecycle rule:
// a failed startup rolls back under ONE overall stop budget guarded by the
// same watchdog as a normal shutdown. Two started components with
// deliberately stuck Stops cannot stretch the rollback into several budgets
// or hang Run; the watchdog abandons the sequence at the deadline, the
// component queued behind the stuck stop is never reached, and Run still
// returns the startup fault promptly.
func TestRollbackRunsUnderOneWatchdogBudget(t *testing.T) {
	log := &callLog{}
	rt, err := New(Options{
		Lifecycle: Lifecycle{
			StartupTimeout: testStartupTimeout,
			DrainTimeout:   watchdogDrainBudget,
			StopTimeout:    watchdogStopTimeout,
		},
		Logger: newTestLogger(t),
		Meter:  noopTestMeter(),
	},
		&fakeComponent{name: compAlpha, log: log, ready: true, stopDelay: watchdogSlowStop},
		&fakeComponent{name: compGamma, log: log, ready: true, stopDelay: watchdogSlowStop},
		&fakeComponent{name: compBeta, log: log, startErr: errors.New(errBetaStartText)})
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}

	begin := time.Now()
	runErr := rt.Run(context.Background())
	elapsed := time.Since(begin)
	assertFault(t, runErr, codeComponentStart, faults.CategoryDependency)
	if elapsed >= testBreachCap {
		t.Fatalf("rollback with two stuck stops ran %s; the watchdog must bound it to ~%s",
			elapsed, watchdogStopTimeout)
	}
	// The first stuck stop was attempted exactly once, the second never
	// started: the whole sequence was abandoned at the deadline.
	if got := log.count(callEntry(compGamma, callStop)); got != 1 {
		t.Fatalf("the first stuck rollback stop was recorded %d times, want 1", got)
	}
	if got := log.count(callEntry(compAlpha, callStop)); got != 0 {
		t.Fatalf("the stop queued behind the stuck stop must not run, got %d", got)
	}
	if got := log.count(callEntry(compBeta, callStop)); got != 0 {
		t.Fatalf("the component whose Start failed must own its own cleanup, got %d stop calls", got)
	}
	if got := rt.Phase(); got != PhaseStopped {
		t.Fatalf("phase after a watchdog-bounded rollback is %s, want %s", got, PhaseStopped)
	}
}

// TestRollbackStopsEveryStartedComponentWithoutDelay pins the non-stuck
// rollback path under the single budget: with quick components, the failed
// startup still stops every started component in reverse order inside the
// overall budget.
func TestRollbackStopsEveryStartedComponentWithoutDelay(t *testing.T) {
	log := &callLog{}
	rt, err := New(Options{
		Lifecycle: Lifecycle{
			StartupTimeout: testStartupTimeout,
			DrainTimeout:   testDrainTimeout,
			StopTimeout:    testStopTimeout,
		},
		Logger: newTestLogger(t),
		Meter:  noopTestMeter(),
	},
		&fakeComponent{name: compAlpha, log: log, ready: true, stopErr: errors.New(errBetaStopText)},
		&fakeComponent{name: compGamma, log: log, ready: true},
		&fakeComponent{name: compBeta, log: log, startErr: errors.New(errBetaStartText)})
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}
	runErr := rt.Run(context.Background())
	assertFault(t, runErr, codeComponentStart, faults.CategoryDependency)
	for _, entry := range []string{
		callEntry(compAlpha, callStart),
		callEntry(compGamma, callStart),
		callEntry(compGamma, callStop),
		callEntry(compAlpha, callStop),
	} {
		if got := log.count(entry); got != 1 {
			t.Fatalf("rollback recorded %s %d times, want 1 (all: %v)", entry, got, log.snapshot())
		}
	}
	// Reverse order holds: gamma stopped before alpha.
	entries := log.snapshot()
	gammaStop, alphaStop := -1, -1
	for i, entry := range entries {
		switch entry {
		case callEntry(compGamma, callStop):
			gammaStop = i
		case callEntry(compAlpha, callStop):
			alphaStop = i
		}
	}
	if gammaStop < 0 || alphaStop < 0 || gammaStop > alphaStop {
		t.Fatalf("rollback stop order was not reverse: gamma at %d, alpha at %d (%v)", gammaStop, alphaStop, entries)
	}
}

// TestRuntimeReadinessIsDynamicAfterStartup pins the reviewer's readiness
// rule: readiness is re-evaluated from the components' current contributions,
// not remembered from startup. A component that withdraws its contribution
// withdraws the process's readiness without touching liveness — the
// supervisor shape for a temporary condition — and a recovery restores it
// without any restart.
func TestRuntimeReadinessIsDynamicAfterStartup(t *testing.T) {
	log := &callLog{}
	rt := newTestRuntime(t,
		&fakeComponent{name: compAlpha, log: log, ready: true},
		&fakeComponent{name: compBeta, log: log, ready: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rt.Run(ctx) }()
	awaitPhase(t, rt, PhaseReady, testDeadline)

	if !rt.Ready() {
		t.Fatal("a fully started runtime must report ready")
	}
	if !rt.Live() {
		t.Fatal("a ready runtime must report live")
	}

	if err := rt.SetReadiness(ctx, compBeta, Report{Ready: false, Detail: detailNotReadyText}); err != nil {
		t.Fatalf("a registered component's withdrawal must be accepted: %v", err)
	}
	if rt.Ready() {
		t.Fatal("a withdrawn contribution must withdraw the process's readiness immediately")
	}
	if !rt.Live() {
		t.Fatal("a readiness withdrawal must not touch liveness")
	}

	if err := rt.SetReadiness(ctx, compBeta, Report{Ready: true}); err != nil {
		t.Fatalf("a recovering component's update must be accepted: %v", err)
	}
	if !rt.Ready() {
		t.Fatal("a restored contribution must restore the process's readiness")
	}

	cancel()
	if err := waitRunResult(t, done, testDeadline); err != nil {
		t.Fatalf("shutdown after readiness churn must stay clean: %v", err)
	}
	if rt.Ready() || rt.Live() {
		t.Fatal("a stopped runtime is neither ready nor live")
	}
}

// TestSetReadinessRejectsUnknownAndEmptyNames pins the wiring guards of the
// readiness channel: readiness from a component the runtime does not own is
// fiction, and an empty name is the same wiring defect New rejects.
func TestSetReadinessRejectsUnknownAndEmptyNames(t *testing.T) {
	log := &callLog{}
	rt := newTestRuntime(t, &fakeComponent{name: compAlpha, log: log, ready: true})
	err := rt.SetReadiness(context.Background(), "nobody", Report{Ready: true})
	assertFault(t, err, codeUnknownComponent, faults.CategoryConfiguration)
	if err := rt.SetReadiness(context.Background(), "", Report{Ready: true}); err == nil {
		t.Fatal("an empty component name must be refused")
	} else {
		assertFault(t, err, codeEmptyName, faults.CategoryConfiguration)
	}
	// Before Run the channel already accepts the registered component's
	// updates; the startup Report pass supersedes them once it runs.
	if err := rt.SetReadiness(context.Background(), compAlpha, Report{Ready: false}); err != nil {
		t.Fatalf("a pre-run update for a registered component must be accepted: %v", err)
	}
}

// TestRuntimeReadinessWithdrawalReachesHealthEndpoints proves the dynamic
// readiness through the real surfaces: the real runtime bound as the real
// health service's prober, its component withdrawing and restoring readiness,
// and the two endpoints answering 503 and 200 accordingly while liveness
// stays 200 throughout.
func TestRuntimeReadinessWithdrawalReachesHealthEndpoints(t *testing.T) {
	log := &callLog{}
	rt := newTestRuntime(t, &fakeComponent{name: compAlpha, log: log, ready: true})
	hs, err := NewHealthService(addrLoopbackZero)
	if err != nil {
		t.Fatalf("valid health address rejected: %v", err)
	}
	hs.Bind(rt)
	if err := rt.Attach(hs); err != nil {
		t.Fatalf("health attach failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rt.Run(ctx) }()
	awaitPhase(t, rt, PhaseReady, testDeadline)

	address := boundAddress(t, hs)
	liveURL := schemeHTTPTest + address + healthLivePath
	readyURL := schemeHTTPTest + address + healthReadyPath

	if code, payload := healthResponse(t, http.MethodGet, liveURL); code != http.StatusOK || payload != testBodyOK {
		t.Fatalf("live endpoint answered %d %q before withdrawal", code, payload)
	}
	if code, payload := healthResponse(t, http.MethodGet, readyURL); code != http.StatusOK || payload != testBodyOK {
		t.Fatalf("ready endpoint answered %d %q before withdrawal", code, payload)
	}

	// The component withdraws: readiness flips on the endpoint, liveness
	// does not budge — the exact temporary-condition shape a supervisor
	// needs to stop sending work without restarting the process.
	if err := rt.SetReadiness(ctx, compAlpha, Report{Ready: false, Detail: detailNotReadyText}); err != nil {
		t.Fatalf("withdrawal failed: %v", err)
	}
	if code, payload := healthResponse(t, http.MethodGet, readyURL); code != http.StatusServiceUnavailable || payload != testBodyUnavailable {
		t.Fatalf("ready endpoint answered %d %q after withdrawal", code, payload)
	}
	if code, payload := healthResponse(t, http.MethodGet, liveURL); code != http.StatusOK || payload != testBodyOK {
		t.Fatalf("live endpoint answered %d %q after withdrawal; liveness must be untouched", code, payload)
	}

	// The component recovers: readiness returns without a restart.
	if err := rt.SetReadiness(ctx, compAlpha, Report{Ready: true}); err != nil {
		t.Fatalf("recovery update failed: %v", err)
	}
	if code, payload := healthResponse(t, http.MethodGet, readyURL); code != http.StatusOK || payload != testBodyOK {
		t.Fatalf("ready endpoint answered %d %q after recovery", code, payload)
	}

	cancel()
	if err := waitRunResult(t, done, testDeadline); err != nil {
		t.Fatalf("shutdown must stay clean after readiness churn: %v", err)
	}
}

// TestHealthServiceStopBeforeStartIsClean pins the no-op edge of the
// one-time stop: a service that never started owns nothing, and its stop is
// a clean nil rather than an invented failure.
func TestHealthServiceStopBeforeStartIsClean(t *testing.T) {
	hs, err := NewHealthService(addrLoopbackZero)
	if err != nil {
		t.Fatalf("valid health address rejected: %v", err)
	}
	if err := hs.Stop(context.Background()); err != nil {
		t.Fatalf("stopping a service that never started must be a clean no-op, got %v", err)
	}
}

// TestHealthServiceBindFailureFailsStart covers the in-package bind branch:
// a second listener holding the address makes Start refuse with the stable
// port code, and the service keeps owning nothing.
func TestHealthServiceBindFailureFailsStart(t *testing.T) {
	listener, err := net.Listen(networkTCP, addrLoopbackZero)
	if err != nil {
		t.Fatalf("reserving a port failed: %v", err)
	}
	defer listener.Close()
	hs, err := NewHealthService(listener.Addr().String())
	if err != nil {
		t.Fatalf("valid health address rejected: %v", err)
	}
	hs.Bind(&stubProber{})
	if err := hs.Start(context.Background()); err == nil {
		t.Fatal("starting against an occupied port must fail")
	} else {
		assertFault(t, err, codePortBindFailed, faults.CategoryResource)
	}
}

// TestRunNotReadyWithoutDetailStillNamesComponent pins the not-ready
// detail's no-report branch: a component that started but reports not ready
// without operational detail is still named, and nothing is appended after
// the verdict.
func TestRunNotReadyWithoutDetailStillNamesComponent(t *testing.T) {
	log := &callLog{}
	rt, err := New(Options{
		Lifecycle: testLifecycle(),
		Logger:    newTestLogger(t),
		Meter:     noopTestMeter(),
	}, &fakeComponent{name: compBeta, log: log, ready: false})
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}
	runErr := rt.Run(context.Background())
	assertFault(t, runErr, codeComponentNotReady, faults.CategoryDependency)
	if !strings.Contains(runErr.Error(), compBeta) {
		t.Fatalf("the not-ready fault must name the component, got %v", runErr)
	}
	var f *faults.Fault
	if !errors.As(runErr, &f) {
		t.Fatalf("error %v is not a *faults.Fault", runErr)
	}
	if got := f.Detail(); got != "component beta started but is not ready" {
		t.Fatalf("detail = %q, want the bare not-ready template", got)
	}
}

// TestSetReadinessLogsVerdictTransitionsOnly pins the transition log: a
// component's readiness verdict change is one operational event, and a
// repeated update of the same verdict is silence — a chatty component cannot
// flood the log through the channel the runtime owns.
func TestSetReadinessLogsVerdictTransitionsOnly(t *testing.T) {
	buf := new(bytes.Buffer)
	logger, err := logging.New(slog.LevelInfo, buf)
	if err != nil {
		t.Fatalf("logger construction failed: %v", err)
	}
	rt, err := New(Options{
		Lifecycle: testLifecycle(),
		Logger:    logger,
		Meter:     noopTestMeter(),
	}, &fakeComponent{name: compBeta, log: &callLog{}, ready: true})
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rt.Run(ctx) }()
	awaitPhase(t, rt, PhaseReady, testDeadline)

	if err := rt.SetReadiness(ctx, compBeta, Report{Ready: false, Detail: detailNotReadyText}); err != nil {
		t.Fatalf("withdrawal failed: %v", err)
	}
	if got := strings.Count(buf.String(), eventReadinessChanged); got != 1 {
		t.Fatalf("withdrawal logged %d readiness-change events, want 1: %s", got, buf.String())
	}
	if !strings.Contains(buf.String(), `"ready":false`) {
		t.Fatalf("the withdrawal event must carry the false verdict: %s", buf.String())
	}
	// Repeating the same verdict adds no event.
	before := buf.Len()
	if err := rt.SetReadiness(ctx, compBeta, Report{Ready: false, Detail: detailNotReadyText}); err != nil {
		t.Fatalf("repeated withdrawal failed: %v", err)
	}
	if buf.Len() != before {
		t.Fatalf("a repeated verdict must not log again: %s", buf.String())
	}
	// Restoring the verdict is the second transition.
	if err := rt.SetReadiness(ctx, compBeta, Report{Ready: true}); err != nil {
		t.Fatalf("recovery failed: %v", err)
	}
	if got := strings.Count(buf.String(), eventReadinessChanged); got != 2 {
		t.Fatalf("recovery logged %d readiness-change events, want 2: %s", got, buf.String())
	}
	if !strings.Contains(buf.String(), `"ready":true`) {
		t.Fatalf("the recovery event must carry the true verdict: %s", buf.String())
	}

	cancel()
	if err := waitRunResult(t, done, testDeadline); err != nil {
		t.Fatalf("shutdown must stay clean: %v", err)
	}
}

// TestHealthServiceReportRefusesBeforeStart pins the boundary the Report
// contract names first: a service that has never started is not ready, and
// the withdrawal does not depend on any stop having begun.
func TestHealthServiceReportRefusesBeforeStart(t *testing.T) {
	hs, err := NewHealthService(addrLoopbackZero)
	if err != nil {
		t.Fatalf("valid health address rejected: %v", err)
	}
	rep := hs.Report(context.Background())
	if rep.Ready {
		t.Fatalf("a health service that has not started must not claim readiness, got %+v", rep)
	}
	if rep.Detail != detailHealthNotBound {
		t.Fatalf("unstarted report detail = %q, want %q", rep.Detail, detailHealthNotBound)
	}
}

// TestHealthServiceStopWithdrawsReadinessWhileDraining pins the withdrawal
// semantics the Report contract promises: readiness is withdrawn the moment
// the drain begins, not when it happens to finish, and the lifecycle flags
// stay honest afterwards — stopping holds for the whole drain and stopped is
// set exactly when the serve goroutine has ended. The blocking prober keeps
// the drain deterministically in flight while the withdrawal is observed.
func TestHealthServiceStopWithdrawsReadinessWhileDraining(t *testing.T) {
	hs, err := NewHealthService(addrLoopbackZero)
	if err != nil {
		t.Fatalf("valid health address rejected: %v", err)
	}
	prober := &blockingProber{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	hs.Bind(prober)
	if err := hs.Start(context.Background()); err != nil {
		t.Fatalf("health start failed: %v", err)
	}
	address := boundAddress(t, hs)
	liveURL := schemeHTTPTest + address + healthLivePath

	requestDone := make(chan struct{})
	client := &http.Client{Timeout: testInflightDeadline}
	go func() {
		defer close(requestDone)
		response, getErr := client.Get(liveURL)
		if getErr == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
	}()
	select {
	case <-prober.entered:
	case <-time.After(testDeadline):
		t.Fatalf("the in-flight request never reached the prober within %s", testDeadline)
	}

	// Before any stop, the bound service is ready.
	if rep := hs.Report(context.Background()); !rep.Ready {
		t.Fatalf("the bound service must report ready before the stop, got %+v", rep)
	}

	// The drain stays open until the request is released, so the withdrawal
	// is observable while the stop is still in flight.
	stopDone := make(chan error, 1)
	go func() { stopDone <- hs.Stop(context.Background()) }()
	withdrawDeadline := time.Now().Add(testDeadline)
	for {
		if rep := hs.Report(context.Background()); !rep.Ready {
			break
		}
		if time.Now().After(withdrawDeadline) {
			t.Fatal("readiness was not withdrawn while the drain was in flight")
		}
		time.Sleep(testPollStep)
	}
	select {
	case <-requestDone:
		t.Fatal("the request must still be in flight when readiness withdraws")
	default:
	}

	close(prober.release)
	select {
	case stopErr := <-stopDone:
		if stopErr != nil {
			t.Fatalf("a drain that finishes inside its budget must return nil, got %v", stopErr)
		}
	case <-time.After(testDeadline):
		t.Fatalf("Stop did not return within %s", testDeadline)
	}
	select {
	case <-requestDone:
	case <-time.After(testDeadline):
		t.Fatalf("the drained request never completed within %s", testDeadline)
	}

	// The lifecycle flags stay honest after the drain: stopping was set
	// before the drain began and stopped is set once it really ended.
	hs.mu.Lock()
	stopping, stopped := hs.stopping, hs.stopped
	hs.mu.Unlock()
	if !stopping {
		t.Fatal("stopping must be set for the whole stop")
	}
	if !stopped {
		t.Fatal("stopped must be set once the serve goroutine ended")
	}
}

// TestAttachRecordsEachNameForDuplicateDetection pins the Attach-side
// registration: a name attached once through Attach must be refused on its
// second attach, so the duplicate detection covers late registrations and
// not only the names the constructor recorded.
func TestAttachRecordsEachNameForDuplicateDetection(t *testing.T) {
	log := &callLog{}
	rt := newTestRuntime(t, &fakeComponent{name: compAlpha, log: log, ready: true})
	if err := rt.Attach(&fakeComponent{name: compBeta, log: log, ready: true}); err != nil {
		t.Fatalf("attaching a fresh name must succeed, got %v", err)
	}
	if err := rt.Attach(&fakeComponent{name: compBeta, log: log, ready: true}); err == nil {
		t.Fatal("a name attached once must be refused on its second attach")
	} else {
		assertFault(t, err, codeDuplicateComponent, faults.CategoryConfiguration)
	}
}

// TestRollbackLogsTheStopFailureOfAStartedComponent pins the rollback's
// stop-sequence honesty: when a later component's Start fails, the already
// started components are stopped, and a stop that fails while rolling back
// is logged with its component — the rollback's results ride on no returned
// error, so the log is their report.
func TestRollbackLogsTheStopFailureOfAStartedComponent(t *testing.T) {
	log := &callLog{}
	var buf bytes.Buffer
	logger, err := logging.New(slog.LevelInfo, &buf)
	if err != nil {
		t.Fatalf("logger: %v", err)
	}
	rt, err := New(Options{
		Lifecycle: testLifecycle(),
		Logger:    logger,
		Meter:     noopTestMeter(),
	},
		&fakeComponent{name: compAlpha, log: log, ready: true, stopErr: errors.New(errBetaStopText)},
		&fakeComponent{name: compBeta, log: log,
			startErr: faults.New(faults.CategoryDependency, codeTestBetaStart, errBetaStartText)})
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}
	runErr := rt.Run(context.Background())
	if runErr == nil {
		t.Fatal("a failed start must fail the run")
	}
	assertFault(t, runErr, codeTestBetaStart, faults.CategoryDependency)
	if got := log.count(callEntry(compAlpha, callStop)); got != 1 {
		t.Fatalf("the started component stopped %d times, want 1", got)
	}
	if !strings.Contains(buf.String(), eventComponentStopFailed) {
		t.Fatalf("the rollback must log the stop failure: %s", buf.String())
	}
	if !strings.Contains(buf.String(), compAlpha) {
		t.Fatalf("the stop-failure log must name the component: %s", buf.String())
	}

	// The mirror case: a rollback whose stops all succeed logs no stop
	// failure at all.
	cleanLog := &callLog{}
	var cleanBuf bytes.Buffer
	cleanLogger, err := logging.New(slog.LevelInfo, &cleanBuf)
	if err != nil {
		t.Fatalf("logger: %v", err)
	}
	rt2, err := New(Options{
		Lifecycle: testLifecycle(),
		Logger:    cleanLogger,
		Meter:     noopTestMeter(),
	},
		&fakeComponent{name: compAlpha, log: cleanLog, ready: true},
		&fakeComponent{name: compBeta, log: cleanLog,
			startErr: faults.New(faults.CategoryDependency, codeTestBetaStart, errBetaStartText)})
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}
	if err := rt2.Run(context.Background()); err == nil {
		t.Fatal("the failed start must still fail the run")
	}
	if strings.Contains(cleanBuf.String(), eventComponentStopFailed) {
		t.Fatalf("a clean rollback must log no stop failure: %s", cleanBuf.String())
	}
}

// TestRunRecordsShutdownSuccessOutcome pins the shutdown metric's verdict
// vocabulary: a clean shutdown records the shutdown operation with the
// success outcome, and no failure datapoint exists for it.
func TestRunRecordsShutdownSuccessOutcome(t *testing.T) {
	log := &callLog{}
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer func() { _ = provider.Shutdown(context.Background()) }()
	meter := provider.Meter(scopeTest)
	rt, err := New(Options{
		Lifecycle: testLifecycle(),
		Logger:    newTestLogger(t),
		Meter:     meter,
	},
		&fakeComponent{name: compAlpha, log: log, ready: true})
	if err != nil {
		t.Fatalf("runtime construction failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rt.Run(ctx) }()
	awaitPhase(t, rt, PhaseReady, testDeadline)
	cancel()
	if err := waitRunResult(t, done, testDeadline); err != nil {
		t.Fatalf("clean shutdown must return nil, got %v", err)
	}

	var collected metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &collected); err != nil {
		t.Fatalf("metric collection failed: %v", err)
	}
	foundSuccess := false
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != metricNameOperations {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("the operations metric is %T, want an int64 sum", m.Data)
			}
			for _, point := range sum.DataPoints {
				var operation, outcome string
				iter := point.Attributes.Iter()
				for iter.Next() {
					kv := iter.Attribute()
					switch string(kv.Key) {
					case metricAttrOperation:
						operation = kv.Value.Emit()
					case metricAttrOutcome:
						outcome = kv.Value.Emit()
					}
				}
				if operation != metricOpShutdown {
					continue
				}
				switch outcome {
				case metricOutcomeSuccess:
					foundSuccess = true
				case metricOutcomeFailure:
					t.Fatalf("a clean shutdown must not record the failure outcome, got a datapoint with %s=%s", metricAttrOutcome, outcome)
				}
			}
		}
	}
	if !foundSuccess {
		t.Fatalf("a clean shutdown must record the shutdown operation with the %s outcome", metricOutcomeSuccess)
	}
}
