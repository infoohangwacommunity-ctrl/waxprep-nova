package assurance

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

// Coverage rule identifiers.
const (
	RuleCoverageFloor   = "COV-FLOOR"
	RuleCoverageMissing = "COV-MISSING"
	RuleCoverageNoFloor = "COV-NOFLOOR"
	RuleCoverageParse   = "COV-PARSE"
)

// Coverage profile modes, declared as named constants.
const (
	coverModeSet    = "set"
	coverModeCount  = "count"
	coverModeAtomic = "atomic"
)

// CheckCoverage enforces per-package statement-coverage floors from a go
// coverprofile. Fail-closed semantics: a configured package that is missing
// from the profile fails (missing evidence is not a pass), and every
// internal/ package must carry an explicit floor so a new package cannot
// appear without a conscious testing decision.
func CheckCoverage(ctx context.Context, cfg *Config, profilePath string) gate.CheckResult {
	res := gate.CheckResult{Name: "coverage", Status: gate.StatusPass}
	if cfg == nil {
		return errorResult("coverage", fmt.Errorf("configuration is required"))
	}
	data, err := os.ReadFile(profilePath)
	if err != nil {
		return errorResult("coverage", fmt.Errorf("read profile: %w", err))
	}
	totals, perr := parseCoverProfile(data)
	if perr != nil {
		res.Status = gate.StatusFail
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     RuleCoverageParse,
			Severity: gate.SeverityHigh,
			Message:  fmt.Sprintf("profile could not be parsed: %v", perr),
		})
		return res
	}
	// Every classified internal package must have an explicit floor.
	var floors []string
	for dir := range cfg.Packages {
		if !strings.HasPrefix(dir, "internal/") {
			continue
		}
		if _, ok := cfg.Coverage[dir]; !ok {
			if cfg.ExceptionFor(RuleCoverageNoFloor, dir) == nil {
				res.Status = gate.StatusFail
				res.Findings = append(res.Findings, gate.Finding{
					Rule:     RuleCoverageNoFloor,
					Severity: gate.SeverityMedium,
					Package:  dir,
					Message:  "internal package has no coverage floor in .wax/assurance.json; set one consciously",
				})
			}
		}
	}
	for dir := range cfg.Coverage {
		floors = append(floors, dir)
	}
	sort.Strings(floors)
	passed, failed := 0, 0
	for _, dir := range floors {
		floor := cfg.Coverage[dir]
		total, ok := totals[dir]
		if !ok || total.statements == 0 {
			res.Status = gate.StatusFail
			failed++
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleCoverageMissing,
				Severity: gate.SeverityHigh,
				Package:  dir,
				Message:  "package has a coverage floor but no evidence in the profile; missing evidence is not a pass",
			})
			continue
		}
		percent := 100 * float64(total.covered) / float64(total.statements)
		if percent+1e-9 < floor {
			res.Status = gate.StatusFail
			failed++
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleCoverageFloor,
				Severity: gate.SeverityHigh,
				Package:  dir,
				Message:  fmt.Sprintf("coverage %.1f%% is below the floor %.1f%%", percent, floor),
			})
			continue
		}
		passed++
	}
	res.Detail = fmt.Sprintf("packages with floors: %d passed, %d failed", passed, failed)
	return res
}

type coverTotals struct {
	statements int
	covered    int
}

// parseCoverProfile aggregates a set-mode coverprofile by package directory.
// Lines look like: github.com/mod/pkg/file.go:12.34,15.2 3 1
func parseCoverProfile(data []byte) (map[string]coverTotals, error) {
	totals := make(map[string]coverTotals)
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "mode:") {
			mode := strings.TrimSpace(strings.TrimPrefix(line, "mode:"))
			if mode != coverModeSet && mode != coverModeCount && mode != coverModeAtomic {
				return nil, fmt.Errorf("unsupported coverage mode %q", mode)
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return nil, fmt.Errorf("line %d: expected 3 fields, got %d", lineNo, len(fields))
		}
		stmts, err := strconv.Atoi(fields[1])
		if err != nil {
			return nil, fmt.Errorf("line %d: statement count: %v", lineNo, err)
		}
		count, err := strconv.Atoi(fields[2])
		if err != nil {
			return nil, fmt.Errorf("line %d: count: %v", lineNo, err)
		}
		dir := packageDirOfProfilePath(fields[0])
		if dir == "" {
			continue
		}
		t := totals[dir]
		t.statements += stmts
		if count > 0 {
			t.covered += stmts
		}
		totals[dir] = t
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(totals) == 0 {
		return nil, fmt.Errorf("profile contains no coverage lines")
	}
	return totals, nil
}

// packageDirOfProfilePath converts a coverprofile file path such as
// "github.com/mod/internal/pkg/file.go" into the module-relative package
// directory "internal/pkg".
func packageDirOfProfilePath(p string) string {
	const modulePrefix = "github.com/infoohangwacommunity-ctrl/waxprep-nova/"
	if !strings.HasPrefix(p, modulePrefix) {
		return ""
	}
	rel := strings.TrimPrefix(p, modulePrefix)
	dir := filepath.ToSlash(filepath.Dir(rel))
	if dir == "." {
		return ""
	}
	return dir
}
