package assurance

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

// Mutation rule identifiers.
const (
	RuleMutationFloor     = "MUT-SCORE"
	RuleMutationNoMutants = "MUT-NOMUTANTS"
)

// Boolean identifier names, declared as named constants.
const (
	identTrue  = "true"
	identFalse = "false"
)

// MutationReport is the outcome for one mutated package.
type MutationReport struct {
	Package  string
	Total    int
	Killed   int
	Skipped  int
	Score    float64
	Survived []string
}

// MutationOptions control a mutation run.
type MutationOptions struct {
	// Root is the module root.
	Root string
	// MaxMutantsPerPackage caps how many mutants run per package; sites are
	// spread evenly across files so the cap does not bias one file.
	MaxMutantsPerPackage int
	// GoBinary is the go command; empty means "go".
	GoBinary string
	// TestTimeout bounds each mutant's test run.
	TestTimeout string
}

// mutationMarker is the file whose presence means a previous mutation run
// was interrupted and a mutant may still be on disk. The engine refuses to
// start in that state: measuring against a mutated tree produces inflated
// scores, and a second run must not stack mutants.
const mutationMarker = ".wax/.mutation-in-progress"

// CheckMutation runs built-in mutation testing over the packages configured
// in cfg.Mutation and enforces their score floors. Ordinary coverage proves
// statements executed; a mutation score proves the tests actually notice
// deliberate defects, which is what "the tests work" means.
//
// Mutants are applied in place and restored immediately; restoration is
// verified byte-for-byte, and a package whose file cannot be restored aborts
// the run with an error rather than leaving a mutated tree behind. A marker
// file guards against runs that were killed mid-mutant.
func CheckMutation(ctx context.Context, cfg *Config, opts MutationOptions) gate.CheckResult {
	res := gate.CheckResult{Name: "mutation", Status: gate.StatusPass}
	if cfg == nil || len(cfg.Mutation) == 0 {
		res.Detail = "no mutation floors configured; nothing to verify"
		return res
	}
	if opts.MaxMutantsPerPackage <= 0 {
		opts.MaxMutantsPerPackage = 50
	}
	if opts.TestTimeout == "" {
		opts.TestTimeout = "5m"
	}
	goBin := opts.GoBinary
	if goBin == "" {
		goBin = "go"
	}
	markerPath := filepath.Join(opts.Root, filepath.FromSlash(mutationMarker))
	if _, err := os.Stat(markerPath); err == nil {
		return errorResult("mutation", fmt.Errorf(
			"mutation marker %s exists: a previous run was interrupted and a mutant may still be on disk; restore the tree (git checkout) and remove the marker", mutationMarker))
	}
	if err := os.MkdirAll(filepath.Dir(markerPath), 0o755); err != nil {
		return errorResult("mutation", err)
	}
	if err := os.WriteFile(markerPath, []byte("mutation run in progress"), 0o644); err != nil {
		return errorResult("mutation", err)
	}
	defer os.Remove(markerPath)
	var reports []MutationReport
	for _, pkgDir := range sortedMapKeys(cfg.Mutation) {
		floor := cfg.Mutation[pkgDir]
		report, err := mutatePackage(ctx, pkgDir, floor, opts, goBin)
		if err != nil {
			return errorResult("mutation", err)
		}
		reports = append(reports, report)
		if report.Total == 0 {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleMutationNoMutants,
				Severity: gate.SeverityMedium,
				Package:  pkgDir,
				Message:  "no viable mutants generated; the package has no mutable decision sites or no tests",
			})
			continue
		}
		if report.Score < floor {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleMutationFloor,
				Severity: gate.SeverityHigh,
				Package:  pkgDir,
				Message: fmt.Sprintf("mutation score %.1f%% is below the floor %.1f%% (%d of %d mutants survived)",
					report.Score, floor, report.Total-report.Killed-report.Skipped, report.Total),
			})
		}
	}
	var detail []string
	for _, r := range reports {
		detail = append(detail, fmt.Sprintf("%s: %.1f%% (%d/%d killed, %d skipped)",
			r.Package, r.Score, r.Killed, r.Total, r.Skipped))
	}
	res.Detail = strings.Join(detail, "; ")
	return res
}

func sortedMapKeys(m map[string]float64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// mutationSite is one mutable decision point.
type mutationSite struct {
	file     string // absolute path
	offset   int
	end      int
	from     string
	to       string
	describe string
}

// collectSites finds mutation sites in a package's production files.
func collectSites(root, pkgDir string) ([]mutationSite, error) {
	absDir := filepath.Join(root, filepath.FromSlash(pkgDir))
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return nil, err
	}
	var sites []mutationSite
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		abs := filepath.Join(absDir, name)
		src, err := os.ReadFile(abs)
		if err != nil {
			return nil, err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, abs, src, 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BinaryExpr:
				from, to := mutationForOp(x.Op)
				if from == "" {
					return true
				}
				base := fset.Position(x.OpPos)
				sites = append(sites, mutationSite{
					file:     abs,
					offset:   base.Offset,
					end:      base.Offset + len(from),
					from:     from,
					to:       to,
					describe: fmt.Sprintf("%s:%d replace %s with %s", pkgDir+"/"+name, base.Line, from, to),
				})
			case *ast.Ident:
				if x.Name != identTrue && x.Name != identFalse {
					return true
				}
				if !isBooleanContext(file, x) {
					return true
				}
				base := fset.Position(x.Pos())
				to := identFalse
				if x.Name == identFalse {
					to = identTrue
				}
				sites = append(sites, mutationSite{
					file:     abs,
					offset:   base.Offset,
					end:      base.Offset + len(x.Name),
					from:     x.Name,
					to:       to,
					describe: fmt.Sprintf("%s:%d flip %s to %s", pkgDir+"/"+name, base.Line, x.Name, to),
				})
			}
			return true
		})
	}
	return sites, nil
}

// mutationForOp maps comparison and logical operators to their mutation.
func mutationForOp(op token.Token) (from, to string) {
	switch op {
	case token.LSS:
		return "<", "<="
	case token.LEQ:
		return "<=", "<"
	case token.GTR:
		return ">", ">="
	case token.GEQ:
		return ">=", ">"
	case token.EQL:
		return "==", "!="
	case token.NEQ:
		return "!=", "=="
	case token.LAND:
		return "&&", "||"
	case token.LOR:
		return "||", "&&"
	}
	return "", ""
}

// isBooleanContext reports whether the ident is used as a value rather than
// declared; flipping only makes sense for boolean literals in expressions.
func isBooleanContext(file *ast.File, id *ast.Ident) bool {
	return id.Obj == nil // a use, not a declaration
}

// mutatePackage mutates one package and returns its report.
func mutatePackage(ctx context.Context, pkgDir string, floor float64, opts MutationOptions, goBin string) (MutationReport, error) {
	report := MutationReport{Package: pkgDir}
	sites, err := collectSites(opts.Root, pkgDir)
	if err != nil {
		return report, err
	}
	if len(sites) == 0 {
		return report, nil
	}
	sites = capSites(sites, opts.MaxMutantsPerPackage)
	// Cache original file bytes per file for guaranteed restoration.
	originals := make(map[string][]byte)
	restore := func(path string) error {
		orig, ok := originals[path]
		if !ok {
			return fmt.Errorf("no original bytes for %s", path)
		}
		if err := os.WriteFile(path, orig, 0o644); err != nil {
			return err
		}
		current, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(current, orig) {
			return fmt.Errorf("restoration of %s could not be verified", path)
		}
		return nil
	}
	for _, site := range sites {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if _, cached := originals[site.file]; !cached {
			data, err := os.ReadFile(site.file)
			if err != nil {
				return report, err
			}
			originals[site.file] = data
		}
		src := originals[site.file]
		if site.end > len(src) || string(src[site.offset:site.end]) != site.from {
			// The file changed under us or the site is stale: skip safely.
			report.Skipped++
			continue
		}
		mutated := append(append([]byte{}, src[:site.offset]...), append([]byte(site.to), src[site.end:]...)...)
		if err := os.WriteFile(site.file, mutated, 0o644); err != nil {
			return report, err
		}
		killed, viable, err := runPackageTests(ctx, opts.Root, pkgDir, goBin, opts.TestTimeout)
		if rerr := restore(site.file); rerr != nil {
			return report, fmt.Errorf("mutation restore failed: %w", rerr)
		}
		if err != nil {
			return report, err
		}
		if !viable {
			// The mutant does not compile: excluded from the score.
			report.Skipped++
			continue
		}
		report.Total++
		if killed {
			report.Killed++
		} else {
			report.Survived = append(report.Survived, site.describe)
		}
	}
	if report.Total > 0 {
		report.Score = 100 * float64(report.Killed) / float64(report.Total)
	}
	return report, nil
}

// capSites evenly samples at most cap sites from the full list.
func capSites(sites []mutationSite, cap int) []mutationSite {
	if len(sites) <= cap {
		return sites
	}
	step := float64(len(sites)) / float64(cap)
	out := make([]mutationSite, 0, cap)
	for i := 0; i < cap; i++ {
		out = append(out, sites[int(float64(i)*step)])
	}
	return out
}

// runPackageTests runs the package tests and reports whether the mutant was
// killed (tests failed) and whether the mutant was viable (compiled).
func runPackageTests(ctx context.Context, root, pkgDir, goBin, timeout string) (killed, viable bool, err error) {
	runCtx, cancel := context.WithTimeout(ctx, parseDurationOrDefault(timeout))
	defer cancel()
	cmd := exec.CommandContext(runCtx, goBin, "test", "-count=1", "./"+pkgDir)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=")
	out, err := cmd.CombinedOutput()
	if runCtx.Err() != nil {
		return false, false, fmt.Errorf("mutant test run timed out for %s", pkgDir)
	}
	if strings.Contains(string(out), "[build failed]") {
		return false, false, nil
	}
	if err != nil {
		// Non-zero exit: at least one test failed, the mutant was killed.
		return true, true, nil
	}
	return false, true, nil
}

// parseDurationOrDefault parses a Go duration string, defaulting to 5m.
func parseDurationOrDefault(s string) time.Duration {
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d
	}
	return 5 * time.Minute
}
