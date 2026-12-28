package composition

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	otelmetric "go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/config"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs"
	jobsMemstore "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/memstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/observability"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/runtime"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler"
	schedMemstore "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/memstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// Test vocabulary: fixed budgets, environment keys, endpoint paths and the
// stable fault codes the tests assert on, declared once as named constants.
// The environment keys are duplicated from the configuration's private
// vocabulary deliberately — these tests drive the real configuration
// loader, which does not expose setting names.
const (
	testDeadline = 10 * time.Second
	// testLoadedDeadline is the budget of the one end-to-end test that
	// starts the whole enabled graph on a real database: on a loaded
	// two-core runner its migrations and first firing take longer than
	// testDeadline, and every poll returns the moment its condition holds.
	testLoadedDeadline = 45 * time.Second
	testPollStep       = 25 * time.Millisecond
	testRequestLimit   = 2 * time.Second
	testCleanupBudget  = "2s"

	testEnvEnvironment            = "WAXPREP_ENV"
	testEnvironmentDevelopment    = "development"
	testEnvHealthAddress          = "WAXPREP_HEALTH_ADDRESS"
	testEnvLifecycleSweep         = "WAXPREP_LIFECYCLE_SWEEP_INTERVAL"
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

	// Hostile constructor fault codes of the background path, synthetic but
	// stable, one per new construction step.
	codeHostileVault      = "TEST-VAULT-BUILD"
	codeHostilePool       = "TEST-PERSISTENCE-BUILD"
	codeHostileJobsStore  = "TEST-JOBS-STORE-BUILD"
	codeHostileSchedStore = "TEST-SCHEDULER-STORE-BUILD"
	codeHostileJobs       = "TEST-JOBS-BUILD"
	codeHostileScheduler  = "TEST-SCHEDULER-BUILD"
	codeHostileObjectStr  = "TEST-OBJECTSTORE-BUILD"

	// Stable runtime fault codes the composition path must surface.
	codeDuplicateComponent = "RUNTIME-DUPLICATE-COMPONENT"

	// Stable fault codes of the packages the background path surfaces.
	codeVaultClosed       = "SECRET-VAULT-CLOSED"
	codeSecretUnavailable = "SECRET-UNAVAILABLE"
	codePoolStartState    = "PERSIST-START-STATE"
	codeDuplicateKind     = "JOBS-DUPLICATE-KIND"
	codeTurnMalformed     = "SCHED-PAYLOAD-MALFORMED"

	// Background-path environment keys and fixtures. The connection URL the
	// vault double serves is never connected to: no compose test starts a
	// component, so the placeholder only has to parse as a requirement.
	testEnvBackgroundEnabled   = "WAXPREP_BACKGROUND_ENABLED"
	testBackgroundOn           = "true"
	testEnvironmentProduction  = "production"
	testEnvProvenanceAccess    = "WAXPREP_PROVENANCE_ACCESS_FILE"
	testAccessFile             = "testdata/composition-test-access.json"
	testAccessContent          = `{"allow": []}`
	testSecretDatabaseURL      = "WAXPREP_SECRET_DATABASE_URL"
	testSecretIdentityKEK      = "WAXPREP_SECRET_IDENTITY_KEK"
	testSecretIdentityPepper   = "WAXPREP_SECRET_IDENTITY_INDEX_PEPPER"
	testIdentityKeyMaterial    = "comp-test-kek-xxxxxxxxxxxxxxxxxx"
	testIdentityPepperMaterial = "comp-test-pepper-xxxxxxxxxxxxxxx"

	// The storage section's keys and fixtures, Stage 08: the enabled path
	// selects the memory provider — development's legitimate shape — and the
	// vault double serves the objectstore's two requirements. The KEK
	// fixture is exactly the 32 bytes the envelope key set requires, and the
	// credential fixture is the driver's fixed two-line form, even though
	// the memory provider never reads it: the vault resolves what the
	// composition asks for, not what the provider will use.
	testEnvStorageProvider             = "WAXPREP_STORAGE_PROVIDER"
	testStorageProviderMemory          = "memory"
	testStorageProviderFilesystem      = "filesystem"
	testEnvStorageFilesystemRoot       = "WAXPREP_STORAGE_FILESYSTEM_ROOT"
	testStorageFilesystemRoot          = "/var/tmp/waxprep-composition-objects"
	testSecretObjectstoreCredentials   = "WAXPREP_SECRET_OBJECT_STORAGE_CREDENTIALS"
	testSecretObjectstoreKEK           = "WAXPREP_SECRET_OBJECTSTORE_KEK"
	testObjectstoreCredentialsMaterial = "comp-test-access\ncomp-test-secret"
	testObjectstoreKEKMaterial         = "comp-test-objectstore-kek-xxxxxx"
	testDatabaseURLUnused              = "postgres://composition-test-unused@127.0.0.1:1/unused?sslmode=disable"
	testOwnerFixture                   = "composition-owner-fixture"
	testMeterScope                     = "waxprep-composition-test"

	// Seeded-schedule vocabulary: the zone the seeded grammar runs in,
	// the technical owner and the opaque instruction's seed text.
	seedZone        = "UTC"
	seedOwner       = "composition-seed-owner"
	seedInstruction = "composition-seed-instruction"

	// Full-path integration vocabulary: the test database URL's
	// environment variable and its local default, the seeded rows'
	// owner and instruction sentinel, and the tightened background
	// cadences the run fits inside the test budget with.
	envTestDatabaseURL     = "WAXPREP_TEST_DATABASE_URL"
	defaultTestDatabaseURL = "postgres://waxprep@127.0.0.1:5432/postgres?sslmode=disable"
	integrationOwner       = "composition-integration-owner"
	integrationInstruction = "composition-integration-instruction-sentinel"
	testEnvBackgroundPoll  = "WAXPREP_BACKGROUND_POLL"
	testEnvBgMaintenance   = "WAXPREP_BACKGROUND_MAINTENANCE_INTERVAL"
	testEnvStartupTimeout  = "WAXPREP_STARTUP_TIMEOUT"
	testEnvDrainTimeout    = "WAXPREP_DRAIN_TIMEOUT"
	testEnvStopTimeout     = "WAXPREP_STOP_TIMEOUT"

	// Constructor invocation order labels, one per construction step.
	stepLogger         = "logger"
	stepTelemetry      = "telemetry"
	stepRuntime        = "runtime"
	stepHealth         = "health"
	stepVault          = "vault"
	stepPersistence    = "persistence"
	stepSchedulerStore = "scheduler-store"
	stepIdentity       = "identity"
	stepObjectStore    = "objectstore"
	stepJobsStore      = "jobs-store"
	stepJobs           = "jobs"
	stepScheduler      = "scheduler"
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
		name       string
		background bool
		base       func(*testing.T) builders
		mutate     func(*builders)
		code       string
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
		// The background rows drive the enabled construction path up to the
		// mutated step: the vault resolves through the fixed test environment
		// and every step before the mutated one stays the production one, so
		// each row proves the root fails closed exactly where its own step
		// handed out no implementation.
		{
			name:       "vault",
			background: true,
			base:       backgroundBuilders,
			mutate: func(b *builders) {
				b.newVault = func(context.Context, secrets.Source, secrets.Policy, ...secrets.Requirement) (*secrets.Vault, error) {
					return nil, nil
				}
			},
			code: codeNilVault,
		},
		{
			name:       "persistence",
			background: true,
			base:       backgroundBuilders,
			mutate: func(b *builders) {
				b.newPersistence = func(persistence.Settings, *secrets.Scope, *logging.Logger, []persistence.Migration) (*persistence.Pool, error) {
					return nil, nil
				}
			},
			code: codeNilPersistence,
		},
		{
			name:       "identity",
			background: true,
			base:       backgroundBuilders,
			mutate: func(b *builders) {
				b.newIdentity = func(identity.Settings, *secrets.Scope, *logging.Logger, *persistence.Pool, identity.PrincipalID) (*identity.Service, error) {
					return nil, nil
				}
			},
			code: codeNilIdentity,
		},
		{
			name:       "objectstore",
			background: true,
			base:       backgroundBuilders,
			mutate: func(b *builders) {
				b.newObjectStore = func(objectstore.Settings, *secrets.Scope, *logging.Logger, *persistence.Pool, objectstore.Decider, otelmetric.Meter, func() time.Time) (*objectstore.Service, error) {
					return nil, nil
				}
			},
			code: codeNilObjectStore,
		},
		{
			name:       "data lifecycle",
			background: true,
			base:       backgroundBuilders,
			mutate: func(b *builders) {
				b.newDataLifecycle = func(datalifecycle.Settings, *logging.Logger, *persistence.Pool, datalifecycle.Store, datalifecycle.Decider, *objectstore.Service, otelmetric.Meter, func() time.Time) (*datalifecycle.Service, error) {
					return nil, nil
				}
			},
			code: codeNilDataLifecycle,
		},
		{
			name:       "scheduler store",
			background: true,
			base:       backgroundBuilders,
			mutate: func(b *builders) {
				b.newSchedulerStore = func(*persistence.Pool, *provenance.Access, persistence.Stamp) (scheduler.Store, error) {
					return nil, nil
				}
			},
			code: codeNilScheduler,
		},
		{
			name:       "jobs store",
			background: true,
			base:       backgroundBuilders,
			mutate: func(b *builders) {
				b.newJobsStore = func(*persistence.Pool) (jobs.Store, error) { return nil, nil }
			},
			code: codeNilJobsStore,
		},
		{
			name:       "jobs",
			background: true,
			base:       backgroundBuilders,
			mutate: func(b *builders) {
				b.newJobs = func(jobs.Settings, jobs.Store, *jobs.Registry, *logging.Logger, otelmetric.Meter, ...jobs.Option) (*jobs.Engine, error) {
					return nil, nil
				}
			},
			code: codeNilJobs,
		},
		{
			name:       "scheduler",
			background: true,
			base:       backgroundBuilders,
			mutate: func(b *builders) {
				b.newScheduler = func(scheduler.Settings, scheduler.Store, scheduler.Dispatcher, *logging.Logger, otelmetric.Meter, ...scheduler.Option) (*scheduler.Service, error) {
					return nil, nil
				}
			},
			code: codeNilService,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := developmentConfig(t, nil)
			if tt.background {
				cfg = backgroundConfig(t)
			}
			b := defaultBuilders()
			if tt.base != nil {
				b = tt.base(t)
			}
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
	if b.newVault == nil || b.newPersistence == nil || b.newSchedulerStore == nil ||
		b.newJobsStore == nil || b.newJobs == nil || b.newScheduler == nil {
		t.Fatal("the approved construction plan must name every background constructor; the plan is checked even when the background block is skipped")
	}
	if b.newObjectStore == nil {
		t.Fatal("the approved construction plan must name the objectstore constructor; the plan is checked even when the background block is skipped")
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
		{
			name:   "vault",
			clear:  func(b *builders) { b.newVault = nil },
			code:   codeMissingVault,
			detail: detailMissingVault,
		},
		{
			name:   "persistence",
			clear:  func(b *builders) { b.newPersistence = nil },
			code:   codeMissingPool,
			detail: detailMissingPool,
		},
		{
			name:   "scheduler store",
			clear:  func(b *builders) { b.newSchedulerStore = nil },
			code:   codeMissingSchedStr,
			detail: detailMissingSchedStr,
		},
		{
			name:   "identity",
			clear:  func(b *builders) { b.newIdentity = nil },
			code:   codeMissingIdentity,
			detail: detailNilPart,
		},
		{
			name:   "objectstore",
			clear:  func(b *builders) { b.newObjectStore = nil },
			code:   codeMissingObjectStr,
			detail: detailNilPart,
		},
		{
			name:   "data lifecycle",
			clear:  func(b *builders) { b.newDataLifecycle = nil },
			code:   codeMissingDataLifecycle,
			detail: detailNilPart,
		},
		{
			name:   "jobs store",
			clear:  func(b *builders) { b.newJobsStore = nil },
			code:   codeMissingJobsStr,
			detail: detailMissingJobsStr,
		},
		{
			name:   "jobs",
			clear:  func(b *builders) { b.newJobs = nil },
			code:   codeMissingJobs,
			detail: detailMissingJobs,
		},
		{
			name:   "scheduler",
			clear:  func(b *builders) { b.newScheduler = nil },
			code:   codeMissingService,
			detail: detailMissingService,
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
			if vault := b.newVault; vault != nil {
				b.newVault = func(ctx context.Context, src secrets.Source, policy secrets.Policy, reqs ...secrets.Requirement) (*secrets.Vault, error) {
					count("vault")
					return vault(ctx, src, policy, reqs...)
				}
			}
			if pool := b.newPersistence; pool != nil {
				b.newPersistence = func(s persistence.Settings, scope *secrets.Scope, logger *logging.Logger, migrations []persistence.Migration) (*persistence.Pool, error) {
					count("persistence")
					return pool(s, scope, logger, migrations)
				}
			}
			if store := b.newSchedulerStore; store != nil {
				b.newSchedulerStore = func(pool *persistence.Pool, access *provenance.Access, stamp persistence.Stamp) (scheduler.Store, error) {
					count("scheduler-store")
					return store(pool, access, stamp)
				}
			}
			if store := b.newJobsStore; store != nil {
				b.newJobsStore = func(pool *persistence.Pool) (jobs.Store, error) {
					count("jobs-store")
					return store(pool)
				}
			}
			if constructor := b.newObjectStore; constructor != nil {
				b.newObjectStore = func(s objectstore.Settings, scope *secrets.Scope, logger *logging.Logger, pool *persistence.Pool, decider objectstore.Decider, meter otelmetric.Meter, now func() time.Time) (*objectstore.Service, error) {
					count("objectstore")
					return constructor(s, scope, logger, pool, decider, meter, now)
				}
			}
			if engine := b.newJobs; engine != nil {
				b.newJobs = func(s jobs.Settings, store jobs.Store, registry *jobs.Registry, logger *logging.Logger, meter otelmetric.Meter, opts ...jobs.Option) (*jobs.Engine, error) {
					count("jobs")
					return engine(s, store, registry, logger, meter, opts...)
				}
			}
			if service := b.newScheduler; service != nil {
				b.newScheduler = func(s scheduler.Settings, store scheduler.Store, dispatcher scheduler.Dispatcher, logger *logging.Logger, meter otelmetric.Meter, opts ...scheduler.Option) (*scheduler.Service, error) {
					count("scheduler")
					return service(s, store, dispatcher, logger, meter, opts...)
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

	// The background steps of the same rule, each through the
	// production constructor with a hostile error attached, so every
	// handed-over resource is released exactly once.

	t.Run("vault handed over with an error is closed once", func(t *testing.T) {
		cfg := backgroundConfig(t)
		hostile := hostileFault(codeHostileVault)
		b := backgroundBuilders(t)
		constructor := b.newVault
		var handed *secrets.Vault
		b.newVault = func(ctx context.Context, src secrets.Source, policy secrets.Policy, reqs ...secrets.Requirement) (*secrets.Vault, error) {
			vault, _ := constructor(ctx, src, policy, reqs...)
			handed = vault
			return vault, hostile
		}

		app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
		if app != nil || err == nil {
			t.Fatalf("a vault handed over with an error must fail construction, got app=%v err=%v", app, err)
		}
		assertPrimaryFault(t, err, hostile, codeHostileVault)
		if joinedCount(err) != 1 {
			t.Fatalf("the vault release succeeds and telemetry is inert, so no cleanup error may be joined, got %v", err)
		}
		if handed == nil {
			t.Fatal("the hostile constructor must have handed over a real vault")
		}
		// Closed exactly once: a later scope claim observes the closed
		// vault, and the idempotent Close keeps observing the first
		// release's result.
		_, scopeErr := handed.For(persistence.Consumer)
		if scopeErr == nil {
			t.Fatal("the handed-over vault must be closed by the failure path")
		} else {
			assertFaultCode(t, scopeErr, codeVaultClosed)
		}
		if err := handed.Close(); err != nil {
			t.Fatalf("a repeated close must observe the first release's result, got %v", err)
		}
	})

	t.Run("pool handed over with an error is stopped once", func(t *testing.T) {
		cfg := backgroundConfig(t)
		hostile := hostileFault(codeHostilePool)
		b := backgroundBuilders(t)
		constructor := b.newPersistence
		var handed *persistence.Pool
		b.newPersistence = func(s persistence.Settings, scope *secrets.Scope, logger *logging.Logger, migrations []persistence.Migration) (*persistence.Pool, error) {
			pool, _ := constructor(s, scope, logger, migrations)
			handed = pool
			return pool, hostile
		}

		app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
		if app != nil || err == nil {
			t.Fatalf("a pool handed over with an error must fail construction, got app=%v err=%v", app, err)
		}
		assertPrimaryFault(t, err, hostile, codeHostilePool)
		if joinedCount(err) != 1 {
			t.Fatalf("the vault and telemetry releases succeed, so no cleanup error may be joined, got %v", err)
		}
		if handed == nil {
			t.Fatal("the hostile constructor must have handed over a real pool")
		}
		// Stopped exactly once: a later Start observes the stopped
		// state instead of acquiring connections.
		if err := handed.Start(context.Background()); err == nil {
			t.Fatal("the handed-over pool must have been stopped by the failure path")
		} else {
			assertFaultCode(t, err, codePoolStartState)
		}
	})

	t.Run("identity handed over with an error is stopped once", func(t *testing.T) {
		cfg := backgroundConfig(t)
		hostile := hostileFault(codeNilIdentity)
		b := backgroundBuilders(t)
		constructor := b.newIdentity
		b.newIdentity = func(s identity.Settings, scope *secrets.Scope, logger *logging.Logger, pool *persistence.Pool, principal identity.PrincipalID) (*identity.Service, error) {
			service, _ := constructor(s, scope, logger, pool, principal)
			return service, hostile
		}

		app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
		if app != nil || err == nil {
			t.Fatalf("an identity service handed over with an error must fail construction, got app=%v err=%v", app, err)
		}
		assertPrimaryFault(t, err, hostile, codeNilIdentity)
	})

	t.Run("objectstore handed over with an error is stopped once", func(t *testing.T) {
		cfg := backgroundConfig(t)
		hostile := hostileFault(codeHostileObjectStr)
		b := backgroundBuilders(t)
		constructor := b.newObjectStore
		b.newObjectStore = func(s objectstore.Settings, scope *secrets.Scope, logger *logging.Logger, pool *persistence.Pool, decider objectstore.Decider, meter otelmetric.Meter, now func() time.Time) (*objectstore.Service, error) {
			service, _ := constructor(s, scope, logger, pool, decider, meter, now)
			return service, hostile
		}

		app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
		if app != nil || err == nil {
			t.Fatalf("an objectstore service handed over with an error must fail construction, got app=%v err=%v", app, err)
		}
		assertPrimaryFault(t, err, hostile, codeHostileObjectStr)
		if joinedCount(err) != 1 {
			t.Fatalf("the objectstore, vault and telemetry releases succeed, so no cleanup error may be joined, got %v", err)
		}
	})

	t.Run("data lifecycle fault surfaces unchanged", func(t *testing.T) {
		b := backgroundBuilders(t)
		hostile := hostileFault("COMPOSITION-HOSTILE-DATALIFECYCLE")
		b.newDataLifecycle = func(datalifecycle.Settings, *logging.Logger, *persistence.Pool, datalifecycle.Store, datalifecycle.Decider, *objectstore.Service, otelmetric.Meter, func() time.Time) (*datalifecycle.Service, error) {
			return nil, hostile
		}
		app, err := compose(context.Background(), Settings{Config: backgroundConfig(t), LogWriter: io.Discard}, b)
		if app != nil || !errors.Is(err, hostile) {
			t.Fatalf("the data lifecycle fault must surface unchanged, got app=%v err=%v", app, err)
		}
	})

	t.Run("schedule store handed over with an error owns nothing to release", func(t *testing.T) {
		cfg := backgroundConfig(t)
		hostile := hostileFault(codeHostileSchedStore)
		b := backgroundBuilders(t)
		constructor := b.newSchedulerStore
		b.newSchedulerStore = func(pool *persistence.Pool, access *provenance.Access, stamp persistence.Stamp) (scheduler.Store, error) {
			store, _ := constructor(pool, access, stamp)
			return store, hostile
		}

		app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
		if app != nil || err == nil {
			t.Fatalf("a schedule store handed over with an error must fail construction, got app=%v err=%v", app, err)
		}
		assertPrimaryFault(t, err, hostile, codeHostileSchedStore)
		if joinedCount(err) != 1 {
			t.Fatalf("stores hold no goroutines and the earlier releases succeed, so no cleanup error may be joined, got %v", err)
		}
	})

	t.Run("job store handed over with an error owns nothing to release", func(t *testing.T) {
		cfg := backgroundConfig(t)
		hostile := hostileFault(codeHostileJobsStore)
		b := backgroundBuilders(t)
		constructor := b.newJobsStore
		b.newJobsStore = func(pool *persistence.Pool) (jobs.Store, error) {
			store, _ := constructor(pool)
			return store, hostile
		}

		app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
		if app != nil || err == nil {
			t.Fatalf("a job store handed over with an error must fail construction, got app=%v err=%v", app, err)
		}
		assertPrimaryFault(t, err, hostile, codeHostileJobsStore)
		if joinedCount(err) != 1 {
			t.Fatalf("stores hold no goroutines and the earlier releases succeed, so no cleanup error may be joined, got %v", err)
		}
	})

	t.Run("engine handed over with an error is stopped once", func(t *testing.T) {
		cfg := backgroundConfig(t)
		hostile := hostileFault(codeHostileJobs)
		b := backgroundBuilders(t)
		constructor := b.newJobs
		b.newJobs = func(s jobs.Settings, store jobs.Store, registry *jobs.Registry, logger *logging.Logger, meter otelmetric.Meter, opts ...jobs.Option) (*jobs.Engine, error) {
			engine, _ := constructor(s, store, registry, logger, meter, opts...)
			return engine, hostile
		}

		app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
		if app != nil || err == nil {
			t.Fatalf("an engine handed over with an error must fail construction, got app=%v err=%v", app, err)
		}
		assertPrimaryFault(t, err, hostile, codeHostileJobs)
		if joinedCount(err) != 1 {
			t.Fatalf("the engine, vault and telemetry releases succeed, so no cleanup error may be joined, got %v", err)
		}
	})

	t.Run("scheduler handed over with an error is stopped once", func(t *testing.T) {
		cfg := backgroundConfig(t)
		hostile := hostileFault(codeHostileScheduler)
		b := backgroundBuilders(t)
		constructor := b.newScheduler
		b.newScheduler = func(s scheduler.Settings, store scheduler.Store, dispatcher scheduler.Dispatcher, logger *logging.Logger, meter otelmetric.Meter, opts ...scheduler.Option) (*scheduler.Service, error) {
			service, _ := constructor(s, store, dispatcher, logger, meter, opts...)
			return service, hostile
		}

		app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
		if app != nil || err == nil {
			t.Fatalf("a scheduler handed over with an error must fail construction, got app=%v err=%v", app, err)
		}
		assertPrimaryFault(t, err, hostile, codeHostileScheduler)
		if joinedCount(err) != 1 {
			t.Fatalf("the scheduler, engine, vault and telemetry releases succeed, so no cleanup error may be joined, got %v", err)
		}
	})
}

// backgroundConfig loads the validated development configuration with the
// background subsystem enabled and the governed reveal list provisioned at a
// throwaway relative path. Composition loads the access file through the
// configuration's relative-path contract, the test binary's working
// directory is the package directory, and the repository's own list lives
// above it where no parent traversal may point — so the enabled-path tests
// provision their own empty list. The file lives under testdata, the one
// directory below the working tree the asset scan excludes, so a file a
// running test leaves behind never reads as an unregistered asset to the
// assurance self-test running in the same go test invocation.
func backgroundConfig(t *testing.T) *config.Config {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(testAccessFile), 0o755); err != nil {
		t.Fatalf("preparing the throwaway reveal allow list directory failed: %v", err)
	}
	if err := os.WriteFile(testAccessFile, []byte(testAccessContent), 0o600); err != nil {
		t.Fatalf("writing the throwaway reveal allow list failed: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(testAccessFile) })
	return developmentConfig(t, map[string]string{
		testEnvBackgroundEnabled: testBackgroundOn,
		testEnvProvenanceAccess:  testAccessFile,
		testEnvStorageProvider:   testStorageProviderMemory,
	})
}

// backgroundBuilders fixes the one enabled-path input the tests cannot draw
// from the test process: the vault resolves through this fixed environment
// instead of the real one, so no test depends on process credentials and
// none mutates the process environment. Every other constructor stays the
// production one — the real pool, the real stores, the real registry, the
// real engine, the real scheduler — so the enabled-path tests exercise the
// production construction, not a parallel one.
func backgroundBuilders(t *testing.T) builders {
	t.Helper()
	b := defaultBuilders()
	b.newVault = func(ctx context.Context, src secrets.Source, policy secrets.Policy, reqs ...secrets.Requirement) (*secrets.Vault, error) {
		environ := func() []string {
			return []string{testSecretDatabaseURL + "=" + testDatabaseURLUnused,
				testSecretIdentityKEK + "=" + testIdentityKeyMaterial,
				testSecretIdentityPepper + "=" + testIdentityPepperMaterial,
				testSecretObjectstoreCredentials + "=" + testObjectstoreCredentialsMaterial,
				testSecretObjectstoreKEK + "=" + testObjectstoreKEKMaterial}
		}
		return secrets.Resolve(ctx, secrets.NewEnvSource(environ), policy, reqs...)
	}
	return b
}

// orderRecorder records the sequence of constructor invocations across the
// whole plan, so the enabled-graph test can assert the construction order
// itself, not just the outcome.
type orderRecorder struct {
	mu    sync.Mutex
	order []string
}

// record appends one construction step to the recorded order.
func (r *orderRecorder) record(step string) {
	r.mu.Lock()
	r.order = append(r.order, step)
	r.mu.Unlock()
}

// steps returns the recorded order under one lock.
func (r *orderRecorder) steps() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.order...)
}

// wrap wraps every constructor the plan names with the recorder, delegating
// to the wrapped constructor, so a later steps() call reads the true
// construction sequence. Constructors the broken plan leaves unset stay
// unset: the recorder must never invent a step.
func (r *orderRecorder) wrap(b builders) builders {
	if constructor := b.newLogger; constructor != nil {
		b.newLogger = func(level slog.Level, w io.Writer) (*logging.Logger, error) {
			r.record(stepLogger)
			return constructor(level, w)
		}
	}
	if constructor := b.newSystem; constructor != nil {
		b.newSystem = func(ctx context.Context, settings observability.Settings) (*observability.System, error) {
			r.record(stepTelemetry)
			return constructor(ctx, settings)
		}
	}
	if constructor := b.newRuntime; constructor != nil {
		b.newRuntime = func(opts runtime.Options, components ...runtime.Component) (*runtime.Runtime, error) {
			r.record(stepRuntime)
			return constructor(opts, components...)
		}
	}
	if constructor := b.newHealth; constructor != nil {
		b.newHealth = func(addr string) (*runtime.HealthService, error) {
			r.record(stepHealth)
			return constructor(addr)
		}
	}
	if constructor := b.newVault; constructor != nil {
		b.newVault = func(ctx context.Context, src secrets.Source, policy secrets.Policy, reqs ...secrets.Requirement) (*secrets.Vault, error) {
			r.record(stepVault)
			return constructor(ctx, src, policy, reqs...)
		}
	}
	if constructor := b.newPersistence; constructor != nil {
		b.newPersistence = func(s persistence.Settings, scope *secrets.Scope, logger *logging.Logger, migrations []persistence.Migration) (*persistence.Pool, error) {
			r.record(stepPersistence)
			return constructor(s, scope, logger, migrations)
		}
	}
	if constructor := b.newSchedulerStore; constructor != nil {
		b.newSchedulerStore = func(pool *persistence.Pool, access *provenance.Access, stamp persistence.Stamp) (scheduler.Store, error) {
			r.record(stepSchedulerStore)
			return constructor(pool, access, stamp)
		}
	}
	if constructor := b.newIdentity; constructor != nil {
		b.newIdentity = func(s identity.Settings, scope *secrets.Scope, logger *logging.Logger, pool *persistence.Pool, principal identity.PrincipalID) (*identity.Service, error) {
			r.record(stepIdentity)
			return constructor(s, scope, logger, pool, principal)
		}
	}
	if constructor := b.newObjectStore; constructor != nil {
		b.newObjectStore = func(s objectstore.Settings, scope *secrets.Scope, logger *logging.Logger, pool *persistence.Pool, decider objectstore.Decider, meter otelmetric.Meter, now func() time.Time) (*objectstore.Service, error) {
			r.record(stepObjectStore)
			return constructor(s, scope, logger, pool, decider, meter, now)
		}
	}
	if constructor := b.newJobsStore; constructor != nil {
		b.newJobsStore = func(pool *persistence.Pool) (jobs.Store, error) {
			r.record(stepJobsStore)
			return constructor(pool)
		}
	}
	if constructor := b.newJobs; constructor != nil {
		b.newJobs = func(s jobs.Settings, store jobs.Store, registry *jobs.Registry, logger *logging.Logger, meter otelmetric.Meter, opts ...jobs.Option) (*jobs.Engine, error) {
			r.record(stepJobs)
			return constructor(s, store, registry, logger, meter, opts...)
		}
	}
	if constructor := b.newScheduler; constructor != nil {
		b.newScheduler = func(s scheduler.Settings, store scheduler.Store, dispatcher scheduler.Dispatcher, logger *logging.Logger, meter otelmetric.Meter, opts ...scheduler.Option) (*scheduler.Service, error) {
			r.record(stepScheduler)
			return constructor(s, store, dispatcher, logger, meter, opts...)
		}
	}
	return b
}

// TestComposeKeepsTheStage04GraphWhenBackgroundIsDisabled proves the
// disabled path constructs exactly the Stage 04 graph and nothing more: the
// recorded plan shows no vault, pool, store, engine or scheduler
// invocation, the component list stays the health service alone, and no
// vault exists for Shutdown to wipe — while the plan-completeness and
// missing-builder tests still cover every builder on this same path.
func TestComposeKeepsTheStage04GraphWhenBackgroundIsDisabled(t *testing.T) {
	cfg := developmentConfig(t, nil)
	recorder := &orderRecorder{}
	b := recorder.wrap(defaultBuilders())

	app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
	if err != nil {
		t.Fatalf("compose with a disabled background section must succeed: %v", err)
	}
	if got := app.Components(); !slices.Equal(got, []string{"health"}) {
		t.Fatalf("a disabled background section must register exactly the health component, got %v", got)
	}
	if app.vault != nil {
		t.Fatal("a disabled background section must not resolve a credential vault")
	}
	if got := recorder.steps(); !slices.Equal(got, []string{stepLogger, stepTelemetry, stepRuntime, stepHealth}) {
		t.Fatalf("a disabled background section must construct nothing beyond the Stage 04 graph; ran: %v", got)
	}
	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown of the disabled graph must succeed, got %v", err)
	}
	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatalf("a second shutdown must return the first result, got %v", err)
	}
}

// TestComposeBuildsTheBackgroundGraphInConstructionOrder proves the enabled
// path constructs the whole background subsystem through the production
// constructors, in the approved construction order — vault, pool, identity,
// objectstore, schedule store, job store, registry, engine, adapter,
// scheduler — the sequence the attach calls sit inside, so the runtime
// receives the components in Start order: health, persistence, identity,
// objectstore, jobs, scheduler. Only the vault resolves through the fixed
// test environment; the pool, the identity service, the objectstore, both
// stores, the registry with its two kinds, the engine, the adapter and the
// scheduler are the production constructions, none of them started. The
// end-to-end proof of the Start order and the reverse drain is the
// PostgreSQL full-path test.
func TestComposeBuildsTheBackgroundGraphInConstructionOrder(t *testing.T) {
	cfg := backgroundConfig(t)
	recorder := &orderRecorder{}
	b := recorder.wrap(backgroundBuilders(t))

	app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
	if err != nil {
		t.Fatalf("compose with the background subsystem enabled must succeed: %v", err)
	}
	want := []string{
		stepLogger, stepTelemetry, stepRuntime, stepHealth,
		stepVault, stepPersistence, stepIdentity, stepObjectStore, stepSchedulerStore, stepJobsStore, stepJobs, stepScheduler,
	}
	if got := recorder.steps(); !slices.Equal(got, want) {
		t.Fatalf("the enabled construction order = %v, want %v", got, want)
	}
	// Components is the runtime's audit view and returns the registered
	// names sorted; the registration sequence itself is carried by the
	// construction order above and proven end to end — Start order and
	// reverse drain — by the PostgreSQL run in the full-path test below.
	if got := app.Components(); !slices.Equal(got, []string{"datalifecycle", "health", "identity", "jobs", "objectstore", "persistence", "scheduler"}) {
		t.Fatalf("the enabled graph must register exactly health, identity, objectstore, datalifecycle, jobs, persistence and scheduler, got %v", got)
	}
	if app.vault == nil {
		t.Fatal("the enabled graph must own the resolved vault so Shutdown can wipe it")
	}

	// Shutdown wipes the vault the app owns, exactly once: a later scope
	// claim observes the closed vault.
	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown of the enabled graph must succeed, got %v", err)
	}
	if _, err := app.vault.For(persistence.Consumer); err == nil {
		t.Fatal("the vault must be closed after Shutdown")
	} else {
		code, ok := faults.CodeOf(err)
		if !ok || code != codeVaultClosed {
			t.Fatalf("a scope claim after Shutdown must observe the closed vault, got %q (%v)", code, err)
		}
	}
}

// syncedBuffer is a log destination safe to read while the application's
// goroutines still write: the full-path test polls the log during the run.
type syncedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write records one log line under the lock.
func (s *syncedBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

// String returns the captured log so far under the same lock.
func (s *syncedBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// TestComposeRunsTheEnabledGraphAgainstPostgreSQL proves the enabled graph
// end to end on a real database: the pool migrates both schemas, the engine
// and the scheduler start on the real stores in Start order, a due schedule
// seeded directly in SQL fires through the dispatch adapter into the turn
// handler, the housekeeping kind completes, a cancelled run drains in
// reverse without a fault, and the seeded instruction never reaches the
// log. The background cadences are tightened so the whole cycle fits
// inside the test budget; every other input is production.
func TestComposeRunsTheEnabledGraphAgainstPostgreSQL(t *testing.T) {
	dsn := createCompositionTestDatabase(t)

	// The throwaway reveal allow list admits exactly the schedule
	// store; without its identity no schedule could be created at all.
	accessContent := `{"allow": ["github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/pgstore"]}`
	// The throwaway allow list lives under testdata, the one directory below
	// the working tree the asset scan excludes, so the file a running test
	// leaves behind never reads as an unregistered asset to the assurance
	// self-test running in the same go test invocation.
	if err := os.MkdirAll(filepath.Dir(testAccessFile), 0o755); err != nil {
		t.Fatalf("preparing the throwaway reveal allow list directory failed: %v", err)
	}
	if err := os.WriteFile(testAccessFile, []byte(accessContent), 0o600); err != nil {
		t.Fatalf("writing the throwaway reveal allow list failed: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(testAccessFile) })

	cfg := developmentConfig(t, map[string]string{
		testEnvBackgroundEnabled: testBackgroundOn,
		testEnvProvenanceAccess:  testAccessFile,
		testEnvStorageProvider:   testStorageProviderMemory,
		testEnvBackgroundPoll:    "200ms",
		testEnvBgMaintenance:     "2s",
		testEnvLifecycleSweep:    "1m",
		testEnvStartupTimeout:    "40s",
		testEnvDrainTimeout:      "3s",
		testEnvStopTimeout:       "3s",
	})
	b := defaultBuilders()
	b.newVault = func(ctx context.Context, src secrets.Source, policy secrets.Policy, reqs ...secrets.Requirement) (*secrets.Vault, error) {
		environ := func() []string {
			return []string{testSecretDatabaseURL + "=" + dsn,
				testSecretIdentityKEK + "=" + testIdentityKeyMaterial,
				testSecretIdentityPepper + "=" + testIdentityPepperMaterial,
				testSecretObjectstoreCredentials + "=" + testObjectstoreCredentialsMaterial,
				testSecretObjectstoreKEK + "=" + testObjectstoreKEKMaterial}
		}
		return secrets.Resolve(ctx, secrets.NewEnvSource(environ), policy, reqs...)
	}

	var logs syncedBuffer
	app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: &logs}, b)
	if err != nil {
		t.Fatalf("compose of the enabled graph against the test database must succeed: %v", err)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(runCtx) }()

	// The pool applies both schemas when it starts; the seeded row can
	// only land after they exist, so the first poll waits for the
	// schedule table and the firing loop's own cadence picks the due
	// schedule up whenever it arrives.
	pollUntil(t, testLoadedDeadline, func() bool {
		return scheduleTableReady(t, dsn)
	}, "the pool to apply both schemas")
	var seedErr error
	pollUntil(t, testLoadedDeadline, func() bool {
		seedErr = seedDueSchedule(t, dsn)
		if seedErr != nil && !isDeadlock(seedErr) {
			t.Fatalf("seeding the due schedule failed: %v", seedErr)
		}
		return seedErr == nil
	}, "the due schedule to seed despite a migration deadlock")

	pollUntil(t, testLoadedDeadline, func() bool {
		return healthResponding(cfg.Health().Address, testHealthLivePath, http.StatusOK)
	}, "the health liveness endpoint to answer")
	pollUntil(t, testLoadedDeadline, func() bool {
		return strings.Contains(logs.String(), eventTurnHandedOff)
	}, "the seeded schedule to fire and the turn to be handed off")

	// The housekeeping kind is the second registered proof: its first
	// enqueue waits out the maintenance interval, so the run stays up
	// until the job has actually completed on the real stores.
	pollUntil(t, testLoadedDeadline, func() bool {
		turnDone, maintenanceDone, err := completedKinds(t, dsn)
		return err == nil && turnDone >= 1 && maintenanceDone >= 1
	}, "the housekeeping kind to complete")
	// The four Stage 08 handlers must execute too, not just register. Their
	// hourly-or-longer production cadences are truncated to period starts,
	// so the one-minute test cadence makes the next maintenance pass enqueue
	// them immediately, including the daily restore drill.
	pollUntil(t, testLoadedDeadline, func() bool {
		completed, err := completedSweepKinds(t, dsn)
		return err == nil && completed == 4
	}, "all four Stage 08 sweep kinds to complete")

	// The seeded instruction never reaches the log: the job payload
	// carries identifiers only, and no component logs content.
	if strings.Contains(logs.String(), integrationInstruction) {
		t.Fatalf("the seeded instruction must never appear in the log, got:\n%s", logs.String())
	}

	cancel()
	select {
	case runErr := <-done:
		if runErr != nil {
			t.Fatalf("a cancelled run must drain the whole graph cleanly, got %v", runErr)
		}
	case <-time.After(testLoadedDeadline):
		t.Fatal("the run did not drain within the deadline after cancellation")
	}
	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown of the enabled graph must succeed, got %v", err)
	}

	// Both registered kinds completed on the real stores: one
	// scheduled turn succeeded, and the housekeeping kind ran at least
	// once with its idempotent enqueue absorbing the repeats.
	turnDone, maintenanceDone, err := completedKinds(t, dsn)
	if err != nil {
		t.Fatalf("reading the finished jobs failed: %v", err)
	}
	if turnDone != 1 {
		t.Fatalf("exactly one scheduled turn must have succeeded, got %d", turnDone)
	}
	if maintenanceDone < 1 {
		t.Fatalf("the housekeeping kind must have completed at least once, got %d", maintenanceDone)
	}
}

// scheduleTableReady reports whether the scheduler schema exists in the
// per-test database, so the seed waits for the pool's migrations.
func scheduleTableReady(t *testing.T, dsn string) bool {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		return false
	}
	defer conn.Close(context.Background())
	var ready bool
	if err := conn.QueryRow(context.Background(),
		`SELECT to_regclass('public.schedule_records') IS NOT NULL`).Scan(&ready); err != nil {
		return false
	}
	return ready
}

// seedDueSchedule writes one active schedule and its revision through the
// schema the migrations created, with the grammar's stored version 1 JSON,
// a run-once-late missed policy, a skip overlap policy and a one-day
// usefulness window, so the firing loop finds a schedule due one second
// ago and hands its occurrence to background execution.
func seedDueSchedule(t *testing.T, dsn string) error {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	// The schedule and its single revision are one test transaction. If the
	// concurrent scheduler migration deadlocks with the seed, a retry rolls
	// the whole attempt back rather than leaving an orphan schedule.
	tx, err := conn.BeginTx(context.Background(), pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	due := time.Now().UTC().Add(-1 * time.Second)
	rules := `{"v":1,"zone":"UTC","rules":[` +
		`{"Start":"2026-12-22T00:00:00","Step":{"Count":1,"Unit":"days"},` +
		`"Selectors":{"Months":null,"DaysOfMonth":null,"Weekdays":null,"Hours":null,"Minutes":null},` +
		`"SetPosition":null,"Until":null,"Count":0}],` +
		`"exclusions":null,"extras":null}`
	_, err = tx.Exec(context.Background(), `
                INSERT INTO schedule_records
                        (id, owner, state, revision_number, next_due, fired_count,
                         skipped_count, created_at, updated_at)
                VALUES ($1, $2, 'active', 1, $3, 0, 0, $3, $3)`,
		id[:], integrationOwner, due)
	if err != nil {
		return err
	}
	_, err = tx.Exec(context.Background(), `
                INSERT INTO schedule_revisions
                        (schedule_id, number, zone_name, rules_json, instruction,
                         missed_policy, overlap_policy, usefulness_interval, created_at)
                VALUES ($1, 1, 'UTC', $2::jsonb, $3, 'run-once-late', 'skip',
                        86400000000000, $4)`,
		id[:], rules, integrationInstruction, due)
	if err != nil {
		return err
	}
	return tx.Commit(context.Background())
}

// isDeadlock identifies PostgreSQL's retryable deadlock SQLSTATE without
// treating unrelated seeding errors as timing races.
func isDeadlock(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40P01"
}

// completedKinds counts the succeeded jobs of the two composition-registered
// kinds in the per-test database, read after the run drained.
func completedKinds(t *testing.T, dsn string) (turnDone, maintenanceDone int, err error) {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		return 0, 0, err
	}
	defer conn.Close(context.Background())
	err = conn.QueryRow(context.Background(), `
                SELECT
                        count(*) FILTER (WHERE kind = 'scheduler-turn' AND state = 'succeeded'),
                        count(*) FILTER (WHERE kind = 'jobs-maintenance' AND state = 'succeeded')
                FROM job_records`).Scan(&turnDone, &maintenanceDone)
	return turnDone, maintenanceDone, err
}

// completedSweepKinds counts the distinct Stage 08 job kinds that have
// succeeded, proving each registered handler ran against its real target.
func completedSweepKinds(t *testing.T, dsn string) (int, error) {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		return 0, err
	}
	defer conn.Close(context.Background())
	var completed int
	err = conn.QueryRow(context.Background(), `
                SELECT count(DISTINCT kind) FROM job_records
                WHERE kind = ANY($1) AND state = 'succeeded'`,
		[]string{string(kindAuditSweep), string(kindReconcile), string(kindLifecycle), string(kindRestoreDrill)}).Scan(&completed)
	return completed, err
}

// createCompositionTestDatabase provisions one empty database for the
// full-path test and returns its connection URL. The database is dropped
// when the test ends.
func createCompositionTestDatabase(t *testing.T) string {
	t.Helper()
	base := os.Getenv(envTestDatabaseURL)
	if base == "" {
		base = defaultTestDatabaseURL
	}
	cfg, err := pgx.ParseConfig(base)
	if err != nil {
		t.Fatalf("parse test dsn: %v", err)
	}
	adminDatabase := cfg.Database
	if adminDatabase == "" {
		adminDatabase = "postgres"
	}
	name := fmt.Sprintf("waxprep_test_composition_%d", dbCounter.Add(1))
	admin, err := pgx.ConnectConfig(context.Background(), withDatabaseConfig(cfg, adminDatabase))
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = admin.Exec(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", name))
		_ = admin.Close(ctx)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := admin.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s", name)); err != nil {
		t.Fatalf("create database: %v", err)
	}
	return withDatabaseName(base, name)
}

// withDatabaseConfig copies the parsed config with a different database
// name, so the admin connection lands on the maintenance database.
func withDatabaseConfig(cfg *pgx.ConnConfig, database string) *pgx.ConnConfig {
	copyCfg := *cfg
	copyCfg.Database = database
	return &copyCfg
}

// withDatabaseName rewrites the database segment of a URL-form DSN.
func withDatabaseName(base, name string) string {
	if idx := strings.LastIndex(base, "/"); idx >= 0 {
		query := ""
		rest := base[idx+1:]
		if q := strings.Index(rest, "?"); q >= 0 {
			query = rest[q:]
			rest = rest[:q]
		}
		if rest != "" {
			return base[:idx+1] + name + query
		}
	}
	return base
}

// TestComposeSurfacesDuplicateEngineIdentityAndReleasesIt proves the
// enabled path does not swallow the runtime's identity rules either: a
// duplicate "jobs" component name fails construction at the engine's
// attachment, and the engine the root acquired — pushed onto the release
// stack because ownership had not moved yet — is released by the failure
// path while the pool, whose ownership already moved to the runtime, is
// left to it.
func TestComposeSurfacesDuplicateEngineIdentityAndReleasesIt(t *testing.T) {
	cfg := backgroundConfig(t)
	b := backgroundBuilders(t)
	b.newRuntime = func(opts runtime.Options, components ...runtime.Component) (*runtime.Runtime, error) {
		rt, err := runtime.New(opts)
		if err != nil {
			return nil, err
		}
		if err := rt.Attach(fakeComponent{name: "jobs"}); err != nil {
			return nil, err
		}
		return rt, nil
	}

	_, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
	if err == nil {
		t.Fatal("a duplicate component identity must fail construction")
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != codeDuplicateComponent {
		t.Fatalf("the duplicate identity must carry %s, got %q (%v)", codeDuplicateComponent, code, err)
	}
	if joinedCount(err) != 1 {
		t.Fatalf("the engine, vault and telemetry releases succeed, so no cleanup error may be joined, got %v", err)
	}
}

// TestComposeFailsClosedWhenTheRevealAllowListIsMissing proves the enabled
// path loads the owner-governed reveal allow list before the schedule store
// is built, and fails the whole construction with the composition fault
// when the configured file cannot be loaded — an unguarded schedule store
// is never handed out.
func TestComposeFailsClosedWhenTheRevealAllowListIsMissing(t *testing.T) {
	cfg := developmentConfig(t, map[string]string{
		testEnvBackgroundEnabled: testBackgroundOn,
		testEnvProvenanceAccess:  "assurance/missing-access-list.json",
		testEnvStorageProvider:   testStorageProviderMemory,
	})
	b := backgroundBuilders(t)

	_, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
	if err == nil {
		t.Fatal("a missing reveal allow list must fail construction")
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != codeProvenanceAccess {
		t.Fatalf("the missing allow list must carry %s, got %q (%v)", codeProvenanceAccess, code, err)
	}
	category, _, _ := faults.Classify(err)
	if category != faults.CategoryConfiguration {
		t.Fatalf("a missing allow list is a configuration fault, got %q", category)
	}
	if joinedCount(err) != 1 {
		t.Fatalf("the vault and telemetry releases succeed and the pool belongs to the runtime, so no cleanup error may be joined, got %v", err)
	}
}

// TestComposeProductionPolicyResolvesThroughTheConfiguredFileSource pins the
// acquisition-source decision: a production configuration runs closed on the
// file source rooted at the configured directory, so the vault resolution
// fails closed when that directory is absent — the process environment is
// never consulted in production.
func TestComposeProductionPolicyResolvesThroughTheConfiguredFileSource(t *testing.T) {
	cfg := developmentConfig(t, map[string]string{
		testEnvEnvironment:           testEnvironmentProduction,
		testEnvBackgroundEnabled:     testBackgroundOn,
		testEnvProvenanceAccess:      testAccessFile,
		testEnvStorageProvider:       testStorageProviderFilesystem,
		testEnvStorageFilesystemRoot: testStorageFilesystemRoot,
	})
	// The filesystem root is never touched: the production policy fails the
	// compose at the vault resolution, strictly before the objectstore step
	// that would open the root.
	accessErr := os.MkdirAll(filepath.Dir(testAccessFile), 0o755)
	if accessErr == nil {
		accessErr = os.WriteFile(testAccessFile, []byte(testAccessContent), 0o600)
	}
	if accessErr != nil {
		t.Fatalf("writing the throwaway reveal allow list failed: %v", accessErr)
	}
	t.Cleanup(func() { _ = os.Remove(testAccessFile) })

	_, err := Compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard})
	if err == nil {
		t.Fatal("production compose must fail closed when the credential directory is absent")
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != codeSecretUnavailable {
		t.Fatalf("the absent credential directory must surface %s, got %q (%v)", codeSecretUnavailable, code, err)
	}
	category, _, _ := faults.Classify(err)
	if category != faults.CategoryResource {
		t.Fatalf("the absent credential directory is a resource fault, got %q", category)
	}

	// The source choice itself, both ways: the permissive policy serves the
	// process environment, the closed one serves the configured file root.
	devSource := secretsSource(testAccessFile, secrets.PolicyFor(config.EnvironmentDevelopment))
	if _, ok := devSource.(*secrets.EnvSource); !ok {
		t.Fatalf("a permissive policy must select the environment source, got %T", devSource)
	}
	prodSource := secretsSource(testAccessFile, secrets.PolicyFor(config.EnvironmentProduction))
	if _, ok := prodSource.(*secrets.FileSource); !ok {
		t.Fatalf("the production policy must select the file source, got %T", prodSource)
	}
}

// TestDatabaseRequirementServesBothPolicies pins the requirement the root
// resolves: the pool's declared credential and consumer, completed with the
// file location the closed policy needs, so one requirement value serves
// both acquisition policies without the environment case ever seeing a
// file and the production case never failing on a file-less requirement.
func TestDatabaseRequirementServesBothPolicies(t *testing.T) {
	requirement := databaseRequirement()
	declared := persistence.Requirement()
	if requirement.Name != declared.Name || requirement.Consumer != declared.Consumer {
		t.Fatalf("the requirement must be the pool's own, got %+v", requirement)
	}
	if requirement.File != persistence.DatabaseRequirementName {
		t.Fatalf("the requirement's file location must be the credential's own name, got %q", requirement.File)
	}
	if err := requirement.Validate(); err != nil {
		t.Fatalf("the completed requirement must be valid: %v", err)
	}
}

// TestBackgroundSettingsMappings pins the three configuration mappings the
// enabled path hands its constructors, so the mapping cannot drift from the
// configuration's meaning.
func TestBackgroundSettingsMappings(t *testing.T) {
	cfg := backgroundConfig(t)
	bg := cfg.Background()

	engine := backgroundJobsSettings(bg)
	if engine.Slots != bg.Slots {
		t.Errorf("engine slots = %d, want the configured %d", engine.Slots, bg.Slots)
	}
	if len(engine.Queues) != len(bg.Queues) {
		t.Errorf("engine queues = %v, want the configured %v", engine.Queues, bg.Queues)
	}
	for i, queue := range engine.Queues {
		if queue != jobs.Queue(bg.Queues[i]) {
			t.Errorf("engine queue %d = %q, want the configured %q", i, queue, bg.Queues[i])
		}
	}
	if engine.Lease != bg.Lease || engine.Heartbeat != bg.Heartbeat || engine.Poll != bg.Poll {
		t.Errorf("engine lease family = (%s, %s, %s), want the configured (%s, %s, %s)",
			engine.Lease, engine.Heartbeat, engine.Poll, bg.Lease, bg.Heartbeat, bg.Poll)
	}
	if engine.BatchSize != bg.Batch || engine.DrainReserve != bg.DrainReserve ||
		engine.SnoozeLimit != bg.SnoozeLimit || engine.Retention != bg.Retention ||
		engine.MaintenanceInterval != bg.MaintenanceInterval {
		t.Errorf("engine housekeeping fields drifted from the configuration: %+v", engine)
	}
	if err := engine.Validate(); err != nil {
		t.Errorf("the mapped engine settings must validate: %v", err)
	}

	pool := persistenceSettings(bg, config.Database{
		StatementTimeout:          5 * time.Second,
		LockTimeout:               2 * time.Second,
		IdleTxTimeout:             10 * time.Second,
		MigrationStatementTimeout: 10 * time.Minute,
		MigrationLockTimeout:      30 * time.Second,
	}, config.EnvironmentDevelopment)
	if pool.MinConns != 1 {
		t.Errorf("pool min connections = %d, want the fixed floor 1", pool.MinConns)
	}
	if want := int32(bg.Slots)*2 + 1; pool.MaxConns != want {
		t.Errorf("pool max connections = %d, want slots*2+1 = %d", pool.MaxConns, want)
	}
	if pool.StatementTimeout != 5*time.Second || pool.LockTimeout != 2*time.Second || pool.IdleTxTimeout != 10*time.Second {
		t.Errorf("pool statement budgets drifted from the configuration: %+v", pool)
	}
	if pool.MigrationStatementTimeout != 10*time.Minute || pool.MigrationLockTimeout != 30*time.Second {
		t.Errorf("pool migration budgets drifted from the configuration: %+v", pool)
	}
	if pool.RequireVerifiedTLS {
		t.Errorf("development must not require a verified connection: %+v", pool)
	}
	production := persistenceSettings(bg, config.Database{
		StatementTimeout:          5 * time.Second,
		LockTimeout:               2 * time.Second,
		IdleTxTimeout:             10 * time.Second,
		MigrationStatementTimeout: 10 * time.Minute,
		MigrationLockTimeout:      30 * time.Second,
	}, config.EnvironmentProduction)
	if !production.RequireVerifiedTLS {
		t.Errorf("production must require a verified connection: %+v", production)
	}
	if pool.MigrationMode != persistence.MigrationModeAuto {
		t.Errorf("the unset migration token must map to the pool's auto mode, got %q", pool.MigrationMode)
	}
	verify := persistenceSettings(bg, config.Database{
		StatementTimeout:          5 * time.Second,
		LockTimeout:               2 * time.Second,
		IdleTxTimeout:             10 * time.Second,
		MigrationStatementTimeout: 10 * time.Minute,
		MigrationLockTimeout:      30 * time.Second,
		Migrations:                "verify",
	}, config.EnvironmentDevelopment)
	if verify.MigrationMode != persistence.MigrationModeVerify {
		t.Errorf("the verify migration token must map to the pool's verify mode, got %q", verify.MigrationMode)
	}
	if pool.ConnectTimeout != 5*time.Second || pool.MaxConnLifetime != 30*time.Minute || pool.MaxConnIdleTime != 5*time.Minute {
		t.Errorf("pool budgets = (%s, %s, %s), want the fixed (5s, 30m, 5m)",
			pool.ConnectTimeout, pool.MaxConnLifetime, pool.MaxConnIdleTime)
	}
	if err := pool.Validate(); err != nil {
		t.Errorf("the mapped pool settings must validate: %v", err)
	}

	sched := schedulerSettings(cfg)
	scfg := cfg.Scheduler()
	if sched.Poll != bg.Poll {
		t.Errorf("scheduler poll = %s, want the background poll %s", sched.Poll, bg.Poll)
	}
	if sched.RecoveryGrace != scfg.RecoveryGrace || sched.RecoverySpread != scfg.RecoverySpread ||
		sched.RecoveryBatch != scfg.RecoveryBatch {
		t.Errorf("scheduler recovery fields drifted from the configuration: %+v", sched)
	}
	if sched.MaxSchedulesPerOwner != scfg.MaxSchedulesPerOwner || sched.MaxRulesPerRevision != scfg.MaxRulesPerRevision ||
		sched.MaxOwnerChangesPerDay != scfg.MaxOwnerChangesPerDay {
		t.Errorf("scheduler owner caps drifted from the configuration: %+v", sched)
	}
	if sched.MinGap != scfg.MinGap || sched.Horizon != scfg.Horizon ||
		sched.UsefulnessWindowDefault != scfg.UsefulnessWindow || sched.PreviewCount != scfg.PreviewCount {
		t.Errorf("scheduler firing fields drifted from the configuration: %+v", sched)
	}
	if err := sched.Validate(); err != nil {
		t.Errorf("the mapped scheduler settings must validate: %v", err)
	}

	// The merged history is version-ascending across owners with expected
	// gaps between their steps: jobs owns 1 and 3, scheduler owns 2 and 4.
	// Every step carries its owner, name, compatibility and SQL, because
	// the history check and the registry gate both read them.
	migrations := Migrations()
	if migrations[0].Version != 1 {
		t.Errorf("the merged history must start at version 1, got %d", migrations[0].Version)
	}
	previous := 0
	for i, migration := range migrations {
		if migration.Version <= previous {
			t.Errorf("migration %d carries version %d, want strictly above %d", i, migration.Version, previous)
		}
		if migration.Owner == "" || migration.Name == "" || migration.SQL == "" || !migration.Compatibility.Valid() {
			t.Errorf("migration %d must carry its owner, name, compatibility and SQL, got %+v", i, migration)
		}
		previous = migration.Version
	}
	// The combined list must also survive the pool's own construction, which
	// validates the migration history; the pool is never started, so no
	// database is needed and the placeholder connection URL is never read.
	constructed, err := persistence.New(migrationsPlaceholderPoolSettings, testPersistenceScope(t), testPoolLogger(t), migrations)
	if err != nil {
		t.Fatalf("the combined migration list must construct a pool: %v", err)
	}
	if err := constructed.Stop(context.Background()); err != nil {
		t.Fatalf("stopping the never-started pool must succeed, got %v", err)
	}
}

// testPersistenceScope resolves a real consumer scope carrying the
// placeholder connection URL, for the test rows that construct a pool.
func testPersistenceScope(t *testing.T) *secrets.Scope {
	t.Helper()
	vault, err := secrets.Resolve(context.Background(),
		secrets.NewEnvSource(func() []string {
			return []string{testSecretDatabaseURL + "=" + testDatabaseURLUnused,
				testSecretIdentityKEK + "=" + testIdentityKeyMaterial,
				testSecretIdentityPepper + "=" + testIdentityPepperMaterial}
		}),
		secrets.PolicyFor(config.EnvironmentDevelopment), databaseRequirement())
	if err != nil {
		t.Fatalf("resolving the test vault failed: %v", err)
	}
	t.Cleanup(func() { _ = vault.Close() })
	scope, err := vault.For(persistence.Consumer)
	if err != nil {
		t.Fatalf("claiming the persistence scope failed: %v", err)
	}
	return scope
}

// testPoolLogger builds the logger the pool-construction rows need.
func testPoolLogger(t *testing.T) *logging.Logger {
	t.Helper()
	logger, err := logging.New(slog.LevelInfo, io.Discard)
	if err != nil {
		t.Fatalf("building the test logger failed: %v", err)
	}
	return logger
}

// dbCounter names the per-test databases of the full-path run so no two
// runs share one database.
var dbCounter atomic.Int64

// migrationsPlaceholderPoolSettings is the validated settings value the
// mapping test's pool construction row uses; the construction is expected
// to fail on the nil scope, which proves the migration list validated first.
var migrationsPlaceholderPoolSettings = persistence.Settings{
	MinConns:                  1,
	MaxConns:                  2,
	ConnectTimeout:            time.Second,
	MaxConnLifetime:           time.Minute,
	MaxConnIdleTime:           time.Minute,
	StatementTimeout:          10 * time.Second,
	LockTimeout:               10 * time.Second,
	IdleTxTimeout:             30 * time.Second,
	MigrationStatementTimeout: 30 * time.Second,
	MigrationLockTimeout:      10 * time.Second,
}

// turnHarness builds the real engine-backed dispatcher over the jobs
// memstore test double with the real Stage 05 registrations, so the adapter
// tests exercise the adapter exactly as production wires it. The memstore
// is a test double only: production composition builds the PostgreSQL
// stores alone.
func turnHarness(t *testing.T) (turnDispatcher, jobs.Store, *bytes.Buffer) {
	t.Helper()
	logs := &bytes.Buffer{}
	logger, err := logging.New(slog.LevelInfo, logs)
	if err != nil {
		t.Fatalf("building the harness logger failed: %v", err)
	}
	store, err := jobsMemstore.New(time.Now)
	if err != nil {
		t.Fatalf("building the jobs memstore double failed: %v", err)
	}
	registry := jobs.NewRegistry()
	if err := registerStage05Kinds(registry, logger, &maintenanceTargets{}); err != nil {
		t.Fatalf("registering the Stage 05 kinds failed: %v", err)
	}
	engine, err := jobs.New(backgroundJobsSettings(backgroundConfig(t).Background()), store, registry, logger,
		metricnoop.NewMeterProvider().Meter(testMeterScope))
	if err != nil {
		t.Fatalf("building the harness engine failed: %v", err)
	}
	return turnDispatcher{engine: engine}, store, logs
}

// pendingCount returns the store's pending job count.
func pendingCount(t *testing.T, store jobs.Store) int {
	t.Helper()
	counts, err := store.CountByState(context.Background())
	if err != nil {
		t.Fatalf("counting the store's records failed: %v", err)
	}
	return counts[jobs.StatePending]
}

// fixtureTurn builds one scheduled turn with fixed identifiers.
func fixtureTurn() scheduler.Turn {
	return scheduler.Turn{
		ScheduleID:     scheduler.ScheduleID(uuid.MustParse("01800000-0000-7000-8000-000000000001")),
		RevisionNumber: 1,
		OccurrenceID:   scheduler.OccurrenceID(uuid.MustParse("01800000-0000-7000-8000-000000000002")),
		Owner:          scheduler.OwnerID(testOwnerFixture),
		Due:            time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC),
		ConcurrencyKey: scheduler.OwnerConcurrencyKey(testOwnerFixture),
	}
}

// TestTurnDispatcherHandsOffOccurrencesIdempotently proves the adapter on
// the real engine: one dispatch enqueues exactly one job of the turn kind
// under the occurrence's idempotency key, a repeated dispatch is absorbed,
// a conflicting payload under the same occurrence key maps to success — the
// repeated dispatch the scheduler's firing loop and recovery pass both rely
// on — and the active-turn question delegates to the engine's concurrency
// accounting.
func TestTurnDispatcherHandsOffOccurrencesIdempotently(t *testing.T) {
	dispatcher, store, _ := turnHarness(t)
	ctx := context.Background()
	turn := fixtureTurn()

	if err := dispatcher.DispatchTurn(ctx, turn); err != nil {
		t.Fatalf("the first dispatch must succeed: %v", err)
	}
	if got := pendingCount(t, store); got != 1 {
		t.Fatalf("the first dispatch must create exactly one pending job, got %d", got)
	}

	if err := dispatcher.DispatchTurn(ctx, turn); err != nil {
		t.Fatalf("a repeated dispatch of the same occurrence must be absorbed: %v", err)
	}
	if got := pendingCount(t, store); got != 1 {
		t.Fatalf("an absorbed dispatch must not create a second job, got %d pending", got)
	}

	conflicting := turn
	conflicting.Due = turn.Due.Add(time.Hour)
	if err := dispatcher.DispatchTurn(ctx, conflicting); err != nil {
		t.Fatalf("an idempotency conflict on the same occurrence must map to success: %v", err)
	}
	if got := pendingCount(t, store); got != 1 {
		t.Fatalf("a conflicting dispatch must not create a second job, got %d pending", got)
	}

	active, err := dispatcher.ActiveTurn(ctx, scheduler.OwnerConcurrencyKey(testOwnerFixture))
	if err != nil || !active {
		t.Fatalf("the dispatched turn's concurrency key must be active, got active=%t err=%v", active, err)
	}
	idle, err := dispatcher.ActiveTurn(ctx, scheduler.OwnerConcurrencyKey("another-owner"))
	if err != nil || idle {
		t.Fatalf("an owner without a dispatched turn must not be active, got active=%t err=%v", idle, err)
	}
}

// TestScheduledTurnAndMaintenancePayloadContracts pins the two serialized
// payload contracts and the handler verdicts: the maintenance decoder accepts
// exactly the engine's version 1 empty object and nothing else, the turn
// decoder bridges the scheduler's version 1 payload, and the turn handler
// logs the handoff with the identifiers only and answers Done.
func TestScheduledTurnAndMaintenancePayloadContracts(t *testing.T) {
	decoded, err := decodeMaintenancePayload(maintenancePayloadVersion, []byte(maintenancePayloadEmpty))
	if err != nil {
		t.Fatalf("the engine's own maintenance envelope must decode: %v", err)
	}
	if _, ok := decoded.(maintenancePayload); !ok {
		t.Fatalf("the maintenance payload must decode to the typed empty struct, got %T", decoded)
	}
	versionFault, err := decodeMaintenancePayload(maintenancePayloadVersion+1, []byte(maintenancePayloadEmpty))
	if err == nil {
		t.Fatalf("an unsupported maintenance payload version must fail, got %v", versionFault)
	}
	assertFaultDetail(t, err, codeMaintenanceBody, detailMaintenanceVersion)
	shapeFault, err := decodeMaintenancePayload(maintenancePayloadVersion, []byte("junk"))
	if err == nil {
		t.Fatalf("a non-empty maintenance payload must fail, got %v", shapeFault)
	}
	assertFaultDetail(t, err, codeMaintenanceBody, detailMaintenanceShape)

	turn := fixtureTurn()
	payload, err := scheduler.EncodeTurnPayloadV1(turn)
	if err != nil {
		t.Fatalf("encoding the fixture turn must succeed: %v", err)
	}
	decodedTurn, err := decodeTurnPayload(turnPayloadVersion, payload)
	if err != nil {
		t.Fatalf("the version 1 handoff payload must decode: %v", err)
	}
	gotTurn, ok := decodedTurn.(scheduler.Turn)
	if !ok {
		t.Fatalf("the turn payload must decode to a turn, got %T", decodedTurn)
	}
	if gotTurn.ScheduleID != turn.ScheduleID || gotTurn.OccurrenceID != turn.OccurrenceID ||
		gotTurn.RevisionNumber != turn.RevisionNumber || gotTurn.Owner != turn.Owner ||
		!gotTurn.Due.Equal(turn.Due) {
		t.Fatalf("the decoded turn must round-trip the fixture, got %+v", gotTurn)
	}
	versionFault, err = decodeTurnPayload(turnPayloadVersion+1, payload)
	if err == nil {
		t.Fatalf("an unsupported handoff payload version must fail, got %v", versionFault)
	}
	assertFaultDetail(t, err, codeTurnPayloadVersion, detailTurnPayloadVersion)
	malformed, err := decodeTurnPayload(turnPayloadVersion, []byte("{"))
	if err == nil {
		t.Fatalf("a malformed handoff payload must fail, got %v", malformed)
	}
	assertFaultCode(t, err, codeTurnMalformed)
}

// assertFaultDetail asserts the fault's code and exact detail.
func assertFaultDetail(t *testing.T, err error, code, detail string) {
	t.Helper()
	if err == nil {
		t.Fatal("assertFaultDetail needs a fault")
	}
	got, ok := faults.CodeOf(err)
	if !ok || got != code {
		t.Fatalf("the fault must carry %s, got %q (%v)", code, got, err)
	}
	var fault *faults.Fault
	if !errors.As(err, &fault) {
		t.Fatalf("the fault must be a composition fault, got %T (%v)", err, err)
	}
	if fault.Detail() != detail {
		t.Fatalf("the fault detail must be %q, got %q", detail, fault.Detail())
	}
}

// assertFaultCode asserts only the fault's stable code.
func assertFaultCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("assertFaultCode needs a fault, wanted %s", code)
	}
	got, ok := faults.CodeOf(err)
	if !ok || got != code {
		t.Fatalf("the fault must carry %s, got %q (%v)", code, got, err)
	}
}

// TestScheduledTurnHandlerLogsTheHandoffOnly proves the Stage 05 turn
// handler: a decoded turn is answered Done and the handoff is logged with
// the job and occurrence identifiers only — the owner never enters the log
// line — while a payload that is not a decoded turn is an internal fault
// the engine records.
func TestScheduledTurnHandlerLogsTheHandoffOnly(t *testing.T) {
	ctx := context.Background()
	logs := &bytes.Buffer{}
	logger, err := logging.New(slog.LevelInfo, logs)
	if err != nil {
		t.Fatalf("building the test logger failed: %v", err)
	}
	handler := handleScheduledTurn(logger)
	turn := fixtureTurn()
	jobID := jobs.JobID(uuid.MustParse("01800000-0000-7000-8000-000000000003"))

	result := handler(ctx, jobs.Run{Job: jobs.Job{ID: jobID}, Payload: turn})
	if result.Fault != nil {
		t.Fatalf("a decoded turn must complete without a fault, got %v", result.Fault)
	}
	if result.Outcome != jobs.OutcomeDone {
		t.Fatalf("the Stage 05 turn handler must answer Done, got %q", result.Outcome)
	}
	rendered := logs.String()
	if !strings.Contains(rendered, eventTurnHandedOff) {
		t.Fatalf("the handoff log event must be recorded, got:\n%s", rendered)
	}
	if !strings.Contains(rendered, uuid.UUID(jobID).String()) {
		t.Fatalf("the handoff log must carry the job identifier, got:\n%s", rendered)
	}
	if !strings.Contains(rendered, uuid.UUID(turn.OccurrenceID).String()) {
		t.Fatalf("the handoff log must carry the occurrence identifier, got:\n%s", rendered)
	}
	if strings.Contains(rendered, testOwnerFixture) {
		t.Fatalf("the handoff log must never carry the owner, got:\n%s", rendered)
	}

	faulted := handler(ctx, jobs.Run{Payload: "not-a-turn"})
	if faulted.Fault == nil {
		t.Fatal("a payload that is not a decoded turn must fault the run")
	}
	assertFaultCode(t, faulted.Fault, codeTurnPayloadBody)
}

// failingPruneStore wraps the jobs memstore double so one store operation
// fails on demand; every other method delegates. It exists to prove the
// housekeeping handler propagates the first fault instead of swallowing it.
type failingPruneStore struct {
	jobs.Store
	prune func(context.Context, jobs.PruneRequest) (int64, error)
}

// Prune delegates to the injected behaviour.
func (s failingPruneStore) Prune(ctx context.Context, req jobs.PruneRequest) (int64, error) {
	return s.prune(ctx, req)
}

// failingScheduleStore wraps the scheduler memstore double so one store
// operation fails on demand; every other method delegates.
type failingScheduleStore struct {
	scheduler.Store
	pruneOccurrences func(context.Context, time.Time, int) (int64, error)
	recalculateDue   func(context.Context, map[scheduler.ScheduleID]time.Time) (int, error)
}

// PruneOccurrences delegates to the injected behaviour.
func (s failingScheduleStore) PruneOccurrences(ctx context.Context, before time.Time, limit int) (int64, error) {
	return s.pruneOccurrences(ctx, before, limit)
}

// RecalculateDue delegates to the injected behaviour.
func (s failingScheduleStore) RecalculateDue(ctx context.Context, nextDue map[scheduler.ScheduleID]time.Time) (int, error) {
	return s.recalculateDue(ctx, nextDue)
}

// maintenanceHarness builds the two components the housekeeping handler
// drives, over the memstore test doubles, with the dispatcher and settings
// the production wiring would supply.
func maintenanceHarness(t *testing.T, scheduleStore scheduler.Store) (*jobs.Engine, *scheduler.Service) {
	t.Helper()
	logger, err := logging.New(slog.LevelInfo, io.Discard)
	if err != nil {
		t.Fatalf("building the harness logger failed: %v", err)
	}
	jobStore, err := jobsMemstore.New(time.Now)
	if err != nil {
		t.Fatalf("building the jobs memstore double failed: %v", err)
	}
	registry := jobs.NewRegistry()
	if err := registerStage05Kinds(registry, logger, &maintenanceTargets{}); err != nil {
		t.Fatalf("registering the Stage 05 kinds failed: %v", err)
	}
	settings := backgroundJobsSettings(backgroundConfig(t).Background())
	engine, err := jobs.New(settings, jobStore, registry, logger,
		metricnoop.NewMeterProvider().Meter(testMeterScope))
	if err != nil {
		t.Fatalf("building the harness engine failed: %v", err)
	}
	dispatcher := turnDispatcher{engine: engine}
	service, err := scheduler.NewService(schedulerSettings(backgroundConfig(t)), scheduleStore, dispatcher, logger,
		metricnoop.NewMeterProvider().Meter(testMeterScope))
	if err != nil {
		t.Fatalf("building the harness scheduler failed: %v", err)
	}
	return engine, service
}

// seedActiveSchedule stores one active schedule whose derived instant
// differs from its stored one: the stored next-due lies in the past while a
// daily rule derives the next future occurrence, so a recalculation pass
// has a move to record through the store. The grammar travels through the
// scheduler's own public aliases, exactly as a caller outside the scheduler
// tree must build it.
func seedActiveSchedule(t *testing.T, store scheduler.Store) {
	t.Helper()
	at := time.Now().UTC()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("seeding the schedule identifier failed: %v", err)
	}
	rules := scheduler.RuleSet{
		Zone: seedZone,
		Rules: []scheduler.Rule{{
			Start: scheduler.LocalDateTime{
				Date:  scheduler.LocalDate{Year: at.Year(), Month: at.Month(), Day: at.Day()},
				Clock: scheduler.LocalClock{Hour: at.Hour(), Minute: at.Minute()},
			},
			Step: scheduler.Step{Count: 1, Unit: scheduler.UnitDays},
		}},
	}
	schedule := scheduler.Schedule{
		ID:             scheduler.ScheduleID(id),
		Owner:          scheduler.OwnerID(seedOwner),
		State:          scheduler.ScheduleActive,
		RevisionNumber: 1,
		NextDue:        at.Add(-2 * time.Hour),
		CreatedAt:      at,
		UpdatedAt:      at,
	}
	revision := scheduler.Revision{
		ScheduleID:  schedule.ID,
		Number:      1,
		Rules:       rules,
		Instruction: provenance.NewModelInterpretation(seedInstruction),
	}
	if err := store.Create(context.Background(), schedule, revision); err != nil {
		t.Fatalf("seeding the active schedule failed: %v", err)
	}
}

// TestMaintenanceHandlerPrunesAndRecovers proves the housekeeping handler on
// the two real components over the memstore doubles: empty stores answer
// Done, a store fault propagates as the handler's fault — the engine then
// classifies it — and the guard against a holder the root never assigned
// fails closed instead of dereferencing nothing.
func TestMaintenanceHandlerPrunesAndRecovers(t *testing.T) {
	ctx := context.Background()

	guard := runMaintenance(ctx, maintenanceTargets{})
	if guard.Fault == nil {
		t.Fatal("the housekeeping handler must fail closed on unassigned targets")
	}
	assertFaultDetail(t, guard.Fault, codeMaintenanceWired, detailMaintenanceWired)

	cleanStore, err := schedMemstore.New(time.Now)
	if err != nil {
		t.Fatalf("building the scheduler memstore double failed: %v", err)
	}
	engine, service := maintenanceHarness(t, cleanStore)
	done := runMaintenance(ctx, maintenanceTargets{engine: engine, service: service, retention: time.Hour})
	if done.Fault != nil {
		t.Fatalf("empty stores must answer the housekeeping pass with Done, got %v", done.Fault)
	}
	if done.Outcome != jobs.OutcomeDone {
		t.Fatalf("the housekeeping pass must answer Done, got %q", done.Outcome)
	}

	pruneFault := hostileFault(codeHostileJobsStore)
	pruneStore := failingPruneStore{
		Store: mustJobsMemstore(t),
		prune: func(context.Context, jobs.PruneRequest) (int64, error) {
			return 0, pruneFault
		},
	}
	registry := jobs.NewRegistry()
	logger, err := logging.New(slog.LevelInfo, io.Discard)
	if err != nil {
		t.Fatalf("building the test logger failed: %v", err)
	}
	if err := registerStage05Kinds(registry, logger, &maintenanceTargets{}); err != nil {
		t.Fatalf("registering the Stage 05 kinds failed: %v", err)
	}
	failingEngine, err := jobs.New(backgroundJobsSettings(backgroundConfig(t).Background()), pruneStore,
		registry, logger, metricnoop.NewMeterProvider().Meter(testMeterScope))
	if err != nil {
		t.Fatalf("building the engine over the failing prune store failed: %v", err)
	}
	pruned := runMaintenance(ctx, maintenanceTargets{engine: failingEngine, service: service, retention: time.Hour})
	if pruned.Fault == nil || !errors.Is(pruned.Fault, pruneFault) {
		t.Fatalf("the engine's prune fault must propagate as the handler's fault, got %v", pruned.Fault)
	}

	occurrenceFault := hostileFault(codeHostileSchedStore)
	occurrenceStore := failingScheduleStore{
		Store: cleanStore,
		pruneOccurrences: func(context.Context, time.Time, int) (int64, error) {
			return 0, occurrenceFault
		},
		recalculateDue: func(ctx context.Context, nextDue map[scheduler.ScheduleID]time.Time) (int, error) {
			return cleanStore.RecalculateDue(ctx, nextDue)
		},
	}
	_, occurrenceService := maintenanceHarness(t, occurrenceStore)
	occurrences := runMaintenance(ctx, maintenanceTargets{engine: engine, service: occurrenceService, retention: time.Hour})
	if occurrences.Fault == nil || !errors.Is(occurrences.Fault, occurrenceFault) {
		t.Fatalf("the scheduler's occurrence-prune fault must propagate as the handler's fault, got %v", occurrences.Fault)
	}

	recalculateFault := hostileFault(codeHostileScheduler)
	// The recalculation step only reaches the store when a schedule's
	// derived instant actually moved, so the block runs over a seeded
	// store: an active schedule whose stored next-due is in the past and
	// whose daily rule derives a future instant the store must record.
	seededStore, err := schedMemstore.New(time.Now)
	if err != nil {
		t.Fatalf("building the seeded scheduler memstore double failed: %v", err)
	}
	seedActiveSchedule(t, seededStore)
	recalculateStore := failingScheduleStore{
		Store: seededStore,
		pruneOccurrences: func(ctx context.Context, before time.Time, limit int) (int64, error) {
			return seededStore.PruneOccurrences(ctx, before, limit)
		},
		recalculateDue: func(context.Context, map[scheduler.ScheduleID]time.Time) (int, error) {
			return 0, recalculateFault
		},
	}
	_, recalculateService := maintenanceHarness(t, recalculateStore)
	recalculated := runMaintenance(ctx, maintenanceTargets{engine: engine, service: recalculateService, retention: time.Hour})
	if recalculated.Fault == nil || !errors.Is(recalculated.Fault, recalculateFault) {
		t.Fatalf("the scheduler's recalculation fault must propagate as the handler's fault, got %v", recalculated.Fault)
	}
}

// mustJobsMemstore builds the jobs memstore double or fails the test.
func mustJobsMemstore(t *testing.T) jobs.Store {
	t.Helper()
	store, err := jobsMemstore.New(time.Now)
	if err != nil {
		t.Fatalf("building the jobs memstore double failed: %v", err)
	}
	return store
}

// TestStage05KindsRegisterExactlyOnce pins the registry discipline: the two
// kinds register cleanly on a fresh registry, and a repeated registration is
// the engine's own duplicate-kind fault — the same fault compose would
// surface if the plan ever changed.
func TestStage05KindsRegisterExactlyOnce(t *testing.T) {
	logger, err := logging.New(slog.LevelInfo, io.Discard)
	if err != nil {
		t.Fatalf("building the test logger failed: %v", err)
	}
	registry := jobs.NewRegistry()
	if err := registerStage05Kinds(registry, logger, &maintenanceTargets{}); err != nil {
		t.Fatalf("registering the Stage 05 kinds on a fresh registry must succeed: %v", err)
	}
	duplicated := registerStage05Kinds(registry, logger, &maintenanceTargets{})
	if duplicated == nil {
		t.Fatal("a repeated registration must fail with the engine's duplicate-kind fault")
	}
	assertFaultCode(t, duplicated, codeDuplicateKind)
}
