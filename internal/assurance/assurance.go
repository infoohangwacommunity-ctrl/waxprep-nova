package assurance

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/hardcoding"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/migrations"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/testevidence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/composition"
)

// ModulePath is the module this repository builds.
const ModulePath = "github.com/infoohangwacommunity-ctrl/waxprep-nova"

// RuleHardcodingDegrade: the detector could not use full type information.
const RuleHardcodingDegrade = "HCD-DEGRADE"

// RunOptions configure a full local run of the source gates.
type RunOptions struct {
	// Root is the module root directory.
	Root string
	// ConfigPath is .wax/assurance.json relative to Root.
	ConfigPath string
	// GoBinary is the go command; empty means "go".
	GoBinary string
}

// LoadConfigOrDefault loads the configuration from the standard location.
func LoadConfigOrDefault(ctx context.Context, root string) (*Config, error) {
	return LoadConfigFile(ctx, filepath.Join(root, ".wax", "assurance.json"))
}

// CheckHardcoding runs the universal hardcoding detector over every
// discovered package and applies the governed exception ledger.
func CheckHardcoding(ctx context.Context, root string, cfg *Config) gate.CheckResult {
	res := gate.CheckResult{Name: "hardcoding", Status: gate.StatusPass}
	if cfg == nil {
		return errorResult("hardcoding", fmt.Errorf("configuration is required"))
	}
	dirs, err := hardcoding.DiscoverPackages(root)
	if err != nil {
		return errorResult("hardcoding", err)
	}
	if len(dirs) == 0 {
		return errorResult("hardcoding", fmt.Errorf("no packages discovered"))
	}
	out, err := hardcoding.Analyze(ctx, hardcoding.Options{
		ModulePath: ModulePath,
		Root:       root,
		Dirs:       dirs,
	})
	if err != nil {
		return errorResult("hardcoding", err)
	}
	kept := 0
	for _, f := range out.Findings {
		if cfg.ExceptionFor(f.Rule, f.File) != nil {
			continue
		}
		kept++
		res.Findings = append(res.Findings, f)
	}
	for _, d := range out.Degradations {
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     RuleHardcodingDegrade,
			Severity: gate.SeverityMedium,
			Message:  d,
		})
	}
	if kept > 0 {
		res.Status = gate.StatusFail
	}
	res.Detail = fmt.Sprintf("checked %d packages, %d findings", out.PackagesChecked, kept)
	return res
}

// RunSourceGates runs every source-analysis gate and returns their results
// in a deterministic order. Test evidence, coverage, mutation and the
// aggregate gate run separately because CI maps them to independent jobs.
func RunSourceGates(ctx context.Context, opts RunOptions) ([]gate.CheckResult, error) {
	cfg, err := LoadConfigOrDefault(ctx, opts.Root)
	if err != nil {
		return nil, err
	}
	results := []gate.CheckResult{
		CheckFormat(ctx, opts.Root),
		CheckHygiene(ctx, opts.Root, cfg),
		CheckArchitecture(ctx, opts.Root, ModulePath, cfg),
		CheckHardcoding(ctx, opts.Root, cfg),
		CheckAssets(ctx, opts.Root, cfg),
		CheckMigrations(ctx, opts.Root, cfg),
		CheckBuild(ctx, opts.Root, opts.GoBinary),
	}
	// The workflow audit only applies when workflows exist.
	if _, err := os.Stat(filepath.Join(opts.Root, ".github", "workflows")); err == nil {
		results = append(results, CheckWorkflow(ctx, opts.Root))
	}
	return results, nil
}

// CheckMigrations runs the Stage 06 migration and table-ownership gate:
// the checked-in registry is compared against the composition root's own
// approved migration list — the one list the application pool and the
// migration release step both consume — and every named SQL constant in
// the repository is checked against the ownership contract.
func CheckMigrations(ctx context.Context, root string, cfg *Config) gate.CheckResult {
	if cfg == nil {
		return migrations.Check(ctx, migrations.Options{Root: root})
	}
	return migrations.Check(ctx, migrations.Options{
		Root:           root,
		List:           composition.Migrations(),
		TableOwnership: cfg.TableOwnershipMap(),
		StudentTables:  cfg.StudentTablesMap(),
	})
}

// RunAllGates runs everything CI runs except mutation (nightly only): the
// source gates, the audited test run and the coverage floors. This is what
// `waxcheck all` executes locally.
func RunAllGates(ctx context.Context, opts RunOptions) ([]gate.CheckResult, error) {
	results, err := RunSourceGates(ctx, opts)
	if err != nil {
		return nil, err
	}
	cfg, err := LoadConfigOrDefault(ctx, opts.Root)
	if err != nil {
		return nil, err
	}
	// Audited test execution.
	report, err := testevidence.Run(ctx, opts.Root, testevidence.Options{}, "-count=1")
	if err != nil {
		return nil, fmt.Errorf("test-evidence: %w", err)
	}
	results = append(results, report.CheckResult("test-evidence"))
	// Coverage with a fresh profile.
	profilePath := filepath.Join(os.TempDir(), fmt.Sprintf("waxcheck-cover-%d.out", os.Getpid()))
	defer os.Remove(profilePath)
	cmd := exec.CommandContext(ctx, goBinaryOrDefault(opts.GoBinary), "test", "./...", "-count=1", "-coverprofile="+profilePath)
	cmd.Dir = opts.Root
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	if out, err := cmd.CombinedOutput(); err != nil {
		results = append(results, gate.CheckResult{
			Name:   "coverage",
			Status: gate.StatusError,
			Detail: string(out),
			Findings: []gate.Finding{{
				Rule:     RuleCoverageParse,
				Severity: gate.SeverityHigh,
				Message:  fmt.Sprintf("coverage run failed: %v", err),
			}},
		})
		return results, nil
	}
	results = append(results, CheckCoverage(ctx, cfg, profilePath))
	// Supply-chain: dependency approvals and the SPDX bill of materials.
	sbom, err := RunSBOM(ctx, opts.Root, cfg)
	if err != nil {
		return nil, fmt.Errorf("supply-chain: %w", err)
	}
	results = append(results, sbom.Check)
	return results, nil
}

func goBinaryOrDefault(goBinary string) string {
	if goBinary == "" {
		return "go"
	}
	return goBinary
}

// Evaluate aggregates check results with the configuration's gate contract.
func Evaluate(ctx context.Context, cfg *Config, results []gate.CheckResult) (gate.Decision, error) {
	return gate.Evaluate(ctx, cfg.GateContract(), results)
}

// FormatResults renders check results for humans, one block per check.
func FormatResults(results []gate.CheckResult) string {
	var b strings.Builder
	for _, r := range results {
		status := string(r.Status)
		if r.Status == "" {
			status = "no status"
		}
		fmt.Fprintf(&b, "== %s: %s\n", r.Name, status)
		if r.Detail != "" {
			fmt.Fprintf(&b, "   %s\n", r.Detail)
		}
		for _, f := range r.Findings {
			location := f.File
			if location == "" && f.Package != "" {
				location = f.Package
			}
			if f.Line > 0 {
				location = fmt.Sprintf("%s:%d", location, f.Line)
			}
			if location != "" {
				fmt.Fprintf(&b, "   [%s] %s (%s) %s\n", f.Rule, location, f.Severity, f.Message)
			} else {
				fmt.Fprintf(&b, "   [%s] (%s) %s\n", f.Rule, f.Severity, f.Message)
			}
		}
	}
	return b.String()
}
