// Package config owns the application's operational configuration: the
// WAXPREP_-prefixed environment settings, their safe built-in defaults,
// parsing, validation and the immutable Config the runtime consumes. It
// implements the application-configuration part of the Stage 03 operational
// infrastructure (docs/ROADMAP.md, Stage 03: application and environment
// configuration).
//
// It does not own: credential material (internal/secrets owns how secrets
// are obtained and consumed), log rendering and redaction (internal/logging),
// telemetry wiring (internal/observability), or process lifecycle execution
// such as startup, readiness, draining and health serving (internal/
// runtime). It also does not own the process environment itself: production
// code reads it through OS, and every caller supplies its own Source.
//
// Precedence is fixed: safe built-in defaults first, then explicit
// WAXPREP_ overrides from the supplied source. There are no configuration
// files and no remote sources. A Config is immutable for the life of the
// process: no setter exists, settings never change mid-operation, and a
// configuration change takes effect only through a controlled restart.
//
// Privacy rules the package enforces by construction:
//   - a configuration fault's detail names the setting key and the failed
//     constraint, never the setting value, so a printed or logged fault
//     cannot leak what the operator configured;
//   - Summary renders only safe operational facts, and a telemetry endpoint
//     only as scheme://host, never userinfo or path.
package config

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Environment is the deployment environment the application runs in. It is
// a distinct type so an unvalidated string can never stand in for a
// declared environment.
type Environment string

// The declared deployment environments.
const (
	// EnvironmentDevelopment is the local development environment.
	EnvironmentDevelopment Environment = "development"
	// EnvironmentTest is the automated test environment.
	EnvironmentTest Environment = "test"
	// EnvironmentProduction is the live production environment, which the
	// production-only restrictions guard.
	EnvironmentProduction Environment = "production"
)

// Valid reports whether e is one of the declared environments.
func (e Environment) Valid() bool {
	switch e {
	case EnvironmentDevelopment, EnvironmentTest, EnvironmentProduction:
		return true
	default:
		return false
	}
}

// Source supplies KEY=VALUE pairs for one configuration load. Production
// reads the process environment through OS; tests supply isolated maps.
type Source interface {
	// Environ returns the pairs in the os.Environ format.
	Environ() []string
}

// OS is the production Source: the process environment of the running
// binary.
type OS struct{}

// Environ returns the process environment in the os.Environ format.
func (OS) Environ() []string { return os.Environ() }

// Map is an in-memory Source, primarily for tests and tooling that need an
// environment isolated from the process. Its rendering is deterministic:
// pairs are emitted in sorted key order, so the same map always produces
// the same output.
type Map map[string]string

// Environ renders the map in deterministic sorted KEY=VALUE order.
func (m Map) Environ() []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys))
	for _, key := range keys {
		pairs = append(pairs, key+"="+m[key])
	}
	return pairs
}

// Logging holds the logging configuration.
type Logging struct {
	// Level is the minimum severity the application emits.
	Level slog.Level
}

// Telemetry holds the OpenTelemetry export configuration. Every field is
// parsed and validated even when telemetry is disabled, so a typo or a bad
// value can never pass silently.
type Telemetry struct {
	// Enabled reports whether telemetry export is switched on.
	Enabled bool
	// Endpoint is the collector's OTLP/HTTP base address, for example
	// http://127.0.0.1:4318; it is required when Enabled is true and must
	// carry no credentials, query, fragment or signal path. The observability
	// system appends the standard signal paths to it.
	Endpoint string
	// Insecure is the explicit permission for a plain-http collector
	// endpoint. It is required for any http endpoint, whatever the
	// environment, and it is rejected outright in production, where the
	// endpoint must be https. Collector authentication, when one is needed,
	// belongs to the secrets subsystem and is not part of the endpoint.
	Insecure bool
	// SampleRatio is the fraction of operations telemetry samples.
	SampleRatio float64
	// ExportInterval is the delay between metric export batches.
	ExportInterval time.Duration
	// ExportTimeout bounds one export attempt.
	ExportTimeout time.Duration
	// QueueLimit is the exporter's pending-work budget.
	QueueLimit int
	// BatchLimit is the exporter's per-batch size budget; it must fit
	// within QueueLimit.
	BatchLimit int
}

// Health holds the health listener configuration.
type Health struct {
	// Address is the host:port the health endpoint listens on.
	Address string
}

// Lifecycle holds the startup and shutdown budgets.
type Lifecycle struct {
	// StartupTimeout bounds how long startup may take.
	StartupTimeout time.Duration
	// DrainTimeout bounds how long in-flight work may drain.
	DrainTimeout time.Duration
	// StopTimeout bounds how long the final stop may take.
	StopTimeout time.Duration
}

// Config is the validated, immutable application configuration produced by
// Load. It contains value copies only, so two loads of the same source yield
// independent values. There is deliberately no setter: settings never change
// mid-operation, and a configuration change takes effect only through a
// controlled restart.
type Config struct {
	env       Environment
	logging   Logging
	telemetry Telemetry
	health    Health
	lifecycle Lifecycle

	// levelName is the canonical level token the log level was parsed
	// from; Summary renders it instead of re-deriving it.
	levelName string
	// endpointScheme is the validated endpoint scheme, kept for the
	// load-time production restriction checks.
	endpointScheme string
	// endpointDisplay is the endpoint reduced to scheme://host, the only
	// endpoint form Summary may render.
	endpointDisplay string
}

// Load reads the supplied source and returns the validated, immutable
// configuration. Safe built-in defaults apply first, then explicit
// WAXPREP_ overrides. Every WAXPREP_-prefixed key must be a recognised
// setting, and every supplied value must satisfy its constraint: an
// unknown, duplicated or invalid setting is a *faults.Fault of category
// configuration whose code names the exact problem and whose detail names
// the setting key and the failed constraint, never the setting value.
// Keys in the reserved WAXPREP_SECRET_ namespace belong to internal/secrets
// and are skipped, so a credential variable never fails configuration load.
// Non-prefixed keys are ignored; they belong to other tools. A cancelled or
// expired context is returned as a fault wrapping the context error.
func Load(ctx context.Context, src Source) (*Config, error) {
	if err := ctx.Err(); err != nil {
		return nil, contextFault(err)
	}
	if src == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeMissingSource, "configuration source is nil")
	}
	pairs := src.Environ()
	if err := ctx.Err(); err != nil {
		return nil, contextFault(err)
	}
	b := newBuilder()
	for _, pair := range pairs {
		key, value, ok := strings.Cut(pair, pairSeparator)
		if !ok {
			return nil, faults.New(faults.CategoryConfiguration, codeMalformedEntry, "environment entry is not a KEY=VALUE pair")
		}
		if !strings.HasPrefix(key, Prefix) {
			continue
		}
		if strings.HasPrefix(key, ReservedSecretsPrefix) {
			// A reserved secrets variable is not a configuration setting and is
			// never an unknown-setting fault; internal/secrets owns its reading
			// and its validation, and the two subsystems are proven to coexist by
			// the integration test in that package.
			continue
		}
		if b.seen[key] {
			return nil, faults.New(faults.CategoryConfiguration, codeDuplicateSetting, settingDetail(key, "is supplied more than once in one source"))
		}
		b.seen[key] = true
		if err := b.apply(key, value); err != nil {
			return nil, err
		}
	}
	if err := b.validate(); err != nil {
		return nil, err
	}
	return &b.cfg, nil
}

// Env returns the deployment environment.
func (c *Config) Env() Environment { return c.env }

// Logging returns the logging configuration.
func (c *Config) Logging() Logging { return c.logging }

// Telemetry returns the telemetry export configuration.
func (c *Config) Telemetry() Telemetry { return c.telemetry }

// Health returns the health listener configuration.
func (c *Config) Health() Health { return c.health }

// Lifecycle returns the startup and shutdown budgets.
func (c *Config) Lifecycle() Lifecycle { return c.lifecycle }

// Summary renders the safe operational summary of the configuration, one
// line per section: environment, log level, telemetry (an enabled endpoint
// reduced to scheme://host, never userinfo or path), health address and the
// three lifecycle budgets as durations. It renders no other values.
func (c *Config) Summary() string {
	telemetry := "telemetry=disabled"
	if c.telemetry.Enabled {
		telemetry = "telemetry=enabled endpoint=" + c.endpointDisplay
	}
	lines := []string{
		"environment=" + string(c.env),
		"log_level=" + c.levelName,
		telemetry,
		"health_address=" + c.health.Address,
		fmt.Sprintf("lifecycle=startup_timeout=%s drain_timeout=%s stop_timeout=%s",
			c.lifecycle.StartupTimeout, c.lifecycle.DrainTimeout, c.lifecycle.StopTimeout),
	}
	return strings.Join(lines, lineSeparator)
}

// contextFault classifies a failed context exactly the way faults.Classify
// does: an expired deadline is a timeout fault, anything else is
// cancellation. The context error stays reachable through Unwrap for
// private diagnostics, and the categories keep their retry dispositions, so
// a configuration fault ("change the configuration") is never invented for
// a caller's cancellation.
func contextFault(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return faults.Wrap(err, faults.CategoryTimeout, codeContextExpired, "context deadline expired before configuration load")
	}
	return faults.Wrap(err, faults.CategoryCancelled, codeContextCancelled, "context was cancelled before configuration load")
}
