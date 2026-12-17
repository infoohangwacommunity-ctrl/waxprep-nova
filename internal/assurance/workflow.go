package assurance

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Workflows audits GitHub workflow files for known gate-weakening patterns.
func Workflows(root string) Report {
	report := Report{Gate: "workflows"}
	dir := filepath.Join(root, ".github", "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Report{Gate: "workflows", Findings: []Finding{{Rule: RuleWorkflow, Path: ".github/workflows", Message: "workflow directory missing"}}}
	}
	sawCI := false
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		rel := ".github/workflows/" + name
		data, readErr := os.ReadFile(filepath.Join(dir, name))
		if readErr != nil {
			report.Findings = append(report.Findings, Finding{Rule: RuleWorkflow, Path: rel, Message: "read failed: " + readErr.Error()})
			continue
		}
		report.Checked++
		text := string(data)
		report.Findings = append(report.Findings, auditWorkflow(rel, text)...)
		if name == "ci.yml" {
			sawCI = true
			if !strings.Contains(text, "if: always()") {
				report.Findings = append(report.Findings, Finding{Rule: RuleWorkflow, Path: rel, Message: "pull request workflow has no aggregator gate with if: always()"})
			}
		}
	}
	if !sawCI {
		report.Findings = append(report.Findings, Finding{Rule: RuleWorkflow, Path: ".github/workflows", Message: "ci.yml is missing"})
	}
	return report
}

// auditWorkflow checks one workflow file's text.
func auditWorkflow(rel, text string) []Finding {
	var findings []Finding
	lines := strings.Split(text, "\n")
	pinnedAction := regexp.MustCompile(`uses:\s*[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+@[0-9a-f]{40}\b`)
	usesLine := regexp.MustCompile(`^\s*-?\s*uses:`)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(trimmed, "continue-on-error:") && !strings.Contains(trimmed, "continue-on-error: false") {
			findings = append(findings, Finding{Rule: RuleWorkflow, Path: rel, Line: i + 1, Message: "continue-on-error can hide a failure"})
		}
		if strings.Contains(trimmed, "|| true") || strings.Contains(trimmed, "set +e") {
			findings = append(findings, Finding{Rule: RuleWorkflow, Path: rel, Line: i + 1, Message: "command failure is swallowed"})
		}
		if strings.Contains(trimmed, "pull_request_target") {
			findings = append(findings, Finding{Rule: RuleWorkflow, Path: rel, Line: i + 1, Message: "pull_request_target is not allowed"})
		}
		if strings.Contains(trimmed, "linguist-generated") {
			findings = append(findings, Finding{Rule: RuleWorkflow, Path: rel, Line: i + 1, Message: "linguist-generated is not allowed"})
		}
		if usesLine.MatchString(trimmed) && strings.Contains(trimmed, "@") && !pinnedAction.MatchString(trimmed) && !strings.HasPrefix(trimmed, "uses: ./") {
			findings = append(findings, Finding{Rule: RuleWorkflow, Path: rel, Line: i + 1, Message: "action is not pinned to a full commit SHA"})
		}
	}
	if strings.Contains(text, "actions/checkout") && !strings.Contains(text, "persist-credentials: false") {
		findings = append(findings, Finding{Rule: RuleWorkflow, Path: rel, Message: "checkout must disable credential persistence"})
	}
	if !strings.Contains(text, "permissions:") || !strings.Contains(text, "contents: read") {
		findings = append(findings, Finding{Rule: RuleWorkflow, Path: rel, Message: "workflow must set top-level read-only permissions"})
	}
	if !strings.Contains(text, "timeout-minutes:") {
		findings = append(findings, Finding{Rule: RuleWorkflow, Path: rel, Message: "workflow needs job timeouts"})
	}
	if !strings.Contains(text, "concurrency:") {
		findings = append(findings, Finding{Rule: RuleWorkflow, Path: rel, Message: "workflow needs a concurrency group"})
	}
	return findings
}
