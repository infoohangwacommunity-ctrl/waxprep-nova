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

// Background holds the background execution configuration: whether this
// process runs the background worker at all, how many worker slots it runs,
// which queues it drains, and the lease, heartbeat, retry and retention
// budgets that keep claimed work from being lost or executed twice. Every
// field is parsed and validated even when background execution is disabled,
// so a typo or a bad value can never pass silently behind a disabled
// section.
type Background struct {
	// Enabled reports whether background execution is switched on. When it
	// is false the process runs without the background worker and its
	// database; the rest of the section still parses and validates.
	Enabled bool
	// Slots is the number of concurrent handler runs; work is claimed only
	// while a slot is free, so the slot count bounds the worker's
	// parallelism and its database footprint.
	Slots int
	// Queues lists the queue names the background workers claim work from,
	// each named once. The names are technical identifiers the job kinds
	// register under, not content.
	Queues []string
	// Lease is how long one claim holds a job before a reaper may hand the
	// job to another worker; the database clock decides expiry.
	Lease time.Duration
	// Heartbeat is the lease renewal interval; it must stay strictly shorter
	// than the lease so a single missed renewal cannot already lapse the
	// claim.
	Heartbeat time.Duration
	// Poll is the claimer's tick: how long a worker with a free slot waits
	// between claim attempts once a pass comes back empty.
	Poll time.Duration
	// Batch bounds how many jobs one poll tick may claim at once.
	Batch int
	// DrainReserve is the part of the stop budget held back after the drain
	// deadline, for releasing claimed jobs and closing the store; it must
	// stay strictly shorter than the lease.
	DrainReserve time.Duration
	// Retention is how long finished job records survive before the
	// maintenance pass prunes them.
	Retention time.Duration
	// MaintenanceInterval is how often the engine self-enqueues its
	// maintenance pass.
	MaintenanceInterval time.Duration
	// BackoffBase is the ceiling the retry backoff grows from when a fault
	// carries no recommended delay of its own.
	BackoffBase time.Duration
	// BackoffCap is the upper bound the exponential backoff growth never
	// passes.
	BackoffCap time.Duration
	// SnoozeLimit bounds how many times one job may defer itself in a row
	// before it fails instead of deferring again.
	SnoozeLimit int
}

// Scheduler holds the schedule service configuration: the firing discipline
// limits (minimum gap, horizon, usefulness window) and the caps that keep an
// owner from filling the store (active schedules, rules per revision,
// self-made changes per day), plus the recovery pass budgets. Every field is
// parsed and validated whatever the background section says, so a typo or a
// bad value can never pass silently.
type Scheduler struct {
	// MinGap is the smallest allowed distance between two firings of one
	// schedule; a schedule that would fire twice within it is rejected.
	MinGap time.Duration
	// Horizon bounds how far into the future the recurrence grammar searches
	// for the next occurrence of a schedule.
	Horizon time.Duration
	// UsefulnessWindow is the default window past its due time within which
	// an occurrence is still worth running; a later one is recorded as
	// skipped instead of executed.
	UsefulnessWindow time.Duration
	// RecoveryGrace bounds how far back the recovery pass looks for
	// occurrences a previous process left dispatched but unfinished.
	RecoveryGrace time.Duration
	// RecoverySpread is the random delay window the recovery pass staggers
	// its re-dispatches within, so recovering servers do not stampede.
	RecoverySpread time.Duration
	// MaxSchedulesPerOwner caps how many active schedules one owner may
	// hold.
	MaxSchedulesPerOwner int
	// MaxRulesPerRevision caps how many rules one schedule revision may
	// carry.
	MaxRulesPerRevision int
	// RecoveryBatch bounds how many occurrences one recovery pass step
	// handles.
	RecoveryBatch int
	// MaxOwnerChangesPerDay caps how many schedule revisions one owner may
	// create per day.
	MaxOwnerChangesPerDay int
	// PreviewCount is how many upcoming run times a preview returns.
	PreviewCount int
}

// Database holds the connection and migration budgets the pool installs on
// every connection it can open: the Stage 06 limits that keep one stuck
// query from holding a connection indefinitely, and the migration runner's
// own generous DDL budgets. Every field parses and validates even when
// background execution is disabled, so a bad value can never hide behind a
// disabled section.
type Database struct {
	// StatementTimeout bounds one query on every pool connection.
	StatementTimeout time.Duration
	// LockTimeout bounds how long one statement waits for a row lock.
	LockTimeout time.Duration
	// IdleTxTimeout bounds how long a transaction may sit idle before the
	// server cancels its session.
	IdleTxTimeout time.Duration
	// MigrationStatementTimeout bounds one migration statement while the
	// runner holds the schema lock.
	MigrationStatementTimeout time.Duration
	// MigrationLockTimeout bounds how long the migration runner waits for
	// its own locks.
	MigrationLockTimeout time.Duration
	// Migrations selects what the application does with the migration list
	// at start: "verify" checks the database's history and compatibility
	// without changing anything — the production rule, where table design
	// belongs to the migration release step — while "auto" applies pending
	// migrations at start, the development behaviour. An empty value is
	// resolved from the environment: production verifies, development
	// applies. The token is validated, and production additionally refuses
	// "auto".
	Migrations string
}

// Identity holds the identity service's budgets. Stage 07 introduces it:
// the session lifetime the server-side session records carry, and the
// security-event audit trail's retention window. Every field parses and
// validates even when background execution is disabled, so a bad value can
// never hide behind a disabled section. The credential material this
// section's consumer resolves never passes through this package: the keys
// arrive through the reserved WAXPREP_SECRET_ namespace.
type Identity struct {
	// SessionTTL bounds one session's lifetime, from its start to its
	// expiry. Sessions are server-side records: revocation is one write,
	// expiry is a read of truth, never token arithmetic.
	SessionTTL time.Duration
	// EventRetention bounds how long the security-event audit records are
	// retained before the data lifecycle stage prunes them: a recorded,
	// tier-validated decision rather than an ambient habit. The events
	// carry technical identifiers and fixed vocabularies only, so a long
	// window is safe by construction.
	EventRetention time.Duration
}

// Provenance holds the provenance boundary configuration, following the
// small single-field section precedent of Health.
type Provenance struct {
	// AccessFile is the owner-governed reveal allow list's location: a
	// cleaned relative path below the process working directory with no
	// parent-directory segment, so the configuration cannot point the
	// boundary at a file outside the deployment tree.
	AccessFile string
}

// Secrets holds the credential-acquisition configuration, following the
// same small-section precedent. The credential material itself never
// passes through this package: the setting below names only where the
// production file source looks for it.
type Secrets struct {
	// FileRoot is the directory the file source resolves every credential
	// requirement's file location against, when the deployment
	// environment's acquisition policy requires the file source. It is a
	// cleaned relative path below the process working directory with no
	// parent-directory segment, so the configuration cannot point the
	// credential loader outside the deployment tree. The reserved
	// WAXPREP_SECRET_ variables carry the material itself when the
	// environment source is allowed; this key deliberately sits outside
	// that reserved namespace so one key can never be read as both a
	// setting and a credential.
	FileRoot string
}

// Storage holds the object storage configuration, Stage 08: the provider
// selection with its per-provider block, the transfer and capability
// budgets, and the per-tenant quota caps. Every field parses and validates
// whatever the background section says, so a bad value can never hide
// behind a disabled section. Credential material never passes through this
// package: the section names the vault requirement that holds it, and the
// material itself travels only through internal/secrets.
type Storage struct {
	// Provider names the selected storage driver: s3, filesystem or
	// memory. The selection has no default — the section's consumer is
	// constructed when background execution is enabled, and a deployment
	// that runs it must select a provider explicitly, never inherit one.
	Provider string
	// FilesystemRoot is the filesystem provider's root directory: an
	// operator path, absolute or relative, with no parent-directory
	// segment, so a traversal cannot point the driver's confined root
	// outside the tree the operator chose.
	FilesystemRoot string
	// S3Endpoint is the S3-compatible provider's base address: an
	// absolute http or https URL with a host and nothing else — the
	// driver appends the bucket and key paths itself.
	S3Endpoint string
	// S3Region is the S3-compatible provider's region.
	S3Region string
	// S3Bucket is the S3-compatible provider's bucket name.
	S3Bucket string
	// S3ForcePathStyle is the explicit selection of path-style
	// addressing, the form MinIO-class endpoints need.
	S3ForcePathStyle bool
	// CredentialsRequirementName names the vault requirement that holds
	// the S3 provider's access credential. It is a requirement name,
	// never credential material, and the s3 selection accepts exactly
	// the objectstore credential requirement's name.
	CredentialsRequirementName string
	// MaxObjectBytes is the global object-size ceiling; registered kinds
	// may lower it, never raise it.
	MaxObjectBytes int64
	// MultipartThresholdBytes is the size above which an upload becomes
	// a multipart transfer.
	MultipartThresholdBytes int64
	// MultipartPartBytes is one multipart part's size, never below the
	// S3 protocol's minimum part size.
	MultipartPartBytes int64
	// PresignTTL bounds one presigned capability's lifetime.
	PresignTTL time.Duration
	// StagingTTL bounds how long an uncommitted transfer session may
	// wait before the reconciliation sweeper reaps its bytes.
	StagingTTL time.Duration
	// QuotaMaxBytes caps one tenant's stored bytes. A quota section that
	// exists must be real: zero-means-unbounded is refused.
	QuotaMaxBytes int64
	// QuotaMaxObjects caps one tenant's object count.
	QuotaMaxObjects int64
	// QuotaMaxVersionsPerObject caps one object's version count.
	QuotaMaxVersionsPerObject int64
	// AuditSampleRate bounds what fraction of each audit batch's
	// oldest-verified-first candidates one audit pass actually verifies;
	// strictly between zero and one, because zero would silently disable
	// verification.
	AuditSampleRate float64
}

// DataLifecycle holds the data lifecycle's configuration, Stage 08: the
// sweep engine's cadence and batch, the system-default archival threshold,
// the event log's own retention floor, the orphan-reaping grace and the
// restore-drill cadence. The section's consumer is the data lifecycle
// subsystem; the keys parse and validate whether or not it is wired yet,
// so a typo or a bad value can never hide behind an unwired section.
type DataLifecycle struct {
	// SweepInterval is how often the lifecycle sweep pass runs.
	SweepInterval time.Duration
	// SweepBatch bounds how many records one sweep pass step handles.
	SweepBatch int
	// ArchivalThresholdDays is the system-default archival threshold in
	// whole days, above any kind policy's own setting.
	ArchivalThresholdDays int
	// EventLogFloorDays is the lifecycle event log's own retention floor
	// in whole days.
	EventLogFloorDays int
	// StagingGrace is the reaping grace an orphaned transfer session
	// gets beyond its staging window before the sweeper deletes its
	// bytes; it is never shorter than the minimum the reaper needs to
	// tell a slow commit from an abandoned one.
	StagingGrace time.Duration
	// DrillInterval is how often the restore drill runs.
	DrillInterval time.Duration
}

// Config is the validated, immutable application configuration produced by
// Load. It contains value copies only, so two loads of the same source yield
// independent values. There is deliberately no setter: settings never change
// mid-operation, and a configuration change takes effect only through a
// controlled restart.
type Config struct {
	env           Environment
	logging       Logging
	telemetry     Telemetry
	health        Health
	lifecycle     Lifecycle
	background    Background
	scheduler     Scheduler
	database      Database
	identity      Identity
	provenance    Provenance
	secrets       Secrets
	storage       Storage
	dataLifecycle DataLifecycle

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

// Background returns the background execution configuration. The queue list
// is copied, so a caller holding the returned section can never mutate the
// configuration through it.
func (c *Config) Background() Background {
	background := c.background
	queues := make([]string, len(background.Queues))
	copy(queues, background.Queues)
	background.Queues = queues
	return background
}

// Scheduler returns the schedule service configuration.
func (c *Config) Scheduler() Scheduler { return c.scheduler }

// Database returns the validated database budget configuration.
func (c *Config) Database() Database { return c.database }

// Identity returns the identity section.
func (c *Config) Identity() Identity { return c.identity }

// ProvenanceAccessFile returns the owner-governed reveal allow list's path,
// cleaned to a relative path below the process working directory.
func (c *Config) ProvenanceAccessFile() string { return c.provenance.AccessFile }

// SecretFileRoot returns the credential file source's root directory,
// cleaned to a relative path below the process working directory.
func (c *Config) SecretFileRoot() string { return c.secrets.FileRoot }

// Storage returns the object storage section.
func (c *Config) Storage() Storage { return c.storage }

// DataLifecycle returns the data lifecycle section.
func (c *Config) DataLifecycle() DataLifecycle { return c.dataLifecycle }

// Summary renders the safe operational summary of the configuration, one
// line per section: environment, log level, telemetry (an enabled endpoint
// reduced to scheme://host, never userinfo or path), health address, the
// three lifecycle budgets as durations, the background section's enabled
// flag, worker slot count and queue count, and the storage section's
// provider with, for the s3 selection, its bucket. It renders no other
// values: no queue name, no path, no storage endpoint, no credential
// requirement name, and none of the secret material that does not exist in
// a configuration in the first place.
func (c *Config) Summary() string {
	telemetry := "telemetry=disabled"
	if c.telemetry.Enabled {
		telemetry = "telemetry=enabled endpoint=" + c.endpointDisplay
	}
	background := "background=disabled"
	if c.background.Enabled {
		background = "background=enabled"
	}
	storage := "storage=provider=none"
	if c.storage.Provider != "" {
		storage = "storage=provider=" + c.storage.Provider
	}
	if c.storage.Provider == providerTokenS3 {
		storage += " bucket=" + c.storage.S3Bucket
	}
	lines := []string{
		"environment=" + string(c.env),
		"log_level=" + c.levelName,
		telemetry,
		"health_address=" + c.health.Address,
		fmt.Sprintf("lifecycle=startup_timeout=%s drain_timeout=%s stop_timeout=%s",
			c.lifecycle.StartupTimeout, c.lifecycle.DrainTimeout, c.lifecycle.StopTimeout),
		fmt.Sprintf("%s slots=%d queues=%d", background, c.background.Slots, len(c.background.Queues)),
		fmt.Sprintf("database=statement_timeout=%s lock_timeout=%s idle_tx_timeout=%s",
			c.database.StatementTimeout, c.database.LockTimeout, c.database.IdleTxTimeout),
		storage,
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
