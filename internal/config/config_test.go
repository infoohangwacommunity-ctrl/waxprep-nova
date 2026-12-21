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

func TestLoadEmptySourceAppliesDefaults(t *testing.T) {
	cfg, err := Load(context.Background(), Map{})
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
	summary := cfg.Summary()
	for _, want := range []string{
		"environment=development",
		"log_level=info",
		"telemetry=disabled",
		"health_address=127.0.0.1:19190",
		"startup_timeout=30s",
		"drain_timeout=15s",
		"stop_timeout=20s",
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
	}
	for _, row := range rows {
		cfg, err := Load(context.Background(), row.src)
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
		cfg, err := Load(context.Background(), Map{"WAXPREP_LOG_LEVEL": row.token})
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
	err := loadErr(Map{"WAXPREP_TELEMETRY_ENABLED": "true"})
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
	err = loadErr(Map{"WAXPREP_TELEMETRY_ENABLED": "true", "WAXPREP_TELEMETRY_ENDPOINT": ""})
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
	cfg, err := Load(context.Background(), Map{
		"WAXPREP_TELEMETRY_ENABLED":  "true",
		"WAXPREP_TELEMETRY_ENDPOINT": "https://collector.example:4318/v1/metrics",
	})
	if err != nil {
		t.Fatalf("Load with a full endpoint failed: %v", err)
	}
	if got := cfg.Telemetry().Endpoint; got != "https://collector.example:4318/v1/metrics" {
		t.Errorf("Telemetry().Endpoint = %q, want the supplied URL preserved", got)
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
	if code, ok := faults.CodeOf(err); !ok || code != "CFG-PROD-RESTRICTION" {
		t.Errorf("fault code = %v, want CFG-PROD-RESTRICTION", code)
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
		err := loadErr(src)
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
	cfg, err := Load(context.Background(), Map{
		"WAXPREP_TELEMETRY_ENDPOINT": "https://collector.example:4318",
		"WAXPREP_TELEMETRY_SAMPLE":   "0.25",
	})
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

func TestSummaryRedactsEndpoint(t *testing.T) {
	cfg, err := Load(context.Background(), Map{
		"WAXPREP_ENV":                "production",
		"WAXPREP_TELEMETRY_ENABLED":  "true",
		"WAXPREP_TELEMETRY_ENDPOINT": "https://aladdin:opensesame@collector.example:4318/v1/metrics",
	})
	if err != nil {
		t.Fatalf("Load with a userinfo endpoint failed: %v", err)
	}
	summary := cfg.Summary()
	if !strings.Contains(summary, "production") {
		t.Errorf("Summary() = %q, missing the environment", summary)
	}
	if !strings.Contains(summary, "https://collector.example:4318") {
		t.Errorf("Summary() = %q, missing the scheme and host", summary)
	}
	if !strings.Contains(summary, "telemetry=enabled endpoint=https://collector.example:4318") {
		t.Errorf("Summary() = %q, missing the telemetry line", summary)
	}
	for _, secret := range []string{"aladdin", "opensesame", "/v1/metrics"} {
		if strings.Contains(summary, secret) {
			t.Errorf("Summary() = %q, leaks %q", summary, secret)
		}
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
		"lifecycle=startup_timeout=5s drain_timeout=4s stop_timeout=3s"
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
	src := Map{
		"WAXPREP_LOG_LEVEL":       "debug",
		"WAXPREP_TELEMETRY_QUEUE": "1024",
		"WAXPREP_TELEMETRY_BATCH": "64",
	}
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
	if first.Summary() != second.Summary() {
		t.Errorf("same source produced different summaries: %q vs %q", first.Summary(), second.Summary())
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
	f.Add("WAXPREP_TELEMETRY_ENDPOIN", "https://collector.example", "WAXPREP_", "")
	f.Add("PATH", "/usr/bin", "HOME", "/home/operator")
	f.Add("WAXPREP_ENV", "staging", "WAXPREP_TELEMETRY_SAMPLE", "nan")
	f.Add("WAXPREP_LOG_LEVEL", "verbose", "WAXPREP_TELEMETRY_QUEUE", "many")
	f.Fuzz(func(t *testing.T, key1, value1, key2, value2 string) {
		src := Map{key1: value1, key2: value2}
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
