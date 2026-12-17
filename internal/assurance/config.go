package assurance

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// DefaultConfigPath is the repository-relative location of the gate config.
const DefaultConfigPath = ".wax/assurance.json"

// Config holds gate thresholds, package classifications and exceptions.
type Config struct {
	Module     string            `json:"module"`
	GoVersion  string            `json:"go_version"`
	Toolchain  string            `json:"toolchain"`
	Thresholds Thresholds        `json:"thresholds"`
	Coverage   CoverageConfig    `json:"coverage"`
	Packages   map[string]string `json:"packages"`
	Exceptions []Exception       `json:"exceptions"`
}

// Thresholds are ratcheted values that may only become stricter.
type Thresholds struct {
	TestMin       int `json:"test_min"`
	CoverageMin   int `json:"coverage_min"`
	MutationMin   int `json:"mutation_min"`
	ExceptionsMax int `json:"exceptions_max"`
}

// CoverageConfig sets per-package minimum statement coverage.
type CoverageConfig struct {
	PerPackage map[string]int `json:"per_package"`
}

// Exception is an owner-approved, expiring waiver for one finding.
type Exception struct {
	Rule    RuleID `json:"rule"`
	Path    string `json:"path"`
	Reason  string `json:"reason"`
	Owner   string `json:"owner"`
	Expires string `json:"expires"`
}

// LoadConfig reads the gate config from a repository root.
func LoadConfig(root string) (Config, error) {
	path := filepath.Join(root, DefaultConfigPath)
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	return ParseConfig(data)
}

// ParseConfig decodes gate config JSON.
func ParseConfig(data []byte) (Config, error) {
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config: %w", err)
	}
	if cfg.Module == "" {
		return Config{}, fmt.Errorf("config has no module")
	}
	if cfg.Packages == nil {
		cfg.Packages = map[string]string{}
	}
	return cfg, nil
}

// ValidateExceptions checks each exception has a reason, owner and a future
// expiry date.
func ValidateExceptions(cfg Config, now time.Time) []Finding {
	var findings []Finding
	for _, ex := range cfg.Exceptions {
		rule := RuleException
		path := ex.Path
		if ex.Reason == "" || ex.Owner == "" {
			findings = append(findings, Finding{Rule: rule, Path: path, Message: "exception needs a reason and an owner"})
			continue
		}
		expires, err := time.Parse("2006-01-02", ex.Expires)
		if err != nil {
			findings = append(findings, Finding{Rule: rule, Path: path, Message: "exception expiry must be YYYY-MM-DD"})
			continue
		}
		if !expires.After(now.UTC()) {
			findings = append(findings, Finding{Rule: rule, Path: path, Message: "exception expired on " + ex.Expires})
		}
	}
	if cfg.Thresholds.ExceptionsMax > 0 && len(cfg.Exceptions) > cfg.Thresholds.ExceptionsMax {
		findings = append(findings, Finding{Rule: RuleException, Message: fmt.Sprintf("exception count %d exceeds limit %d", len(cfg.Exceptions), cfg.Thresholds.ExceptionsMax)})
	}
	return findings
}

// HasException reports whether an unexpired exception covers a finding.
func HasException(cfg Config, f Finding, now time.Time) bool {
	for _, ex := range cfg.Exceptions {
		if ex.Rule != f.Rule || ex.Path != f.Path {
			continue
		}
		expires, err := time.Parse("2006-01-02", ex.Expires)
		if err == nil && expires.After(now.UTC()) {
			return true
		}
	}
	return false
}

// ApplyExceptions removes findings covered by valid, unexpired exceptions.
func ApplyExceptions(cfg Config, findings []Finding, now time.Time) []Finding {
	var kept []Finding
	for _, f := range findings {
		if HasException(cfg, f, now) {
			continue
		}
		kept = append(kept, f)
	}
	return kept
}
