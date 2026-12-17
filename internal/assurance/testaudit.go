package assurance

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

// testEvent is one record from `go test -json`.
type testEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

// TestAudit reads a `go test -json` stream and fails closed on silence,
// truncation, skips, missing tests and count drops.
func TestAudit(reader io.Reader, cfg Config, now time.Time) Report {
	report := Report{Gate: "test-audit"}
	type pkgState struct {
		terminal string
		ran      int
		failed   bool
	}
	packages := map[string]*pkgState{}
	skipped := []Finding{}
	testCount := 0
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	sawEvent := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev testEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			report.Findings = append(report.Findings, Finding{Rule: RuleTestAudit, Message: "invalid JSON in test stream"})
			continue
		}
		sawEvent = true
		if strings.Contains(ev.Output, "no tests to run") {
			report.Findings = append(report.Findings, Finding{Rule: RuleTestAudit, Message: "no tests to run in " + ev.Package})
		}
		if ev.Action == "build-fail" {
			report.Findings = append(report.Findings, Finding{Rule: RuleTestAudit, Message: "build failed in " + ev.Package})
		}
		if ev.Action == "fail" && ev.Test == "" {
			report.Findings = append(report.Findings, Finding{Rule: RuleTestAudit, Message: "package failed: " + ev.Package})
		}
		if ev.Action == "fail" && ev.Test != "" {
			report.Findings = append(report.Findings, Finding{Rule: RuleTestAudit, Path: ev.Package, Message: "test failed: " + ev.Test})
		}
		if ev.Package == "" {
			continue
		}
		state := packages[ev.Package]
		if state == nil {
			state = &pkgState{}
			packages[ev.Package] = state
		}
		if ev.Test == "" {
			switch ev.Action {
			case "pass", "fail", "skip":
				state.terminal = ev.Action
			}
		}
		switch ev.Action {
		case "run":
			if ev.Test != "" {
				testCount++
				state.ran++
			}
		case "skip":
			if ev.Test != "" {
				skipped = append(skipped, Finding{Rule: RuleTestSkip, Path: ev.Package, Message: "skipped test: " + ev.Test})
			}
		}
	}
	if err := scanner.Err(); err != nil {
		report.Findings = append(report.Findings, Finding{Rule: RuleTestAudit, Message: "test stream read error: " + err.Error()})
	}
	if !sawEvent {
		report.Findings = append(report.Findings, Finding{Rule: RuleTestAudit, Message: "test stream is empty"})
	}
	if len(packages) == 0 && sawEvent {
		report.Findings = append(report.Findings, Finding{Rule: RuleTestAudit, Message: "test stream contains no packages"})
	}
	for name, state := range packages {
		if state.terminal == "" {
			report.Findings = append(report.Findings, Finding{Rule: RuleTestAudit, Path: name, Message: "package stream ended without a terminal event"})
		}
	}
	for _, f := range skipped {
		if !HasException(cfg, Finding{Rule: RuleTestSkip, Path: f.Path}, now) {
			report.Findings = append(report.Findings, f)
		}
	}
	if testCount < cfg.Thresholds.TestMin {
		report.Findings = append(report.Findings, Finding{Rule: RuleTestCount, Message: fmt.Sprintf("tests ran %d, below baseline %d", testCount, cfg.Thresholds.TestMin)})
	}
	report.Checked = testCount
	return report
}
