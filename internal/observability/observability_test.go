package observability

import (
	"context"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"

	"go.opentelemetry.io/otel/propagation"
	oteltrace "go.opentelemetry.io/otel/trace"
)

// Test vocabulary, declared as named constants: fixed technical states stay
// declared and reviewable instead of scattered as inline literals.
const (
	contentTypeHeader  = "Content-Type"
	contentTypeProto   = "application/x-protobuf"
	traceparentKey     = "traceparent"
	baggageKey         = "baggage"
	testScope          = metricNamespace + "/test"
	testSpanName       = "flush-probe-span"
	testCounterName    = metricNamespace + "_test_operations"
	sampleTraceparent  = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	sampleTraceIDHex   = "4bf92f3577b34da6a3ce929d0e0e4736"
	smuggledBaggage    = "student-id=42,credential=hunter2"
	flushProbeDeadline = 5 * time.Second
)

// Byte images of the sample trace and span identifiers. Array literals are
// not constants in Go, so they are declared once as fixed test data.
var (
	roundTripTraceBytes = [16]byte{0x4b, 0xf9, 0x2f, 0x35, 0x77, 0xb3, 0x4d,
		0xa6, 0xa3, 0xce, 0x92, 0x9d, 0x0e, 0x0e, 0x47, 0x36}
	roundTripSpanBytes = [8]byte{0x00, 0xf0, 0x67, 0xaa, 0x0b, 0xa9, 0x02, 0xb7}
)

// recordedPost is one observed OTLP request.
type recordedPost struct {
	method      string
	bodyLen     int
	contentType string
}

// otlpRecorder stands in for a collector: it records every request's path,
// method, body length and content type, and answers 200 with an empty body,
// which is how a collector accepts an export. It does not parse protobuf:
// the contract under test is path, non-empty body and content type.
type otlpRecorder struct {
	mu   sync.Mutex
	seen map[string][]recordedPost
}

// newOTLPRecorder returns a ready recorder.
func newOTLPRecorder() *otlpRecorder {
	return &otlpRecorder{seen: make(map[string][]recordedPost)}
}

// serveHTTP records one export request and accepts it.
func (rec *otlpRecorder) serveHTTP(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "request body could not be read", http.StatusBadRequest)
		return
	}
	rec.mu.Lock()
	rec.seen[r.URL.Path] = append(rec.seen[r.URL.Path], recordedPost{
		method:      r.Method,
		bodyLen:     len(data),
		contentType: r.Header.Get(contentTypeHeader),
	})
	rec.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

// posts returns a copy of the requests recorded for one path.
func (rec *otlpRecorder) posts(path string) []recordedPost {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return append([]recordedPost(nil), rec.seen[path]...)
}

func TestDisabledSystemIsInertAndUsable(t *testing.T) {
	sys, err := New(context.Background(), Settings{})
	if err != nil {
		t.Fatalf("zero-value settings must construct without error, got %v", err)
	}
	if sys == nil {
		t.Fatal("New must return a system for disabled settings")
	}

	// A no-op tracer is usable: a span can be created and ended.
	_, span := sys.Tracer(testScope).Start(context.Background(), testSpanName)
	if span == nil {
		t.Fatal("disabled system must hand out a usable tracer")
	}
	if span.SpanContext().IsValid() {
		t.Fatalf("no-op span must carry an invalid span context, got trace %s span %s",
			span.SpanContext().TraceID(), span.SpanContext().SpanID())
	}
	span.End()

	// A no-op meter is usable: a counter accepts a value.
	counter, counterErr := sys.Meter(testScope).Int64Counter(testCounterName)
	if counterErr != nil {
		t.Fatalf("disabled meter must create instruments, got %v", counterErr)
	}
	counter.Add(context.Background(), 1)

	// The inert system counts nothing and flushes and stops cleanly.
	if got := sys.ExportFailures(); got != 0 {
		t.Fatalf("disabled system counted %d export failures, want 0", got)
	}
	if err := sys.ForceFlush(context.Background()); err != nil {
		t.Fatalf("ForceFlush on a disabled system must be nil, got %v", err)
	}
	if err := sys.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown on a disabled system must be nil, got %v", err)
	}
	if err := sys.Shutdown(context.Background()); err != nil {
		t.Fatalf("second Shutdown must stay nil, got %v", err)
	}

	// The propagator still extracts a traceparent header: inert telemetry
	// must not mean broken propagation.
	carrier := propagation.MapCarrier{traceparentKey: sampleTraceparent}
	extracted := sys.Propagator().Extract(context.Background(), carrier)
	sc := oteltrace.SpanContextFromContext(extracted)
	if !sc.IsValid() {
		t.Fatal("propagator must extract a valid span context from a traceparent header")
	}
	if got := sc.TraceID().String(); got != sampleTraceIDHex {
		t.Fatalf("extracted trace id = %s, want %s", got, sampleTraceIDHex)
	}
	if !sc.IsRemote() {
		t.Fatal("extracted span context must be remote")
	}
	if !sc.TraceFlags().IsSampled() {
		t.Fatal("extracted span context must keep the sampled flag")
	}
}

func TestPropagatorCarriesTraceContextOnly(t *testing.T) {
	sys, err := New(context.Background(), Settings{})
	if err != nil {
		t.Fatalf("disabled settings must construct, got %v", err)
	}
	prop := sys.Propagator()

	fields := prop.Fields()
	var hasTraceparent, hasBaggage bool
	for _, field := range fields {
		switch field {
		case traceparentKey:
			hasTraceparent = true
		case baggageKey:
			hasBaggage = true
		}
	}
	if !hasTraceparent {
		t.Fatalf("propagator fields %v must carry traceparent", fields)
	}
	if hasBaggage {
		t.Fatalf("propagator fields %v must not carry baggage", fields)
	}

	injected := oteltrace.NewSpanContext(oteltrace.SpanContextConfig{
		TraceID:    oteltrace.TraceID(roundTripTraceBytes),
		SpanID:     oteltrace.SpanID(roundTripSpanBytes),
		TraceFlags: oteltrace.FlagsSampled,
	})
	source := oteltrace.ContextWithSpanContext(context.Background(), injected)
	outbound := propagation.MapCarrier{}
	prop.Inject(source, outbound)
	if _, ok := outbound[traceparentKey]; !ok {
		t.Fatalf("injected carrier %v lacks traceparent", outbound)
	}

	// A baggage header smuggled onto an inbound request must not survive
	// the propagator: extraction is TraceContext only, so a re-injection
	// of the extracted context carries no baggage keys.
	inbound := propagation.MapCarrier{}
	for key, value := range outbound {
		inbound[key] = value
	}
	inbound[baggageKey] = smuggledBaggage
	returned := propagation.MapCarrier{}
	prop.Inject(prop.Extract(context.Background(), inbound), returned)
	if _, ok := returned[baggageKey]; ok {
		t.Fatal("propagator must not extract or re-inject baggage")
	}
	if _, ok := returned[traceparentKey]; !ok {
		t.Fatal("traceparent must survive the extract and inject round trip")
	}
	roundTripped := oteltrace.SpanContextFromContext(prop.Extract(context.Background(), inbound))
	if roundTripped.TraceID() != injected.TraceID() || roundTripped.SpanID() != injected.SpanID() {
		t.Fatalf("round-tripped trace = %s span %s, want trace %s span %s",
			roundTripped.TraceID(), roundTripped.SpanID(), injected.TraceID(), injected.SpanID())
	}
}

func TestBuildResourceDeclaresServiceIdentity(t *testing.T) {
	res := buildResource()
	if res == nil {
		t.Fatal("buildResource must return a resource")
	}
	attrs := res.Attributes()
	found := false
	for _, attr := range attrs {
		if string(attr.Key) != serviceKey {
			continue
		}
		found = true
		if attr.Value.Emit() != serviceName {
			t.Fatalf("service attribute = %q, want %q", attr.Value.Emit(), serviceName)
		}
	}
	if !found {
		t.Fatalf("resource attributes %v lack %s", attrs, serviceKey)
	}
	if got := res.SchemaURL(); got != resourceSchemaURL {
		t.Fatalf("resource schema URL = %q, want %q", got, resourceSchemaURL)
	}
}

func TestEndpointURLJoinsSignalPaths(t *testing.T) {
	cases := []struct {
		name       string
		base       string
		signalPath string
		want       string
	}{
		{"plain base", "http://127.0.0.1:4318", tracesPath, "http://127.0.0.1:4318/v1/traces"},
		{"trailing slash", "http://127.0.0.1:4318/", metricsPath, "http://127.0.0.1:4318/v1/metrics"},
		{"https base", "https://collector.example", tracesPath, "https://collector.example/v1/traces"},
	}
	for _, tc := range cases {
		if got := endpointURL(tc.base, tc.signalPath); got != tc.want {
			t.Fatalf("%s: endpointURL(%q, %q) = %q, want %q", tc.name, tc.base, tc.signalPath, got, tc.want)
		}
	}
}

func TestNewRejectsMalformedEnabledSettings(t *testing.T) {
	valid := Settings{
		Enabled:        true,
		Endpoint:       "http://127.0.0.1:4318",
		SampleRatio:    1,
		ExportInterval: time.Second,
		ExportTimeout:  time.Second,
		QueueLimit:     64,
		BatchLimit:     32,
	}
	cases := []struct {
		name   string
		mutate func(s *Settings)
	}{
		{"empty endpoint", func(s *Settings) { s.Endpoint = "" }},
		{"unsupported scheme", func(s *Settings) { s.Endpoint = "ftp://collector.example" }},
		{"empty host", func(s *Settings) { s.Endpoint = "http://" }},
		{"embedded credentials", func(s *Settings) { s.Endpoint = "http://user:token@127.0.0.1:4318" }},
		{"query string", func(s *Settings) { s.Endpoint = "http://127.0.0.1:4318?debug=1" }},
		{"fragment", func(s *Settings) { s.Endpoint = "http://127.0.0.1:4318#signals" }},
		{"signal path", func(s *Settings) { s.Endpoint = "http://127.0.0.1:4318/v1/metrics" }},
		{"ratio below range", func(s *Settings) { s.SampleRatio = -0.1 }},
		{"ratio above range", func(s *Settings) { s.SampleRatio = 1.5 }},
		{"ratio not a number", func(s *Settings) { s.SampleRatio = math.NaN() }},
		{"interval zero", func(s *Settings) { s.ExportInterval = 0 }},
		{"timeout zero", func(s *Settings) { s.ExportTimeout = 0 }},
		{"queue zero", func(s *Settings) { s.QueueLimit = 0 }},
		{"batch zero", func(s *Settings) { s.BatchLimit = 0 }},
		{"batch above queue", func(s *Settings) { s.QueueLimit = 4; s.BatchLimit = 8 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := valid
			tc.mutate(&s)
			sys, err := New(context.Background(), s)
			if err == nil {
				t.Fatalf("malformed settings must fail construction: %s", tc.name)
			}
			if sys != nil {
				t.Fatal("failed construction must return no system")
			}
			code, ok := faults.CodeOf(err)
			if !ok {
				t.Fatalf("error %v must carry a fault code", err)
			}
			if code != codeInvalidSettings {
				t.Fatalf("fault code = %s, want %s", code, codeInvalidSettings)
			}
			var f *faults.Fault
			if !errors.As(err, &f) {
				t.Fatalf("error %v must be a fault", err)
			}
			if f.Category() != faults.CategoryConfiguration {
				t.Fatalf("fault category = %s, want %s", f.Category(), faults.CategoryConfiguration)
			}
		})
	}
}

func TestEnabledSystemExportsOverOTLPHTTP(t *testing.T) {
	rec := newOTLPRecorder()
	receiver := httptest.NewServer(http.HandlerFunc(rec.serveHTTP))
	defer receiver.Close()

	sys, err := New(context.Background(), Settings{
		Enabled:        true,
		Endpoint:       receiver.URL,
		SampleRatio:    1,
		ExportInterval: 100 * time.Millisecond,
		ExportTimeout:  2 * time.Second,
		QueueLimit:     64,
		BatchLimit:     32,
	})
	if err != nil {
		t.Fatalf("enabled system must construct against a live receiver, got %v", err)
	}

	flushCtx, cancel := context.WithTimeout(context.Background(), flushProbeDeadline)
	defer cancel()

	_, span := sys.Tracer(testScope).Start(context.Background(), testSpanName)
	if !span.IsRecording() {
		t.Fatal("a sampled root span must record")
	}
	span.End()
	if err := sys.ForceFlush(flushCtx); err != nil {
		t.Fatalf("ForceFlush against a live receiver failed: %v", err)
	}
	tracePosts := rec.posts(tracesPath)
	if len(tracePosts) == 0 {
		t.Fatal("receiver saw no export to the traces path")
	}
	first := tracePosts[0]
	if first.method != http.MethodPost {
		t.Fatalf("trace export method = %s, want %s", first.method, http.MethodPost)
	}
	if first.bodyLen == 0 {
		t.Fatal("trace export body must not be empty")
	}
	if first.contentType != contentTypeProto {
		t.Fatalf("trace export content type = %q, want %q", first.contentType, contentTypeProto)
	}

	counter, counterErr := sys.Meter(testScope).Int64Counter(testCounterName)
	if counterErr != nil {
		t.Fatalf("meter must create the counter, got %v", counterErr)
	}
	counter.Add(context.Background(), 1)
	if err := sys.ForceFlush(flushCtx); err != nil {
		t.Fatalf("ForceFlush of metrics against a live receiver failed: %v", err)
	}
	metricPosts := rec.posts(metricsPath)
	if len(metricPosts) == 0 {
		t.Fatal("receiver saw no export to the metrics path")
	}
	firstMetric := metricPosts[0]
	if firstMetric.method != http.MethodPost {
		t.Fatalf("metric export method = %s, want %s", firstMetric.method, http.MethodPost)
	}
	if firstMetric.bodyLen == 0 {
		t.Fatal("metric export body must not be empty")
	}
	if firstMetric.contentType != contentTypeProto {
		t.Fatalf("metric export content type = %q, want %q", firstMetric.contentType, contentTypeProto)
	}

	if got := sys.ExportFailures(); got != 0 {
		t.Fatalf("healthy receiver must yield no export failures, got %d", got)
	}
	if err := sys.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown against a live receiver must be nil, got %v", err)
	}
	if err := sys.Shutdown(context.Background()); err != nil {
		t.Fatalf("second Shutdown must be nil, got %v", err)
	}
}

func TestSystemsAreIndependent(t *testing.T) {
	recA := newOTLPRecorder()
	receiverA := httptest.NewServer(http.HandlerFunc(recA.serveHTTP))
	defer receiverA.Close()
	recB := newOTLPRecorder()
	receiverB := httptest.NewServer(http.HandlerFunc(recB.serveHTTP))
	defer receiverB.Close()

	settings := func(endpoint string) Settings {
		return Settings{
			Enabled:        true,
			Endpoint:       endpoint,
			SampleRatio:    1,
			ExportInterval: 100 * time.Millisecond,
			ExportTimeout:  2 * time.Second,
			QueueLimit:     64,
			BatchLimit:     32,
		}
	}
	systemA, err := New(context.Background(), settings(receiverA.URL))
	if err != nil {
		t.Fatalf("system A must construct, got %v", err)
	}
	systemB, err := New(context.Background(), settings(receiverB.URL))
	if err != nil {
		t.Fatalf("system B must construct, got %v", err)
	}

	flushCtx, cancel := context.WithTimeout(context.Background(), flushProbeDeadline)
	defer cancel()

	// Both systems are used while both are alive: each must export to its
	// own receiver, which is only possible when nothing was installed in
	// OpenTelemetry's global state.
	_, spanB := systemB.Tracer(testScope).Start(context.Background(), testSpanName)
	spanB.End()
	_, spanA := systemA.Tracer(testScope).Start(context.Background(), testSpanName)
	spanA.End()
	if err := systemB.ForceFlush(flushCtx); err != nil {
		t.Fatalf("system B flush failed: %v", err)
	}
	if err := systemA.ForceFlush(flushCtx); err != nil {
		t.Fatalf("system A flush failed: %v", err)
	}
	if len(recB.posts(tracesPath)) == 0 {
		t.Fatal("system B must export to its own receiver")
	}
	if len(recA.posts(tracesPath)) == 0 {
		t.Fatal("system A must export to its own receiver")
	}

	// Shutting one system down must not touch the other: each owns its
	// whole pipeline.
	if err := systemB.Shutdown(context.Background()); err != nil {
		t.Fatalf("system B shutdown against its live receiver must be nil, got %v", err)
	}
	_, spanA2 := systemA.Tracer(testScope).Start(context.Background(), testSpanName)
	if spanA2 == nil {
		t.Fatal("system A tracer must stay usable after system B shut down")
	}
	spanA2.End()
	if err := systemA.ForceFlush(flushCtx); err != nil {
		t.Fatalf("system A must keep flushing after system B shut down: %v", err)
	}
	if len(recA.posts(tracesPath)) < 2 {
		t.Fatal("system A must keep exporting after system B shut down")
	}
	if err := systemA.Shutdown(context.Background()); err != nil {
		t.Fatalf("system A shutdown must be nil, got %v", err)
	}
	if err := systemA.Shutdown(context.Background()); err != nil {
		t.Fatalf("second Shutdown of system A must be nil, got %v", err)
	}
}

func TestSystemSurvivesCollectorUnavailability(t *testing.T) {
	// Reserve a port, then close the listener so nothing answers there.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserving a port failed: %v", err)
	}
	deadEndpoint := "http://" + listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("closing the reserved port failed: %v", err)
	}

	sys, err := New(context.Background(), Settings{
		Enabled: true,
		// A dormant interval keeps the background timer out of the test:
		// ForceFlush drives the only export attempts.
		ExportInterval: 10 * time.Second,
		ExportTimeout:  300 * time.Millisecond,
		Endpoint:       deadEndpoint,
		SampleRatio:    1,
		QueueLimit:     64,
		BatchLimit:     32,
	})
	if err != nil {
		t.Fatalf("construction must succeed against an unreachable collector, got %v", err)
	}

	_, span := sys.Tracer(testScope).Start(context.Background(), testSpanName)
	if !span.IsRecording() {
		t.Fatal("a sampled root span must record even when the collector is down")
	}
	span.End()

	flushCtx, cancel := context.WithTimeout(context.Background(), flushProbeDeadline)
	defer cancel()
	if err := sys.ForceFlush(flushCtx); err == nil {
		t.Fatal("ForceFlush against an unreachable collector must report the failure")
	}

	// The failed flush did not break the system: the tracer still creates
	// spans and the failure was counted.
	_, stillUsable := sys.Tracer(testScope).Start(context.Background(), testSpanName)
	if stillUsable == nil {
		t.Fatal("tracer must stay usable after a failed flush")
	}
	stillUsable.End()
	if got := sys.ExportFailures(); got < 1 {
		t.Fatalf("export failures = %d, want at least 1", got)
	}

	// The one-time shutdown performs the pipeline's own cleanup, whose
	// result reflects what was still pending. The contract under test
	// is that the result — failure included — is what every later caller
	// observes: a previous failure is never converted into an apparent
	// success by calling shutdown again.
	firstShutdownErr := sys.Shutdown(context.Background())
	if firstShutdownErr == nil {
		t.Fatal("shutdown against an unreachable collector must report the pending export failure")
	}
	if second := sys.Shutdown(context.Background()); second == nil {
		t.Fatal("a failed shutdown must stay failed for every later caller")
	} else if second != firstShutdownErr {
		t.Fatalf("second Shutdown must observe the first's result; got %v, first was %v", second, firstShutdownErr)
	}
}

func TestCountingRoundTripperCountsFailuresOnly(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "http://collector.example"+tracesPath, nil)

	// A transport error counts and is passed through unchanged.
	wantErr := errors.New("connection refused")
	transportErr := &countingRoundTripper{base: failingRoundTripper{err: wantErr}}
	resp, err := transportErr.RoundTrip(req)
	if !errors.Is(err, wantErr) {
		t.Fatalf("transport error was altered: %v", err)
	}
	if resp != nil {
		t.Fatal("transport error must not manufacture a response")
	}
	if got := transportErr.failures.Load(); got != 1 {
		t.Fatalf("failure count after transport error = %d, want 1", got)
	}

	// An error-class status counts; the response is returned unchanged.
	transportStatus := &countingRoundTripper{base: fixedRoundTripper{status: http.StatusServiceUnavailable}}
	resp, err = transportStatus.RoundTrip(req)
	if err != nil {
		t.Fatalf("a response is not a transport error: %v", err)
	}
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status rewritten: %d", resp.StatusCode)
	}
	if got := transportStatus.failures.Load(); got != 1 {
		t.Fatalf("failure count after error-class status = %d, want 1", got)
	}

	// A successful response counts nothing.
	transportOK := &countingRoundTripper{base: fixedRoundTripper{status: http.StatusOK}}
	resp, err = transportOK.RoundTrip(req)
	if err != nil {
		t.Fatalf("successful round trip failed: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status rewritten: %d", resp.StatusCode)
	}
	if got := transportOK.failures.Load(); got != 0 {
		t.Fatalf("failure count after a successful round trip = %d, want 0", got)
	}

	// A zero transport falls back to the default transport instead of
	// panicking; against a dead local port that still counts a failure.
	listener, lerr := net.Listen("tcp", "127.0.0.1:0")
	if lerr != nil {
		t.Fatalf("reserving a port failed: %v", lerr)
	}
	deadURL := "http://" + listener.Addr().String() + tracesPath
	if err := listener.Close(); err != nil {
		t.Fatalf("closing the reserved port failed: %v", err)
	}
	fallback := &countingRoundTripper{}
	deadReq, reqErr := http.NewRequest(http.MethodPost, deadURL, nil)
	if reqErr != nil {
		t.Fatalf("building the probe request failed: %v", reqErr)
	}
	resp, err = fallback.RoundTrip(deadReq)
	if err == nil {
		t.Fatalf("a request to %s must fail", deadURL)
	}
	if resp != nil {
		t.Fatal("the failed probe must not return a response")
	}
	if got := fallback.failures.Load(); got < 1 {
		t.Fatalf("failure count after the fallback probe = %d, want at least 1", got)
	}
}

// failingRoundTripper is a stub transport that always fails with err.
type failingRoundTripper struct {
	err error
}

// RoundTrip returns the configured error, ignoring the request.
func (f failingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, f.err
}

// fixedRoundTripper is a stub transport that always answers one fixed
// status with an empty body.
type fixedRoundTripper struct {
	status int
}

// RoundTrip returns the configured response, ignoring the request.
func (f fixedRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: f.status, Body: http.NoBody}, nil
}

// TestShutdownResultObservedByEveryCaller proves the one-time shutdown's
// result contract under concurrency: the caller whose context governs the
// shutdown and every caller racing it — and every later caller — observe the
// same result. A shutdown that failed is never repainted as success, and no
// concurrent caller returns before the one real shutdown finished.
func TestShutdownResultObservedByEveryCaller(t *testing.T) {
	rec := newOTLPRecorder()
	receiver := httptest.NewServer(http.HandlerFunc(rec.serveHTTP))
	defer receiver.Close()

	sys, err := New(context.Background(), Settings{
		Enabled:        true,
		Endpoint:       receiver.URL,
		SampleRatio:    1,
		ExportInterval: 10 * time.Second,
		ExportTimeout:  time.Second,
		QueueLimit:     64,
		BatchLimit:     32,
	})
	if err != nil {
		t.Fatalf("construction against the live test collector failed: %v", err)
	}
	_, span := sys.Tracer(testScope).Start(context.Background(), testSpanName)
	span.End()

	// The one shutdown runs under an already-expired context, so its
	// bounded export attempts fail deterministically; all four racing
	// callers hand in that same expired context, so whichever of them
	// wins the Once and runs the shutdown, the governing context and
	// its failure are the same — and that result is what every caller
	// and every later call must see.
	expired, cancelExpired := context.WithTimeout(context.Background(), -time.Hour)
	defer cancelExpired()
	const callers = 4
	results := make(chan error, callers)
	for i := 0; i < callers; i++ {
		go func() { results <- sys.Shutdown(expired) }()
	}
	var first error
	for i := 0; i < callers; i++ {
		observed := <-results
		if observed == nil {
			t.Fatal("a shutdown that failed under its context must be reported to every caller")
		}
		if first == nil {
			first = observed
			continue
		}
		if observed != first {
			t.Fatalf("concurrent callers observed different shutdown results: %v vs %v", observed, first)
		}
	}
	if err := sys.Shutdown(context.Background()); err != nil {
		if err != first {
			t.Fatalf("the later caller observed %v, want the first's result %v", err, first)
		}
	} else {
		t.Fatal("the later caller must observe the first's failed result, not a clean success")
	}
}

// TestDisabledSystemShutdownIsAlwaysClean pins the inert branch: a disabled
// system owns nothing, so its one-time shutdown succeeds and every caller —
// concurrent or later — observes the same clean nil.
func TestDisabledSystemShutdownIsAlwaysClean(t *testing.T) {
	sys, err := New(context.Background(), Settings{})
	if err != nil {
		t.Fatalf("disabled construction failed: %v", err)
	}
	const callers = 4
	results := make(chan error, callers)
	for i := 0; i < callers; i++ {
		go func() { results <- sys.Shutdown(context.Background()) }()
	}
	for i := 0; i < callers; i++ {
		if err := <-results; err != nil {
			t.Fatalf("a disabled system's shutdown must be clean, got %v", err)
		}
	}
	if err := sys.Shutdown(context.Background()); err != nil {
		t.Fatalf("the later call must observe the clean result, got %v", err)
	}
}
