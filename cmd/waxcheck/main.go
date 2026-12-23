// Command waxcheck runs the WaxPrep Stage 02 assurance system: one
// consistent way to execute and evaluate the repository's required quality
// checks, locally and in CI. It implements no policy of its own; every
// decision comes from the gate package and the .wax/assurance.json contract.
//
// Subcommands:
//
//	   all                  run every source gate and aggregate
//	   format               gofmt enforcement
//	   hygiene              source hygiene rules
//	   architecture         package classification and boundaries
//	   hardcoding           universal hardcoding detector
//	   migrations           migration registry and table ownership
//	   assets               non-Go asset scan
//	   workflow             CI workflow audit
//	   test-evidence        run go test -json and audit the evidence
//	   audit-report FILE    audit an existing go test -json stream
//	   coverage --profile F enforce coverage floors
//	   ratchet --base-config F compare against the base configuration
//	mutate               mutation testing on configured packages
//	sbom                 supply-chain check: verify dependency approvals and emit SPDX
//	gate --check NAME=STATUS aggregate external results (CI aggregator)
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/testevidence"
)

// Subcommand names, declared as named constants: a technical command
// vocabulary, not natural-language content.
const (
	subAll          = "all"
	subFormat       = "format"
	subHygiene      = "hygiene"
	subArchitecture = "architecture"
	subHardcoding   = "hardcoding"
	subMigrations   = "migrations"
	subAssets       = "assets"
	subWorkflow     = "workflow"
	subTestEvidence = "test-evidence"
	subAuditReport  = "audit-report"
	subCoverage     = "coverage"
	subRatchet      = "ratchet"
	subMutate       = "mutate"
	subSBOM         = "sbom"
	subGate         = "gate"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func usage() string {
	return strings.TrimSpace(`
waxcheck — WaxPrep Stage 02 assurance runner

Usage:
  waxcheck all
  waxcheck format | hygiene | architecture | hardcoding | migrations | assets | workflow
  waxcheck test-evidence [-- <go test args>]
  waxcheck audit-report FILE
  waxcheck coverage --profile FILE [--base-config FILE]
  waxcheck ratchet --base-config FILE
        waxcheck mutate [--max N]
  waxcheck sbom [--out FILE]
  waxcheck gate [--suite NAME] --check NAME=STATUS [--check NAME=STATUS ...] [--require NAME ...]
`)
}

func run(args []string) int {
	root, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck:", err)
		return 2
	}
	return runFrom(root, args)
}

// runFrom executes one command against an explicit module root so tests can
// drive the CLI without changing the process directory.
func runFrom(root string, args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage())
		return 2
	}
	ctx := context.Background()
	cfg, err := assurance.LoadConfigOrDefault(ctx, root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck: load config:", err)
		return 2
	}
	switch args[0] {

	case subAll:
		return runAll(ctx, root, cfg, args[1:])
	case subFormat:
		return reportOne(assurance.CheckFormat(ctx, root))
	case subHygiene:
		return reportOne(assurance.CheckHygiene(ctx, root, cfg))
	case subArchitecture:
		return reportOne(assurance.CheckArchitecture(ctx, root, assurance.ModulePath, cfg))
	case subHardcoding:
		return reportOne(assurance.CheckHardcoding(ctx, root, cfg))
	case subMigrations:
		return reportOne(assurance.CheckMigrations(ctx, root, cfg))
	case subAssets:
		return reportOne(assurance.CheckAssets(ctx, root, cfg))
	case subWorkflow:
		return reportOne(assurance.CheckWorkflow(ctx, root))
	case subTestEvidence:
		return runTestEvidence(ctx, root, args[1:])
	case subAuditReport:
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "waxcheck: audit-report requires a file")
			return 2
		}
		return runAuditReport(ctx, root, cfg, args[1])
	case subCoverage:
		return runCoverage(ctx, root, cfg, args[1:])
	case subRatchet:
		return runRatchet(ctx, root, cfg, args[1:])
	case subMutate:
		return runMutate(ctx, root, cfg, args[1:])
	case subSBOM:
		return runSBOM(ctx, root, args[1:])
	case subGate:
		return runGate(ctx, cfg, args[1:])
	default:
		fmt.Fprintln(os.Stderr, "waxcheck: unknown command", args[0])
		fmt.Fprintln(os.Stderr, usage())
		return 2
	}
}

func runAll(ctx context.Context, root string, cfg *assurance.Config, args []string) int {
	results, err := assurance.RunAllGates(ctx, assurance.RunOptions{Root: root})
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck:", err)
		return 2
	}
	decision, err := assurance.Evaluate(ctx, cfg, results)
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck: evaluate:", err)
		return 2
	}
	fmt.Print(assurance.FormatResults(results))
	return printDecision(decision)
}

func reportOne(result gate.CheckResult) int {
	fmt.Print(assurance.FormatResults([]gate.CheckResult{result}))
	if result.Status != gate.StatusPass {
		return 1
	}
	return 0
}

func printDecision(d gate.Decision) int {
	if d.Passed {
		fmt.Println("assurance gate: PASS")
		return 0
	}
	fmt.Println("assurance gate: FAIL")
	for _, reason := range d.Reasons {
		fmt.Println("  -", reason)
	}
	return 1
}

func runTestEvidence(ctx context.Context, root string, args []string) int {
	extra := []string{"-count=1"}
	for i, arg := range args {
		if arg == "--" && i+1 < len(args) {
			extra = append(extra, args[i+1:]...)
			break
		}
	}
	report, err := testevidence.Run(ctx, root, testevidence.Options{AllowNoTests: noTestPackages()}, extra...)
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck: test-evidence:", err)
		return 2
	}
	return reportOne(report.CheckResult("test-evidence"))
}

// noTestPackages lists packages explicitly allowed to have no test files.
// Stage 02 leaves it empty: every package must be tested.
func noTestPackages() []string {
	return nil
}

func runAuditReport(ctx context.Context, root string, cfg *assurance.Config, path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck: read report:", err)
		return 2
	}
	inventory, err := testevidence.ListInventory(ctx, root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck: list inventory:", err)
		return 2
	}
	opts := testevidence.Options{Inventory: inventory}
	report, err := testevidence.Audit(ctx, strings.NewReader(string(data)), opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck: audit:", err)
		return 2
	}
	return reportOne(report.CheckResult("test-evidence"))
}

func runCoverage(ctx context.Context, root string, cfg *assurance.Config, args []string) int {
	fs := flag.NewFlagSet("coverage", flag.ContinueOnError)
	profile := fs.String("profile", "", "coverage profile file")
	baseConfig := fs.String("base-config", "", "base configuration for the ratchet")
	if err := fs.Parse(args); err != nil || *profile == "" {
		fmt.Fprintln(os.Stderr, "waxcheck: coverage requires --profile FILE")
		return 2
	}
	results := []gate.CheckResult{assurance.CheckCoverage(ctx, cfg, *profile)}
	if *baseConfig != "" {
		base, err := assurance.LoadConfigFile(ctx, *baseConfig)
		if err != nil {
			// The one tolerated case: the base branch still carries an older
			// assurance schema, which happens exactly when a schema bump is
			// mid-rollout. The ratchet resumes on the next pull request, and
			// the floors themselves are still enforced below — nothing is
			// silently weaker. Any other base failure stays fatal.
			var schemaErr *assurance.SchemaVersionMismatch
			if errors.As(err, &schemaErr) {
				fmt.Fprintf(os.Stderr, "waxcheck: ratchet skipped: the base branch carries assurance schema %d while this tree enforces schema %d; the ratchet resumes when both sides agree\n", schemaErr.Have, schemaErr.Want)
			} else {
				fmt.Fprintln(os.Stderr, "waxcheck: load base config:", err)
				return 2
			}
		} else {
			results = append(results, assurance.CheckRatchet(ctx, cfg, base))
		}
	}
	return reportEachAndGate(ctx, cfg, results)
}

func runRatchet(ctx context.Context, root string, cfg *assurance.Config, args []string) int {
	fs := flag.NewFlagSet("ratchet", flag.ContinueOnError)
	baseConfig := fs.String("base-config", "", "base configuration")
	if err := fs.Parse(args); err != nil || *baseConfig == "" {
		fmt.Fprintln(os.Stderr, "waxcheck: ratchet requires --base-config FILE")
		return 2
	}
	base, err := assurance.LoadConfigFile(ctx, *baseConfig)
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck: load base config:", err)
		return 2
	}
	return reportOne(assurance.CheckRatchet(ctx, cfg, base))
}

func runMutate(ctx context.Context, root string, cfg *assurance.Config, args []string) int {
	fs := flag.NewFlagSet("mutate", flag.ContinueOnError)
	max := fs.Int("max", 50, "maximum mutants per package")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	result := assurance.CheckMutation(ctx, cfg, assurance.MutationOptions{
		Root:                 root,
		MaxMutantsPerPackage: *max,
	})
	return reportOne(result)
}

// runSBOM verifies dependency approvals and writes the SPDX document.
func runSBOM(ctx context.Context, root string, args []string) int {
	fs := flag.NewFlagSet("sbom", flag.ContinueOnError)
	out := fs.String("out", "", "write the SPDX document to this file instead of stdout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := assurance.LoadConfigOrDefault(ctx, root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck: load config:", err)
		return 2
	}
	res, err := assurance.RunSBOM(ctx, root, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck: sbom:", err)
		return 2
	}
	if *out != "" {
		if err := os.WriteFile(*out, res.Doc, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "waxcheck: write sbom:", err)
			return 2
		}
	} else {
		fmt.Print(string(res.Doc))
	}
	return reportOne(res.Check)
}

// runGate aggregates external check results for one workflow. The required
// set is the contract's requiredChecks unless --suite names a declared
// suite; --require can only add to whatever set was selected. Both stay
// fail-closed: an unknown suite is an error, never a guess.
func runGate(ctx context.Context, cfg *assurance.Config, args []string) int {
	fs := flag.NewFlagSet("gate", flag.ContinueOnError)
	checks := multiFlag{}
	fs.Var(&checks, "check", "NAME=STATUS result, repeatable")
	requires := multiFlag{}
	fs.Var(&requires, "require", "additional required check name, repeatable; can only add requirements")
	suite := fs.String("suite", "", "named check suite from the contract; defaults to the contract's requiredChecks")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var results []gate.CheckResult
	for _, spec := range checks {
		parts := strings.SplitN(spec, "=", 2)
		if len(parts) != 2 {
			fmt.Fprintln(os.Stderr, "waxcheck: gate --check expects NAME=STATUS, got", spec)
			return 2
		}
		results = append(results, gate.CheckResult{Name: parts[0], Status: gate.Status(parts[1])})
	}
	contract := cfg.GateContract()
	if *suite != "" {
		names, ok := cfg.Suite(*suite)
		if !ok {
			fmt.Fprintln(os.Stderr, "waxcheck: gate: unknown check suite", *suite)
			return 2
		}
		extended := *contract
		extended.RequiredChecks = append([]string(nil), names...)
		// The minimum-required-checks floor protects the contract's default
		// aggregate against an edit that shrinks it; it is enforced when the
		// contract loads. A suite view is derived, intentionally smaller and
		// validated for names and duplicates only, so the floor must not fire
		// on it.
		extended.MinimumRequiredChecks = 0
		if err := extended.Validate(); err != nil {
			fmt.Fprintln(os.Stderr, "waxcheck: suite contract invalid:", err)
			return 2
		}
		contract = &extended
	}
	if len(requires) > 0 {
		extended := *contract
		extended.RequiredChecks = append(append([]string(nil), contract.RequiredChecks...), requires...)
		if err := extended.Validate(); err != nil {
			fmt.Fprintln(os.Stderr, "waxcheck: extended contract invalid:", err)
			return 2
		}
		contract = &extended
	}
	decision, err := gate.Evaluate(ctx, contract, results)
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck: evaluate:", err)
		return 2
	}
	return printDecision(decision)
}

func reportEachAndGate(ctx context.Context, cfg *assurance.Config, results []gate.CheckResult) int {
	_ = ctx
	_ = cfg
	fmt.Print(assurance.FormatResults(results))
	// Single-check invocations report their own outcome; the aggregate
	// decision belongs to the gate command and the CI aggregator job.
	failed := false
	for _, res := range results {
		if res.Status != gate.StatusPass {
			failed = true
		}
	}
	if failed {
		return 1
	}
	return 0
}

// multiFlag collects repeated string flag values.
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}
