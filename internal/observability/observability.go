// Package observability owns the application's telemetry system: it
// constructs the OpenTelemetry tracer and meter providers, the W3C
// TraceContext propagator and the OTLP/HTTP exporters that ship traces and
// metrics to a collector, with every queue, batch and timeout bounded by
// Settings. It implements the Stage 03 operational-infrastructure
// responsibility (docs/ROADMAP.md, Stage 03: observability, designed as one
// operational system).
//
// It does not own: configuration parsing (internal/config decides how
// Settings values are produced and from what sources), logging
// (internal/logging renders faults and operational records), or application
// metrics semantics — consumers create their own instruments through the
// meters this package hands out.
//
// Rules the package enforces by construction:
//   - it never installs anything through OpenTelemetry's global mutable
//     state: no function here calls otel.SetTracerProvider,
//     otel.SetMeterProvider, otel.SetTextMapPropagator or otel.Handle.
//     Providers are constructed explicitly and passed to consumers, so two
//     systems never fight over globals and telemetry cannot become a hidden
//     single point of failure;
//   - a disabled system is inert, not absent: New returns a fully usable
//     system backed by no-op providers, so callers never branch on whether
//     telemetry is on;
//   - the propagator is W3C TraceContext only, with no baggage, on purpose:
//     untrusted external input must not smuggle key/value baggage into the
//     process, and secrets, credentials and student identifiers must never
//     propagate as baggage;
//   - export failures are counted, never fatal: instruments keep working
//     while exports fail, and ForceFlush and Shutdown report the failures.
package observability

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"

	otelattribute "go.opentelemetry.io/otel/attribute"
	otlpmetrichttp "go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	otlptracehttp "go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otelmetric "go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	oteltrace "go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// serviceName and metricNamespace are the fixed service identity: the
// resource reports serviceName, and consumers prefix their instrument names
// with metricNamespace. This package defines no instruments itself.
const (
	serviceName     = "waxprep"
	metricNamespace = "waxprep"
)

// serviceKey is the resource attribute key a collector uses to identify the
// emitting service.
const serviceKey = "service.name"

// resourceSchemaURL is the semantic-convention schema the resource declares.
// It is fixed on purpose: the resource is built with explicit attributes
// instead of the generated semconv packages, which would pull dependencies
// the owner has not approved.
const resourceSchemaURL = "https://opentelemetry.io/schemas/1.26.0"

// tracesPath and metricsPath are the standard OTLP/HTTP signal paths,
// appended to the configured collector base endpoint.
const (
	tracesPath  = "/v1/traces"
	metricsPath = "/v1/metrics"
)

// The only forms a collector base endpoint may carry: no path at all or a
// lone trailing slash, and no query or fragment. The signal paths above are
// appended by this package, so an endpoint that already carries one is a
// contract violation, whatever the configuration layer that produced it.
const (
	emptyPath     = ""
	slashPath     = "/"
	emptyQuery    = ""
	emptyFragment = ""
)

// Fault codes of this package, part of the repository's technical rule
// vocabulary.
const (
	codeInvalidSettings = "OBS-INVALID-SETTINGS"
	codeExporterInit    = "OBS-EXPORTER-INIT"
)

// schemeHTTP and schemeHTTPS are the only schemes a collector endpoint may
// carry; the scheme alone decides plain transport or TLS.
const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

// Settings is the operational configuration for one telemetry System.
//
// The zero value is a valid, disabled configuration: when Enabled is false
// the system is inert, so no other field is validated and no exporter, queue
// or background worker is created. When Enabled is true, New enforces every
// bound below, and a violation is a configuration fault with code
// OBS-INVALID-SETTINGS.
type Settings struct {
	// Enabled turns telemetry on. Disabled settings are not validated: a
	// disabled system owns no resources, so a partially filled or stale
	// Settings can never fail construction when telemetry is off.
	Enabled bool
	// Endpoint is the OTLP/HTTP base URL of the collector, for example
	// http://127.0.0.1:4318: an absolute URL whose scheme must be http or
	// https and decides plain transport or TLS, carrying no credentials,
	// query, fragment or signal path — this package appends the standard
	// signal paths itself, and the configuration layer enforces the same
	// contract at load time, so the two components that own the endpoint can
	// never disagree about what the value means (the executable-level
	// integration test proves the final request URLs against a live test
	// collector). Collector authentication, when one is needed, belongs to
	// the secrets subsystem, not to the endpoint string.
	Endpoint string
	// SampleRatio is the fraction of root traces the sampler keeps, from 0
	// (keep nothing) to 1 (keep everything). Sampled parents are honoured
	// regardless of the ratio.
	SampleRatio float64
	// ExportInterval is how often pending telemetry ships out: the trace
	// batch timeout and the metric collection interval both use it. It must
	// be positive, because a system that never ships would grow without
	// bound.
	ExportInterval time.Duration
	// ExportTimeout bounds one export attempt. It must be positive so a
	// dead collector delays a flush by a fixed, configured amount and never
	// indefinitely.
	ExportTimeout time.Duration
	// QueueLimit bounds the pending span queue. When the queue is full,
	// spans are dropped rather than allowed to stall the application; the
	// bound is what keeps telemetry's memory a fixed cost. It must be at
	// least 1.
	QueueLimit int
	// BatchLimit bounds how many spans one export request carries. It must
	// be at least 1 and must not exceed QueueLimit.
	BatchLimit int
}

// validate reports the first reason the settings cannot build an enabled
// system, as a configuration fault with code OBS-INVALID-SETTINGS. A
// disabled configuration is inert and therefore always valid. The
// sample-ratio check is a double negative on purpose: a chain like
// r < 0 || r > 1 lets NaN slip through, and a NaN ratio would silently
// sample nothing while appearing configured.
func (s Settings) validate() error {
	if !s.Enabled {
		return nil
	}
	if s.Endpoint == "" {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings,
			"enabled telemetry requires a collector endpoint")
	}
	u, err := url.Parse(s.Endpoint)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidSettings,
			"collector endpoint is not a valid URL")
	}
	if u.Scheme != schemeHTTP && u.Scheme != schemeHTTPS {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings,
			"collector endpoint scheme must be http or https")
	}
	if u.Host == "" {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings,
			"collector endpoint must name a host")
	}
	if u.User != nil {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings,
			"collector endpoint must not carry credentials in the URL; authentication material belongs to the secrets subsystem")
	}
	if u.RawQuery != emptyQuery || u.Fragment != emptyFragment {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings,
			"collector endpoint must be a base address without a query string or fragment")
	}
	if u.Path != emptyPath && u.Path != slashPath {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings,
			"collector endpoint must be the collector base address; the signal paths are appended by this system")
	}
	if !(s.SampleRatio >= 0 && s.SampleRatio <= 1) {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings,
			"sample ratio must be within 0 to 1")
	}
	if s.ExportInterval <= 0 {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings,
			"export interval must be positive")
	}
	if s.ExportTimeout <= 0 {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings,
			"export timeout must be positive")
	}
	if s.QueueLimit < 1 {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings,
			"queue limit must be at least 1")
	}
	if s.BatchLimit < 1 || s.BatchLimit > s.QueueLimit {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings,
			"batch limit must be at least 1 and must not exceed the queue limit")
	}
	return nil
}

// System is one complete telemetry system: tracer and meter providers, a
// context propagator and a bounded count of export failures. It is safe for
// concurrent use, and it never installs itself into OpenTelemetry's global
// state: consumers hold the System explicitly and create their instruments
// from it.
//
// The zero value is not usable; construct one with New.
type System struct {
	// tracers and meters are what Tracer and Meter delegate to: the SDK
	// providers when enabled, no-op providers when disabled.
	tracers oteltrace.TracerProvider
	meters  otelmetric.MeterProvider
	// traceSDK and metricSDK are non-nil exactly when the system is enabled;
	// New sets both together or neither. They carry the flush and shutdown
	// lifecycle the API interfaces deliberately do not expose.
	traceSDK  *sdktrace.TracerProvider
	metricSDK *sdkmetric.MeterProvider
	// propagators carries trace context across process boundaries.
	propagators propagation.TextMapPropagator
	// transport counts failed export round trips; nil when disabled.
	transport *countingRoundTripper
	// shutdownOnce makes shutdown run exactly once: the first call executes
	// it, and every later call — concurrent or not — waits for the first to
	// finish and returns the same result, so a previous failure can never be
	// converted into an apparent success by calling shutdown again.
	shutdownOnce sync.Once
	// shutdownErr is the first shutdown's result, written inside Once.Do and
	// read only after Do returns, which establishes the ordering.
	shutdownErr error
}

// New constructs one telemetry System from Settings. A disabled
// configuration produces a fully usable inert system backed by no-op
// providers, never an error. An enabled configuration builds the OTLP/HTTP
// exporters, the service resource, the batched tracer provider and the
// periodic meter provider; malformed settings fail with a configuration
// fault (OBS-INVALID-SETTINGS) and an exporter construction failure fails
// with a resource fault (OBS-EXPORTER-INIT) whose wrapped cause is the
// exporter's own error.
func New(ctx context.Context, s Settings) (*System, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	if !s.Enabled {
		return &System{
			tracers:     tracenoop.NewTracerProvider(),
			meters:      metricnoop.NewMeterProvider(),
			propagators: propagation.TraceContext{},
		}, nil
	}
	// One transport is shared by both exporters so ExportFailures counts
	// every failed round trip of either signal.
	transport := &countingRoundTripper{base: http.DefaultTransport}
	// The exporters are built before the providers because they own no
	// goroutines: if the second exporter fails, the first cannot leak a
	// batch loop or a periodic reader, and no worker is ever started on a
	// failed construction.
	traceExp, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(endpointURL(s.Endpoint, tracesPath)),
		otlptracehttp.WithHTTPClient(&http.Client{Transport: transport}))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryResource, codeExporterInit,
			"trace exporter construction failed")
	}
	metricExp, err := otlpmetrichttp.New(ctx,
		otlpmetrichttp.WithEndpointURL(endpointURL(s.Endpoint, metricsPath)),
		otlpmetrichttp.WithHTTPClient(&http.Client{Transport: transport}))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryResource, codeExporterInit,
			"metric exporter construction failed")
	}
	res := buildResource()
	traceProvider := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithBatcher(traceExp,
			sdktrace.WithMaxQueueSize(s.QueueLimit),
			sdktrace.WithBatchTimeout(s.ExportInterval),
			sdktrace.WithExportTimeout(s.ExportTimeout),
			sdktrace.WithMaxExportBatchSize(s.BatchLimit),
		),
		// ParentBased keeps an incoming sampled trace alive across service
		// boundaries while the ratio governs new roots only, so sampling
		// decisions stay with the entry point rather than being re-rolled
		// per hop.
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(s.SampleRatio))),
	)
	meterProvider := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExp,
			sdkmetric.WithInterval(s.ExportInterval),
			sdkmetric.WithTimeout(s.ExportTimeout),
		)),
	)
	return &System{
		tracers:     traceProvider,
		meters:      meterProvider,
		traceSDK:    traceProvider,
		metricSDK:   meterProvider,
		propagators: propagation.TraceContext{},
		transport:   transport,
	}, nil
}

// Tracer returns the tracer for the named scope from the system's provider.
// A disabled system returns a no-op tracer, so callers never branch on
// whether telemetry is enabled.
func (s *System) Tracer(name string) oteltrace.Tracer {
	return s.tracers.Tracer(name)
}

// Meter returns the meter for the named scope from the system's provider. A
// disabled system returns a no-op meter; instruments created from it accept
// measurements and discard them.
func (s *System) Meter(name string) otelmetric.Meter {
	return s.meters.Meter(name)
}

// Propagator returns the system's context propagator, W3C TraceContext only.
// Baggage is deliberately excluded: untrusted external input must not
// smuggle key/value baggage into the process, and secrets, credentials and
// student identifiers must never propagate as baggage.
func (s *System) Propagator() propagation.TextMapPropagator {
	return s.propagators
}

// ForceFlush exports the telemetry currently pending in the system, bounded
// by ctx. Trace and metric flush failures are joined into one error; a
// disabled system has nothing to flush and returns nil. A failed flush
// never disables the system: tracers and meters keep working.
func (s *System) ForceFlush(ctx context.Context) error {
	if s.traceSDK == nil {
		return nil
	}
	return faults.Join(s.traceSDK.ForceFlush(ctx), s.metricSDK.ForceFlush(ctx))
}

// Shutdown releases the system's exporters and stops its background
// processing, joining any flush failures into one error. It runs exactly
// once: the first call performs the release under its own context, and
// every later call — concurrent or not — waits for the first to finish and
// returns the same result. A failed shutdown therefore stays failed for
// every caller; it is never repainted as success by a second call, and a
// caller that shuts down concurrently with the first observes the real
// outcome instead of an early nil. The first call's context governs the
// whole shutdown. A disabled system has nothing to release and returns
// nil. It never panics: New fixes the enabled and disabled shapes, so the
// lifecycle providers are always present together or absent together.
func (s *System) Shutdown(ctx context.Context) error {
	s.shutdownOnce.Do(func() {
		s.shutdownErr = s.shutdown(ctx)
	})
	return s.shutdownErr
}

// shutdown performs the one-time release behind Shutdown.
func (s *System) shutdown(ctx context.Context) error {
	if s.traceSDK == nil {
		return nil
	}
	return faults.Join(s.traceSDK.Shutdown(ctx), s.metricSDK.Shutdown(ctx))
}

// ExportFailures returns how many export attempts have failed since
// construction: transport errors and any HTTP status from 400 up, across
// both signals. It is bounded diagnostics for the caller deciding what to
// report; the counter grows by one integer per failed round trip and nothing
// else. A disabled system owns no exporters and counts nothing.
func (s *System) ExportFailures() uint64 {
	if s.transport == nil {
		return 0
	}
	return s.transport.failures.Load()
}

// endpointURL joins the configured collector base URL with one signal path.
// The paths are fixed protocol constants, so a trailing slash on the base
// is the only join ambiguity to resolve.
func endpointURL(base, signalPath string) string {
	return strings.TrimSuffix(base, "/") + signalPath
}

// buildResource constructs the telemetry resource identifying this service:
// name and schema only. It uses explicit attributes rather than the
// generated semconv packages (which would pull unapproved dependencies) and
// NewWithAttributes rather than an environment-detecting constructor,
// because the service identity is a code-level fact that deployment
// environment variables must not silently override.
func buildResource() *resource.Resource {
	return resource.NewWithAttributes(resourceSchemaURL,
		otelattribute.String(serviceKey, serviceName))
}
