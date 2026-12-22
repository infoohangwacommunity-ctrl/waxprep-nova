package composition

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
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/config"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/observability"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/runtime"
)

// Test vocabulary: fixed budgets, environment keys, endpoint paths and the
// stable fault codes the tests assert on, declared once as named constants.
// The environment keys are duplicated from the configuration's private
// vocabulary deliberately — these tests drive the real configuration
// loader, which does not expose setting names.
const (
	testDeadline      = 10 * time.Second
	testPollStep      = 25 * time.Millisecond
	testRequestLimit  = 2 * time.Second
	testCleanupBudget = "2s"

	testEnvEnvironment            = "WAXPREP_ENV"
	testEnvironmentDevelopment    = "development"
	testEnvHealthAddress          = "WAXPREP_HEALTH_ADDRESS"
	testEnvTelemetryEnabled       = "WAXPREP_TELEMETRY_ENABLED"
	testEnvTelemetryEndpoint      = "WAXPREP_TELEMETRY_ENDPOINT"
	testEnvTelemetryInsecure      = "WAXPREP_TELEMETRY_INSECURE"
	testEnvTelemetryExportTimeout = "WAXPREP_TELEMETRY_EXPORT_TIMEOUT"
	testTelemetryOn               = "true"

	collectorTracesPath  = "/v1/traces"
	collectorMetricsPath = "/v1/metrics"

	deadEndpointURL = "http://127.0.0.1:9"

	testHealthLivePath  = "/health/live"
	testHealthReadyPath = "/health/ready"
	loopbackZeroAddr    = "127.0.0.1:0"
	networkTCPTest      = "tcp"

	testEventStartupComplete   = "startup complete"
	testEventShutdownBeginning = "shutdown beginning"

	testTraceProbeName   = "waxprep/composition/endpoint-contract"
	testTraceProbeSpan   = "telemetry contract probe"
	testMetricProbeName  = "waxprep/composition/endpoint-contract"
	testMetricProbeCount = "waxprep.composition.endpoint_contract_requests"

	// Hostile constructor fault codes, synthetic but stable.
	codeHostileRuntime = "TEST-RUNTIME-BUILD"
	codeHostileLogger  = "TEST-LOGGER-BUILD"
	codeHostileSystem  = "TEST-SYSTEM-BUILD"
	codeHostileHealth  = "TEST-HEALTH-BUILD"

	// Stable runtime fault codes the composition path must surface.
	codeDuplicateComponent = "RUNTIME-DUPLICATE-COMPONENT"
)

// developmentConfig loads the validated configuration the composition
// tests compose from, with telemetry disabled and the health service on a
// free port.
func developmentConfig(t *testing.T, extra map[string]string) *config.Config {
	t.Helper()
	settings := map[string]string{
		testEnvEnvironment:   testEnvironmentDevelopment,
		testEnvHealthAddress: freePort(t),
	}
	for key, value := range extra {
		settings[key] = value
	}
	cfg, err := config.Load(context.Background(), config.Map(settings))
	if err != nil {
		t.Fatalf("development configuration must load: %v", err)
	}
	return cfg
}

// freePort reserves an ephemeral port and releases it for the caller.
func freePort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen(networkTCPTest, loopbackZeroAddr)
	if err != nil {
		t.Fatalf("reserving a free port failed: %v", err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("releasing the reserved port failed: %v", err)
	}
	return address
}

// pollUntil repeatedly probes until the check passes or the deadline ends.
func pollUntil(t *testing.T, within time.Duration, check func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(testPollStep)
	}
	t.Fatalf("%s did not happen within %s", what, within)
}

// healthResponding reports whether the health endpoint answers with the
// expected status for one path.
func healthResponding(address, path string, wantStatus int) bool {
	client := &http.Client{Timeout: testRequestLimit}
	resp, err := client.Get(schemeHTTPLocal + address + path)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == wantStatus
}

// schemeHTTPLocal is the fixed local transport prefix of the health probes.
const schemeHTTPLocal = "http://"

// portOpen reports whether a TCP dial to the address succeeds right now.
func portOpen(address string) bool {
	conn, err := net.DialTimeout(networkTCPTest, address, testRequestLimit)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// stubProber is the minimal runtime.Prober the started-service test binds.
type stubProber struct{}

func (stubProber) Live() bool  { return true }
func (stubProber) Ready() bool { return true }

// fakeComponent is a minimal runtime.Component used only to occupy a
// component name before the root attaches the real one.
type fakeComponent struct {
	name string
}

func (f fakeComponent) Name() string                { return f.name }
func (f fakeComponent) Start(context.Context) error { return nil }
func (f fakeComponent) Report(context.Context) runtime.Report {
	return runtime.Report{Ready: true, Detail: "hostile fixture component"}
}
func (f fakeComponent) Stop(context.Context) error { return nil }

// hostileFault is the synthetic construction fault injected through the
// builders seam.
func hostileFault(code string) *faults.Fault {
	return faults.New(faults.CategoryResource, code, "hostile constructor fixture")
}

// joinedCount reports how many errors an aggregate error chain carries, so
// the tests can prove cleanup failures were joined, not hidden.
func joinedCount(err error) int {
	type aggregate interface{ Unwrap() []error }
	if agg, ok := err.(aggregate); ok {
		return len(agg.Unwrap())
	}
	return 1
}

// TestComposeRejectsMissingInputs proves the root fails closed on its own
// boundary before any construction happens: no validated configuration, no
// log destination, and each rejection carries a stable fault code.
func TestComposeRejectsMissingInputs(t *testing.T) {
	ctx := context.Background()
	cfg := developmentConfig(t, nil)

	_, err := Compose(ctx, Settings{Config: nil, LogWriter: io.Discard})
	if err == nil {
		t.Fatal("compose without configuration must fail")
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != codeNilConfig {
		t.Fatalf("missing configuration must carry %s, got %q (%v)", codeNilConfig, code, err)
	}
	category, _, classified := faults.Classify(err)
	if !classified || category != faults.CategoryConfiguration {
		t.Fatalf("missing configuration must be a configuration fault, got %q", category)
	}

	_, err = Compose(ctx, Settings{Config: cfg, LogWriter: nil})
	if err == nil {
		t.Fatal("compose without a log writer must fail")
	}
	code, ok = faults.CodeOf(err)
	if !ok || code != codeNilWriter {
		t.Fatalf("missing log writer must carry %s, got %q (%v)", codeNilWriter, code, err)
	}
}

// TestComposeRejectsDeadContext proves a dead context is classified with the
// shared fault vocabulary before construction begins: an expired context is
// a timeout, a cancelled one is never a retry instruction.
func TestComposeRejectsDeadContext(t *testing.T) {
	cfg := developmentConfig(t, nil)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Compose(cancelled, Settings{Config: cfg, LogWriter: io.Discard})
	if err == nil {
		t.Fatal("compose on a cancelled context must fail")
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != codeContextCancelled {
		t.Fatalf("cancelled context must carry %s, got %q (%v)", codeContextCancelled, code, err)
	}
	category, _, _ := faults.Classify(err)
	if category != faults.CategoryCancelled {
		t.Fatalf("cancelled context must classify as cancelled, got %q", category)
	}

	expired, cancelTimeout := context.WithTimeout(context.Background(), 0)
	defer cancelTimeout()
	<-expired.Done()
	_, err = Compose(expired, Settings{Config: cfg, LogWriter: io.Discard})
	if err == nil {
		t.Fatal("compose on an expired context must fail")
	}
	code, ok = faults.CodeOf(err)
	if !ok || code != codeContextExpired {
		t.Fatalf("expired context must carry %s, got %q (%v)", codeContextExpired, code, err)
	}
	category, _, _ = faults.Classify(err)
	if category != faults.CategoryTimeout {
		t.Fatalf("expired context must classify as timeout, got %q", category)
	}
}

// TestReleaseStackRunsInReverseOrderAndReportsEveryFailure proves the
// cleanup mechanism itself: releases run in reverse acquisition order, a
// failing release never stops the remaining ones, every failure is
// reported, and a resource whose ownership moved away is not released twice.
func TestReleaseStackRunsInReverseOrderAndReportsEveryFailure(t *testing.T) {
	ctx := context.Background()
	var order []string
	var mu sync.Mutex
	record := func(step string) func(context.Context) error {
		return func(context.Context) error {
			mu.Lock()
			order = append(order, step)
			mu.Unlock()
			return nil
		}
	}
	failing := func(context.Context) error {
		mu.Lock()
		order = append(order, "failing")
		mu.Unlock()
		return errors.New("release failed")
	}

	var stack releaseStack
	stack.push("first", record("first"))
	stack.push("second", failing)
	stack.push("third", record("third"))

	errs := stack.releaseEvery(ctx)
	mu.Lock()
	got := strings.Join(order, ",")
	mu.Unlock()
	if got != "third,failing,first" {
		t.Fatalf("releases must run in reverse order (third, failing, first), got %q", got)
	}
	if len(errs) != 1 {
		t.Fatalf("exactly one cleanup failure must be reported, got %d (%v)", len(errs), errs)
	}
	if !strings.Contains(errs[0].Error(), "release second") {
		t.Fatalf("the cleanup failure must name its step, got %v", errs[0])
	}

	// A resource whose ownership moved away is popped, never released. The
	// check runs on a fresh all-success stack: popping must remove exactly
	// the last pushed step, and everything still owned must be released.
	var owned releaseStack
	owned.push("owned-first", record("owned-first"))
	owned.push("owned-second", record("owned-second"))
	owned.push("owned-third", record("owned-third"))
	owned.pop()
	order = nil
	errs = owned.releaseEvery(ctx)
	mu.Lock()
	got = strings.Join(order, ",")
	mu.Unlock()
	if got != "owned-second,owned-first" {
		t.Fatalf("a popped step must not be released; expected owned-second,owned-first, got %q", got)
	}
	if len(errs) != 0 {
		t.Fatalf("a popped step must not be released, got %v", errs)
	}
}

// TestComposeConstructsTheApprovedGraph drives the real construction path
// end to end: the configured logger, telemetry system, runtime and health
// service are built from the validated configuration, the health service is
// the runtime's single registered component, the application serves both
// health paths, and a cancellation produces the runtime's clean shutdown.
func TestComposeConstructsTheApprovedGraph(t *testing.T) {
	cfg := developmentConfig(t, map[string]string{
		testEnvTelemetryExportTimeout: testCleanupBudget,
	})
	var logs bytes.Buffer

	app, err := Compose(context.Background(), Settings{Config: cfg, LogWriter: &logs})
	if err != nil {
		t.Fatalf("compose from the validated configuration must succeed: %v", err)
	}
	components := app.Components()
	if len(components) != 1 || components[0] != "health" {
		t.Fatalf("the approved graph registers exactly the health component, got %v", components)
	}
	if app.Logger() == nil {
		t.Fatal("the constructed graph must expose its configured logger")
	}

	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(runCtx) }()

	pollUntil(t, testDeadline, func() bool {
		return healthResponding(cfg.Health().Address, testHealthLivePath, http.StatusOK)
	}, "the health liveness endpoint to answer")
	pollUntil(t, testDeadline, func() bool {
		return healthResponding(cfg.Health().Address, testHealthReadyPath, http.StatusOK)
	}, "the health readiness endpoint to answer")

	cancel()
	select {
	case runErr := <-done:
		if runErr != nil {
			t.Fatalf("a cancelled run must shut down cleanly, got %v", runErr)
		}
	case <-time.After(testDeadline):
		t.Fatal("the run did not end within the deadline after cancellation")
	}

	if !strings.Contains(logs.String(), testEventStartupComplete) {
		t.Fatalf("the configured logger must carry the runtime's startup event, got:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), testEventShutdownBeginning) {
		t.Fatalf("the configured logger must carry the runtime's shutdown event, got:\n%s", logs.String())
	}
	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown of a disabled telemetry system must succeed, got %v", err)
	}
	if portOpen(cfg.Health().Address) {
		t.Fatal("the health listener must be closed after the run ended")
	}
}

// TestComposeSurfacesDuplicateComponentIdentity proves the root does not
// swallow the runtime's identity rules: a duplicate component name fails
// construction, and the health service the root acquired — started by the
// hostile constructor to make the release observable — is actually stopped
// by the failure-path cleanup.
func TestComposeSurfacesDuplicateComponentIdentity(t *testing.T) {
	cfg := developmentConfig(t, nil)
	address := cfg.Health().Address

	b := defaultBuilders()
	occupied := false
	b.newRuntime = func(opts runtime.Options, components ...runtime.Component) (*runtime.Runtime, error) {
		rt, err := runtime.New(opts)
		if err != nil {
			return nil, err
		}
		if err := rt.Attach(fakeComponent{name: "health"}); err != nil {
			return nil, err
		}
		return rt, nil
	}
	b.newHealth = func(addr string) (*runtime.HealthService, error) {
		service, err := runtime.NewHealthService(addr)
		if err != nil {
			return nil, err
		}
		service.Bind(stubProber{})
		if err := service.Start(context.Background()); err != nil {
			return nil, err
		}
		occupied = portOpen(addr)
		return service, nil
	}

	_, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
	if err == nil {
		t.Fatal("a duplicate component identity must fail construction")
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != codeDuplicateComponent {
		t.Fatalf("the duplicate identity must carry %s, got %q (%v)", codeDuplicateComponent, code, err)
	}
	if !occupied {
		t.Fatal("the hostile constructor must have proved the health port open before the failure")
	}
	if portOpen(address) {
		t.Fatal("the failure path must have stopped the acquired health service")
	}
}

// TestComposeReleasesTelemetryWhenRuntimeConstructionFails proves the
// release of the first acquired resource: with telemetry enabled and data
// recorded against a dead collector, a later construction failure is
// reported together with the telemetry flush failure, so the cleanup is
// visible in the returned error rather than assumed.
func TestComposeReleasesTelemetryWhenRuntimeConstructionFails(t *testing.T) {
	cfg := developmentConfig(t, map[string]string{
		testEnvTelemetryEnabled:       testTelemetryOn,
		testEnvTelemetryEndpoint:      deadEndpointURL,
		testEnvTelemetryInsecure:      testTelemetryOn,
		testEnvTelemetryExportTimeout: testCleanupBudget,
	})
	hostile := hostileFault(codeHostileRuntime)

	b := defaultBuilders()
	b.newSystem = func(ctx context.Context, settings observability.Settings) (*observability.System, error) {
		system, err := observability.New(ctx, settings)
		if err != nil {
			return nil, err
		}
		// Record real data so the failure-path shutdown flush must
		// actually attempt an export against the dead collector.
		_, span := system.Tracer(testTraceProbeName).Start(ctx, testTraceProbeSpan)
		span.End()
		return system, nil
	}
	b.newRuntime = func(runtime.Options, ...runtime.Component) (*runtime.Runtime, error) {
		return nil, hostile
	}

	app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
	if app != nil {
		t.Fatal("a failed construction must not hand out an application")
	}
	if err == nil {
		t.Fatal("the runtime construction failure must surface")
	}
	if !errors.Is(err, hostile) {
		t.Fatalf("the construction fault must stay reachable, got %v", err)
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != codeHostileRuntime {
		t.Fatalf("the primary fault must decide the code, got %q (%v)", code, err)
	}
	if joinedCount(err) < 2 {
		t.Fatalf("the telemetry release failure must be joined to the construction fault, got %v", err)
	}
}

// TestComposeSurfacesConstructorFaultsUnchanged proves a failure before any
// resource is acquired reports exactly the constructor's own fault.
func TestComposeSurfacesConstructorFaultsUnchanged(t *testing.T) {
	cfg := developmentConfig(t, nil)
	hostile := hostileFault(codeHostileLogger)

	b := defaultBuilders()
	b.newLogger = func(slog.Level, io.Writer) (*logging.Logger, error) {
		return nil, hostile
	}

	app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
	if app != nil || err == nil {
		t.Fatalf("the logger construction failure must surface with no application, got %v", err)
	}
	if joinedCount(err) != 1 {
		t.Fatalf("nothing was acquired, so no cleanup error may be joined, got %v", err)
	}
	if !errors.Is(err, hostile) {
		t.Fatalf("the constructor fault must be reachable unchanged, got %v", err)
	}
}

// TestComposeRejectsSilentPartialConstruction proves the root fails closed
// when a builder hands out no implementation and no error: a partially
// constructed application is never handed out.
func TestComposeRejectsSilentPartialConstruction(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*builders)
		code   string
	}{
		{
			name: "logger",
			mutate: func(b *builders) {
				b.newLogger = func(slog.Level, io.Writer) (*logging.Logger, error) { return nil, nil }
			},
			code: codeNilLogger,
		},
		{
			name: "telemetry",
			mutate: func(b *builders) {
				b.newSystem = func(context.Context, observability.Settings) (*observability.System, error) {
					return nil, nil
				}
			},
			code: codeNilSystem,
		},
		{
			name: "runtime",
			mutate: func(b *builders) {
				b.newRuntime = func(runtime.Options, ...runtime.Component) (*runtime.Runtime, error) {
					return nil, nil
				}
			},
			code: codeNilRuntime,
		},
		{
			name: "health",
			mutate: func(b *builders) {
				b.newHealth = func(string) (*runtime.HealthService, error) { return nil, nil }
			},
			code: codeNilHealth,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := developmentConfig(t, nil)
			b := defaultBuilders()
			tt.mutate(&b)
			app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
			if app != nil || err == nil {
				t.Fatalf("a silent partial construction must fail, got app=%v err=%v", app, err)
			}
			code, ok := faults.CodeOf(err)
			if !ok || code != tt.code {
				t.Fatalf("silent partial construction must carry %s, got %q (%v)", tt.code, code, err)
			}
			category, _, _ := faults.Classify(err)
			if category != faults.CategoryInternal {
				t.Fatalf("a nil implementation without error is a programming defect, got %q", category)
			}
		})
	}
}

// TestComposeWiresTelemetryToTheConfiguredCollectorSignalPaths proves the
// composition root's telemetry mapping on the real construction path: a
// configuration with a live collector base address builds a system whose
// exports reach exactly the two standard signal paths, and the constructed
// graph registers the health component.
func TestComposeWiresTelemetryToTheConfiguredCollectorSignalPaths(t *testing.T) {
	var requestsMu sync.Mutex
	signalHits := make(map[string]int)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestsMu.Lock()
		signalHits[r.URL.Path]++
		requestsMu.Unlock()
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	cfg := developmentConfig(t, map[string]string{
		testEnvTelemetryEnabled:       testTelemetryOn,
		testEnvTelemetryEndpoint:      collector.URL,
		testEnvTelemetryInsecure:      testTelemetryOn,
		testEnvTelemetryExportTimeout: "5s",
	})

	ctx, cancel := context.WithTimeout(context.Background(), testDeadline)
	defer cancel()
	app, err := Compose(ctx, Settings{Config: cfg, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("compose with an enabled telemetry system must succeed: %v", err)
	}

	_, span := app.system.Tracer(testTraceProbeName).Start(ctx, testTraceProbeSpan)
	span.End()
	counter, err := app.system.Meter(testMetricProbeName).Int64Counter(testMetricProbeCount)
	if err != nil {
		t.Fatalf("probe instrument could not be created: %v", err)
	}
	counter.Add(ctx, 1)
	if err := app.system.ForceFlush(ctx); err != nil {
		t.Fatalf("flush to the live collector must succeed: %v", err)
	}

	components := app.Components()
	if len(components) != 1 || components[0] != "health" {
		t.Fatalf("the constructed graph registers exactly the health component, got %v", components)
	}

	// The hit snapshot is taken under the lock and released before the
	// shutdown below: shutdown performs one final metrics export to this
	// collector, and the handler needs the same mutex to answer it, so
	// holding the lock across Shutdown would deadlock the export against
	// the reader's export deadline.
	requestsMu.Lock()
	hits := make(map[string]int, len(signalHits))
	for path, count := range signalHits {
		hits[path] = count
	}
	requestsMu.Unlock()
	if hits[collectorTracesPath] == 0 {
		t.Fatalf("collector received no trace export at %s; saw %v", collectorTracesPath, hits)
	}
	if hits[collectorMetricsPath] == 0 {
		t.Fatalf("collector received no metric export at %s; saw %v", collectorMetricsPath, hits)
	}
	for path := range hits {
		if path != collectorTracesPath && path != collectorMetricsPath {
			t.Fatalf("collector received an export on %q, outside the two standard signal paths; saw %v",
				path, hits)
		}
	}
	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown after a successful flush must succeed, got %v", err)
	}
}

// TestComposeConstructionPlanIsComplete documents the honest-selection rule
// the stage records: the approved graph is fixed today, so there is no
// adapter selection to guess — every construction step must name the
// approved concrete constructor, and the plan is checked rather than
// assumed. The moment a real selection exists, its unknown values must fail
// construction with a stable fault. The enforcement below this test — the
// plan validation compose runs before any constructor — is what the check
// records; see TestComposeRejectsIncompleteConstructionPlan.
func TestComposeConstructionPlanIsComplete(t *testing.T) {
	b := defaultBuilders()
	if b.newLogger == nil || b.newSystem == nil || b.newRuntime == nil || b.newHealth == nil {
		t.Fatal("the approved construction plan must name every constructor; a missing selection is not a default")
	}
}

// TestComposeRejectsIncompleteConstructionPlan proves the fail-closed
// guarantee the architecture documentation promises: a construction plan
// that names no constructor for one of its steps is rejected with that
// step's stable COMPOSITION-MISSING-* fault before any constructor runs —
// a missing selection fails construction; it never becomes a panic.
func TestComposeRejectsIncompleteConstructionPlan(t *testing.T) {
	tests := []struct {
		name   string
		clear  func(*builders)
		code   string
		detail string
	}{
		{
			name:   "logger",
			clear:  func(b *builders) { b.newLogger = nil },
			code:   codeMissingLogger,
			detail: detailMissingLogger,
		},
		{
			name:   "telemetry",
			clear:  func(b *builders) { b.newSystem = nil },
			code:   codeMissingSystem,
			detail: detailMissingSystem,
		},
		{
			name:   "runtime",
			clear:  func(b *builders) { b.newRuntime = nil },
			code:   codeMissingRuntime,
			detail: detailMissingRuntime,
		},
		{
			name:   "health",
			clear:  func(b *builders) { b.newHealth = nil },
			code:   codeMissingHealth,
			detail: detailMissingHealth,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := developmentConfig(t, nil)
			b := defaultBuilders()
			tt.clear(&b)

			// Every constructor the broken plan still names is
			// wrapped with an invocation counter, so the test
			// proves validation finished before any of them ran.
			var mu sync.Mutex
			invocations := make(map[string]int)
			count := func(step string) {
				mu.Lock()
				invocations[step]++
				mu.Unlock()
			}
			if logger := b.newLogger; logger != nil {
				b.newLogger = func(level slog.Level, w io.Writer) (*logging.Logger, error) {
					count("logger")
					return logger(level, w)
				}
			}
			if system := b.newSystem; system != nil {
				b.newSystem = func(ctx context.Context, s observability.Settings) (*observability.System, error) {
					count("telemetry")
					return system(ctx, s)
				}
			}
			if constructor := b.newRuntime; constructor != nil {
				b.newRuntime = func(opts runtime.Options, components ...runtime.Component) (*runtime.Runtime, error) {
					count("runtime")
					return constructor(opts, components...)
				}
			}
			if health := b.newHealth; health != nil {
				b.newHealth = func(addr string) (*runtime.HealthService, error) {
					count("health")
					return health(addr)
				}
			}

			app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
			if app != nil || err == nil {
				t.Fatalf("an incomplete construction plan must fail with no application, got app=%v err=%v", app, err)
			}
			code, ok := faults.CodeOf(err)
			if !ok || code != tt.code {
				t.Fatalf("a missing constructor must carry %s, got %q (%v)", tt.code, code, err)
			}
			var fault *faults.Fault
			if !errors.As(err, &fault) {
				t.Fatalf("a missing constructor must surface a composition fault, got %T (%v)", err, err)
			}
			if fault.Detail() != tt.detail {
				t.Fatalf("the fault must identify the missing construction step %q, got %q", tt.detail, fault.Detail())
			}
			category, _, classified := faults.Classify(err)
			if !classified || category != faults.CategoryInternal {
				t.Fatalf("a missing constructor is a wiring defect of the plan, got category %q (classified=%t)", category, classified)
			}
			mu.Lock()
			ran := make([]string, 0, len(invocations))
			for step := range invocations {
				ran = append(ran, step)
			}
			mu.Unlock()
			if len(ran) != 0 {
				t.Fatalf("no constructor may run before plan validation finishes; ran: %v", ran)
			}
		})
	}
}

// TestComposeReleasesResourcesReturnedAlongsideErrors proves the ownership
// rule on every construction step: a constructor that hands out an
// implementation together with an error has still transferred that
// implementation to the root, so the failure path releases the handed-over
// resource instead of leaking it, the constructor's error stays the primary
// fault, any release failure is joined to it, and nothing is released
// twice.
func TestComposeReleasesResourcesReturnedAlongsideErrors(t *testing.T) {
	deadCollector := map[string]string{
		testEnvTelemetryEnabled:       testTelemetryOn,
		testEnvTelemetryEndpoint:      deadEndpointURL,
		testEnvTelemetryInsecure:      testTelemetryOn,
		testEnvTelemetryExportTimeout: testCleanupBudget,
	}
	assertPrimaryFault := func(t *testing.T, err error, hostile *faults.Fault, code string) {
		t.Helper()
		if !errors.Is(err, hostile) {
			t.Fatalf("the constructor's error must stay the primary fault, got %v", err)
		}
		got, ok := faults.CodeOf(err)
		if !ok || got != code {
			t.Fatalf("the primary fault must decide the code %s, got %q (%v)", code, got, err)
		}
	}

	t.Run("logger owns nothing its release must undo", func(t *testing.T) {
		cfg := developmentConfig(t, nil)
		hostile := hostileFault(codeHostileLogger)
		b := defaultBuilders()
		constructor := b.newLogger
		b.newLogger = func(level slog.Level, w io.Writer) (*logging.Logger, error) {
			handed, _ := constructor(level, w)
			return handed, hostile
		}

		app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
		if app != nil || err == nil {
			t.Fatalf("a logger handed over with an error must fail construction, got app=%v err=%v", app, err)
		}
		assertPrimaryFault(t, err, hostile, codeHostileLogger)
		if joinedCount(err) != 1 {
			t.Fatalf("the logger's destination belongs to the executable, so no cleanup error may be joined, got %v", err)
		}
	})

	t.Run("telemetry handed over with an error is shut down", func(t *testing.T) {
		cfg := developmentConfig(t, deadCollector)
		hostile := hostileFault(codeHostileSystem)
		b := defaultBuilders()
		constructor := b.newSystem
		b.newSystem = func(ctx context.Context, s observability.Settings) (*observability.System, error) {
			handed, _ := constructor(ctx, s)
			if handed != nil {
				// Real data so the failure-path shutdown must
				// actually attempt an export against the dead
				// collector, making the release observable in
				// the returned error.
				_, span := handed.Tracer(testTraceProbeName).Start(ctx, testTraceProbeSpan)
				span.End()
			}
			return handed, hostile
		}

		app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
		if app != nil || err == nil {
			t.Fatalf("a telemetry system handed over with an error must fail construction, got app=%v err=%v", app, err)
		}
		assertPrimaryFault(t, err, hostile, codeHostileSystem)
		if joinedCount(err) < 2 {
			t.Fatalf("the handed-over telemetry system must be released on the failure path with its flush failure joined to the primary fault, got %v", err)
		}
	})

	t.Run("runtime handed over with an error owns nothing to release", func(t *testing.T) {
		cfg := developmentConfig(t, deadCollector)
		hostile := hostileFault(codeHostileRuntime)
		b := defaultBuilders()
		system := b.newSystem
		b.newSystem = func(ctx context.Context, s observability.Settings) (*observability.System, error) {
			handed, err := system(ctx, s)
			if handed != nil {
				_, span := handed.Tracer(testTraceProbeName).Start(ctx, testTraceProbeSpan)
				span.End()
			}
			return handed, err
		}
		constructor := b.newRuntime
		b.newRuntime = func(opts runtime.Options, components ...runtime.Component) (*runtime.Runtime, error) {
			handed, _ := constructor(opts, components...)
			return handed, hostile
		}

		app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
		if app != nil || err == nil {
			t.Fatalf("a runtime handed over with an error must fail construction, got app=%v err=%v", app, err)
		}
		assertPrimaryFault(t, err, hostile, codeHostileRuntime)
		if joinedCount(err) < 2 {
			t.Fatalf("the earlier-acquired telemetry system must be released, and the bare runtime owns nothing before Run, got %v", err)
		}
	})

	t.Run("health handed over with an error is stopped once", func(t *testing.T) {
		cfg := developmentConfig(t, nil)
		address := cfg.Health().Address
		hostile := hostileFault(codeHostileHealth)
		b := defaultBuilders()
		var handed *runtime.HealthService
		constructor := b.newHealth
		b.newHealth = func(addr string) (*runtime.HealthService, error) {
			service, err := constructor(addr)
			if err != nil {
				return nil, err
			}
			// A started service makes the failure-path release
			// observable: the listener is the acquired resource.
			service.Bind(stubProber{})
			if err := service.Start(context.Background()); err != nil {
				return nil, err
			}
			handed = service
			return service, hostile
		}

		app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
		if app != nil || err == nil {
			t.Fatalf("a health service handed over with an error must fail construction, got app=%v err=%v", app, err)
		}
		assertPrimaryFault(t, err, hostile, codeHostileHealth)
		if portOpen(address) {
			t.Fatal("the handed-over health service must be stopped by the failure path")
		}
		if joinedCount(err) != 1 {
			t.Fatalf("the health release succeeds and telemetry is inert, so no cleanup error may be joined, got %v", err)
		}
		// Nothing is released twice: the failure path's release
		// decided the service's stop result, and a later Stop
		// observes that result instead of draining again.
		if err := handed.Stop(context.Background()); err != nil {
			t.Fatalf("a stop after the failure path must observe the first release's result, got %v", err)
		}
		if portOpen(address) {
			t.Fatal("the listener must stay closed after the repeated stop")
		}
	})
}
