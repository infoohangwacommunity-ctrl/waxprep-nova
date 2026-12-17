package assurance

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Coverage parses a Go coverage profile and enforces per-package minimums.
func Coverage(reader io.Reader, cfg Config) Report {
	report := Report{Gate: "coverage"}
	type totals struct {
		total   int
		covered int
	}
	perPkg := map[string]*totals{}
	scanner := bufio.NewScanner(reader)
	sawLine := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "mode:") {
			continue
		}
		sawLine = true
		fields := strings.Fields(line)
		if len(fields) != 3 {
			report.Findings = append(report.Findings, Finding{Rule: RuleCoverage, Message: "malformed coverage line"})
			continue
		}
		file := fields[0]
		if i := strings.Index(file, ":"); i >= 0 {
			file = file[:i]
		}
		if cfg.Module != "" {
			file = strings.TrimPrefix(file, cfg.Module+"/")
		}
		if strings.HasPrefix(file, "github.com/") {
			if i := strings.Index(file, "/internal/"); i >= 0 {
				file = file[i+1:]
			} else if i := strings.Index(file, "/cmd/"); i >= 0 {
				file = file[i+1:]
			}
		}
		statements, err1 := strconv.Atoi(fields[1])
		count, err2 := strconv.Atoi(fields[2])
		if err1 != nil || err2 != nil {
			report.Findings = append(report.Findings, Finding{Rule: RuleCoverage, Path: file, Message: "malformed coverage counts"})
			continue
		}
		dir := dirOf(file)
		t := perPkg[dir]
		if t == nil {
			t = &totals{}
			perPkg[dir] = t
		}
		t.total += statements
		if count > 0 {
			t.covered += statements
		}
	}
	if err := scanner.Err(); err != nil {
		report.Findings = append(report.Findings, Finding{Rule: RuleCoverage, Message: "coverage read error: " + err.Error()})
	}
	if !sawLine {
		report.Findings = append(report.Findings, Finding{Rule: RuleCoverage, Message: "coverage profile is empty"})
		return report
	}
	report.Checked = len(perPkg)
	for dir, min := range cfg.Coverage.PerPackage {
		if min <= 0 {
			continue
		}
		t := perPkg[dir]
		if t == nil || t.total == 0 {
			if dir == "internal/contracts" || dir == "internal/assurance/behavior" {
				report.Findings = append(report.Findings, Finding{Rule: RuleCoverage, Path: dir, Message: "no coverage data for package"})
			}
			continue
		}
		pct := t.covered * 100 / t.total
		if pct < min {
			report.Findings = append(report.Findings, Finding{Rule: RuleCoverage, Path: dir, Message: fmt.Sprintf("coverage %d%% is below minimum %d%%", pct, min)})
		}
	}
	return report
}
