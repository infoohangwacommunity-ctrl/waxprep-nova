package config

import (
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Prefix is the environment-variable namespace this package owns: every
// WAXPREP_-prefixed key belongs to the configuration, and every other key
// is ignored — with one reserved exception below.
const Prefix = "WAXPREP_"

// ReservedSecretsPrefix is the slice of the WAXPREP_ namespace owned by
// internal/secrets, not by this package: every key starting with it names a
// credential the environment source reads, so Load skips it instead of
// treating it as an unknown setting. The two packages derive the same
// prefix from their own vocabulary, and the cross-package integration test
// in internal/secrets proves a source carrying both a normal setting and a
// reserved secret variable loads cleanly and resolves the credential.
const ReservedSecretsPrefix = "WAXPREP_SECRET_"

// Setting-key constants: the fixed technical vocabulary of the WAXPREP_
// namespace. Any prefixed key outside this set is a fault, so a spelling
// mistake can never pass silently.
const (
	envNameEnv            = "WAXPREP_ENV"
	envNameLogLevel       = "WAXPREP_LOG_LEVEL"
	envNameTelEnabled     = "WAXPREP_TELEMETRY_ENABLED"
	envNameTelEndpoint    = "WAXPREP_TELEMETRY_ENDPOINT"
	envNameTelInsecure    = "WAXPREP_TELEMETRY_INSECURE"
	envNameTelSample      = "WAXPREP_TELEMETRY_SAMPLE"
	envNameTelInterval    = "WAXPREP_TELEMETRY_EXPORT_INTERVAL"
	envNameTelTimeout     = "WAXPREP_TELEMETRY_EXPORT_TIMEOUT"
	envNameTelQueue       = "WAXPREP_TELEMETRY_QUEUE"
	envNameTelBatch       = "WAXPREP_TELEMETRY_BATCH"
	envNameHealthAddr     = "WAXPREP_HEALTH_ADDRESS"
	envNameStartupTimeout = "WAXPREP_STARTUP_TIMEOUT"
	envNameDrainTimeout   = "WAXPREP_DRAIN_TIMEOUT"
	envNameStopTimeout    = "WAXPREP_STOP_TIMEOUT"

	envNameBgEnabled      = "WAXPREP_BACKGROUND_ENABLED"
	envNameBgSlots        = "WAXPREP_BACKGROUND_SLOTS"
	envNameBgQueues       = "WAXPREP_BACKGROUND_QUEUES"
	envNameBgLease        = "WAXPREP_BACKGROUND_LEASE"
	envNameBgHeartbeat    = "WAXPREP_BACKGROUND_HEARTBEAT"
	envNameBgPoll         = "WAXPREP_BACKGROUND_POLL"
	envNameBgBatch        = "WAXPREP_BACKGROUND_BATCH"
	envNameBgDrainReserve = "WAXPREP_BACKGROUND_DRAIN_RESERVE"
	envNameBgRetention    = "WAXPREP_BACKGROUND_RETENTION"
	envNameBgMaintenance  = "WAXPREP_BACKGROUND_MAINTENANCE_INTERVAL"
	envNameBgBackoffBase  = "WAXPREP_BACKGROUND_BACKOFF_BASE"
	envNameBgBackoffCap   = "WAXPREP_BACKGROUND_BACKOFF_CAP"
	envNameBgSnoozeLimit  = "WAXPREP_BACKGROUND_SNOOZE_LIMIT"

	envNameSchedMinGap       = "WAXPREP_SCHEDULER_MIN_GAP"
	envNameSchedMaxSchedules = "WAXPREP_SCHEDULER_MAX_SCHEDULES_PER_OWNER"
	envNameSchedMaxRules     = "WAXPREP_SCHEDULER_MAX_RULES_PER_REVISION"
	envNameSchedHorizon      = "WAXPREP_SCHEDULER_HORIZON"
	envNameSchedUsefulness   = "WAXPREP_SCHEDULER_USEFULNESS_WINDOW"
	envNameSchedGrace        = "WAXPREP_SCHEDULER_RECOVERY_GRACE"
	envNameSchedBatch        = "WAXPREP_SCHEDULER_RECOVERY_BATCH"
	envNameSchedSpread       = "WAXPREP_SCHEDULER_RECOVERY_SPREAD"
	envNameSchedOwnerChanges = "WAXPREP_SCHEDULER_MAX_OWNER_CHANGES_PER_DAY"
	envNameSchedPreview      = "WAXPREP_SCHEDULER_PREVIEW_COUNT"

	envNameDbStatement   = "WAXPREP_DATABASE_STATEMENT_TIMEOUT"
	envNameDbLock        = "WAXPREP_DATABASE_LOCK_TIMEOUT"
	envNameDbIdleTx      = "WAXPREP_DATABASE_IDLE_TRANSACTION_TIMEOUT"
	envNameDbMigrateStmt = "WAXPREP_DATABASE_MIGRATION_STATEMENT_TIMEOUT"
	envNameDbMigrateLock = "WAXPREP_DATABASE_MIGRATION_LOCK_TIMEOUT"
	envNameDbMigrations  = "WAXPREP_DATABASE_MIGRATIONS"

	envNameIdentitySessionTTL     = "WAXPREP_IDENTITY_SESSION_TTL"
	envNameIdentityEventRetention = "WAXPREP_IDENTITY_SECURITY_EVENT_RETENTION"

	envNameProvenanceAccess = "WAXPREP_PROVENANCE_ACCESS_FILE"

	// envNameSecretFileRoot sits deliberately outside the reserved
	// WAXPREP_SECRET_ credential namespace: Load skips every key carrying
	// that prefix before parsing (the prefix belongs to internal/secrets
	// material), and the environment source maps a credential named
	// file-root onto exactly the prefixed spelling, so a settings key inside
	// the reserved prefix could never be parsed and would collide with a
	// credential. The plural keeps the two vocabularies disjoint.
	envNameSecretFileRoot = "WAXPREP_SECRETS_FILE_ROOT"
)

// The storage and data-lifecycle sections' setting keys, Stage 08. The
// storage section configures the objectstore and the lifecycle section the
// data lifecycle; both keep the fixed-vocabulary discipline of the keys
// above, so a misspelling is a fault, never a silent ignore.
const (
	envNameStorageProvider           = "WAXPREP_STORAGE_PROVIDER"
	envNameStorageFilesystemRoot     = "WAXPREP_STORAGE_FILESYSTEM_ROOT"
	envNameStorageS3Endpoint         = "WAXPREP_STORAGE_S3_ENDPOINT"
	envNameStorageS3Region           = "WAXPREP_STORAGE_S3_REGION"
	envNameStorageS3Bucket           = "WAXPREP_STORAGE_S3_BUCKET"
	envNameStorageS3ForcePathStyle   = "WAXPREP_STORAGE_S3_FORCE_PATH_STYLE"
	envNameStorageCredentials        = "WAXPREP_STORAGE_CREDENTIALS"
	envNameStorageMaxObjectBytes     = "WAXPREP_STORAGE_MAX_OBJECT_BYTES"
	envNameStorageMultipartThreshold = "WAXPREP_STORAGE_MULTIPART_THRESHOLD_BYTES"
	envNameStorageMultipartPart      = "WAXPREP_STORAGE_MULTIPART_PART_BYTES"
	envNameStoragePresignTTL         = "WAXPREP_STORAGE_PRESIGN_TTL"
	envNameStorageStagingTTL         = "WAXPREP_STORAGE_STAGING_TTL"
	envNameStorageQuotaMaxBytes      = "WAXPREP_STORAGE_QUOTA_MAX_BYTES"
	envNameStorageQuotaMaxObjects    = "WAXPREP_STORAGE_QUOTA_MAX_OBJECTS"
	envNameStorageQuotaMaxVersions   = "WAXPREP_STORAGE_QUOTA_MAX_VERSIONS_PER_OBJECT"
	envNameStorageAuditSampleRate    = "WAXPREP_STORAGE_AUDIT_SAMPLE_RATE"

	envNameLifecycleSweepInterval     = "WAXPREP_LIFECYCLE_SWEEP_INTERVAL"
	envNameLifecycleSweepBatch        = "WAXPREP_LIFECYCLE_SWEEP_BATCH"
	envNameLifecycleArchivalThreshold = "WAXPREP_LIFECYCLE_ARCHIVAL_THRESHOLD_DAYS"
	envNameLifecycleEventLogFloor     = "WAXPREP_LIFECYCLE_EVENT_LOG_FLOOR_DAYS"
	envNameLifecycleStagingGrace      = "WAXPREP_LIFECYCLE_STAGING_GRACE"
	envNameLifecycleDrillInterval     = "WAXPREP_LIFECYCLE_DRILL_INTERVAL"
)

// Log-level token constants: the declared level vocabulary of
// WAXPREP_LOG_LEVEL. The parse switch dispatches on these named constants,
// never on inline literals.
const (
	levelTokenDebug = "debug"
	levelTokenInfo  = "info"
	levelTokenWarn  = "warn"
	levelTokenError = "error"
)

// Endpoint scheme constants: the only schemes a telemetry endpoint may use.
const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

// Migration mode tokens: the declared vocabulary of
// WAXPREP_DATABASE_MIGRATIONS.
const (
	migrationTokenAuto   = "auto"
	migrationTokenVerify = "verify"
)

// Storage provider tokens: the declared vocabulary of
// WAXPREP_STORAGE_PROVIDER, mirroring the objectstore's own provider
// selection. The parse switch dispatches on these named constants, never on
// inline literals, and an unknown token is a fault, never a guess.
const (
	providerTokenS3         = "s3"
	providerTokenFilesystem = "filesystem"
	providerTokenMemory     = "memory"
)

// storageCredentialsRequirementName is the one requirement name the s3
// provider selection accepts for WAXPREP_STORAGE_CREDENTIALS: the
// objectstore credential requirement the vault resolves. The constant
// mirrors objectstore.CredentialsRequirementName deliberately — this
// package configures the storage subsystem and cannot import it — and the
// test suite pins the two spellings together, so they cannot drift.
const storageCredentialsRequirementName = "object-storage-credentials"

// Fault codes emitted by Load. They extend the stable CFG- vocabulary of
// configuration faults; a failed context uses the timeout and cancelled
// categories with its own codes.
const (
	codeUnknownSetting     = "CFG-UNKNOWN-SETTING"
	codeDuplicateSetting   = "CFG-DUPLICATE-SETTING"
	codeInvalidValue       = "CFG-INVALID-VALUE"
	codeInvalidCombination = "CFG-INVALID-COMBINATION"
	codeUnknownEnv         = "CFG-UNKNOWN-ENV"
	codeMissingRequired    = "CFG-MISSING-REQUIRED"
	codeProdRestriction    = "CFG-PROD-RESTRICTION"
	codeMissingSource      = "CFG-MISSING-SOURCE"
	codeMalformedEntry     = "CFG-MALFORMED-ENTRY"
	codeContextCancelled   = "CFG-CONTEXT-CANCELLED"
	codeContextExpired     = "CFG-CONTEXT-EXPIRED"
)

// Safe built-in defaults, applied before any override is read. They are
// deliberately conservative so an unconfigured process starts validly —
// with one deliberate exception: the environment identity has no default.
// A deployment that forgets WAXPREP_ENV must not silently run as
// development, because the production-only restrictions would then not
// apply; the missing key is a configuration fault instead.
const (
	defaultLogLevel       = slog.LevelInfo
	defaultSampleRatio    = 1.0
	defaultExportInterval = 30 * time.Second
	defaultExportTimeout  = 10 * time.Second
	defaultQueueLimit     = 2048
	defaultBatchLimit     = 512
	defaultHealthAddress  = "127.0.0.1:19190"
	defaultStartupTimeout = 30 * time.Second
	defaultDrainTimeout   = 15 * time.Second
	defaultStopTimeout    = 20 * time.Second
)

// Background and scheduler defaults. Background execution is deliberately
// opt-in: Enabled keeps its zero value, and every other knob is the
// conservative budget a small deployment can run on unchanged. The default
// heartbeat and drain reserve sit well below the default lease, so the
// cross-field lease discipline holds out of the box.
const (
	defaultBackgroundSlots        = 4
	defaultBackgroundLease        = 30 * time.Second
	defaultBackgroundHeartbeat    = 10 * time.Second
	defaultBackgroundPoll         = time.Second
	defaultBackgroundBatch        = 50
	defaultBackgroundDrainReserve = 3 * time.Second
	defaultBackgroundRetention    = 168 * time.Hour
	defaultBackgroundMaintenance  = time.Hour
	defaultBackgroundBackoffBase  = 5 * time.Second
	defaultBackgroundBackoffCap   = 10 * time.Minute
	defaultBackgroundSnoozeLimit  = 10
	defaultSchedulerMinGap        = 15 * time.Minute
	defaultSchedulerMaxSchedules  = 20
	defaultSchedulerMaxRules      = 8
	defaultSchedulerHorizon       = 8760 * time.Hour
	defaultSchedulerUsefulness    = time.Hour
	defaultSchedulerGrace         = 30 * time.Second
	defaultSchedulerBatch         = 100
	defaultSchedulerSpread        = 5 * time.Second
	defaultSchedulerOwnerChanges  = 50
	defaultSchedulerPreviewCount  = 3

	// Database budget defaults, the Stage 06 decision: five seconds per
	// query, two seconds per lock wait and ten seconds for an idle
	// transaction — measured starting points, tunable per deployment —
	// with the migration runner's own far larger DDL budgets. The
	// defaults are deliberately finite: no query or lock wait runs
	// unbounded by accident.
	defaultDatabaseStatement   = 5 * time.Second
	defaultDatabaseLock        = 2 * time.Second
	defaultDatabaseIdleTx      = 10 * time.Second
	defaultDatabaseMigrateStmt = 10 * time.Minute
	defaultDatabaseMigrateLock = 30 * time.Second

	// The migration mode itself has no default value: an empty setting is
	// resolved from the environment in the cross-field rules, production
	// verifying and development applying, so neither environment can
	// inherit the other's rule silently.
	defaultDatabaseMigrations = ""

	defaultProvenanceAccessFile = ".wax/provenance-access.json"
	defaultSecretsFileRoot      = "secrets"
)

// The identity section's safe defaults and bounds, Stage 07: a one-day
// session lifetime, a thirty-day audit retention, and hard ceilings a
// deployment cannot talk the configuration past.
const (
	defaultIdentitySessionTTL     = 24 * time.Hour
	defaultIdentityEventRetention = 30 * 24 * time.Hour
	maxIdentitySessionTTL         = 30 * 24 * time.Hour
	maxIdentityEventRetention     = 365 * 24 * time.Hour
)

// The storage section's safe defaults and bounds, Stage 08. The provider
// selection deliberately has no default — the honest-selection rule: a
// deployment that runs the objectstore names its provider explicitly. The
// byte ceilings keep one object between one byte and a gibibyte, the
// multipart knobs inside the S3 protocol's part-size rules, and the two
// windows minutes-to-hours wide. The quota defaults are generous and their
// lower bound is one, because zero-means-unbounded is refused: a quota
// section that exists must be real.
const (
	defaultStorageMaxObjectBytes     = 64 << 20 // 64 MiB
	minStorageMaxObjectBytes         = 1
	maxStorageMaxObjectBytes         = 1 << 30  // 1 GiB
	defaultStorageMultipartThreshold = 32 << 20 // 32 MiB
	minStorageMultipartThreshold     = 1
	maxStorageMultipartThreshold     = 512 << 20 // 512 MiB
	defaultStorageMultipartPart      = 8 << 20   // 8 MiB
	// minStorageMultipartPart is S3's minimum part size: a smaller part
	// would make every multipart commit fail at the provider.
	minStorageMultipartPart = 5 << 20 // 5 MiB
	maxStorageMultipartPart = 64 << 20

	defaultStoragePresignTTL = 5 * time.Minute
	maxStoragePresignTTL     = time.Hour
	defaultStorageStagingTTL = 6 * time.Hour
	maxStorageStagingTTL     = 24 * time.Hour

	defaultStorageQuotaMaxBytes   = 10 << 30 // 10 GiB
	minStorageQuotaMaxBytes       = 1
	maxStorageQuotaMaxBytes       = 1 << 40 // 1 TiB
	defaultStorageQuotaMaxObjects = 10000
	minStorageQuotaMaxObjects     = 1
	maxStorageQuotaMaxObjects     = 1000000

	defaultStorageQuotaMaxVersions = 50
	minStorageQuotaMaxVersions     = 1
	maxStorageQuotaMaxVersions     = 10000

	// The audit sample rate defaults to auditing every candidate the batch
	// claims: sampling is a deliberate opt-in reduction, never a silent
	// behavior change on upgrade. The bounds are the open-closed (0, 1]:
	// zero would silently disable verification.
	defaultStorageAuditSampleRate = 1.0
)

// The data-lifecycle section's safe defaults and bounds, Stage 08: the
// sweep engine runs every five minutes in bounded batches, the two
// day-count windows are whole days with a hundred-year ceiling, the
// reaping grace never drops below the five minutes the reaper needs to
// tell a slow commit from an abandoned session, and the restore drill
// keeps the Stage 06 weekly cadence inside a thirty-day ceiling.
const (
	defaultLifecycleSweepInterval = 5 * time.Minute
	maxLifecycleSweepInterval     = time.Hour

	minLifecycleSweepBatch     = 1
	defaultLifecycleSweepBatch = 100
	maxLifecycleSweepBatch     = 10000

	minLifecycleArchivalThresholdDays     = 1
	defaultLifecycleArchivalThresholdDays = 730
	maxLifecycleArchivalThresholdDays     = 36500

	minLifecycleEventLogFloorDays     = 1
	defaultLifecycleEventLogFloorDays = 365
	maxLifecycleEventLogFloorDays     = 36500

	minLifecycleStagingGrace     = 5 * time.Minute
	defaultLifecycleStagingGrace = 30 * time.Minute
	maxLifecycleStagingGrace     = 24 * time.Hour

	// transientRetentionFloor mirrors the datalifecycle's own
	// retention-class floor for the transient class: the reaping grace
	// must cover it. Config cannot import the datalifecycle (the cycle
	// runs datalifecycle → objectstore → secrets → config), so the value
	// is mirrored deliberately and pinned behaviorally by the
	// datalifecycle suite's cross-check.
	transientRetentionFloor = 10 * time.Minute

	defaultLifecycleDrillInterval = 168 * time.Hour
	maxLifecycleDrillInterval     = 720 * time.Hour
)

// defaultQueueName is the name of the shared lane every job kind lands in
// unless it declares another queue: the background queue list defaults to
// this one queue, so an unconfigured worker still drains the work the
// composition root enqueues into it.
const defaultQueueName = "default"

// Constraint bounds. The constraint phrases in fault details describe these
// same bounds, so the detail and the check cannot drift apart.
const (
	minSampleRatio    = 0.0
	maxSampleRatio    = 1.0
	maxExportInterval = 10 * time.Minute
	maxExportTimeout  = 5 * time.Minute
	minQueueLimit     = 1
	maxQueueLimit     = 65536
	maxStartupTimeout = 10 * time.Minute
	maxDrainTimeout   = 5 * time.Minute
	maxStopTimeout    = 10 * time.Minute

	// The valid TCP port range a health listener may bind. A port outside
	// it is refused at configuration load, not discovered later when the
	// listener fails to bind.
	minTCPPort = 1
	maxTCPPort = 65535

	// The only path a telemetry endpoint may carry: none at all, or a lone
	// trailing slash. The signal-specific paths are appended by the
	// observability system, so an endpoint that already carries one is a
	// contract violation, not a base address.
	emptyPath = ""
	slashPath = "/"
)

// Background bounds. The lease-family ceilings are wide enough for a slow,
// deliberate deployment and narrow enough that a mistake cannot configure
// an unusable worker; the cross-field rules in validate tighten the
// heartbeat and the drain reserve against the lease itself.
const (
	minBackgroundSlots        = 1
	maxBackgroundSlots        = 256
	minBackgroundBatch        = 1
	maxBackgroundBatch        = 1000
	minBackgroundSnoozeLimit  = 1
	maxBackgroundSnoozeLimit  = 1000
	maxBackgroundLease        = time.Hour
	maxBackgroundHeartbeat    = 15 * time.Minute
	maxBackgroundPoll         = 5 * time.Minute
	maxBackgroundDrainReserve = 15 * time.Minute
	maxBackgroundRetention    = 90 * 24 * time.Hour
	maxBackgroundMaintenance  = 7 * 24 * time.Hour
	maxBackgroundBackoffBase  = time.Hour
	maxBackgroundBackoffCap   = 24 * time.Hour
)

// Scheduler bounds. The horizon ceiling matches the ten-year planning
// window the recurrence grammar's own limits assume, so the configuration
// cannot widen the search past what the time engine will scan.
const (
	minSchedulerMaxSchedules  = 1
	maxSchedulerMaxSchedules  = 1000
	minSchedulerMaxRules      = 1
	maxSchedulerMaxRules      = 64
	minSchedulerRecoveryBatch = 1
	maxSchedulerRecoveryBatch = 1000
	minSchedulerOwnerChanges  = 1
	maxSchedulerOwnerChanges  = 10000
	minSchedulerPreviewCount  = 1
	maxSchedulerPreviewCount  = 20
	maxSchedulerMinGap        = 24 * time.Hour
	maxSchedulerHorizon       = 10 * 365 * 24 * time.Hour
	maxSchedulerUsefulness    = 24 * time.Hour
	maxSchedulerGrace         = time.Hour
	maxSchedulerSpread        = 5 * time.Minute
)

// Database budget bounds: generous in both directions, but finite, because
// every unbounded budget is a stuck-connection budget.
const (
	minDatabaseStatement   = 100 * time.Millisecond
	maxDatabaseStatement   = time.Hour
	minDatabaseLock        = 10 * time.Millisecond
	maxDatabaseLock        = time.Hour
	minDatabaseIdleTx      = time.Second
	maxDatabaseIdleTx      = time.Hour
	minDatabaseMigrateStmt = time.Second
	maxDatabaseMigrateStmt = 24 * time.Hour
	minDatabaseMigrateLock = 10 * time.Millisecond
	maxDatabaseMigrateLock = time.Hour
)

// Small technical separators, named so no inline literal carries meaning.
const (
	pairSeparator      = "="
	lineSeparator      = "\n"
	queueListSeparator = ","
	pathSeparator      = "/"
)

// parentDirSegment is the one path segment a configured relative path may
// never contain: it names the parent of the current position and would let
// the configuration step outside the deployment tree.
const parentDirSegment = ".."

// builder accumulates defaults, parsed overrides and the derived display
// forms while one Load call runs, then hands back an immutable Config. It
// exists only inside that single call, so the Config type itself never
// gains a mutating method.
type builder struct {
	cfg    Config
	seen   map[string]bool
	envSet bool
}

// newBuilder starts from the safe built-in defaults, with the environment
// identity deliberately unset: only an explicit WAXPREP_ENV selects it.
func newBuilder() *builder {
	return &builder{
		cfg: Config{
			logging: Logging{
				Level: defaultLogLevel,
			},
			telemetry: Telemetry{
				SampleRatio:    defaultSampleRatio,
				ExportInterval: defaultExportInterval,
				ExportTimeout:  defaultExportTimeout,
				QueueLimit:     defaultQueueLimit,
				BatchLimit:     defaultBatchLimit,
			},
			health: Health{
				Address: defaultHealthAddress,
			},
			lifecycle: Lifecycle{
				StartupTimeout: defaultStartupTimeout,
				DrainTimeout:   defaultDrainTimeout,
				StopTimeout:    defaultStopTimeout,
			},
			background: Background{
				// Enabled keeps its zero value: background execution is
				// opt-in, and the safe default is not to run it.
				Slots:               defaultBackgroundSlots,
				Queues:              []string{defaultQueueName},
				Lease:               defaultBackgroundLease,
				Heartbeat:           defaultBackgroundHeartbeat,
				Poll:                defaultBackgroundPoll,
				Batch:               defaultBackgroundBatch,
				DrainReserve:        defaultBackgroundDrainReserve,
				Retention:           defaultBackgroundRetention,
				MaintenanceInterval: defaultBackgroundMaintenance,
				BackoffBase:         defaultBackgroundBackoffBase,
				BackoffCap:          defaultBackgroundBackoffCap,
				SnoozeLimit:         defaultBackgroundSnoozeLimit,
			},
			scheduler: Scheduler{
				MinGap:                defaultSchedulerMinGap,
				Horizon:               defaultSchedulerHorizon,
				UsefulnessWindow:      defaultSchedulerUsefulness,
				RecoveryGrace:         defaultSchedulerGrace,
				RecoverySpread:        defaultSchedulerSpread,
				MaxSchedulesPerOwner:  defaultSchedulerMaxSchedules,
				MaxRulesPerRevision:   defaultSchedulerMaxRules,
				RecoveryBatch:         defaultSchedulerBatch,
				MaxOwnerChangesPerDay: defaultSchedulerOwnerChanges,
				PreviewCount:          defaultSchedulerPreviewCount,
			},
			database: Database{
				StatementTimeout:          defaultDatabaseStatement,
				LockTimeout:               defaultDatabaseLock,
				IdleTxTimeout:             defaultDatabaseIdleTx,
				MigrationStatementTimeout: defaultDatabaseMigrateStmt,
				MigrationLockTimeout:      defaultDatabaseMigrateLock,
				Migrations:                defaultDatabaseMigrations,
			},
			identity: Identity{
				SessionTTL:     defaultIdentitySessionTTL,
				EventRetention: defaultIdentityEventRetention,
			},
			provenance: Provenance{
				AccessFile: defaultProvenanceAccessFile,
			},
			secrets: Secrets{
				FileRoot: defaultSecretsFileRoot,
			},
			storage: Storage{
				// Provider keeps its zero value: the selection has no
				// default, and the cross-field rules refuse a
				// background-enabled deployment that never made one.
				MaxObjectBytes:            defaultStorageMaxObjectBytes,
				MultipartThresholdBytes:   defaultStorageMultipartThreshold,
				MultipartPartBytes:        defaultStorageMultipartPart,
				PresignTTL:                defaultStoragePresignTTL,
				StagingTTL:                defaultStorageStagingTTL,
				QuotaMaxBytes:             defaultStorageQuotaMaxBytes,
				QuotaMaxObjects:           defaultStorageQuotaMaxObjects,
				QuotaMaxVersionsPerObject: defaultStorageQuotaMaxVersions,
				AuditSampleRate:           defaultStorageAuditSampleRate,
			},
			dataLifecycle: DataLifecycle{
				SweepInterval:         defaultLifecycleSweepInterval,
				SweepBatch:            defaultLifecycleSweepBatch,
				ArchivalThresholdDays: defaultLifecycleArchivalThresholdDays,
				EventLogFloorDays:     defaultLifecycleEventLogFloorDays,
				StagingGrace:          defaultLifecycleStagingGrace,
				DrillInterval:         defaultLifecycleDrillInterval,
			},
			levelName: levelTokenInfo,
		},
		seen: make(map[string]bool),
	}
}

// apply parses one recognised setting into the builder. The default arm
// turns any prefixed key outside the setting vocabulary into a fault.
func (b *builder) apply(key, value string) error {
	switch key {
	case envNameEnv:
		return b.applyEnvironment(value)
	case envNameLogLevel:
		return b.applyLogLevel(value)
	case envNameTelEnabled:
		return b.applyBoolSetting(envNameTelEnabled, value, &b.cfg.telemetry.Enabled)
	case envNameTelInsecure:
		return b.applyBoolSetting(envNameTelInsecure, value, &b.cfg.telemetry.Insecure)
	case envNameTelEndpoint:
		return b.applyEndpoint(value)
	case envNameTelSample:
		return b.applySampleRatio(value)
	case envNameTelInterval:
		return b.applyDurationSetting(envNameTelInterval, value, maxExportInterval, &b.cfg.telemetry.ExportInterval)
	case envNameTelTimeout:
		return b.applyDurationSetting(envNameTelTimeout, value, maxExportTimeout, &b.cfg.telemetry.ExportTimeout)
	case envNameTelQueue:
		return b.applyIntSetting(envNameTelQueue, value, minQueueLimit, maxQueueLimit, &b.cfg.telemetry.QueueLimit)
	case envNameTelBatch:
		return b.applyIntSetting(envNameTelBatch, value, minQueueLimit, maxQueueLimit, &b.cfg.telemetry.BatchLimit)
	case envNameHealthAddr:
		return b.applyHealthAddress(value)
	case envNameStartupTimeout:
		return b.applyDurationSetting(envNameStartupTimeout, value, maxStartupTimeout, &b.cfg.lifecycle.StartupTimeout)
	case envNameDrainTimeout:
		return b.applyDurationSetting(envNameDrainTimeout, value, maxDrainTimeout, &b.cfg.lifecycle.DrainTimeout)
	case envNameStopTimeout:
		return b.applyDurationSetting(envNameStopTimeout, value, maxStopTimeout, &b.cfg.lifecycle.StopTimeout)
	case envNameBgEnabled:
		return b.applyBoolSetting(envNameBgEnabled, value, &b.cfg.background.Enabled)
	case envNameBgSlots:
		return b.applyIntSetting(envNameBgSlots, value, minBackgroundSlots, maxBackgroundSlots, &b.cfg.background.Slots)
	case envNameBgQueues:
		return b.applyQueues(value)
	case envNameBgLease:
		return b.applyDurationSetting(envNameBgLease, value, maxBackgroundLease, &b.cfg.background.Lease)
	case envNameBgHeartbeat:
		return b.applyDurationSetting(envNameBgHeartbeat, value, maxBackgroundHeartbeat, &b.cfg.background.Heartbeat)
	case envNameBgPoll:
		return b.applyDurationSetting(envNameBgPoll, value, maxBackgroundPoll, &b.cfg.background.Poll)
	case envNameBgBatch:
		return b.applyIntSetting(envNameBgBatch, value, minBackgroundBatch, maxBackgroundBatch, &b.cfg.background.Batch)
	case envNameBgDrainReserve:
		return b.applyDurationSetting(envNameBgDrainReserve, value, maxBackgroundDrainReserve, &b.cfg.background.DrainReserve)
	case envNameBgRetention:
		return b.applyDurationSetting(envNameBgRetention, value, maxBackgroundRetention, &b.cfg.background.Retention)
	case envNameBgMaintenance:
		return b.applyDurationSetting(envNameBgMaintenance, value, maxBackgroundMaintenance, &b.cfg.background.MaintenanceInterval)
	case envNameBgBackoffBase:
		return b.applyDurationSetting(envNameBgBackoffBase, value, maxBackgroundBackoffBase, &b.cfg.background.BackoffBase)
	case envNameBgBackoffCap:
		return b.applyDurationSetting(envNameBgBackoffCap, value, maxBackgroundBackoffCap, &b.cfg.background.BackoffCap)
	case envNameBgSnoozeLimit:
		return b.applyIntSetting(envNameBgSnoozeLimit, value, minBackgroundSnoozeLimit, maxBackgroundSnoozeLimit, &b.cfg.background.SnoozeLimit)
	case envNameSchedMinGap:
		return b.applyDurationSetting(envNameSchedMinGap, value, maxSchedulerMinGap, &b.cfg.scheduler.MinGap)
	case envNameSchedMaxSchedules:
		return b.applyIntSetting(envNameSchedMaxSchedules, value, minSchedulerMaxSchedules, maxSchedulerMaxSchedules, &b.cfg.scheduler.MaxSchedulesPerOwner)
	case envNameSchedMaxRules:
		return b.applyIntSetting(envNameSchedMaxRules, value, minSchedulerMaxRules, maxSchedulerMaxRules, &b.cfg.scheduler.MaxRulesPerRevision)
	case envNameSchedHorizon:
		return b.applyDurationSetting(envNameSchedHorizon, value, maxSchedulerHorizon, &b.cfg.scheduler.Horizon)
	case envNameSchedUsefulness:
		return b.applyDurationSetting(envNameSchedUsefulness, value, maxSchedulerUsefulness, &b.cfg.scheduler.UsefulnessWindow)
	case envNameSchedGrace:
		return b.applyDurationSetting(envNameSchedGrace, value, maxSchedulerGrace, &b.cfg.scheduler.RecoveryGrace)
	case envNameSchedBatch:
		return b.applyIntSetting(envNameSchedBatch, value, minSchedulerRecoveryBatch, maxSchedulerRecoveryBatch, &b.cfg.scheduler.RecoveryBatch)
	case envNameSchedSpread:
		return b.applyDurationSetting(envNameSchedSpread, value, maxSchedulerSpread, &b.cfg.scheduler.RecoverySpread)
	case envNameSchedOwnerChanges:
		return b.applyIntSetting(envNameSchedOwnerChanges, value, minSchedulerOwnerChanges, maxSchedulerOwnerChanges, &b.cfg.scheduler.MaxOwnerChangesPerDay)
	case envNameSchedPreview:
		return b.applyIntSetting(envNameSchedPreview, value, minSchedulerPreviewCount, maxSchedulerPreviewCount, &b.cfg.scheduler.PreviewCount)
	case envNameDbStatement:
		return b.applyDurationSetting(envNameDbStatement, value, maxDatabaseStatement, &b.cfg.database.StatementTimeout)
	case envNameDbLock:
		return b.applyDurationSetting(envNameDbLock, value, maxDatabaseLock, &b.cfg.database.LockTimeout)
	case envNameDbIdleTx:
		return b.applyDurationSetting(envNameDbIdleTx, value, maxDatabaseIdleTx, &b.cfg.database.IdleTxTimeout)
	case envNameIdentitySessionTTL:
		return b.applyDurationSetting(envNameIdentitySessionTTL, value, maxIdentitySessionTTL, &b.cfg.identity.SessionTTL)
	case envNameIdentityEventRetention:
		return b.applyDurationSetting(envNameIdentityEventRetention, value, maxIdentityEventRetention, &b.cfg.identity.EventRetention)
	case envNameDbMigrateStmt:
		return b.applyDurationSetting(envNameDbMigrateStmt, value, maxDatabaseMigrateStmt, &b.cfg.database.MigrationStatementTimeout)
	case envNameDbMigrateLock:
		return b.applyDurationSetting(envNameDbMigrateLock, value, maxDatabaseMigrateLock, &b.cfg.database.MigrationLockTimeout)
	case envNameDbMigrations:
		if value != migrationTokenAuto && value != migrationTokenVerify {
			return faults.New(faults.CategoryConfiguration, codeInvalidValue,
				settingDetail(envNameDbMigrations, "must be one of "+migrationTokenAuto+" or "+migrationTokenVerify))
		}
		b.cfg.database.Migrations = value
		return nil
	case envNameProvenanceAccess:
		return b.applyProvenanceAccessFile(value)
	case envNameSecretFileRoot:
		return b.applySecretFileRoot(value)
	case envNameStorageProvider:
		return b.applyStorageProvider(value)
	case envNameStorageFilesystemRoot:
		return b.applyFilesystemRoot(value)
	case envNameStorageS3Endpoint:
		return b.applyS3Endpoint(value)
	case envNameStorageS3Region:
		b.cfg.storage.S3Region = value
		return nil
	case envNameStorageS3Bucket:
		b.cfg.storage.S3Bucket = value
		return nil
	case envNameStorageS3ForcePathStyle:
		return b.applyBoolSetting(envNameStorageS3ForcePathStyle, value, &b.cfg.storage.S3ForcePathStyle)
	case envNameStorageCredentials:
		b.cfg.storage.CredentialsRequirementName = value
		return nil
	case envNameStorageMaxObjectBytes:
		return b.applyInt64Setting(envNameStorageMaxObjectBytes, value, minStorageMaxObjectBytes, maxStorageMaxObjectBytes, &b.cfg.storage.MaxObjectBytes)
	case envNameStorageMultipartThreshold:
		return b.applyInt64Setting(envNameStorageMultipartThreshold, value, minStorageMultipartThreshold, maxStorageMultipartThreshold, &b.cfg.storage.MultipartThresholdBytes)
	case envNameStorageMultipartPart:
		return b.applyInt64Setting(envNameStorageMultipartPart, value, minStorageMultipartPart, maxStorageMultipartPart, &b.cfg.storage.MultipartPartBytes)
	case envNameStoragePresignTTL:
		return b.applyDurationSetting(envNameStoragePresignTTL, value, maxStoragePresignTTL, &b.cfg.storage.PresignTTL)
	case envNameStorageStagingTTL:
		return b.applyDurationSetting(envNameStorageStagingTTL, value, maxStorageStagingTTL, &b.cfg.storage.StagingTTL)
	case envNameStorageQuotaMaxBytes:
		return b.applyInt64Setting(envNameStorageQuotaMaxBytes, value, minStorageQuotaMaxBytes, maxStorageQuotaMaxBytes, &b.cfg.storage.QuotaMaxBytes)
	case envNameStorageQuotaMaxObjects:
		return b.applyInt64Setting(envNameStorageQuotaMaxObjects, value, minStorageQuotaMaxObjects, maxStorageQuotaMaxObjects, &b.cfg.storage.QuotaMaxObjects)
	case envNameStorageQuotaMaxVersions:
		return b.applyInt64Setting(envNameStorageQuotaMaxVersions, value, minStorageQuotaMaxVersions, maxStorageQuotaMaxVersions, &b.cfg.storage.QuotaMaxVersionsPerObject)
	case envNameStorageAuditSampleRate:
		return b.applyAuditSampleRate(value)
	case envNameLifecycleSweepInterval:
		return b.applyDurationSetting(envNameLifecycleSweepInterval, value, maxLifecycleSweepInterval, &b.cfg.dataLifecycle.SweepInterval)
	case envNameLifecycleSweepBatch:
		return b.applyIntSetting(envNameLifecycleSweepBatch, value, minLifecycleSweepBatch, maxLifecycleSweepBatch, &b.cfg.dataLifecycle.SweepBatch)
	case envNameLifecycleArchivalThreshold:
		return b.applyIntSetting(envNameLifecycleArchivalThreshold, value, minLifecycleArchivalThresholdDays, maxLifecycleArchivalThresholdDays, &b.cfg.dataLifecycle.ArchivalThresholdDays)
	case envNameLifecycleEventLogFloor:
		return b.applyIntSetting(envNameLifecycleEventLogFloor, value, minLifecycleEventLogFloorDays, maxLifecycleEventLogFloorDays, &b.cfg.dataLifecycle.EventLogFloorDays)
	case envNameLifecycleStagingGrace:
		return b.applyRangedDurationSetting(envNameLifecycleStagingGrace, value, minLifecycleStagingGrace, maxLifecycleStagingGrace, &b.cfg.dataLifecycle.StagingGrace)
	case envNameLifecycleDrillInterval:
		return b.applyDurationSetting(envNameLifecycleDrillInterval, value, maxLifecycleDrillInterval, &b.cfg.dataLifecycle.DrillInterval)
	default:
		return faults.New(faults.CategoryConfiguration, codeUnknownSetting, settingDetail(key, "is not a recognised setting in the "+Prefix+" namespace"))
	}
}

// applyEnvironment parses WAXPREP_ENV. A name outside the declared
// environments is a fault, never a silent fallback, and the key has no
// default: an explicit selection is required at validation time.
func (b *builder) applyEnvironment(value string) error {
	env := Environment(value)
	if !env.Valid() {
		return faults.New(faults.CategoryConfiguration, codeUnknownEnv, settingDetail(envNameEnv, "must name one of the declared environments"))
	}
	b.cfg.env = env
	b.envSet = true
	return nil
}

// applyLogLevel parses WAXPREP_LOG_LEVEL by dispatching on the named level
// tokens; anything else is a fault. The matched token is kept as the
// canonical level name Summary renders.
func (b *builder) applyLogLevel(value string) error {
	var level slog.Level
	switch value {
	case levelTokenDebug:
		level = slog.LevelDebug
	case levelTokenInfo:
		level = slog.LevelInfo
	case levelTokenWarn:
		level = slog.LevelWarn
	case levelTokenError:
		level = slog.LevelError
	default:
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameLogLevel, "must be one of the declared level tokens"))
	}
	b.cfg.logging.Level = level
	b.cfg.levelName = value
	return nil
}

// applyBoolSetting parses one boolean setting with strconv.ParseBool.
func (b *builder) applyBoolSetting(key, value string, target *bool) error {
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(key, "must be a boolean accepted by strconv.ParseBool"))
	}
	*target = parsed
	return nil
}

// applySampleRatio parses WAXPREP_TELEMETRY_SAMPLE and enforces the closed
// [0, 1] range. NaN is rejected explicitly because it compares false
// against both bounds and would otherwise slip through.
func (b *builder) applySampleRatio(value string) error {
	ratio, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameTelSample, "must be a number"))
	}
	if math.IsNaN(ratio) || ratio < minSampleRatio || ratio > maxSampleRatio {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameTelSample, fmt.Sprintf("must be a number within [%g, %g]", minSampleRatio, maxSampleRatio)))
	}
	b.cfg.telemetry.SampleRatio = ratio
	return nil
}

// applyAuditSampleRate parses WAXPREP_STORAGE_AUDIT_SAMPLE_RATE and
// enforces the open-closed (0, 1] range: zero would silently disable
// verification, so the lower bound is exclusive. NaN is rejected
// explicitly because it compares false against both bounds.
func (b *builder) applyAuditSampleRate(value string) error {
	rate, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameStorageAuditSampleRate, "must be a number"))
	}
	if math.IsNaN(rate) || rate <= 0 || rate > 1 {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameStorageAuditSampleRate, fmt.Sprintf("must be a number within (%g, %g]", 0.0, 1.0)))
	}
	b.cfg.storage.AuditSampleRate = rate
	return nil
}

// applyDurationSetting parses one duration setting and enforces its
// strictly-positive, upper-bounded range.
func (b *builder) applyDurationSetting(key, value string, upper time.Duration, target *time.Duration) error {
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(key, "must be a duration accepted by time.ParseDuration"))
	}
	if parsed <= 0 || parsed > upper {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(key, "must be greater than zero and at most "+upper.String()))
	}
	*target = parsed
	return nil
}

// applyIntSetting parses one integer setting and enforces its closed range.
// The batch limit's cross-field fit within the queue limit is checked in
// validate, because source order must not decide whether it holds.
func (b *builder) applyIntSetting(key, value string, lower, upper int, target *int) error {
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(key, "must be an integer"))
	}
	if parsed < lower || parsed > upper {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(key, fmt.Sprintf("must be an integer within [%d, %d]", lower, upper)))
	}
	*target = parsed
	return nil
}

// applyHealthAddress parses WAXPREP_HEALTH_ADDRESS as a host:port listener
// address: both parts must be present, the port numeric, and the port inside
// the valid TCP range, so an unbindable address is refused at configuration
// load instead of being discovered when the listener fails to bind.
func (b *builder) applyHealthAddress(value string) error {
	host, port, err := net.SplitHostPort(value)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameHealthAddr, "must be a host:port address"))
	}
	if host == "" || port == "" {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameHealthAddr, "must be a host:port address with a non-empty host and port"))
	}
	portNum, err := strconv.Atoi(port)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameHealthAddr, "must be a host:port address with a numeric port"))
	}
	if portNum < minTCPPort || portNum > maxTCPPort {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue,
			settingDetail(envNameHealthAddr, fmt.Sprintf("must be a host:port address with a TCP port within [%d, %d]", minTCPPort, maxTCPPort)))
	}
	b.cfg.health.Address = value
	return nil
}

// applyEndpoint parses WAXPREP_TELEMETRY_ENDPOINT as the collector's base
// address: an absolute http or https URL with a non-empty host and nothing
// else. Embedded credentials, a query string, a fragment or any
// signal-specific path are contract violations and are refused, because the
// observability system appends the standard signal paths itself and
// credentials belong to the secrets subsystem, not to a configuration
// string. The scheme://host display form Summary renders is derived here.
func (b *builder) applyEndpoint(value string) error {
	parsed, err := url.Parse(value)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameTelEndpoint, "must be an absolute http or https URL with a host"))
	}
	if !parsed.IsAbs() || parsed.Host == "" || (parsed.Scheme != schemeHTTP && parsed.Scheme != schemeHTTPS) {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameTelEndpoint, "must be an absolute http or https URL with a host"))
	}
	if parsed.User != nil {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameTelEndpoint, "must not carry credentials in the URL; authentication material belongs to the secrets subsystem"))
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameTelEndpoint, "must be a base address without a query string or fragment"))
	}
	if parsed.Path != emptyPath && parsed.Path != slashPath {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameTelEndpoint, "must be the collector base address; the signal paths are appended by the observability system"))
	}
	b.cfg.telemetry.Endpoint = value
	b.cfg.endpointScheme = parsed.Scheme
	b.cfg.endpointDisplay = parsed.Scheme + "://" + parsed.Host
	return nil
}

// applyQueues parses WAXPREP_BACKGROUND_QUEUES as the comma-separated list
// of queues the background workers drain: at least one name, every name
// trimmed and non-empty, and no name twice. The parser is bespoke, like the
// other shape-specific parsers, because a list is a different contract
// from a single-token setting, and a worker configured with an empty or
// duplicated lane would silently miss or double-claim work.
func (b *builder) applyQueues(value string) error {
	if value == "" {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue,
			settingDetail(envNameBgQueues, "must be a comma-separated list naming at least one queue"))
	}
	parts := strings.Split(value, queueListSeparator)
	queues := make([]string, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, name := range parts {
		name = strings.TrimSpace(name)
		if name == "" {
			return faults.New(faults.CategoryConfiguration, codeInvalidValue,
				settingDetail(envNameBgQueues, "must be a comma-separated list without an empty queue name"))
		}
		if seen[name] {
			return faults.New(faults.CategoryConfiguration, codeInvalidValue,
				settingDetail(envNameBgQueues, "must be a comma-separated list naming each queue at most once"))
		}
		seen[name] = true
		queues = append(queues, name)
	}
	b.cfg.background.Queues = queues
	return nil
}

// applyProvenanceAccessFile parses WAXPREP_PROVENANCE_ACCESS_FILE as the
// location of the owner-governed reveal allow list: a non-empty relative
// path below the process working directory, with no parent-directory
// segment anywhere in the supplied value, so the configuration cannot
// point the provenance boundary at a file outside the deployment tree. The
// cleaned path is what the configuration stores, so two spellings of one
// location cannot become two different access lists.
func (b *builder) applyProvenanceAccessFile(value string) error {
	if value == "" {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue,
			settingDetail(envNameProvenanceAccess, "must be a non-empty relative file path"))
	}
	for _, segment := range strings.Split(value, pathSeparator) {
		if segment == parentDirSegment {
			return faults.New(faults.CategoryConfiguration, codeInvalidValue,
				settingDetail(envNameProvenanceAccess, "must be a relative path without a parent-directory segment"))
		}
	}
	cleaned := path.Clean(value)
	if path.IsAbs(cleaned) {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue,
			settingDetail(envNameProvenanceAccess, "must be a relative path, not an absolute path"))
	}
	b.cfg.provenance.AccessFile = cleaned
	return nil
}

// applySecretFileRoot parses WAXPREP_SECRETS_FILE_ROOT as the credential
// file source's root directory: a non-empty relative path below the process
// working directory, with no parent-directory segment anywhere in the
// supplied value, so the configuration cannot point the credential loader
// outside the deployment tree. The cleaned path is what the configuration
// stores, mirroring the provenance access file's parser exactly, because the
// two paths obey the same confinement rule and two spellings of one root
// must not become two different roots.
func (b *builder) applySecretFileRoot(value string) error {
	if value == "" {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue,
			settingDetail(envNameSecretFileRoot, "must be a non-empty relative directory path"))
	}
	for _, segment := range strings.Split(value, pathSeparator) {
		if segment == parentDirSegment {
			return faults.New(faults.CategoryConfiguration, codeInvalidValue,
				settingDetail(envNameSecretFileRoot, "must be a relative path without a parent-directory segment"))
		}
	}
	cleaned := path.Clean(value)
	if path.IsAbs(cleaned) {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue,
			settingDetail(envNameSecretFileRoot, "must be a relative path, not an absolute path"))
	}
	b.cfg.secrets.FileRoot = cleaned
	return nil
}

// applyStorageProvider parses WAXPREP_STORAGE_PROVIDER by dispatching on the
// named provider tokens; anything else — an explicitly empty value included
// — is a fault, never a silent fallback. The key itself has no default: a
// background-enabled deployment that never names a provider is refused at
// validation time, the honest-selection rule WAXPREP_ENV follows, scoped to
// the section's consumer the way the telemetry endpoint rule is.
func (b *builder) applyStorageProvider(value string) error {
	switch value {
	case providerTokenS3, providerTokenFilesystem, providerTokenMemory:
		b.cfg.storage.Provider = value
		return nil
	default:
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameStorageProvider, "must be one of the declared provider tokens"))
	}
}

// applyS3Endpoint parses WAXPREP_STORAGE_S3_ENDPOINT as the provider's base
// address: an absolute http or https URL with a non-empty host and nothing
// else. The discipline is the telemetry endpoint's — embedded credentials,
// a query string, a fragment and any bucket path are refused, because the
// driver appends the bucket and key paths itself and credentials belong to
// the secrets subsystem, never to a configuration string — with one
// deliberate difference: a plain-http address needs no separate permission,
// because an S3-compatible endpoint on a private network is a legitimate
// shape the operator selects knowingly.
func (b *builder) applyS3Endpoint(value string) error {
	parsed, err := url.Parse(value)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameStorageS3Endpoint, "must be an absolute http or https URL with a host"))
	}
	if !parsed.IsAbs() || parsed.Host == "" || (parsed.Scheme != schemeHTTP && parsed.Scheme != schemeHTTPS) {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameStorageS3Endpoint, "must be an absolute http or https URL with a host"))
	}
	if parsed.User != nil {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameStorageS3Endpoint, "must not carry credentials in the URL; authentication material belongs to the secrets subsystem"))
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameStorageS3Endpoint, "must be a base address without a query string or fragment"))
	}
	if parsed.Path != emptyPath && parsed.Path != slashPath {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameStorageS3Endpoint, "must be the provider's base address; the bucket and key paths are appended by the storage driver"))
	}
	b.cfg.storage.S3Endpoint = value
	return nil
}

// applyFilesystemRoot parses WAXPREP_STORAGE_FILESYSTEM_ROOT as the
// filesystem provider's root directory. It follows the credential file
// root's parser — a non-empty value, no parent-directory segment anywhere,
// cleaned before it is stored — with one deliberate difference: an absolute
// path is legitimate, because a storage root is an operator path, chosen
// when the volume was provisioned, not a file the deployment tree confines.
func (b *builder) applyFilesystemRoot(value string) error {
	if value == "" {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue,
			settingDetail(envNameStorageFilesystemRoot, "must be a non-empty directory path"))
	}
	for _, segment := range strings.Split(value, pathSeparator) {
		if segment == parentDirSegment {
			return faults.New(faults.CategoryConfiguration, codeInvalidValue,
				settingDetail(envNameStorageFilesystemRoot, "must be a path without a parent-directory segment"))
		}
	}
	b.cfg.storage.FilesystemRoot = path.Clean(value)
	return nil
}

// applyInt64Setting parses one 64-bit integer setting and enforces its
// closed range: the byte-sized and quota settings' parser, because their
// values cross the range a plain int setting bounds.
func (b *builder) applyInt64Setting(key, value string, lower, upper int64, target *int64) error {
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(key, "must be an integer"))
	}
	if parsed < lower || parsed > upper {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(key, fmt.Sprintf("must be an integer within [%d, %d]", lower, upper)))
	}
	*target = parsed
	return nil
}

// applyRangedDurationSetting parses one duration setting with an explicit
// lower bound: the reaping grace's parser, because the grace must stay
// above its minimum for the reaper to tell a slow commit from an abandoned
// session — a constraint the strictly-positive upper-bounded parser cannot
// express.
func (b *builder) applyRangedDurationSetting(key, value string, lower, upper time.Duration, target *time.Duration) error {
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return faults.Wrap(err, faults.CategoryConfiguration, codeInvalidValue, settingDetail(key, "must be a duration accepted by time.ParseDuration"))
	}
	if parsed < lower || parsed > upper {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue,
			settingDetail(key, "must be a duration within ["+lower.String()+", "+upper.String()+"]"))
	}
	*target = parsed
	return nil
}

// validate enforces the cross-field rules once every override is parsed:
// the environment identity was selected explicitly, the batch limit fits
// the queue limit, a required endpoint exists when telemetry is enabled, an
// http endpoint needs the explicit insecure permission, the background
// lease discipline holds, the storage section's provider rules hold, and
// production keeps its stricter policy.
func (b *builder) validate() error {
	if !b.envSet {
		return faults.New(faults.CategoryConfiguration, codeMissingRequired,
			settingDetail(envNameEnv, "is required; the deployment environment must be selected explicitly and has no default"))
	}
	telemetry := b.cfg.telemetry
	if telemetry.BatchLimit > telemetry.QueueLimit {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue, settingDetail(envNameTelBatch, "must not exceed "+envNameTelQueue))
	}
	if telemetry.Enabled && telemetry.Endpoint == "" {
		return faults.New(faults.CategoryConfiguration, codeMissingRequired, settingDetail(envNameTelEndpoint, "is required when "+envNameTelEnabled+" is true"))
	}
	if telemetry.Endpoint != "" && b.cfg.endpointScheme == schemeHTTP && !telemetry.Insecure {
		return faults.New(faults.CategoryConfiguration, codeInvalidValue,
			settingDetail(envNameTelEndpoint, "must use https unless "+envNameTelInsecure+" is true"))
	}
	// The migration mode resolves from the environment when unset, so
	// production verifies and development applies without either
	// inheriting the other's rule; an explicit token stands as parsed.
	if b.cfg.database.Migrations == "" {
		if b.cfg.env == EnvironmentProduction {
			b.cfg.database.Migrations = migrationTokenVerify
		} else {
			b.cfg.database.Migrations = migrationTokenAuto
		}
	}
	// The background lease discipline holds without any special-casing on
	// the enabled flag: a worker whose heartbeat or drain reserve reaches the
	// lease cannot honour its own recovery promises, the defaults satisfy
	// the rules, and a disabled section carrying an impossible combination
	// still fails closed instead of waiting to be switched on.
	background := b.cfg.background
	if background.Heartbeat >= background.Lease {
		return faults.New(faults.CategoryConfiguration, codeInvalidCombination,
			settingDetail(envNameBgHeartbeat, "must be shorter than "+envNameBgLease))
	}
	if background.DrainReserve >= background.Lease {
		return faults.New(faults.CategoryConfiguration, codeInvalidCombination,
			settingDetail(envNameBgDrainReserve, "must be shorter than "+envNameBgLease))
	}
	// The storage section's rules, Stage 08. The provider selection has no
	// default, and the section's consumer — the objectstore the background
	// block constructs — must never inherit one: a background-enabled
	// deployment names its provider explicitly, exactly the way a
	// telemetry-enabled deployment names its endpoint. The per-selection
	// completeness rules run whatever the enabled flag says, because a
	// selected provider with an incomplete block is a broken configuration
	// even while the section is unused, and it fails closed instead of
	// waiting to be switched on.
	storage := b.cfg.storage
	if b.cfg.background.Enabled && storage.Provider == "" {
		return faults.New(faults.CategoryConfiguration, codeMissingRequired,
			settingDetail(envNameStorageProvider, "is required when "+envNameBgEnabled+" is true; the provider selection has no default"))
	}
	switch storage.Provider {
	case providerTokenFilesystem:
		if storage.FilesystemRoot == "" {
			return faults.New(faults.CategoryConfiguration, codeMissingRequired,
				settingDetail(envNameStorageFilesystemRoot, "is required when "+envNameStorageProvider+" is "+providerTokenFilesystem))
		}
	case providerTokenS3:
		if storage.S3Endpoint == "" {
			return faults.New(faults.CategoryConfiguration, codeMissingRequired,
				settingDetail(envNameStorageS3Endpoint, "is required when "+envNameStorageProvider+" is "+providerTokenS3))
		}
		if storage.S3Region == "" {
			return faults.New(faults.CategoryConfiguration, codeMissingRequired,
				settingDetail(envNameStorageS3Region, "is required when "+envNameStorageProvider+" is "+providerTokenS3))
		}
		if storage.S3Bucket == "" {
			return faults.New(faults.CategoryConfiguration, codeMissingRequired,
				settingDetail(envNameStorageS3Bucket, "is required when "+envNameStorageProvider+" is "+providerTokenS3))
		}
		if storage.CredentialsRequirementName == "" {
			return faults.New(faults.CategoryConfiguration, codeMissingRequired,
				settingDetail(envNameStorageCredentials, "is required when "+envNameStorageProvider+" is "+providerTokenS3))
		}
		if storage.CredentialsRequirementName != storageCredentialsRequirementName {
			return faults.New(faults.CategoryConfiguration, codeInvalidValue,
				settingDetail(envNameStorageCredentials, "must name the objectstore credential requirement"))
		}
	case providerTokenMemory:
		// The memory provider needs no block; production refuses the
		// selection itself in the production rules below.
	}
	// The staging-grace floor rule: the reaping grace must cover the
	// transient retention class's floor, because the reaper must not reap a
	// session whose class floor still binds it — floors bind everyone. The
	// mirrored constant is pinned behaviorally by the datalifecycle suite.
	if b.cfg.dataLifecycle.StagingGrace < transientRetentionFloor {
		return faults.New(faults.CategoryConfiguration, codeInvalidCombination,
			settingDetail(envNameLifecycleStagingGrace, "must be at least the transient retention class floor of "+transientRetentionFloor.String()+"; floors bind everyone"))
	}
	if b.cfg.env != EnvironmentProduction {
		return nil
	}
	if telemetry.Insecure {
		return faults.New(faults.CategoryConfiguration, codeProdRestriction, settingDetail(envNameTelInsecure, "must be false in production"))
	}
	// The production database rule: the running application never changes
	// table design. Migrations are the release step's job, run with the
	// migrator credential, so an explicit auto mode in production is a
	// configuration fault rather than a permission the app quietly holds.
	if b.cfg.database.Migrations == migrationTokenAuto {
		return faults.New(faults.CategoryConfiguration, codeProdRestriction,
			settingDetail(envNameDbMigrations, "must be "+migrationTokenVerify+" in production; the migration release step applies migrations"))
	}
	// The production storage rule: the memory provider is a test shape,
	// never a deployment's real storage — an object that lands in it dies
	// with the process, which no retention floor can honour.
	if b.cfg.storage.Provider == providerTokenMemory {
		return faults.New(faults.CategoryConfiguration, codeProdRestriction,
			settingDetail(envNameStorageProvider, "must not be "+providerTokenMemory+" in production"))
	}
	return nil
}

// settingDetail renders the privacy-safe form of a configuration fault
// detail: the setting key and the failed constraint, never the value the
// operator supplied.
func settingDetail(key, constraint string) string {
	return key + " " + constraint
}
