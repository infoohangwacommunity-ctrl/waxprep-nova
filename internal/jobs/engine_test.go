// The engine tests assemble the engine over the in-memory store with the
// bubble clock (testing/synctest) for every loop-driven behaviour, so leases,
// retries, drains and maintenance are observed on deterministic fake time.
// These tests are white-box on purpose: the engine's typed stop causes and
// readiness details are unexported contracts, and the tests are their proof.

package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	otelmetric "go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/memstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
)

// Fixed technical vocabulary for the engine tests: the served queue, the
// hold queue no engine serves, the standard probe kind, the stop budget every
// bounded Stop uses, and the shared payload bytes. They are test data, not
// engine vocabulary.
const (
	testQueue   = Queue("engine-tests")
	holdQueue   = Queue("engine-hold")
	testKind    = Kind("test.probe")
	stopBudget  = 5 * time.Second
	payloadJSON = `{"turnID":"t-1","count":2}`
)

// Test fault codes and details follow the repository's code grammar like
// every other code.
const (
	testDecodeCode   = "TEST-PAYLOAD-DECODE"
	testDecodeDetail = "the test payload could not be decoded"
)

// testSettings returns the engine's standard test settings. The heartbeat is
// deliberately indivisible by the poll interval, so reaper ticks and claimer
// ticks never share a fake instant: a recovered job then always has a
// claimer-free window in which the pending state is observable.
func testSettings() Settings {
	return Settings{
		Slots:               4,
		Queues:              []Queue{testQueue},
		Lease:               30 * time.Second,
		Heartbeat:           13 * time.Second,
		Poll:                2 * time.Second,
		BatchSize:           8,
		DrainReserve:        1 * time.Second,
		SnoozeLimit:         3,
		MaintenanceInterval: 90 * time.Second,
		Retention:           5 * time.Minute,
	}
}

// technicalPayload is a clean technical payload shape: identifiers and counts
// only, exactly what registration must accept.
type technicalPayload struct {
	OwnerID string
	TurnID  string
	Count   int
}

// technicalPolicy returns a valid repeatable policy for the served queue.
func technicalPolicy() Policy {
	return Policy{
		Queue:       testQueue,
		Priority:    5,
		Timeout:     30 * time.Second,
		MaxAttempts: 3,
		BackoffBase: time.Second,
		BackoffCap:  10 * time.Second,
		Effect:      EffectRepeatable,
	}
}

// jsonDecoder decodes version-1 JSON payloads into the technical payload.
func jsonDecoder() Decoder {
	return func(version int, payload []byte) (any, error) {
		if version != 1 {
			return nil, faults.New(faults.CategoryValidation, testDecodeCode, testDecodeDetail)
		}
		var decoded technicalPayload
		if err := json.Unmarshal(payload, &decoded); err != nil {
			return nil, faults.Wrap(err, faults.CategoryValidation, testDecodeCode, testDecodeDetail)
		}
		return decoded, nil
	}
}

// kindRegistration builds one complete registration around a handler.
func kindRegistration(kind Kind, policy Policy, handle Handler) Registration {
	return Registration{
		Kind:        kind,
		Policy:      policy,
		PayloadType: func() any { return technicalPayload{} },
		Decode:      jsonDecoder(),
		Handle:      handle,
	}
}

// doneHandler reports Done.
func doneHandler() Handler {
	return func(context.Context, Run) Result { return Result{Outcome: OutcomeDone} }
}

// engineHarness collects what one test needs around one engine: the engine,
// the raw memory store for record and attempt inspection, the captured log
// buffer, the release channel every blocking handler selects on so cleanup
// can end the bubble without a stranded goroutine, and, when metrics are
// asserted, the manual reader the meter was built from.
type engineHarness struct {
	engine  *Engine
	store   *memstore.Store
	log     *bytes.Buffer
	release chan struct{}
	once    sync.Once
	reader  *sdkmetric.ManualReader
}

// engineParts names what a test varies when assembling an engine harness.
// Every field is optional except regs.
type engineParts struct {
	settings Settings
	regs     []Registration
	// wrap substitutes the store the engine consumes; the harness keeps the
	// raw memory store the wrapper must be built around.
	wrap func(*memstore.Store) jobmodel.Store
	// meter and reader wire metric assertions; nil meter means the noop one.
	meter  otelmetric.Meter
	reader *sdkmetric.ManualReader
	// log substitutes the captured log buffer.
	log *bytes.Buffer
	// release substitutes the channel cleanup closes to end blocked test
	// handlers; nil means the harness creates a fresh one.
	release chan struct{}
	opts    []Option
}

// buildEngine assembles one engine over a fresh memory store on the current
// clock and registers the cleanup that keeps every test bubble goroutine-free
// at exit: release any blocked handler, stop the engine within a bounded
// budget, and only then hand the bubble back.
func buildEngine(t *testing.T, parts engineParts) *engineHarness {
	t.Helper()
	settings := parts.settings
	if len(settings.Queues) == 0 {
		settings = testSettings()
	}
	logBuffer := parts.log
	if logBuffer == nil {
		logBuffer = &bytes.Buffer{}
	}
	logger, err := logging.New(slog.LevelDebug, logBuffer)
	if err != nil {
		t.Fatalf("construct logger: %v", err)
	}
	store, err := memstore.New(time.Now)
	if err != nil {
		t.Fatalf("construct memory store: %v", err)
	}
	consumed := jobmodel.Store(store)
	if parts.wrap != nil {
		consumed = parts.wrap(store)
	}
	registry := NewRegistry()
	for _, reg := range parts.regs {
		if err := registry.Register(reg); err != nil {
			t.Fatalf("register kind %s: %v", reg.Kind, err)
		}
	}
	meter := parts.meter
	if meter == nil {
		meter = metricnoop.NewMeterProvider().Meter("waxprep-jobs-engine-test")
	}
	engine, err := New(settings, consumed, registry, logger, meter, parts.opts...)
	if err != nil {
		t.Fatalf("construct engine: %v", err)
	}
	harness := &engineHarness{
		engine:  engine,
		store:   store,
		log:     logBuffer,
		release: parts.release,
		reader:  parts.reader,
	}
	if harness.release == nil {
		harness.release = make(chan struct{})
	}
	t.Cleanup(func() {
		// Blocked handlers must leave first: a stubborn handler ignoring its
		// context could otherwise hold a goroutine in the bubble forever.
		harness.once.Do(func() { close(harness.release) })
		ctx, cancel := context.WithTimeout(context.Background(), stopBudget)
		defer cancel()
		// Stop is a no-op for an engine that never started or already stopped.
		_ = engine.Stop(ctx)
		if harness.reader != nil {
			_ = harness.reader.Shutdown(context.Background())
		}
	})
	return harness
}

// metricEngineParts returns engine parts wired to a manual metric reader, so
// counter assertions can read what the engine recorded.
func metricEngineParts(regs []Registration, opts ...Option) (engineParts, *sdkmetric.ManualReader) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	return engineParts{
		regs:   regs,
		meter:  provider.Meter("waxprep-jobs-engine-test"),
		reader: reader,
		opts:   opts,
	}, reader
}

// counterTotal collects the reader and sums every data point of the named
// counter, so tests assert the engine recorded the metric at all.
func counterTotal(t *testing.T, reader *sdkmetric.ManualReader, name string) int64 {
	t.Helper()
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &collected); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}
	var total int64
	for _, scope := range collected.ScopeMetrics {
		for _, metric := range scope.Metrics {
			if metric.Name != name {
				continue
			}
			sum, ok := metric.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("metric %s is not an int64 sum", name)
			}
			for _, point := range sum.DataPoints {
				total += point.Value
			}
		}
	}
	return total
}

// mustStart starts the engine.
func mustStart(t *testing.T, engine *Engine) {
	t.Helper()
	if err := engine.Start(context.Background()); err != nil {
		t.Fatalf("start engine: %v", err)
	}
}

// stopEngine stops the engine within the budget and proves Stop honoured it.
func stopEngine(t *testing.T, engine *Engine, budget time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	started := time.Now()
	if err := engine.Stop(ctx); err != nil {
		t.Fatalf("stop engine: %v", err)
	}
	if elapsed := time.Since(started); elapsed > budget {
		t.Fatalf("stop exceeded its budget: %s > %s", elapsed, budget)
	}
}

// enqueue stores one payload of the kind at the current time.
func enqueue(t *testing.T, engine *Engine, kind Kind, payload []byte) JobID {
	t.Helper()
	id, err := engine.Enqueue(context.Background(), EnqueueRequest{
		Kind:           kind,
		PayloadVersion: 1,
		Payload:        payload,
		RunAt:          time.Now(),
	})
	if err != nil {
		t.Fatalf("enqueue %s: %v", kind, err)
	}
	return id
}

// getJob reads one record and proves it exists.
func getJob(t *testing.T, store *memstore.Store, id JobID) Job {
	t.Helper()
	job, err := store.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("get job: %v", err)
	}
	return job
}

// attemptRows reads one job's attempt history.
func attemptRows(t *testing.T, store *memstore.Store, id JobID) []Attempt {
	t.Helper()
	rows, err := store.Attempts(context.Background(), id)
	if err != nil {
		t.Fatalf("read attempts: %v", err)
	}
	return rows
}

// jobStateIs returns a wait condition for the job reaching the state.
func jobStateIs(store *memstore.Store, id JobID, want State) func() bool {
	return func() bool {
		job, err := store.Get(context.Background(), id)
		return err == nil && job.State == want
	}
}

// waitFor polls the condition on the bubble clock until it holds, and fails
// the test when the fake-time budget runs out first. It only runs inside a
// synctest bubble because synctest.Sleep settles every other goroutine
// between samples, which is what makes the observation deterministic.
func waitFor(t *testing.T, what string, budget time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(budget)
	for !cond() {
		if !time.Now().Before(deadline) {
			if cond() {
				return
			}
			t.Fatalf("timed out waiting for %s", what)
		}
		synctest.Sleep(10 * time.Millisecond)
	}
}

// faultCodeOf proves the error carries exactly the wanted fault code.
func faultCodeOf(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected a fault with code %s, got nil", want)
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != want {
		t.Fatalf("expected fault code %s, got %q (ok=%v)", want, code, ok)
	}
}

// fakePropagator is a test-only trace-context propagator: Inject writes a
// fixed traceparent under the trace-context header, Extract restores nothing.
// It exists so the enqueue test can prove the engine captured the traceparent
// through the propagator seam without any real tracing. The field name stays
// clear of secret keywords on purpose, as does the constant that feeds it: the
// nightly secret scan carries no allowlist by design, and a high-entropy sample
// value beside a keyword-shaped name reads to it as a committed credential.
type fakePropagator struct {
	traceParent string
}

// Inject writes the fixed traceparent into the carrier under the engine's
// declared trace-context header.
func (p fakePropagator) Inject(_ context.Context, carrier propagation.TextMapCarrier) {
	carrier.Set(traceParentHeader, p.traceParent)
}

// Extract leaves the context alone; the tests never restore a span.
func (p fakePropagator) Extract(ctx context.Context, _ propagation.TextMapCarrier) context.Context {
	return ctx
}

// Fields names the one header this propagator carries.
func (p fakePropagator) Fields() []string {
	return []string{traceParentHeader}
}

// flakyClaimStore can be told to fail every claim, which withdraws the
// engine's readiness until a later successful pass restores it.
type flakyClaimStore struct {
	*memstore.Store
	failClaims atomic.Bool
}

// Claim answers the injected failure while armed, and otherwise delegates.
func (s *flakyClaimStore) Claim(ctx context.Context, req jobmodel.ClaimRequest) (jobmodel.Job, bool, error) {
	if s.failClaims.Load() {
		return jobmodel.Job{}, false,
			faults.New(faults.CategoryDependency, "TEST-CLAIM-UNAVAILABLE", "the test store refuses claims")
	}
	return s.Store.Claim(ctx, req)
}

// TestEnqueueRejectsUnknownKind proves an enqueue for an unregistered kind is
// a validation fault with the engine's stable code.
func TestEnqueueRejectsUnknownKind(t *testing.T) {
	h := buildEngine(t, engineParts{regs: []Registration{
		kindRegistration(testKind, technicalPolicy(), doneHandler()),
	}})
	_, err := h.engine.Enqueue(context.Background(), EnqueueRequest{
		Kind:    Kind("test.missing"),
		Payload: []byte(payloadJSON),
		RunAt:   time.Now(),
	})
	if code, ok := faults.CodeOf(err); !ok || code != "JOBS-UNKNOWN-KIND" {
		t.Fatalf("enqueue of an unregistered kind must fail with JOBS-UNKNOWN-KIND, got (%q, %v)", code, err)
	}
}

// TestEnqueueRejectsZeroRunAt proves a job without a run time cannot be
// scheduled honestly, per the engine's enqueue contract.
func TestEnqueueRejectsZeroRunAt(t *testing.T) {
	h := buildEngine(t, engineParts{regs: []Registration{
		kindRegistration(testKind, technicalPolicy(), doneHandler()),
	}})
	_, err := h.engine.Enqueue(context.Background(), EnqueueRequest{
		Kind:    testKind,
		Payload: []byte(payloadJSON),
	})
	if code, ok := faults.CodeOf(err); !ok || code != "JOBS-ENQUEUE-INVALID" {
		t.Fatalf("enqueue without a run time must fail with JOBS-ENQUEUE-INVALID, got (%q, %v)", code, err)
	}
}

// TestEnqueueBuildsRecordFromPolicy proves the stored record carries every
// policy-derived field and starts pending: the composition root never sets
// them, so the engine must.
func TestEnqueueBuildsRecordFromPolicy(t *testing.T) {
	policy := technicalPolicy()
	policy.Priority = 7
	policy.MaxAttempts = 4
	policy.Effect = EffectOnceOnly
	h := buildEngine(t, engineParts{regs: []Registration{
		kindRegistration(testKind, policy, doneHandler()),
	}})
	before := time.Now()
	id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
	job := getJob(t, h.store, id)
	if job.Kind != testKind {
		t.Fatalf("record kind = %q, want %q", job.Kind, testKind)
	}
	if job.State != StatePending {
		t.Fatalf("record state = %q, want pending", job.State)
	}
	if job.Queue != policy.Queue || job.Priority != policy.Priority {
		t.Fatalf("record queue/priority = %q/%d, want %q/%d",
			job.Queue, job.Priority, policy.Queue, policy.Priority)
	}
	if job.MaxAttempts != policy.MaxAttempts {
		t.Fatalf("record max attempts = %d, want %d", job.MaxAttempts, policy.MaxAttempts)
	}
	if job.EffectSafety != policy.Effect {
		t.Fatalf("record effect safety = %q, want %q", job.EffectSafety, policy.Effect)
	}
	if job.PayloadVersion != 1 || string(job.Payload) != payloadJSON {
		t.Fatalf("record payload = %q v%d, want the enqueued bytes", job.Payload, job.PayloadVersion)
	}
	if job.Attempts != 0 || job.Refunds != 0 || job.Snoozes != 0 {
		t.Fatalf("fresh record counters attempts=%d refunds=%d snoozes=%d, want all zero",
			job.Attempts, job.Refunds, job.Snoozes)
	}
	if job.CreatedAt.Before(before) || job.UpdatedAt.Before(before) {
		t.Fatalf("record timestamps %v/%v predate the enqueue %v",
			job.CreatedAt, job.UpdatedAt, before)
	}
	depth, err := h.store.Depth(context.Background(), DepthRequest{Queues: []Queue{testQueue}})
	if err != nil {
		t.Fatalf("read depth: %v", err)
	}
	if depth[testQueue] != 1 {
		t.Fatalf("queue depth = %d, want 1", depth[testQueue])
	}
}

// TestEnqueueIdempotentKeyReturnsFirstID proves a re-enqueue of the same
// kind, key and payload answers the first record's identifier and stores no
// second row.
func TestEnqueueIdempotentKeyReturnsFirstID(t *testing.T) {
	h := buildEngine(t, engineParts{regs: []Registration{
		kindRegistration(testKind, technicalPolicy(), doneHandler()),
	}})
	request := EnqueueRequest{
		Kind:           testKind,
		PayloadVersion: 1,
		Payload:        []byte(payloadJSON),
		RunAt:          time.Now(),
		IdempotencyKey: "idem-1",
	}
	first, err := h.engine.Enqueue(context.Background(), request)
	if err != nil {
		t.Fatalf("first enqueue: %v", err)
	}
	second, err := h.engine.Enqueue(context.Background(), request)
	if err != nil {
		t.Fatalf("second enqueue: %v", err)
	}
	if second != first {
		t.Fatalf("idempotent re-enqueue returned %v, want the first id", second)
	}
	depth, err := h.store.Depth(context.Background(), DepthRequest{Queues: []Queue{testQueue}})
	if err != nil {
		t.Fatalf("read depth: %v", err)
	}
	if depth[testQueue] != 1 {
		t.Fatalf("queue depth after re-enqueue = %d, want 1 (no duplicate row)", depth[testQueue])
	}
}

// TestEnqueueIdempotencyConflictPropagates proves reusing a key with a
// different payload surfaces the store's sentinel unchanged, so callers can
// branch on it with errors.Is.
func TestEnqueueIdempotencyConflictPropagates(t *testing.T) {
	h := buildEngine(t, engineParts{regs: []Registration{
		kindRegistration(testKind, technicalPolicy(), doneHandler()),
	}})
	base := EnqueueRequest{
		Kind:           testKind,
		PayloadVersion: 1,
		Payload:        []byte(payloadJSON),
		RunAt:          time.Now(),
		IdempotencyKey: "idem-conflict",
	}
	if _, err := h.engine.Enqueue(context.Background(), base); err != nil {
		t.Fatalf("first enqueue: %v", err)
	}
	conflicting := base
	conflicting.Payload = []byte(`{"turnID":"t-2","count":2}`)
	_, err := h.engine.Enqueue(context.Background(), conflicting)
	if !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("expected ErrIdempotencyConflict, got %v", err)
	}
}

// TestEnqueueCapturesTraceParent proves the engine captures the parent trace
// context through the propagator seam at enqueue time: the fake propagator
// writes a fixed traceparent, and the stored record must carry it.
func TestEnqueueCapturesTraceParent(t *testing.T) {
	const sampleTraceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	h := buildEngine(t, engineParts{
		regs: []Registration{kindRegistration(testKind, technicalPolicy(), doneHandler())},
		opts: []Option{WithPropagator(fakePropagator{traceParent: sampleTraceparent})},
	})
	id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
	job := getJob(t, h.store, id)
	if job.TraceParent != sampleTraceparent {
		t.Fatalf("record trace parent = %q, want the injected traceparent", job.TraceParent)
	}
}

// TestNewRejectsInvalidCollaborators proves construction fails closed on each
// missing collaborator and on invalid settings, before anything runs.
func TestNewRejectsInvalidCollaborators(t *testing.T) {
	logger, err := logging.New(slog.LevelDebug, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("construct logger: %v", err)
	}
	store, err := memstore.New(time.Now)
	if err != nil {
		t.Fatalf("construct memory store: %v", err)
	}
	freshRegistry := func() *Registry {
		registry := NewRegistry()
		if err := registry.Register(kindRegistration(testKind, technicalPolicy(), doneHandler())); err != nil {
			t.Fatalf("register kind: %v", err)
		}
		return registry
	}
	invalidSlots := testSettings()
	invalidSlots.Slots = 0
	cases := []struct {
		name     string
		settings Settings
		store    Store
		registry *Registry
		logger   *logging.Logger
		meter    otelmetric.Meter
		want     string
	}{
		{name: "invalid settings", settings: invalidSlots, store: store, registry: freshRegistry(),
			logger: logger, meter: metricnoop.NewMeterProvider().Meter("waxprep-jobs-engine-test"), want: "JOBS-INVALID-SETTINGS"},
		{name: "nil store", settings: testSettings(), registry: freshRegistry(),
			logger: logger, meter: metricnoop.NewMeterProvider().Meter("waxprep-jobs-engine-test"), want: "JOBS-NIL-STORE"},
		{name: "nil registry", settings: testSettings(), store: store,
			logger: logger, meter: metricnoop.NewMeterProvider().Meter("waxprep-jobs-engine-test"), want: "JOBS-NIL-REGISTRY"},
		{name: "nil logger", settings: testSettings(), store: store, registry: freshRegistry(),
			meter: metricnoop.NewMeterProvider().Meter("waxprep-jobs-engine-test"), want: "JOBS-NIL-LOGGER"},
		{name: "nil meter", settings: testSettings(), store: store, registry: freshRegistry(),
			logger: logger, want: "JOBS-NIL-METER"},
	}
	for _, c := range cases {
		_, err := New(c.settings, c.store, c.registry, c.logger, c.meter)
		if err == nil {
			t.Fatalf("%s: expected a construction fault", c.name)
		}
		faultCodeOf(t, err, c.want)
	}
}

// TestEngineLifecycleGuards proves the start and stop state machine: stop
// before start is a no-op, a second start is refused, stop is idempotent,
// and a stopped engine refuses to restart.
func TestEngineLifecycleGuards(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := buildEngine(t, engineParts{regs: []Registration{
			kindRegistration(testKind, technicalPolicy(), doneHandler()),
		}})
		if err := h.engine.Stop(context.Background()); err != nil {
			t.Fatalf("stop before start must be a no-op, got %v", err)
		}
		mustStart(t, h.engine)
		faultCodeOf(t, h.engine.Start(context.Background()), "JOBS-START-STATE")
		stopEngine(t, h.engine, stopBudget)
		if err := h.engine.Stop(context.Background()); err != nil {
			t.Fatalf("second stop must be a no-op, got %v", err)
		}
		faultCodeOf(t, h.engine.Start(context.Background()), "JOBS-START-STATE")
	})
}

// TestReportReadinessStates proves the readiness verdicts: not ready before
// start, ready while running, withdrawn when the store starts failing claims,
// and restored by a later successful pass.
func TestReportReadinessStates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var inner *flakyClaimStore
		h := buildEngine(t, engineParts{
			regs: []Registration{kindRegistration(testKind, technicalPolicy(), doneHandler())},
			wrap: func(m *memstore.Store) jobmodel.Store {
				inner = &flakyClaimStore{Store: m}
				return inner
			},
		})
		if report := h.engine.Report(context.Background()); report.Ready {
			t.Fatal("engine must not report ready before start")
		}
		mustStart(t, h.engine)
		if report := h.engine.Report(context.Background()); !report.Ready {
			t.Fatalf("running engine must report ready, got %q", report.Detail)
		}
		inner.failClaims.Store(true)
		waitFor(t, "readiness withdrawn after failed claims", 30*time.Second,
			func() bool { return !h.engine.Report(context.Background()).Ready })
		if report := h.engine.Report(context.Background()); report.Detail != detailReportStoreFailed {
			t.Fatalf("withdrawn readiness detail = %q, want %q", report.Detail, detailReportStoreFailed)
		}
		inner.failClaims.Store(false)
		waitFor(t, "readiness restored", 30*time.Second,
			func() bool { return h.engine.Report(context.Background()).Ready })
		if report := h.engine.Report(context.Background()); report.Detail != detailReportReady {
			t.Fatalf("restored readiness detail = %q, want %q", report.Detail, detailReportReady)
		}
		stopEngine(t, h.engine, stopBudget)
	})
}

// TestFutureRunAtNotClaimedUntilDue proves the claimer respects the run time:
// a job scheduled in the future stays pending until its time arrives, and no
// early claim ever starts the handler.
func TestFutureRunAtNotClaimedUntilDue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var runs atomic.Int32
		var firstStart atomic.Value
		h := buildEngine(t, engineParts{regs: []Registration{
			kindRegistration(testKind, technicalPolicy(), func(context.Context, Run) Result {
				runs.Add(1)
				firstStart.CompareAndSwap(nil, time.Now())
				return Result{Outcome: OutcomeDone}
			}),
		}})
		due := time.Now().Add(30 * time.Second)
		id, err := h.engine.Enqueue(context.Background(), EnqueueRequest{
			Kind:           testKind,
			PayloadVersion: 1,
			Payload:        []byte(payloadJSON),
			RunAt:          due,
		})
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		mustStart(t, h.engine)
		// Ten seconds of polls and claimer ticks must leave the job pending.
		synctest.Sleep(10 * time.Second)
		job := getJob(t, h.store, id)
		if job.State != StatePending {
			t.Fatalf("job state before due = %q, want pending", job.State)
		}
		if runs.Load() != 0 {
			t.Fatalf("handler ran %d times before the job was due", runs.Load())
		}
		waitFor(t, "job claimed once due", 30*time.Second, jobStateIs(h.store, id, StateSucceeded))
		started, ok := firstStart.Load().(time.Time)
		if !ok {
			t.Fatal("handler never recorded its start time")
		}
		if started.Before(due) {
			t.Fatalf("handler started at %v, before the run time %v", started, due)
		}
		if runs.Load() != 1 {
			t.Fatalf("handler ran %d times, want exactly one", runs.Load())
		}
	})
}

// TestPrivacyNeverLogsPayloadOrCause proves the privacy boundary end to end:
// a payload carrying a distinctive sentinel and faults whose wrapped and
// plain cause messages carry other sentinels run through the full logging
// pipeline, and no sentinel reaches the log destination.
func TestPrivacyNeverLogsPayloadOrCause(t *testing.T) {
	const (
		payloadSentinel = "zz-payload-sentinel-9f3a"
		wrappedCause    = "zz-wrapped-cause-77ce"
		plainCause      = "zz-plain-cause-31d0"
	)
	synctest.Test(t, func(t *testing.T) {
		h := buildEngine(t, engineParts{regs: []Registration{
			kindRegistration(Kind("test.privacy-wrapped"), technicalPolicy(), func(context.Context, Run) Result {
				return Result{Fault: faults.Wrap(errors.New(wrappedCause),
					faults.CategoryValidation, "TEST-PRIVACY-WRAPPED", "privacy probe faulted")}
			}),
			kindRegistration(Kind("test.privacy-plain"), technicalPolicy(), func(context.Context, Run) Result {
				return Result{Fault: errors.New(plainCause)}
			}),
		}})
		payload := []byte(`{"turnID":"` + payloadSentinel + `","count":1}`)
		wrapped := enqueue(t, h.engine, Kind("test.privacy-wrapped"), payload)
		plain := enqueue(t, h.engine, Kind("test.privacy-plain"), payload)
		mustStart(t, h.engine)
		waitFor(t, "wrapped-cause job failed", 30*time.Second, jobStateIs(h.store, wrapped, StateFailed))
		waitFor(t, "plain-error job failed", 30*time.Second, jobStateIs(h.store, plain, StateFailed))
		stopEngine(t, h.engine, stopBudget)
		written := h.log.Bytes()
		for _, leak := range []string{payloadSentinel, wrappedCause, plainCause} {
			if bytes.Contains(written, []byte(leak)) {
				t.Fatalf("log output leaked the sentinel %q", leak)
			}
		}
		// The fault codes must be present, so the absent sentinels prove the
		// redaction worked, not that the events were never logged.
		if !bytes.Contains(written, []byte("TEST-PRIVACY-WRAPPED")) {
			t.Fatal("expected the wrapped fault code in the log output")
		}
		if !bytes.Contains(written, []byte("JOBS-UNCLASSIFIED")) {
			t.Fatal("expected the unclassified fault code in the log output")
		}
	})
}

// TestTelemetryNoopMeterFullCycle proves the instruments initialise from the
// noop meter and a complete run records without panic, which is the minimum
// the meter injection promises.
func TestTelemetryNoopMeterFullCycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := buildEngine(t, engineParts{
			regs:  []Registration{kindRegistration(testKind, technicalPolicy(), doneHandler())},
			meter: metricnoop.NewMeterProvider().Meter("waxprep-jobs-engine-test"),
		})
		id := enqueue(t, h.engine, testKind, []byte(payloadJSON))
		mustStart(t, h.engine)
		waitFor(t, "job succeeded under the noop meter", 30*time.Second, jobStateIs(h.store, id, StateSucceeded))
		stopEngine(t, h.engine, stopBudget)
		rows := attemptRows(t, h.store, id)
		if len(rows) != 1 || rows[0].Outcome != AttemptSucceeded {
			t.Fatalf("attempt rows = %+v, want one succeeded attempt", rows)
		}
	})
}
