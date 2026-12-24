package config

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// pairSource is a Source with fixed raw pairs, used where a Map cannot
// express the case (duplicate keys, entries without a separator).
type pairSource []string

// Environ returns the fixed pairs verbatim.
func (p pairSource) Environ() []string { return p }

// loadErr runs Load and returns only its error, for cases that expect a
// fault.
func loadErr(src Source) error {
	_, err := Load(context.Background(), src)
	return err
}

// devSource merges the development environment identity into a test source
// when it does not carry one of its own. The environment selection has no
// default any more, and the tests that are not specifically about the
// environment itself run under the development baseline.
func devSource(src Map) Map {
	merged := make(Map, len(src)+1)
	for key, value := range src {
		merged[key] = value
	}
	if _, ok := merged[envNameEnv]; !ok {
		merged[envNameEnv] = string(EnvironmentDevelopment)
	}
	return merged
}

// TestLoadEmptySourceFaultsMissingEnvironment pins the fail-closed rule: an
// empty source no longer loads with silent development defaults, because a
// deployment that forgets the environment selection must never run the
// permissive policy by accident.
func TestLoadEmptySourceFaultsMissingEnvironment(t *testing.T) {
	err := loadErr(Map{})
	if err == nil {
		t.Fatal("Load of an empty source succeeded without an environment selection")
	}
	var f *faults.Fault
	if !errors.As(err, &f) {
		t.Fatalf("error %v is not a *faults.Fault", err)
	}
	if got := f.Code(); got != "CFG-MISSING-REQUIRED" {
		t.Errorf("fault code = %s, want CFG-MISSING-REQUIRED", got)
	}
	if !strings.Contains(f.Detail(), "WAXPREP_ENV") {
		t.Errorf("fault detail %q does not name WAXPREP_ENV", f.Detail())
	}
	if !strings.Contains(f.Detail(), "no default") {
		t.Errorf("fault detail %q does not state that the key has no default", f.Detail())
	}
}

func TestLoadDevelopmentDefaultsApply(t *testing.T) {
	cfg, err := Load(context.Background(), Map{envNameEnv: string(EnvironmentDevelopment)})
	if err != nil {
		t.Fatalf("Load of an empty source failed: %v", err)
	}
	if got := cfg.Env(); got != EnvironmentDevelopment {
		t.Errorf("Env() = %q, want %q", got, EnvironmentDevelopment)
	}
	if got := cfg.Logging().Level; got != slog.LevelInfo {
		t.Errorf("Logging().Level = %v, want info", got)
	}
	telemetry := cfg.Telemetry()
	if telemetry.Enabled {
		t.Errorf("Telemetry().Enabled = true, want false")
	}
	if telemetry.Endpoint != "" {
		t.Errorf("Telemetry().Endpoint = %q, want empty", telemetry.Endpoint)
	}
	if telemetry.Insecure {
		t.Errorf("Telemetry().Insecure = true, want false")
	}
	if telemetry.SampleRatio != 1.0 {
		t.Errorf("Telemetry().SampleRatio = %v, want 1", telemetry.SampleRatio)
	}
	if telemetry.ExportInterval != 30*time.Second {
		t.Errorf("Telemetry().ExportInterval = %v, want 30s", telemetry.ExportInterval)
	}
	if telemetry.ExportTimeout != 10*time.Second {
		t.Errorf("Telemetry().ExportTimeout = %v, want 10s", telemetry.ExportTimeout)
	}
	if telemetry.QueueLimit != 2048 {
		t.Errorf("Telemetry().QueueLimit = %d, want 2048", telemetry.QueueLimit)
	}
	if telemetry.BatchLimit != 512 {
		t.Errorf("Telemetry().BatchLimit = %d, want 512", telemetry.BatchLimit)
	}
	if got := cfg.Health().Address; got != "127.0.0.1:19190" {
		t.Errorf("Health().Address = %q, want the default listener address", got)
	}
	lifecycle := cfg.Lifecycle()
	if lifecycle.StartupTimeout != 30*time.Second {
		t.Errorf("Lifecycle().StartupTimeout = %v, want 30s", lifecycle.StartupTimeout)
	}
	if lifecycle.DrainTimeout != 15*time.Second {
		t.Errorf("Lifecycle().DrainTimeout = %v, want 15s", lifecycle.DrainTimeout)
	}
	if lifecycle.StopTimeout != 20*time.Second {
		t.Errorf("Lifecycle().StopTimeout = %v, want 20s", lifecycle.StopTimeout)
	}
	background := cfg.Background()
	if background.Enabled {
		t.Errorf("Background().Enabled = true, want false")
	}
	if background.Slots != 4 {
		t.Errorf("Background().Slots = %d, want 4", background.Slots)
	}
	if len(background.Queues) != 1 || background.Queues[0] != "default" {
		t.Errorf("Background().Queues = %v, want the single default queue", background.Queues)
	}
	if background.Lease != 30*time.Second {
		t.Errorf("Background().Lease = %v, want 30s", background.Lease)
	}
	if background.Heartbeat != 10*time.Second {
		t.Errorf("Background().Heartbeat = %v, want 10s", background.Heartbeat)
	}
	if background.Poll != time.Second {
		t.Errorf("Background().Poll = %v, want 1s", background.Poll)
	}
	if background.Batch != 50 {
		t.Errorf("Background().Batch = %d, want 50", background.Batch)
	}
	if background.DrainReserve != 3*time.Second {
		t.Errorf("Background().DrainReserve = %v, want 3s", background.DrainReserve)
	}
	if background.Retention != 168*time.Hour {
		t.Errorf("Background().Retention = %v, want 168h", background.Retention)
	}
	if background.MaintenanceInterval != time.Hour {
		t.Errorf("Background().MaintenanceInterval = %v, want 1h", background.MaintenanceInterval)
	}
	if background.BackoffBase != 5*time.Second {
		t.Errorf("Background().BackoffBase = %v, want 5s", background.BackoffBase)
	}
	if background.BackoffCap != 10*time.Minute {
		t.Errorf("Background().BackoffCap = %v, want 10m", background.BackoffCap)
	}
	if background.SnoozeLimit != 10 {
		t.Errorf("Background().SnoozeLimit = %d, want 10", background.SnoozeLimit)
	}
	scheduler := cfg.Scheduler()
	if scheduler.MinGap != 15*time.Minute {
		t.Errorf("Scheduler().MinGap = %v, want 15m", scheduler.MinGap)
	}
	if scheduler.MaxSchedulesPerOwner != 20 {
		t.Errorf("Scheduler().MaxSchedulesPerOwner = %d, want 20", scheduler.MaxSchedulesPerOwner)
	}
	if scheduler.MaxRulesPerRevision != 8 {
		t.Errorf("Scheduler().MaxRulesPerRevision = %d, want 8", scheduler.MaxRulesPerRevision)
	}
	if scheduler.Horizon != 8760*time.Hour {
		t.Errorf("Scheduler().Horizon = %v, want 8760h", scheduler.Horizon)
	}
	if scheduler.UsefulnessWindow != time.Hour {
		t.Errorf("Scheduler().UsefulnessWindow = %v, want 1h", scheduler.UsefulnessWindow)
	}
	if scheduler.RecoveryGrace != 30*time.Second {
		t.Errorf("Scheduler().RecoveryGrace = %v, want 30s", scheduler.RecoveryGrace)
	}
	if scheduler.RecoveryBatch != 100 {
		t.Errorf("Scheduler().RecoveryBatch = %d, want 100", scheduler.RecoveryBatch)
	}
	if scheduler.RecoverySpread != 5*time.Second {
		t.Errorf("Scheduler().RecoverySpread = %v, want 5s", scheduler.RecoverySpread)
	}
	if scheduler.MaxOwnerChangesPerDay != 50 {
		t.Errorf("Scheduler().MaxOwnerChangesPerDay = %d, want 50", scheduler.MaxOwnerChangesPerDay)
	}
	if scheduler.PreviewCount != 3 {
		t.Errorf("Scheduler().PreviewCount = %d, want 3", scheduler.PreviewCount)
	}
	database := cfg.Database()
	if database.StatementTimeout != 5*time.Second {
		t.Errorf("Database().StatementTimeout = %v, want 5s", database.StatementTimeout)
	}
	if database.LockTimeout != 2*time.Second {
		t.Errorf("Database().LockTimeout = %v, want 2s", database.LockTimeout)
	}
	if database.IdleTxTimeout != 10*time.Second {
		t.Errorf("Database().IdleTxTimeout = %v, want 10s", database.IdleTxTimeout)
	}
	if database.MigrationStatementTimeout != 10*time.Minute {
		t.Errorf("Database().MigrationStatementTimeout = %v, want 10m", database.MigrationStatementTimeout)
	}
	if database.MigrationLockTimeout != 30*time.Second {
		t.Errorf("Database().MigrationLockTimeout = %v, want 30s", database.MigrationLockTimeout)
	}
	if database.Migrations != "auto" {
		t.Errorf("Database().Migrations = %q, want the development-resolved auto", database.Migrations)
	}
	identity := cfg.Identity()
	if identity.SessionTTL != 24*time.Hour {
		t.Errorf("Identity().SessionTTL = %v, want the 24h default", identity.SessionTTL)
	}
	if identity.EventRetention != 30*24*time.Hour {
		t.Errorf("Identity().EventRetention = %v, want the 30d default", identity.EventRetention)
	}
	if got := cfg.ProvenanceAccessFile(); got != ".wax/provenance-access.json" {
		t.Errorf("ProvenanceAccessFile() = %q, want the default access file path", got)
	}
	if got := cfg.SecretFileRoot(); got != "secrets" {
		t.Errorf("SecretFileRoot() = %q, want the default credential root directory", got)
	}
	summary := cfg.Summary()
	for _, want := range []string{
		"environment=development",
		"log_level=info",
		"telemetry=disabled",
		"health_address=127.0.0.1:19190",
		"startup_timeout=30s",
		"drain_timeout=15s",
		"stop_timeout=20s",
		"background=disabled slots=4 queues=1",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("Summary() = %q, missing %q", summary, want)
		}
	}
}

func TestLoadOverridesEverySetting(t *testing.T) {
	rows := []struct {
		name   string
		src    Map
		verify func(t *testing.T, cfg *Config)
	}{
		{
			name: "environment",
			src:  Map{"WAXPREP_ENV": "production"},
			verify: func(t *testing.T, cfg *Config) {
				if cfg.Env() != EnvironmentProduction {
					t.Errorf("Env() = %q, want production", cfg.Env())
				}
			},
		},
		{
			name: "identity session ttl",
			src:  Map{"WAXPREP_IDENTITY_SESSION_TTL": "4h"},
			verify: func(t *testing.T, cfg *Config) {
				if cfg.Identity().SessionTTL != 4*time.Hour {
					t.Errorf("Identity().SessionTTL = %v, want 4h", cfg.Identity().SessionTTL)
				}
			},
		},
		{
			name: "identity event retention",
			src:  Map{"WAXPREP_IDENTITY_SECURITY_EVENT_RETENTION": "48h"},
			verify: func(t *testing.T, cfg *Config) {
				if cfg.Identity().EventRetention != 48*time.Hour {
					t.Errorf("Identity().EventRetention = %v, want 48h", cfg.Identity().EventRetention)
				}
			},
		},
		{
			name: "log level",
			src:  Map{"WAXPREP_LOG_LEVEL": "debug"},
			verify: func(t *testing.T, cfg *Config) {
				if cfg.Logging().Level != slog.LevelDebug {
					t.Errorf("Logging().Level = %v, want debug", cfg.Logging().Level)
				}
			},
		},
		{
			name: "telemetry enabled",
			src:  Map{"WAXPREP_TELEMETRY_ENABLED": "true", "WAXPREP_TELEMETRY_ENDPOINT": "https://collector.example:4318"},
			verify: func(t *testing.T, cfg *Config) {
				if !cfg.Telemetry().Enabled {
					t.Errorf("Telemetry().Enabled = false, want true")
				}
			},
		},
		{
			name: "telemetry endpoint",
			src:  Map{"WAXPREP_TELEMETRY_ENDPOINT": "https://collector.example:4318"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Telemetry().Endpoint; got != "https://collector.example:4318" {
					t.Errorf("Telemetry().Endpoint = %q, want the supplied URL", got)
				}
			},
		},
		{
			name: "telemetry insecure",
			src:  Map{"WAXPREP_TELEMETRY_INSECURE": "true"},
			verify: func(t *testing.T, cfg *Config) {
				if !cfg.Telemetry().Insecure {
					t.Errorf("Telemetry().Insecure = false, want true")
				}
			},
		},
		{
			name: "telemetry sample",
			src:  Map{"WAXPREP_TELEMETRY_SAMPLE": "0.25"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Telemetry().SampleRatio; got != 0.25 {
					t.Errorf("Telemetry().SampleRatio = %v, want 0.25", got)
				}
			},
		},
		{
			name: "telemetry export interval",
			src:  Map{"WAXPREP_TELEMETRY_EXPORT_INTERVAL": "5m"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Telemetry().ExportInterval; got != 5*time.Minute {
					t.Errorf("Telemetry().ExportInterval = %v, want 5m", got)
				}
			},
		},
		{
			name: "telemetry export timeout",
			src:  Map{"WAXPREP_TELEMETRY_EXPORT_TIMEOUT": "2500ms"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Telemetry().ExportTimeout; got != 2500*time.Millisecond {
					t.Errorf("Telemetry().ExportTimeout = %v, want 2500ms", got)
				}
			},
		},
		{
			name: "telemetry queue",
			src:  Map{"WAXPREP_TELEMETRY_QUEUE": "1024"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Telemetry().QueueLimit; got != 1024 {
					t.Errorf("Telemetry().QueueLimit = %d, want 1024", got)
				}
			},
		},
		{
			name: "telemetry batch",
			src:  Map{"WAXPREP_TELEMETRY_BATCH": "256"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Telemetry().BatchLimit; got != 256 {
					t.Errorf("Telemetry().BatchLimit = %d, want 256", got)
				}
			},
		},
		{
			name: "health address",
			src:  Map{"WAXPREP_HEALTH_ADDRESS": "0.0.0.0:9999"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Health().Address; got != "0.0.0.0:9999" {
					t.Errorf("Health().Address = %q, want 0.0.0.0:9999", got)
				}
			},
		},
		{
			name: "startup timeout",
			src:  Map{"WAXPREP_STARTUP_TIMEOUT": "2m"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Lifecycle().StartupTimeout; got != 2*time.Minute {
					t.Errorf("Lifecycle().StartupTimeout = %v, want 2m", got)
				}
			},
		},
		{
			name: "drain timeout",
			src:  Map{"WAXPREP_DRAIN_TIMEOUT": "45s"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Lifecycle().DrainTimeout; got != 45*time.Second {
					t.Errorf("Lifecycle().DrainTimeout = %v, want 45s", got)
				}
			},
		},
		{
			name: "stop timeout",
			src:  Map{"WAXPREP_STOP_TIMEOUT": "90s"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Lifecycle().StopTimeout; got != 90*time.Second {
					t.Errorf("Lifecycle().StopTimeout = %v, want 90s", got)
				}
			},
		},
		{
			name: "background enabled",
			src:  Map{"WAXPREP_BACKGROUND_ENABLED": "true"},
			verify: func(t *testing.T, cfg *Config) {
				if !cfg.Background().Enabled {
					t.Errorf("Background().Enabled = false, want true")
				}
			},
		},
		{
			name: "background slots",
			src:  Map{"WAXPREP_BACKGROUND_SLOTS": "16"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Background().Slots; got != 16 {
					t.Errorf("Background().Slots = %d, want 16", got)
				}
			},
		},
		{
			name: "background queues",
			src:  Map{"WAXPREP_BACKGROUND_QUEUES": "default, maintenance"},
			verify: func(t *testing.T, cfg *Config) {
				want := []string{"default", "maintenance"}
				if got := cfg.Background().Queues; !slices.Equal(got, want) {
					t.Errorf("Background().Queues = %v, want %v", got, want)
				}
			},
		},
		{
			name: "background lease",
			src:  Map{"WAXPREP_BACKGROUND_LEASE": "2m"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Background().Lease; got != 2*time.Minute {
					t.Errorf("Background().Lease = %v, want 2m", got)
				}
			},
		},
		{
			name: "background heartbeat",
			src:  Map{"WAXPREP_BACKGROUND_LEASE": "2m", "WAXPREP_BACKGROUND_HEARTBEAT": "45s"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Background().Heartbeat; got != 45*time.Second {
					t.Errorf("Background().Heartbeat = %v, want 45s", got)
				}
			},
		},
		{
			name: "background poll",
			src:  Map{"WAXPREP_BACKGROUND_POLL": "2s"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Background().Poll; got != 2*time.Second {
					t.Errorf("Background().Poll = %v, want 2s", got)
				}
			},
		},
		{
			name: "background batch",
			src:  Map{"WAXPREP_BACKGROUND_BATCH": "25"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Background().Batch; got != 25 {
					t.Errorf("Background().Batch = %d, want 25", got)
				}
			},
		},
		{
			name: "background drain reserve",
			src:  Map{"WAXPREP_BACKGROUND_DRAIN_RESERVE": "10s"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Background().DrainReserve; got != 10*time.Second {
					t.Errorf("Background().DrainReserve = %v, want 10s", got)
				}
			},
		},
		{
			name: "background retention",
			src:  Map{"WAXPREP_BACKGROUND_RETENTION": "72h"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Background().Retention; got != 72*time.Hour {
					t.Errorf("Background().Retention = %v, want 72h", got)
				}
			},
		},
		{
			name: "background maintenance interval",
			src:  Map{"WAXPREP_BACKGROUND_MAINTENANCE_INTERVAL": "6h"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Background().MaintenanceInterval; got != 6*time.Hour {
					t.Errorf("Background().MaintenanceInterval = %v, want 6h", got)
				}
			},
		},
		{
			name: "background backoff base",
			src:  Map{"WAXPREP_BACKGROUND_BACKOFF_BASE": "30s"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Background().BackoffBase; got != 30*time.Second {
					t.Errorf("Background().BackoffBase = %v, want 30s", got)
				}
			},
		},
		{
			name: "background backoff cap",
			src:  Map{"WAXPREP_BACKGROUND_BACKOFF_CAP": "1h"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Background().BackoffCap; got != time.Hour {
					t.Errorf("Background().BackoffCap = %v, want 1h", got)
				}
			},
		},
		{
			name: "background snooze limit",
			src:  Map{"WAXPREP_BACKGROUND_SNOOZE_LIMIT": "3"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Background().SnoozeLimit; got != 3 {
					t.Errorf("Background().SnoozeLimit = %d, want 3", got)
				}
			},
		},
		{
			name: "scheduler min gap",
			src:  Map{"WAXPREP_SCHEDULER_MIN_GAP": "30m"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Scheduler().MinGap; got != 30*time.Minute {
					t.Errorf("Scheduler().MinGap = %v, want 30m", got)
				}
			},
		},
		{
			name: "scheduler max schedules",
			src:  Map{"WAXPREP_SCHEDULER_MAX_SCHEDULES_PER_OWNER": "5"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Scheduler().MaxSchedulesPerOwner; got != 5 {
					t.Errorf("Scheduler().MaxSchedulesPerOwner = %d, want 5", got)
				}
			},
		},
		{
			name: "scheduler max rules",
			src:  Map{"WAXPREP_SCHEDULER_MAX_RULES_PER_REVISION": "2"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Scheduler().MaxRulesPerRevision; got != 2 {
					t.Errorf("Scheduler().MaxRulesPerRevision = %d, want 2", got)
				}
			},
		},
		{
			name: "scheduler horizon",
			src:  Map{"WAXPREP_SCHEDULER_HORIZON": "4380h"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Scheduler().Horizon; got != 4380*time.Hour {
					t.Errorf("Scheduler().Horizon = %v, want 4380h", got)
				}
			},
		},
		{
			name: "scheduler usefulness window",
			src:  Map{"WAXPREP_SCHEDULER_USEFULNESS_WINDOW": "30m"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Scheduler().UsefulnessWindow; got != 30*time.Minute {
					t.Errorf("Scheduler().UsefulnessWindow = %v, want 30m", got)
				}
			},
		},
		{
			name: "scheduler recovery grace",
			src:  Map{"WAXPREP_SCHEDULER_RECOVERY_GRACE": "1m"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Scheduler().RecoveryGrace; got != time.Minute {
					t.Errorf("Scheduler().RecoveryGrace = %v, want 1m", got)
				}
			},
		},
		{
			name: "scheduler recovery batch",
			src:  Map{"WAXPREP_SCHEDULER_RECOVERY_BATCH": "64"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Scheduler().RecoveryBatch; got != 64 {
					t.Errorf("Scheduler().RecoveryBatch = %d, want 64", got)
				}
			},
		},
		{
			name: "database statement timeout",
			src:  Map{"WAXPREP_DATABASE_STATEMENT_TIMEOUT": "8s"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Database().StatementTimeout; got != 8*time.Second {
					t.Errorf("Database().StatementTimeout = %v, want 8s", got)
				}
			},
		},
		{
			name: "database lock timeout",
			src:  Map{"WAXPREP_DATABASE_LOCK_TIMEOUT": "1500ms"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Database().LockTimeout; got != 1500*time.Millisecond {
					t.Errorf("Database().LockTimeout = %v, want 1.5s", got)
				}
			},
		},
		{
			name: "database idle transaction timeout",
			src:  Map{"WAXPREP_DATABASE_IDLE_TRANSACTION_TIMEOUT": "30s"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Database().IdleTxTimeout; got != 30*time.Second {
					t.Errorf("Database().IdleTxTimeout = %v, want 30s", got)
				}
			},
		},
		{
			name: "database migration statement timeout",
			src:  Map{"WAXPREP_DATABASE_MIGRATION_STATEMENT_TIMEOUT": "2m"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Database().MigrationStatementTimeout; got != 2*time.Minute {
					t.Errorf("Database().MigrationStatementTimeout = %v, want 2m", got)
				}
			},
		},
		{
			name: "database migration lock timeout",
			src:  Map{"WAXPREP_DATABASE_MIGRATION_LOCK_TIMEOUT": "45s"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Database().MigrationLockTimeout; got != 45*time.Second {
					t.Errorf("Database().MigrationLockTimeout = %v, want 45s", got)
				}
			},
		},
		{
			name: "scheduler recovery spread",
			src:  Map{"WAXPREP_SCHEDULER_RECOVERY_SPREAD": "10s"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Scheduler().RecoverySpread; got != 10*time.Second {
					t.Errorf("Scheduler().RecoverySpread = %v, want 10s", got)
				}
			},
		},
		{
			name: "scheduler owner changes",
			src:  Map{"WAXPREP_SCHEDULER_MAX_OWNER_CHANGES_PER_DAY": "10"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Scheduler().MaxOwnerChangesPerDay; got != 10 {
					t.Errorf("Scheduler().MaxOwnerChangesPerDay = %d, want 10", got)
				}
			},
		},
		{
			name: "scheduler preview count",
			src:  Map{"WAXPREP_SCHEDULER_PREVIEW_COUNT": "5"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.Scheduler().PreviewCount; got != 5 {
					t.Errorf("Scheduler().PreviewCount = %d, want 5", got)
				}
			},
		},
		{
			name: "provenance access file",
			src:  Map{"WAXPREP_PROVENANCE_ACCESS_FILE": "assurance/access.json"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.ProvenanceAccessFile(); got != "assurance/access.json" {
					t.Errorf("ProvenanceAccessFile() = %q, want the supplied relative path", got)
				}
			},
		},
		{
			name: "secrets file root",
			src:  Map{"WAXPREP_SECRETS_FILE_ROOT": "credentials/prod"},
			verify: func(t *testing.T, cfg *Config) {
				if got := cfg.SecretFileRoot(); got != "credentials/prod" {
					t.Errorf("SecretFileRoot() = %q, want the supplied relative path", got)
				}
			},
		},
	}
	for _, row := range rows {
		cfg, err := Load(context.Background(), devSource(row.src))
		if err != nil {
			t.Errorf("%s: Load failed: %v", row.name, err)
			continue
		}
		row.verify(t, cfg)
	}
}

func TestLoadIgnoresUnprefixedKeys(t *testing.T) {
	src := Map{
		"HOME":        "/home/operator",
		"PATH":        "/usr/bin:/bin",
		"LANG":        "C.UTF-8",
		"WAXPREP_ENV": "test",
	}
	cfg, err := Load(context.Background(), src)
	if err != nil {
		t.Fatalf("Load with unrelated keys failed: %v", err)
	}
	if cfg.Env() != EnvironmentTest {
		t.Errorf("Env() = %q, want test", cfg.Env())
	}
	if got := cfg.Health().Address; got != "127.0.0.1:19190" {
		t.Errorf("Health().Address = %q, want the default", got)
	}
}

func TestLoadUnknownSettingFaultsAndHidesValue(t *testing.T) {
	const (
		unknownKey  = "WAXPREP_TELEMETRY_ENDPOIN"
		secretValue = "https://collector.example:4318/v1/metrics"
	)
	err := loadErr(Map{unknownKey: secretValue})
	if err == nil {
		t.Fatal("Load accepted an unknown WAXPREP_-prefixed setting")
	}
	var f *faults.Fault
	if !errors.As(err, &f) {
		t.Fatalf("error %v is not a *faults.Fault", err)
	}
	if got := f.Code(); got != "CFG-UNKNOWN-SETTING" {
		t.Errorf("fault code = %s, want CFG-UNKNOWN-SETTING", got)
	}
	if got := f.Category(); got != faults.CategoryConfiguration {
		t.Errorf("fault category = %s, want configuration", got)
	}
	if !strings.Contains(f.Detail(), unknownKey) {
		t.Errorf("fault detail %q does not name the key %q", f.Detail(), unknownKey)
	}
	if strings.Contains(f.Detail(), secretValue) {
		t.Errorf("fault detail %q echoes the setting value", f.Detail())
	}
}

func TestLoadDuplicateSettingFaults(t *testing.T) {
	// A duplicated unknown key faults as unknown on its first occurrence,
	// so only known keys exercise the duplicate rule.
	sources := []pairSource{
		{"WAXPREP_ENV=development", "WAXPREP_ENV=production"},
		{"WAXPREP_ENV=development", "WAXPREP_LOG_LEVEL=info", "WAXPREP_ENV=test"},
		{"WAXPREP_LOG_LEVEL=info", "WAXPREP_LOG_LEVEL=warn"},
		{"WAXPREP_ENV=development", "WAXPREP_BACKGROUND_SLOTS=8", "WAXPREP_BACKGROUND_SLOTS=16"},
		{"WAXPREP_ENV=development", "WAXPREP_SCHEDULER_HORIZON=4380h", "WAXPREP_SCHEDULER_HORIZON=8760h"},
		{"WAXPREP_PROVENANCE_ACCESS_FILE=.wax/one.json", "WAXPREP_PROVENANCE_ACCESS_FILE=.wax/two.json"},
	}
	for _, src := range sources {
		err := loadErr(src)
		if err == nil {
			t.Fatalf("Load accepted a duplicate setting in %v", src)
		}
		var f *faults.Fault
		if !errors.As(err, &f) {
			t.Fatalf("error %v is not a *faults.Fault", err)
		}
		if got := f.Code(); got != "CFG-DUPLICATE-SETTING" {
			t.Errorf("fault code = %s, want CFG-DUPLICATE-SETTING", got)
		}
		if got := f.Category(); got != faults.CategoryConfiguration {
			t.Errorf("fault category = %s, want configuration", got)
		}
		if !strings.Contains(f.Detail(), "WAXPREP_") {
			t.Errorf("fault detail %q does not name the duplicated key", f.Detail())
		}
	}
	err := loadErr(pairSource{"WAXPREP_ENV=development", "WAXPREP_ENV=production"})
	var f *faults.Fault
	if !errors.As(err, &f) {
		t.Fatalf("error %v is not a *faults.Fault", err)
	}
	if !strings.Contains(f.Detail(), "WAXPREP_ENV") {
		t.Errorf("fault detail %q does not name WAXPREP_ENV", f.Detail())
	}
	if strings.Contains(f.Detail(), "production") {
		t.Errorf("fault detail %q echoes the duplicated value", f.Detail())
	}
}

func TestLoadMalformedEntryFaults(t *testing.T) {
	for _, src := range []pairSource{
		{"NOT-A-PAIR"},
		{"WAXPREP_ENV=test", "garbage-without-a-separator"},
	} {
		err := loadErr(src)
		if err == nil {
			t.Fatalf("Load accepted a malformed entry in %v", src)
		}
		var f *faults.Fault
		if !errors.As(err, &f) {
			t.Fatalf("error %v is not a *faults.Fault", err)
		}
		if got := f.Code(); got != "CFG-MALFORMED-ENTRY" {
			t.Errorf("fault code = %s, want CFG-MALFORMED-ENTRY", got)
		}
	}
}

func TestLoadNilSourceFaults(t *testing.T) {
	err := loadErr(nil)
	if err == nil {
		t.Fatal("Load accepted a nil source")
	}
	var f *faults.Fault
	if !errors.As(err, &f) {
		t.Fatalf("error %v is not a *faults.Fault", err)
	}
	if got := f.Code(); got != "CFG-MISSING-SOURCE" {
		t.Errorf("fault code = %s, want CFG-MISSING-SOURCE", got)
	}
	if got := f.Category(); got != faults.CategoryConfiguration {
		t.Errorf("fault category = %s, want configuration", got)
	}
}

func TestLoadInvalidValueFaults(t *testing.T) {
	rows := []struct {
		name  string
		key   string
		value string
	}{
		{"bool parse", "WAXPREP_TELEMETRY_ENABLED", "perhaps"},
		{"bool parse insecure", "WAXPREP_TELEMETRY_INSECURE", "maybe-so"},
		{"float parse", "WAXPREP_TELEMETRY_SAMPLE", "purple"},
		{"float nan", "WAXPREP_TELEMETRY_SAMPLE", "nan"},
		{"float above range", "WAXPREP_TELEMETRY_SAMPLE", "1.5"},
		{"float below range", "WAXPREP_TELEMETRY_SAMPLE", "-0.25"},
		{"duration parse", "WAXPREP_TELEMETRY_EXPORT_INTERVAL", "soon"},
		{"duration above range", "WAXPREP_TELEMETRY_EXPORT_INTERVAL", "11m"},
		{"duration above drain bound", "WAXPREP_DRAIN_TIMEOUT", "6m"},
		{"int parse", "WAXPREP_TELEMETRY_QUEUE", "many"},
		{"int below range", "WAXPREP_TELEMETRY_QUEUE", "0"},
		{"int above range", "WAXPREP_TELEMETRY_QUEUE", "65537"},
		{"int batch below range", "WAXPREP_TELEMETRY_BATCH", "0"},
		{"level token", "WAXPREP_LOG_LEVEL", "verbose"},
		{"health no port", "WAXPREP_HEALTH_ADDRESS", "example-dot-com"},
		{"health empty host", "WAXPREP_HEALTH_ADDRESS", ":9999"},
		{"health empty port", "WAXPREP_HEALTH_ADDRESS", "example.com:"},
		{"health named port", "WAXPREP_HEALTH_ADDRESS", "127.0.0.1:metrics"},
		{"bool parse background enabled", "WAXPREP_BACKGROUND_ENABLED", "affirmative"},
		{"int parse background slots", "WAXPREP_BACKGROUND_SLOTS", "four"},
		{"slots below range", "WAXPREP_BACKGROUND_SLOTS", "0"},
		{"slots above range", "WAXPREP_BACKGROUND_SLOTS", "257"},
		{"duration parse background lease", "WAXPREP_BACKGROUND_LEASE", "short"},
		{"lease above range", "WAXPREP_BACKGROUND_LEASE", "2h"},
		{"duration parse background heartbeat", "WAXPREP_BACKGROUND_HEARTBEAT", "often"},
		{"heartbeat above range", "WAXPREP_BACKGROUND_HEARTBEAT", "20m"},
		{"duration parse background poll", "WAXPREP_BACKGROUND_POLL", "whenever"},
		{"poll above range", "WAXPREP_BACKGROUND_POLL", "10m"},
		{"int parse background batch", "WAXPREP_BACKGROUND_BATCH", "dozens"},
		// The below-range probes use -1 where the bound text itself contains
		// the digit zero, so the value-echo check cannot false-positive on the
		// fixed constraint phrase.
		{"batch below range", "WAXPREP_BACKGROUND_BATCH", "-1"},
		{"batch above range", "WAXPREP_BACKGROUND_BATCH", "1001"},
		{"duration parse background drain reserve", "WAXPREP_BACKGROUND_DRAIN_RESERVE", "quickly"},
		{"drain reserve above range", "WAXPREP_BACKGROUND_DRAIN_RESERVE", "30m"},
		{"duration parse background retention", "WAXPREP_BACKGROUND_RETENTION", "forever"},
		{"retention above range", "WAXPREP_BACKGROUND_RETENTION", "2161h"},
		{"duration parse background maintenance interval", "WAXPREP_BACKGROUND_MAINTENANCE_INTERVAL", "rarely"},
		{"maintenance interval above range", "WAXPREP_BACKGROUND_MAINTENANCE_INTERVAL", "169h"},
		{"duration parse background backoff base", "WAXPREP_BACKGROUND_BACKOFF_BASE", "later"},
		{"backoff base above range", "WAXPREP_BACKGROUND_BACKOFF_BASE", "2h"},
		{"duration parse background backoff cap", "WAXPREP_BACKGROUND_BACKOFF_CAP", "eventually"},
		{"backoff cap above range", "WAXPREP_BACKGROUND_BACKOFF_CAP", "48h"},
		{"int parse background snooze limit", "WAXPREP_BACKGROUND_SNOOZE_LIMIT", "few"},
		{"snooze limit below range", "WAXPREP_BACKGROUND_SNOOZE_LIMIT", "-1"},
		{"snooze limit above range", "WAXPREP_BACKGROUND_SNOOZE_LIMIT", "1001"},
		{"duration parse database statement timeout", "WAXPREP_DATABASE_STATEMENT_TIMEOUT", "whenever"},
		{"duration above range database statement timeout", "WAXPREP_DATABASE_STATEMENT_TIMEOUT", "2h"},
		{"duration parse database lock timeout", "WAXPREP_DATABASE_LOCK_TIMEOUT", "never"},
		{"duration parse database idle transaction timeout", "WAXPREP_DATABASE_IDLE_TRANSACTION_TIMEOUT", "sometime"},
		{"duration parse database migration statement timeout", "WAXPREP_DATABASE_MIGRATION_STATEMENT_TIMEOUT", "eventually"},
		{"duration parse database migration lock timeout", "WAXPREP_DATABASE_MIGRATION_LOCK_TIMEOUT", "later"},
		{"duration parse scheduler min gap", "WAXPREP_SCHEDULER_MIN_GAP", "never"},
		{"min gap above range", "WAXPREP_SCHEDULER_MIN_GAP", "48h"},
		{"int parse scheduler max schedules", "WAXPREP_SCHEDULER_MAX_SCHEDULES_PER_OWNER", "many"},
		{"max schedules below range", "WAXPREP_SCHEDULER_MAX_SCHEDULES_PER_OWNER", "-1"},
		{"max schedules above range", "WAXPREP_SCHEDULER_MAX_SCHEDULES_PER_OWNER", "1001"},
		{"int parse scheduler max rules", "WAXPREP_SCHEDULER_MAX_RULES_PER_REVISION", "several"},
		{"max rules below range", "WAXPREP_SCHEDULER_MAX_RULES_PER_REVISION", "0"},
		{"max rules above range", "WAXPREP_SCHEDULER_MAX_RULES_PER_REVISION", "65"},
		{"duration parse scheduler horizon", "WAXPREP_SCHEDULER_HORIZON", "someday"},
		{"horizon above range", "WAXPREP_SCHEDULER_HORIZON", "87601h"},
		{"duration parse scheduler usefulness window", "WAXPREP_SCHEDULER_USEFULNESS_WINDOW", "late"},
		{"usefulness window above range", "WAXPREP_SCHEDULER_USEFULNESS_WINDOW", "48h"},
		{"duration parse scheduler recovery grace", "WAXPREP_SCHEDULER_RECOVERY_GRACE", "soon"},
		{"recovery grace above range", "WAXPREP_SCHEDULER_RECOVERY_GRACE", "2h"},
		{"int parse scheduler recovery batch", "WAXPREP_SCHEDULER_RECOVERY_BATCH", "lots"},
		{"recovery batch below range", "WAXPREP_SCHEDULER_RECOVERY_BATCH", "-1"},
		{"recovery batch above range", "WAXPREP_SCHEDULER_RECOVERY_BATCH", "1001"},
		{"duration parse scheduler recovery spread", "WAXPREP_SCHEDULER_RECOVERY_SPREAD", "eventually"},
		{"recovery spread above range", "WAXPREP_SCHEDULER_RECOVERY_SPREAD", "10m"},
		{"int parse scheduler owner changes", "WAXPREP_SCHEDULER_MAX_OWNER_CHANGES_PER_DAY", "plenty"},
		{"owner changes below range", "WAXPREP_SCHEDULER_MAX_OWNER_CHANGES_PER_DAY", "-1"},
		{"owner changes above range", "WAXPREP_SCHEDULER_MAX_OWNER_CHANGES_PER_DAY", "10001"},
		{"int parse scheduler preview count", "WAXPREP_SCHEDULER_PREVIEW_COUNT", "some"},
		{"preview count below range", "WAXPREP_SCHEDULER_PREVIEW_COUNT", "-1"},
		{"preview count above range", "WAXPREP_SCHEDULER_PREVIEW_COUNT", "21"},
	}
	for _, row := range rows {
		err := loadErr(Map{row.key: row.value})
		if err == nil {
			t.Errorf("%s: Load accepted the invalid value", row.name)
			continue
		}
		var f *faults.Fault
		if !errors.As(err, &f) {
			t.Errorf("%s: error %v is not a *faults.Fault", row.name, err)
			continue
		}
		if got := f.Code(); got != "CFG-INVALID-VALUE" {
			t.Errorf("%s: fault code = %s, want CFG-INVALID-VALUE", row.name, got)
		}
		if got := f.Category(); got != faults.CategoryConfiguration {
			t.Errorf("%s: fault category = %s, want configuration", row.name, got)
		}
		if !strings.Contains(f.Detail(), row.key) {
			t.Errorf("%s: fault detail %q does not name the key %q", row.name, f.Detail(), row.key)
		}
		if strings.Contains(f.Detail(), row.value) {
			t.Errorf("%s: fault detail %q echoes the setting value", row.name, f.Detail())
		}
	}
}

func TestLoadZeroDurationsRejected(t *testing.T) {
	for _, key := range []string{
		"WAXPREP_TELEMETRY_EXPORT_INTERVAL",
		"WAXPREP_TELEMETRY_EXPORT_TIMEOUT",
		"WAXPREP_STARTUP_TIMEOUT",
		"WAXPREP_DRAIN_TIMEOUT",
		"WAXPREP_STOP_TIMEOUT",
		"WAXPREP_BACKGROUND_LEASE",
		"WAXPREP_BACKGROUND_HEARTBEAT",
		"WAXPREP_BACKGROUND_POLL",
		"WAXPREP_BACKGROUND_DRAIN_RESERVE",
		"WAXPREP_BACKGROUND_RETENTION",
		"WAXPREP_BACKGROUND_MAINTENANCE_INTERVAL",
		"WAXPREP_BACKGROUND_BACKOFF_BASE",
		"WAXPREP_BACKGROUND_BACKOFF_CAP",
		"WAXPREP_SCHEDULER_MIN_GAP",
		"WAXPREP_SCHEDULER_HORIZON",
		"WAXPREP_SCHEDULER_USEFULNESS_WINDOW",
		"WAXPREP_SCHEDULER_RECOVERY_GRACE",
		"WAXPREP_SCHEDULER_RECOVERY_SPREAD",
		"WAXPREP_DATABASE_STATEMENT_TIMEOUT",
		"WAXPREP_DATABASE_LOCK_TIMEOUT",
		"WAXPREP_DATABASE_IDLE_TRANSACTION_TIMEOUT",
		"WAXPREP_DATABASE_MIGRATION_STATEMENT_TIMEOUT",
		"WAXPREP_DATABASE_MIGRATION_LOCK_TIMEOUT",
	} {
		err := loadErr(Map{key: "0s"})
		if err == nil {
			t.Errorf("%s: Load accepted a zero duration", key)
			continue
		}
		var f *faults.Fault
		if !errors.As(err, &f) {
			t.Errorf("%s: error %v is not a *faults.Fault", key, err)
			continue
		}
		if got := f.Code(); got != "CFG-INVALID-VALUE" {
			t.Errorf("%s: fault code = %s, want CFG-INVALID-VALUE", key, got)
		}
	}
}

func TestEnvironmentValid(t *testing.T) {
	for _, env := range []Environment{EnvironmentDevelopment, EnvironmentTest, EnvironmentProduction} {
		if !env.Valid() {
			t.Errorf("Environment(%q).Valid() = false, want true", env)
		}
	}
	for _, env := range []Environment{"", "staging", "prod", "PRODUCTION"} {
		if env.Valid() {
			t.Errorf("Environment(%q).Valid() = true, want false", env)
		}
	}
}

func TestLoadEnvironmentValues(t *testing.T) {
	for _, want := range []string{"development", "test", "production"} {
		cfg, err := Load(context.Background(), Map{"WAXPREP_ENV": want})
		if err != nil {
			t.Fatalf("Load with WAXPREP_ENV=%s failed: %v", want, err)
		}
		if got := cfg.Env(); got != Environment(want) {
			t.Errorf("Env() = %q, want %q", got, want)
		}
	}
	err := loadErr(Map{"WAXPREP_ENV": "staging"})
	if err == nil {
		t.Fatal("Load accepted an unknown environment")
	}
	var f *faults.Fault
	if !errors.As(err, &f) {
		t.Fatalf("error %v is not a *faults.Fault", err)
	}
	if got := f.Code(); got != "CFG-UNKNOWN-ENV" {
		t.Errorf("fault code = %s, want CFG-UNKNOWN-ENV", got)
	}
	if got := f.Category(); got != faults.CategoryConfiguration {
		t.Errorf("fault category = %s, want configuration", got)
	}
	if !strings.Contains(f.Detail(), "WAXPREP_ENV") {
		t.Errorf("fault detail %q does not name WAXPREP_ENV", f.Detail())
	}
	if strings.Contains(f.Detail(), "staging") {
		t.Errorf("fault detail %q echoes the setting value", f.Detail())
	}
}

func TestLoadLogTokens(t *testing.T) {
	rows := []struct {
		token string
		want  slog.Level
	}{
		{"debug", slog.LevelDebug},
		{"info", slog.LevelInfo},
		{"warn", slog.LevelWarn},
		{"error", slog.LevelError},
	}
	for _, row := range rows {
		cfg, err := Load(context.Background(), devSource(Map{"WAXPREP_LOG_LEVEL": row.token}))
		if err != nil {
			t.Fatalf("Load with WAXPREP_LOG_LEVEL=%s failed: %v", row.token, err)
		}
		if got := cfg.Logging().Level; got != row.want {
			t.Errorf("Logging().Level = %v, want %v", got, row.want)
		}
		if !strings.Contains(cfg.Summary(), "log_level="+row.token) {
			t.Errorf("Summary() = %q, missing the level name %q", cfg.Summary(), row.token)
		}
	}
}

func TestLoadTelemetryRequiresEndpoint(t *testing.T) {
	err := loadErr(devSource(Map{"WAXPREP_TELEMETRY_ENABLED": "true"}))
	if err == nil {
		t.Fatal("Load accepted telemetry without an endpoint")
	}
	var f *faults.Fault
	if !errors.As(err, &f) {
		t.Fatalf("error %v is not a *faults.Fault", err)
	}
	if got := f.Code(); got != "CFG-MISSING-REQUIRED" {
		t.Errorf("fault code = %s, want CFG-MISSING-REQUIRED", got)
	}
	if got := f.Category(); got != faults.CategoryConfiguration {
		t.Errorf("fault category = %s, want configuration", got)
	}
	if !strings.Contains(f.Detail(), "WAXPREP_TELEMETRY_ENDPOINT") {
		t.Errorf("fault detail %q does not name WAXPREP_TELEMETRY_ENDPOINT", f.Detail())
	}
	// An explicitly empty endpoint is a supplied value that fails the URL
	// constraint, not an absent one.
	err = loadErr(devSource(Map{"WAXPREP_TELEMETRY_ENABLED": "true", "WAXPREP_TELEMETRY_ENDPOINT": ""}))
	if err == nil {
		t.Fatal("Load accepted an explicitly empty telemetry endpoint")
	}
	if code, ok := faults.CodeOf(err); !ok || code != "CFG-INVALID-VALUE" {
		t.Errorf("fault code = %v, want CFG-INVALID-VALUE", code)
	}
}

func TestLoadEndpointForms(t *testing.T) {
	rows := []struct {
		name  string
		value string
	}{
		{"no scheme", "collector.example:4318"},
		{"ftp scheme", "ftp://collector.example"},
		{"empty host", "https://"},
		{"invalid escape", "https://collector.example/%zz"},
		{"embedded credentials", "https://aladdin:opensesame@collector.example:4318"},
		{"query string", "https://collector.example:4318?token=abcd"},
		{"fragment", "https://collector.example:4318#section"},
		{"signal path", "https://collector.example:4318/v1/metrics"},
	}
	for _, row := range rows {
		err := loadErr(Map{"WAXPREP_TELEMETRY_ENDPOINT": row.value})
		if err == nil {
			t.Errorf("%s: Load accepted the endpoint", row.name)
			continue
		}
		var f *faults.Fault
		if !errors.As(err, &f) {
			t.Errorf("%s: error %v is not a *faults.Fault", row.name, err)
			continue
		}
		if got := f.Code(); got != "CFG-INVALID-VALUE" {
			t.Errorf("%s: fault code = %s, want CFG-INVALID-VALUE", row.name, got)
		}
		if !strings.Contains(f.Detail(), "WAXPREP_TELEMETRY_ENDPOINT") {
			t.Errorf("%s: fault detail %q does not name the key", row.name, f.Detail())
		}
		if strings.Contains(f.Detail(), row.value) {
			t.Errorf("%s: fault detail %q echoes the endpoint", row.name, f.Detail())
		}
	}
	// The base address is the one accepted form: scheme, host, nothing else.
	cfg, err := Load(context.Background(), devSource(Map{
		"WAXPREP_TELEMETRY_ENABLED":  "true",
		"WAXPREP_TELEMETRY_ENDPOINT": "https://collector.example:4318",
	}))
	if err != nil {
		t.Fatalf("Load with a base-address endpoint failed: %v", err)
	}
	if got := cfg.Telemetry().Endpoint; got != "https://collector.example:4318" {
		t.Errorf("Telemetry().Endpoint = %q, want the supplied base address preserved", got)
	}
	// A trailing slash is still the base address.
	if _, err := Load(context.Background(), devSource(Map{
		"WAXPREP_TELEMETRY_ENDPOINT": "https://collector.example:4318/",
	})); err != nil {
		t.Fatalf("Load with a trailing-slash base endpoint failed: %v", err)
	}
	// A plain-http base address needs the explicit insecure permission, and
	// the permission is a cross-field rule, so it is a validation fault that
	// names the endpoint key, not an endpoint-shape fault.
	err = loadErr(devSource(Map{"WAXPREP_TELEMETRY_ENDPOINT": "http://collector.example:4318"}))
	if err == nil {
		t.Fatal("Load accepted a plain-http endpoint without the insecure permission")
	}
	if code, ok := faults.CodeOf(err); !ok || code != "CFG-INVALID-VALUE" {
		t.Errorf("fault code = %v, want CFG-INVALID-VALUE", code)
	}
	if f, ok := err.(*faults.Fault); ok {
		if !strings.Contains(f.Detail(), "WAXPREP_TELEMETRY_INSECURE") {
			t.Errorf("fault detail %q does not name the insecure permission", f.Detail())
		}
	} else {
		var faultErr *faults.Fault
		if !errors.As(err, &faultErr) {
			t.Fatalf("error %v is not a *faults.Fault", err)
		}
		if !strings.Contains(faultErr.Detail(), "WAXPREP_TELEMETRY_INSECURE") {
			t.Errorf("fault detail %q does not name the insecure permission", faultErr.Detail())
		}
	}
	// With the permission, the plain-http base address loads.
	if _, err := Load(context.Background(), devSource(Map{
		"WAXPREP_TELEMETRY_ENDPOINT": "http://collector.example:4318",
		"WAXPREP_TELEMETRY_INSECURE": "true",
	})); err != nil {
		t.Fatalf("Load with the insecure permission and a plain-http base endpoint failed: %v", err)
	}
}

func TestLoadDatabaseMigrationModeRules(t *testing.T) {
	// Development resolves the unset mode to auto.
	dev, err := Load(context.Background(), Map{"WAXPREP_ENV": "development"})
	if err != nil {
		t.Fatalf("development load: %v", err)
	}
	if got := dev.Database().Migrations; got != "auto" {
		t.Errorf("development default migration mode = %q, want auto", got)
	}
	// Production resolves the unset mode to verify.
	prod, err := Load(context.Background(), Map{"WAXPREP_ENV": "production"})
	if err != nil {
		t.Fatalf("production load: %v", err)
	}
	if got := prod.Database().Migrations; got != "verify" {
		t.Errorf("production default migration mode = %q, want verify", got)
	}
	// Production refuses an explicit auto: the running application never
	// changes table design.
	_, err = Load(context.Background(), Map{"WAXPREP_ENV": "production", "WAXPREP_DATABASE_MIGRATIONS": "auto"})
	if err == nil {
		t.Fatalf("production must refuse the auto migration mode")
	}
	var f *faults.Fault
	if !errors.As(err, &f) || f.Code() != "CFG-PROD-RESTRICTION" {
		t.Fatalf("production auto mode fault: got %v", err)
	}
	// Production accepts an explicit verify.
	if _, err := Load(context.Background(), Map{"WAXPREP_ENV": "production", "WAXPREP_DATABASE_MIGRATIONS": "verify"}); err != nil {
		t.Fatalf("production verify mode must load: %v", err)
	}
	// Development accepts both tokens.
	if _, err := Load(context.Background(), Map{"WAXPREP_ENV": "development", "WAXPREP_DATABASE_MIGRATIONS": "verify"}); err != nil {
		t.Fatalf("development verify mode must load: %v", err)
	}
	// An unknown token is a value fault, never a guess.
	_, err = Load(context.Background(), Map{"WAXPREP_ENV": "development", "WAXPREP_DATABASE_MIGRATIONS": "sometimes"})
	if err == nil {
		t.Fatalf("an unknown migration mode must fail")
	}
	if !errors.As(err, &f) || f.Code() != "CFG-INVALID-VALUE" {
		t.Fatalf("unknown mode fault: got %v", err)
	}
}

func TestLoadProductionRestrictions(t *testing.T) {
	err := loadErr(Map{
		"WAXPREP_ENV":                "production",
		"WAXPREP_TELEMETRY_INSECURE": "true",
	})
	if err == nil {
		t.Fatal("Load accepted the insecure flag in production")
	}
	var f *faults.Fault
	if !errors.As(err, &f) {
		t.Fatalf("error %v is not a *faults.Fault", err)
	}
	if got := f.Code(); got != "CFG-PROD-RESTRICTION" {
		t.Errorf("fault code = %s, want CFG-PROD-RESTRICTION", got)
	}
	if got := f.Category(); got != faults.CategoryConfiguration {
		t.Errorf("fault category = %s, want configuration", got)
	}
	if !strings.Contains(f.Detail(), "WAXPREP_TELEMETRY_INSECURE") {
		t.Errorf("fault detail %q does not name WAXPREP_TELEMETRY_INSECURE", f.Detail())
	}

	err = loadErr(Map{
		"WAXPREP_ENV":                "production",
		"WAXPREP_TELEMETRY_ENABLED":  "true",
		"WAXPREP_TELEMETRY_ENDPOINT": "http://collector.example:4318",
	})
	if err == nil {
		t.Fatal("Load accepted an http telemetry endpoint in production")
	}
	// The plain-http endpoint without the permission is a value fault first,
	// because the missing permission names the more precise problem.
	if code, ok := faults.CodeOf(err); !ok || code != "CFG-INVALID-VALUE" {
		t.Errorf("fault code = %v, want CFG-INVALID-VALUE", code)
	}

	// With the permission supplied, production rejects the permission itself.
	err = loadErr(Map{
		"WAXPREP_ENV":                "production",
		"WAXPREP_TELEMETRY_ENABLED":  "true",
		"WAXPREP_TELEMETRY_ENDPOINT": "http://collector.example:4318",
		"WAXPREP_TELEMETRY_INSECURE": "true",
	})
	if err == nil {
		t.Fatal("Load accepted the insecure permission in production")
	}
	if code, ok := faults.CodeOf(err); !ok || code != "CFG-PROD-RESTRICTION" {
		t.Errorf("fault code = %v, want CFG-PROD-RESTRICTION", code)
	}
	if code, _ := faults.CodeOf(err); code == "CFG-PROD-RESTRICTION" {
		var f2 *faults.Fault
		if errors.As(err, &f2) && !strings.Contains(f2.Detail(), "WAXPREP_TELEMETRY_INSECURE") {
			t.Errorf("fault detail %q does not name WAXPREP_TELEMETRY_INSECURE", f2.Detail())
		}
	}

	cfg, err := Load(context.Background(), Map{
		"WAXPREP_ENV":                "production",
		"WAXPREP_TELEMETRY_ENABLED":  "true",
		"WAXPREP_TELEMETRY_ENDPOINT": "https://collector.example:4318",
	})
	if err != nil {
		t.Fatalf("Load with production and https failed: %v", err)
	}
	if cfg.Env() != EnvironmentProduction {
		t.Errorf("Env() = %q, want production", cfg.Env())
	}
	if !cfg.Telemetry().Enabled {
		t.Errorf("Telemetry().Enabled = false, want true")
	}

	cfg, err = Load(context.Background(), Map{
		"WAXPREP_ENV":                "development",
		"WAXPREP_TELEMETRY_ENABLED":  "true",
		"WAXPREP_TELEMETRY_INSECURE": "true",
		"WAXPREP_TELEMETRY_ENDPOINT": "http://collector.example:4318",
	})
	if err != nil {
		t.Fatalf("Load with development and the insecure flag failed: %v", err)
	}
	if !cfg.Telemetry().Insecure {
		t.Errorf("Telemetry().Insecure = false, want true")
	}

	cfg, err = Load(context.Background(), Map{
		"WAXPREP_ENV":                "test",
		"WAXPREP_TELEMETRY_INSECURE": "true",
	})
	if err != nil {
		t.Fatalf("Load with the test environment and the insecure flag failed: %v", err)
	}
	if cfg.Env() != EnvironmentTest {
		t.Errorf("Env() = %q, want test", cfg.Env())
	}
}

func TestLoadBatchExceedsQueue(t *testing.T) {
	rows := []Map{
		{"WAXPREP_TELEMETRY_QUEUE": "512", "WAXPREP_TELEMETRY_BATCH": "1024"},
		{"WAXPREP_TELEMETRY_BATCH": "4096"},
	}
	for _, src := range rows {
		err := loadErr(devSource(src))
		if err == nil {
			t.Errorf("Load accepted a batch limit above the queue limit: %v", src)
			continue
		}
		var f *faults.Fault
		if !errors.As(err, &f) {
			t.Errorf("error %v is not a *faults.Fault", err)
			continue
		}
		if got := f.Code(); got != "CFG-INVALID-VALUE" {
			t.Errorf("fault code = %s, want CFG-INVALID-VALUE", got)
		}
		if !strings.Contains(f.Detail(), "WAXPREP_TELEMETRY_BATCH") {
			t.Errorf("fault detail %q does not name WAXPREP_TELEMETRY_BATCH", f.Detail())
		}
		if !strings.Contains(f.Detail(), "WAXPREP_TELEMETRY_QUEUE") {
			t.Errorf("fault detail %q does not name WAXPREP_TELEMETRY_QUEUE", f.Detail())
		}
	}
}

func TestLoadTelemetryParsedWhenDisabled(t *testing.T) {
	cfg, err := Load(context.Background(), devSource(Map{
		"WAXPREP_TELEMETRY_ENDPOINT": "https://collector.example:4318",
		"WAXPREP_TELEMETRY_SAMPLE":   "0.25",
	}))
	if err != nil {
		t.Fatalf("Load of telemetry settings with telemetry disabled failed: %v", err)
	}
	if cfg.Telemetry().Enabled {
		t.Errorf("Telemetry().Enabled = true, want false")
	}
	if got := cfg.Telemetry().Endpoint; got != "https://collector.example:4318" {
		t.Errorf("Telemetry().Endpoint = %q, want the supplied URL", got)
	}
	if got := cfg.Telemetry().SampleRatio; got != 0.25 {
		t.Errorf("Telemetry().SampleRatio = %v, want 0.25", got)
	}

	if err := loadErr(Map{"WAXPREP_TELEMETRY_ENDPOINT": "ftp://collector.example"}); err == nil {
		t.Error("Load accepted an invalid endpoint while telemetry was disabled")
	}
	err = loadErr(Map{"WAXPREP_TELEMETRY_ENDPOIT": "https://collector.example"})
	if err == nil {
		t.Fatal("Load accepted a misspelled telemetry key while telemetry was disabled")
	}
	if code, ok := faults.CodeOf(err); !ok || code != "CFG-UNKNOWN-SETTING" {
		t.Errorf("fault code = %v, want CFG-UNKNOWN-SETTING", code)
	}
}

// TestLoadRejectsEndpointCredentials pins the contract the endpoint now
// carries: authentication material in the URL is refused at load, because it
// belongs to the secrets subsystem and a configuration string must never be
// a hiding place for it. The fault detail names the key and the constraint,
// never the credentials themselves.
func TestLoadRejectsEndpointCredentials(t *testing.T) {
	err := loadErr(Map{
		"WAXPREP_TELEMETRY_ENDPOINT": "https://aladdin:opensesame@collector.example:4318",
	})
	if err == nil {
		t.Fatal("Load accepted an endpoint with embedded credentials")
	}
	var f *faults.Fault
	if !errors.As(err, &f) {
		t.Fatalf("error %v is not a *faults.Fault", err)
	}
	if got := f.Code(); got != "CFG-INVALID-VALUE" {
		t.Errorf("fault code = %s, want CFG-INVALID-VALUE", got)
	}
	if !strings.Contains(f.Detail(), "WAXPREP_TELEMETRY_ENDPOINT") {
		t.Errorf("fault detail %q does not name the key", f.Detail())
	}
	rendered := f.Error()
	for _, secret := range []string{"aladdin", "opensesame"} {
		if strings.Contains(rendered, secret) {
			t.Errorf("fault rendering %q leaks the credential %q", rendered, secret)
		}
	}
}

// TestSummaryRendersBaseEndpointAsSchemeHost pins what an accepted endpoint
// contributes to the summary: the scheme and host, and nothing else — the
// only forms an endpoint may take now carry nothing else to render.
func TestSummaryRendersBaseEndpointAsSchemeHost(t *testing.T) {
	cfg, err := Load(context.Background(), Map{
		"WAXPREP_ENV":                "production",
		"WAXPREP_TELEMETRY_ENABLED":  "true",
		"WAXPREP_TELEMETRY_ENDPOINT": "https://collector.example:4318",
	})
	if err != nil {
		t.Fatalf("Load with a base endpoint failed: %v", err)
	}
	summary := cfg.Summary()
	if !strings.Contains(summary, "production") {
		t.Errorf("Summary() = %q, missing the environment", summary)
	}
	if !strings.Contains(summary, "telemetry=enabled endpoint=https://collector.example:4318") {
		t.Errorf("Summary() = %q, missing the telemetry line", summary)
	}
	if strings.Contains(summary, "4318/") {
		t.Errorf("Summary() = %q, renders a path beyond scheme and host", summary)
	}
}

func TestSummaryExactLines(t *testing.T) {
	cfg, err := Load(context.Background(), Map{
		"WAXPREP_ENV":             "test",
		"WAXPREP_LOG_LEVEL":       "warn",
		"WAXPREP_HEALTH_ADDRESS":  "0.0.0.0:8080",
		"WAXPREP_STARTUP_TIMEOUT": "5s",
		"WAXPREP_DRAIN_TIMEOUT":   "4s",
		"WAXPREP_STOP_TIMEOUT":    "3s",
	})
	if err != nil {
		t.Fatalf("Load of summary overrides failed: %v", err)
	}
	want := "environment=test\n" +
		"log_level=warn\n" +
		"telemetry=disabled\n" +
		"health_address=0.0.0.0:8080\n" +
		"lifecycle=startup_timeout=5s drain_timeout=4s stop_timeout=3s\n" +
		"background=disabled slots=4 queues=1\n" +
		"database=statement_timeout=5s lock_timeout=2s idle_tx_timeout=10s"
	if got := cfg.Summary(); got != want {
		t.Errorf("Summary() = %q, want %q", got, want)
	}
}

func TestMapEnvironDeterministic(t *testing.T) {
	src := Map{
		"WAXPREP_ENV":       "test",
		"HOME":              "/home/operator",
		"WAXPREP_LOG_LEVEL": "warn",
		"PATH":              "/usr/bin",
	}
	first := src.Environ()
	second := src.Environ()
	if !slices.Equal(first, second) {
		t.Errorf("Environ() is not stable: %v vs %v", first, second)
	}
	want := []string{
		"HOME=/home/operator",
		"PATH=/usr/bin",
		"WAXPREP_ENV=test",
		"WAXPREP_LOG_LEVEL=warn",
	}
	if !slices.Equal(first, want) {
		t.Errorf("Environ() = %v, want sorted %v", first, want)
	}
}

func TestOSEnvironMatchesProcessEnvironment(t *testing.T) {
	got := OS{}.Environ()
	want := os.Environ()
	if !slices.Equal(got, want) {
		t.Errorf("OS{}.Environ() does not match os.Environ(): %d vs %d entries", len(got), len(want))
	}
}

// TestLoadIndependentConfigs documents the immutability contract: Load
// returns a fresh value each call, the section accessors hand out value
// copies, and no setter exists on Config — there is nothing a caller could
// call to mutate a loaded configuration, so the compile-time check the
// specification suggests is unnecessary by construction.
func TestLoadIndependentConfigs(t *testing.T) {
	src := devSource(Map{
		"WAXPREP_LOG_LEVEL":       "debug",
		"WAXPREP_TELEMETRY_QUEUE": "1024",
		"WAXPREP_TELEMETRY_BATCH": "64",
	})
	first, err := Load(context.Background(), src)
	if err != nil {
		t.Fatalf("first Load failed: %v", err)
	}
	second, err := Load(context.Background(), src)
	if err != nil {
		t.Fatalf("second Load failed: %v", err)
	}
	if first == second {
		t.Fatal("two Load calls returned the same Config pointer")
	}
	logging := first.Logging()
	logging.Level = slog.LevelError
	if first.Logging().Level != slog.LevelDebug {
		t.Errorf("mutating an accessor copy changed the Config: %v", first.Logging().Level)
	}
	telemetry := first.Telemetry()
	telemetry.QueueLimit = 999999
	if first.Telemetry().QueueLimit != 1024 {
		t.Errorf("mutating an accessor copy changed the Config: %d", first.Telemetry().QueueLimit)
	}
	background := first.Background()
	background.Slots = 999
	if first.Background().Slots != 4 {
		t.Errorf("mutating an accessor copy changed the Config: %d", first.Background().Slots)
	}
	background.Queues[0] = "mutated"
	if first.Background().Queues[0] != "default" {
		t.Errorf("mutating the accessor's queue list changed the Config: %v", first.Background().Queues)
	}
	scheduler := first.Scheduler()
	scheduler.MaxSchedulesPerOwner = 999999
	if first.Scheduler().MaxSchedulesPerOwner != 20 {
		t.Errorf("mutating an accessor copy changed the Config: %d", first.Scheduler().MaxSchedulesPerOwner)
	}
	if first.Summary() != second.Summary() {
		t.Errorf("same source produced different summaries: %q vs %q", first.Summary(), second.Summary())
	}
}

func TestLoadHealthAddressPortRange(t *testing.T) {
	for _, row := range []struct {
		name  string
		value string
		want  string
	}{
		{"port zero", "127.0.0.1:0", "CFG-INVALID-VALUE"},
		{"port above the TCP range", "127.0.0.1:65536", "CFG-INVALID-VALUE"},
		{"port far above the range", "127.0.0.1:99999", "CFG-INVALID-VALUE"},
		{"negative port", "127.0.0.1:-1", "CFG-INVALID-VALUE"},
		{"port at the low edge", "127.0.0.1:1", ""},
		{"port at the high edge", "127.0.0.1:65535", ""},
	} {
		err := loadErr(Map{"WAXPREP_HEALTH_ADDRESS": row.value})
		if row.want == "" {
			_, loadErr := Load(context.Background(), devSource(Map{"WAXPREP_HEALTH_ADDRESS": row.value}))
			if loadErr != nil {
				t.Errorf("%s: a valid TCP port range address must load, got %v", row.name, loadErr)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: Load accepted the address %q", row.name, row.value)
			continue
		}
		if code, ok := faults.CodeOf(err); !ok || code != row.want {
			t.Errorf("%s: fault code = %v, want %s", row.name, code, row.want)
		}
		if f, ok := err.(*faults.Fault); ok && !strings.Contains(f.Detail(), "WAXPREP_HEALTH_ADDRESS") {
			t.Errorf("%s: fault detail %q does not name the key", row.name, f.Detail())
		}
	}
}

// TestLoadSkipsReservedSecretsNamespace pins the namespace treaty with
// internal/secrets: a WAXPREP_SECRET_ key is not a configuration setting and
// is never an unknown-setting fault, while a genuine configuration typo in
// the rest of the WAXPREP_ namespace still fails closed. The cross-package
// proof that both subsystems work on one shared source lives in
// internal/secrets.
func TestLoadSkipsReservedSecretsNamespace(t *testing.T) {
	cfg, err := Load(context.Background(), Map{
		envNameEnv:                             string(EnvironmentDevelopment),
		"WAXPREP_LOG_LEVEL":                    "debug",
		"WAXPREP_SECRET_MODEL_GATEWAY_API_KEY": "material-with-no-config-meaning",
		"WAXPREP_SECRET_DB_PASSWORD":           "also-material",
	})
	if err != nil {
		t.Fatalf("Load with reserved secrets keys failed: %v", err)
	}
	if got := cfg.Logging().Level; got != slog.LevelDebug {
		t.Errorf("Logging().Level = %v, want debug: the normal setting must still apply", got)
	}
	// A typo in the configuration namespace itself still fails closed.
	err = loadErr(Map{
		envNameEnv:                  string(EnvironmentDevelopment),
		"WAXPREP_TELEMETRY_SAMPLEE": "0.5",
	})
	if err == nil {
		t.Fatal("Load accepted a typo in the configuration namespace")
	}
	if code, ok := faults.CodeOf(err); !ok || code != "CFG-UNKNOWN-SETTING" {
		t.Errorf("fault code = %v, want CFG-UNKNOWN-SETTING", code)
	}
	// A key that starts like the reserved namespace is the reserved
	// namespace: no partial overlap can smuggle a secret variable into the
	// unknown-setting fault.
	if _, err := Load(context.Background(), Map{
		envNameEnv:              string(EnvironmentDevelopment),
		"WAXPREP_SECRETISH_KEY": "reserved-looking",
	}); err == nil {
		// WAXPREP_SECRETISH_KEY does not carry the reserved prefix, so it is a
		// configuration typo and must fault.
		t.Fatal("Load accepted a typo that resembles the reserved namespace without carrying it")
	}
}

// TestLoadQueuesListForms pins the bespoke queue-list parser: the list is
// comma-separated, every name is trimmed and stored verbatim otherwise, and
// an empty list, an empty name or a duplicate name is refused. The fault
// detail names the key and the constraint, never the queue names themselves.
func TestLoadQueuesListForms(t *testing.T) {
	accepted := []struct {
		name  string
		value string
		want  []string
	}{
		{"single queue", "default", []string{"default"}},
		{"two queues", "default, maintenance", []string{"default", "maintenance"}},
		{"trimmed values", " default ,maintenance ,\tnightly\t", []string{"default", "maintenance", "nightly"}},
		{"lone lane with a dash", "night-shift", []string{"night-shift"}},
	}
	for _, row := range accepted {
		cfg, err := Load(context.Background(), devSource(Map{"WAXPREP_BACKGROUND_QUEUES": row.value}))
		if err != nil {
			t.Errorf("%s: Load failed: %v", row.name, err)
			continue
		}
		if got := cfg.Background().Queues; !slices.Equal(got, row.want) {
			t.Errorf("%s: Background().Queues = %v, want %v", row.name, got, row.want)
		}
	}
	for _, row := range []struct {
		name  string
		value string
	}{
		{"empty list", ""},
		{"empty name", "default,,maintenance"},
		{"leading comma", ",default"},
		{"trailing comma", "default,"},
		{"only blanks", "   "},
		{"duplicate name", "default, maintenance, default"},
		{"duplicate after trim", "default,maintenance ,  default"},
	} {
		err := loadErr(Map{"WAXPREP_BACKGROUND_QUEUES": row.value})
		if err == nil {
			t.Errorf("%s: Load accepted the queue list", row.name)
			continue
		}
		var f *faults.Fault
		if !errors.As(err, &f) {
			t.Errorf("%s: error %v is not a *faults.Fault", row.name, err)
			continue
		}
		if got := f.Code(); got != "CFG-INVALID-VALUE" {
			t.Errorf("%s: fault code = %s, want CFG-INVALID-VALUE", row.name, got)
		}
		if !strings.Contains(f.Detail(), "WAXPREP_BACKGROUND_QUEUES") {
			t.Errorf("%s: fault detail %q does not name the key", row.name, f.Detail())
		}
	}
	// The duplicate fault hides the duplicated name, like every value fault.
	err := loadErr(Map{"WAXPREP_BACKGROUND_QUEUES": "alpha,alpha"})
	if err == nil {
		t.Fatal("Load accepted a duplicated queue name")
	}
	var f *faults.Fault
	if !errors.As(err, &f) {
		t.Fatalf("error %v is not a *faults.Fault", err)
	}
	if strings.Contains(f.Detail(), "alpha") {
		t.Errorf("fault detail %q echoes the duplicated queue name", f.Detail())
	}
}

// TestLoadProvenanceAccessFileForms pins the bespoke access-file parser: a
// non-empty relative path below the working directory, with no
// parent-directory segment anywhere in the supplied value, cleaned before it
// is stored. A traversal or an absolute path is refused because either would
// move the governed reveal allow list outside the deployment tree, and the
// fault detail names the key and the constraint, never the path.
func TestLoadProvenanceAccessFileForms(t *testing.T) {
	for _, row := range []struct {
		name  string
		value string
		want  string
	}{
		{"default form", ".wax/provenance-access.json", ".wax/provenance-access.json"},
		{"nested directory", ".wax/assurance/access.json", ".wax/assurance/access.json"},
		{"redundant dot cleaned", "./.wax/provenance-access.json", ".wax/provenance-access.json"},
		{"double separator cleaned", ".wax//provenance-access.json", ".wax/provenance-access.json"},
		{"dot-prefixed name is not traversal", "..wax/access.json", "..wax/access.json"},
	} {
		cfg, err := Load(context.Background(), devSource(Map{"WAXPREP_PROVENANCE_ACCESS_FILE": row.value}))
		if err != nil {
			t.Errorf("%s: Load failed: %v", row.name, err)
			continue
		}
		if got := cfg.ProvenanceAccessFile(); got != row.want {
			t.Errorf("%s: ProvenanceAccessFile() = %q, want %q", row.name, got, row.want)
		}
	}
	for _, row := range []struct {
		name  string
		value string
	}{
		{"empty", ""},
		{"parent traversal", "../secrets.json"},
		{"parent traversal inside", ".wax/../secrets.json"},
		{"parent traversal at the end", "secrets/.."},
		{"deep parent traversal", ".wax/a/../../secrets.json"},
		{"absolute path", "/etc/waxprep/access.json"},
	} {
		err := loadErr(Map{"WAXPREP_PROVENANCE_ACCESS_FILE": row.value})
		if err == nil {
			t.Errorf("%s: Load accepted the access file path", row.name)
			continue
		}
		var f *faults.Fault
		if !errors.As(err, &f) {
			t.Errorf("%s: error %v is not a *faults.Fault", row.name, err)
			continue
		}
		if got := f.Code(); got != "CFG-INVALID-VALUE" {
			t.Errorf("%s: fault code = %s, want CFG-INVALID-VALUE", row.name, got)
		}
		if !strings.Contains(f.Detail(), "WAXPREP_PROVENANCE_ACCESS_FILE") {
			t.Errorf("%s: fault detail %q does not name the key", row.name, f.Detail())
		}
		if strings.Contains(f.Detail(), "secrets.json") {
			t.Errorf("%s: fault detail %q echoes the supplied path", row.name, f.Detail())
		}
	}
}

// TestLoadBackgroundLeaseCombinations pins the cross-field lease discipline:
// the heartbeat and the drain reserve must each stay strictly shorter than
// the lease, the fault names the offending key, the lease key and the
// constraint, and it never names the configured values. The rules are
// deliberately not special-cased on the enabled flag: the defaults satisfy
// them, and a disabled section carrying an impossible combination still
// fails closed.
func TestLoadBackgroundLeaseCombinations(t *testing.T) {
	for _, row := range []struct {
		name string
		key  string
		src  Map
	}{
		{"heartbeat equal to lease when enabled", "WAXPREP_BACKGROUND_HEARTBEAT", Map{
			"WAXPREP_BACKGROUND_ENABLED":   "true",
			"WAXPREP_BACKGROUND_LEASE":     "30s",
			"WAXPREP_BACKGROUND_HEARTBEAT": "30s",
		}},
		{"heartbeat above lease when enabled", "WAXPREP_BACKGROUND_HEARTBEAT", Map{
			"WAXPREP_BACKGROUND_ENABLED":   "true",
			"WAXPREP_BACKGROUND_LEASE":     "10s",
			"WAXPREP_BACKGROUND_HEARTBEAT": "45s",
		}},
		{"drain reserve equal to lease when enabled", "WAXPREP_BACKGROUND_DRAIN_RESERVE", Map{
			"WAXPREP_BACKGROUND_ENABLED":       "true",
			"WAXPREP_BACKGROUND_LEASE":         "30s",
			"WAXPREP_BACKGROUND_DRAIN_RESERVE": "30s",
		}},
		{"drain reserve above lease when enabled", "WAXPREP_BACKGROUND_DRAIN_RESERVE", Map{
			"WAXPREP_BACKGROUND_ENABLED":       "true",
			"WAXPREP_BACKGROUND_LEASE":         "10s",
			"WAXPREP_BACKGROUND_HEARTBEAT":     "5s",
			"WAXPREP_BACKGROUND_DRAIN_RESERVE": "25s",
		}},
		{"heartbeat above lease while disabled", "WAXPREP_BACKGROUND_HEARTBEAT", Map{
			"WAXPREP_BACKGROUND_LEASE":     "10s",
			"WAXPREP_BACKGROUND_HEARTBEAT": "45s",
		}},
		{"drain reserve above lease while disabled", "WAXPREP_BACKGROUND_DRAIN_RESERVE", Map{
			"WAXPREP_BACKGROUND_LEASE":         "10s",
			"WAXPREP_BACKGROUND_HEARTBEAT":     "5s",
			"WAXPREP_BACKGROUND_DRAIN_RESERVE": "25s",
		}},
	} {
		err := loadErr(devSource(row.src))
		if err == nil {
			t.Errorf("%s: Load accepted the combination", row.name)
			continue
		}
		var f *faults.Fault
		if !errors.As(err, &f) {
			t.Errorf("%s: error %v is not a *faults.Fault", row.name, err)
			continue
		}
		if got := f.Code(); got != "CFG-INVALID-COMBINATION" {
			t.Errorf("%s: fault code = %s, want CFG-INVALID-COMBINATION", row.name, got)
		}
		if got := f.Category(); got != faults.CategoryConfiguration {
			t.Errorf("%s: fault category = %s, want configuration", row.name, got)
		}
		if !strings.Contains(f.Detail(), row.key) {
			t.Errorf("%s: fault detail %q does not name the offending key %q", row.name, f.Detail(), row.key)
		}
		if !strings.Contains(f.Detail(), "WAXPREP_BACKGROUND_LEASE") {
			t.Errorf("%s: fault detail %q does not name WAXPREP_BACKGROUND_LEASE", row.name, f.Detail())
		}
		if !strings.Contains(f.Detail(), "must be shorter than") {
			t.Errorf("%s: fault detail %q does not state the constraint", row.name, f.Detail())
		}
		if strings.Contains(f.Detail(), "45s") || strings.Contains(f.Detail(), "25s") {
			t.Errorf("%s: fault detail %q echoes a configured value", row.name, f.Detail())
		}
	}
	// The defaults validate while background execution stays disabled, and a
	// combination just inside the limit validates when enabled: the rules are
	// strict inequalities, not fences one cannot stand on.
	cfg, err := Load(context.Background(), devSource(Map{}))
	if err != nil {
		t.Fatalf("Load of the default background section failed: %v", err)
	}
	if cfg.Background().Enabled {
		t.Errorf("Background().Enabled = true, want the default false")
	}
	cfg, err = Load(context.Background(), devSource(Map{
		"WAXPREP_BACKGROUND_ENABLED":       "true",
		"WAXPREP_BACKGROUND_HEARTBEAT":     "29s",
		"WAXPREP_BACKGROUND_DRAIN_RESERVE": "29s",
	}))
	if err != nil {
		t.Fatalf("Load with heartbeat and drain reserve just under the lease failed: %v", err)
	}
	if !cfg.Background().Enabled {
		t.Errorf("Background().Enabled = false, want true")
	}
}

// TestLoadSecretFileRootForms pins the credential file-root parser: it
// accepts the same relative-path forms the provenance access file accepts,
// stores the cleaned path, and refuses an empty value, parent traversal and
// absolute paths with a CFG-INVALID-VALUE fault whose detail names the key
// and the constraint, never the supplied path.
func TestLoadSecretFileRootForms(t *testing.T) {
	for _, row := range []struct {
		name  string
		value string
		want  string
	}{
		{"default form", "secrets", "secrets"},
		{"nested directory", "credentials/production", "credentials/production"},
		{"redundant dot cleaned", "./secrets", "secrets"},
		{"double separator cleaned", "credentials//prod", "credentials/prod"},
		{"dot-prefixed name is not traversal", "..secrets/keys", "..secrets/keys"},
	} {
		cfg, err := Load(context.Background(), devSource(Map{"WAXPREP_SECRETS_FILE_ROOT": row.value}))
		if err != nil {
			t.Errorf("%s: Load failed: %v", row.name, err)
			continue
		}
		if got := cfg.SecretFileRoot(); got != row.want {
			t.Errorf("%s: SecretFileRoot() = %q, want %q", row.name, got, row.want)
		}
	}
	for _, row := range []struct {
		name  string
		value string
	}{
		{"empty", ""},
		{"parent traversal", "../secrets"},
		{"parent traversal inside", "secrets/../secrets"},
		{"parent traversal at the end", "secrets/.."},
		{"deep parent traversal", "secrets/a/../../keys"},
		{"absolute path", "/etc/waxprep/secrets"},
	} {
		err := loadErr(Map{"WAXPREP_SECRETS_FILE_ROOT": row.value})
		if err == nil {
			t.Errorf("%s: Load accepted the credential root path", row.name)
			continue
		}
		var f *faults.Fault
		if !errors.As(err, &f) {
			t.Errorf("%s: error %v is not a *faults.Fault", row.name, err)
			continue
		}
		if got := f.Code(); got != "CFG-INVALID-VALUE" {
			t.Errorf("%s: fault code = %s, want CFG-INVALID-VALUE", row.name, got)
		}
		if !strings.Contains(f.Detail(), "WAXPREP_SECRETS_FILE_ROOT") {
			t.Errorf("%s: fault detail %q does not name the key", row.name, f.Detail())
		}
		if strings.Contains(f.Detail(), "secrets") {
			t.Errorf("%s: fault detail %q echoes the supplied path", row.name, f.Detail())
		}
	}
	// The credential-root key sits outside the reserved WAXPREP_SECRET_
	// namespace on purpose: the reserved spellings stay credentials, skipped
	// by Load, while the settings key parses as a setting. Both coexist.
	if _, err := Load(context.Background(), devSource(Map{
		"WAXPREP_SECRETS_FILE_ROOT":   "operator-secrets",
		"WAXPREP_SECRET_DATABASE_URL": "material-with-no-config-meaning",
	})); err != nil {
		t.Fatalf("Load with the credential-root setting and a reserved credential variable failed: %v", err)
	}
}

// TestLoadUnknownNewSectionKeysFault pins the fail-closed vocabulary of the
// new sections: a misspelled background, scheduler or provenance key is an
// unknown setting and never a silent ignore, whatever the value.
func TestLoadUnknownNewSectionKeysFault(t *testing.T) {
	for _, key := range []string{
		"WAXPREP_BACKGROUND_ENABLE",
		"WAXPREP_BACKGROUND_QUEUE",
		"WAXPREP_BACKGROUND_SNOOZE",
		"WAXPREP_SCHEDULER_MINGAP",
		"WAXPREP_SCHEDULER_RECOVERY_GRACE_PERIOD",
		"WAXPREP_PROVENANCE_ACCESS",
	} {
		err := loadErr(devSource(Map{key: "1"}))
		if err == nil {
			t.Errorf("%s: Load accepted an unknown key", key)
			continue
		}
		if code, ok := faults.CodeOf(err); !ok || code != "CFG-UNKNOWN-SETTING" {
			t.Errorf("%s: fault code = %v, want CFG-UNKNOWN-SETTING", key, code)
		}
	}
}

// TestSummaryRendersBackgroundFacts pins what the background section
// contributes to the summary: the enabled flag, the worker slot count and
// the queue count, and nothing else from the section — no queue name, and no
// path of any kind.
func TestSummaryRendersBackgroundFacts(t *testing.T) {
	cfg, err := Load(context.Background(), devSource(Map{
		"WAXPREP_BACKGROUND_ENABLED": "true",
		"WAXPREP_BACKGROUND_SLOTS":   "8",
		"WAXPREP_BACKGROUND_QUEUES":  "default, maintenance",
	}))
	if err != nil {
		t.Fatalf("Load of an enabled background section failed: %v", err)
	}
	summary := cfg.Summary()
	if !strings.Contains(summary, "background=enabled slots=8 queues=2") {
		t.Errorf("Summary() = %q, missing the background facts", summary)
	}
	if strings.Contains(summary, "maintenance") {
		t.Errorf("Summary() = %q renders a queue name, which is not a summary fact", summary)
	}
	if strings.Contains(summary, ".wax") {
		t.Errorf("Summary() = %q renders a path, which is not a summary fact", summary)
	}
}

func TestLoadCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Load(ctx, Map{})
	if err == nil {
		t.Fatal("Load with a cancelled context succeeded")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error %v does not wrap context.Canceled", err)
	}
	var f *faults.Fault
	if !errors.As(err, &f) {
		t.Fatalf("error %v is not a *faults.Fault", err)
	}
	if got := f.Code(); got != "CFG-CONTEXT-CANCELLED" {
		t.Errorf("fault code = %s, want CFG-CONTEXT-CANCELLED", got)
	}
	if got := f.Category(); got != faults.CategoryCancelled {
		t.Errorf("fault category = %s, want cancelled", got)
	}

	expired, cancelDeadline := context.WithDeadline(context.Background(), time.Now().Add(-time.Hour))
	defer cancelDeadline()
	_, err = Load(expired, Map{})
	if err == nil {
		t.Fatal("Load with an expired deadline succeeded")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error %v does not wrap context.DeadlineExceeded", err)
	}
	if code, ok := faults.CodeOf(err); !ok || code != "CFG-CONTEXT-EXPIRED" {
		t.Errorf("fault code = %v, want CFG-CONTEXT-EXPIRED", code)
	}
	var deadlineFault *faults.Fault
	if !errors.As(err, &deadlineFault) {
		t.Fatalf("error %v is not a *faults.Fault", err)
	}
	if got := deadlineFault.Category(); got != faults.CategoryTimeout {
		t.Errorf("fault category = %s, want timeout", got)
	}
}

func FuzzLoad(f *testing.F) {
	f.Add("WAXPREP_ENV", "production", "WAXPREP_LOG_LEVEL", "warn")
	f.Add("WAXPREP_TELEMETRY_ENABLED", "true", "WAXPREP_TELEMETRY_ENDPOINT", "https://collector.example:4318")
	f.Add("WAXPREP_TELEMETRY_ENDPOINT", "https://aladdin:opensesame@collector.example:4318/v1", "WAXPREP_TELEMETRY_SAMPLE", "0.5")
	f.Add("WAXPREP_TELEMETRY_EXPORT_INTERVAL", "30s", "WAXPREP_TELEMETRY_EXPORT_TIMEOUT", "10s")
	f.Add("WAXPREP_TELEMETRY_QUEUE", "2048", "WAXPREP_TELEMETRY_BATCH", "512")
	f.Add("WAXPREP_HEALTH_ADDRESS", "127.0.0.1:19190", "WAXPREP_STARTUP_TIMEOUT", "30s")
	f.Add("WAXPREP_DRAIN_TIMEOUT", "15s", "WAXPREP_STOP_TIMEOUT", "20s")
	f.Add("WAXPREP_BACKGROUND_ENABLED", "true", "WAXPREP_BACKGROUND_QUEUES", "default, maintenance")
	f.Add("WAXPREP_BACKGROUND_HEARTBEAT", "10s", "WAXPREP_BACKGROUND_LEASE", "30s")
	f.Add("WAXPREP_BACKGROUND_SLOTS", "4", "WAXPREP_BACKGROUND_SNOOZE_LIMIT", "10")
	f.Add("WAXPREP_SCHEDULER_MIN_GAP", "15m", "WAXPREP_SCHEDULER_HORIZON", "8760h")
	f.Add("WAXPREP_SCHEDULER_PREVIEW_COUNT", "3", "WAXPREP_PROVENANCE_ACCESS_FILE", ".wax/provenance-access.json")
	f.Add("WAXPREP_TELEMETRY_ENDPOIN", "https://collector.example", "WAXPREP_", "")
	f.Add("PATH", "/usr/bin", "HOME", "/home/operator")
	f.Add("WAXPREP_ENV", "staging", "WAXPREP_TELEMETRY_SAMPLE", "nan")
	f.Add("WAXPREP_LOG_LEVEL", "verbose", "WAXPREP_TELEMETRY_QUEUE", "many")
	f.Fuzz(func(t *testing.T, key1, value1, key2, value2 string) {
		src := Map{key1: value1, key2: value2}
		// The environment key has no default: fuzz cases that do not exercise
		// it themselves run under the development baseline, so the invariants
		// below still reach the parsing logic instead of stopping at the
		// missing-environment fault every time.
		if key1 != envNameEnv && key2 != envNameEnv {
			src[envNameEnv] = string(EnvironmentDevelopment)
		}
		cfg, err := Load(context.Background(), src)
		if err != nil {
			if cfg != nil {
				t.Fatalf("Load returned a config alongside the error %v", err)
			}
			var faultErr *faults.Fault
			if !errors.As(err, &faultErr) {
				t.Fatalf("Load returned a non-fault error: %v", err)
			}
			return
		}
		if cfg == nil {
			t.Fatal("Load returned a nil config with a nil error")
		}
		again, errAgain := Load(context.Background(), src)
		if errAgain != nil {
			t.Fatalf("a source that loaded once failed to load twice: %v", errAgain)
		}
		if cfg.Summary() != again.Summary() {
			t.Fatalf("the same source produced different summaries: %q vs %q", cfg.Summary(), again.Summary())
		}
	})
}
