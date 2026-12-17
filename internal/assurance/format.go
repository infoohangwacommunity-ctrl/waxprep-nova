package assurance

import (
	"bytes"
	"go/format"
	"os"
	"path/filepath"
	"strings"
)

// Format checks that every Go file is gofmt-clean. It formats in process so
// the decision does not depend on an external command's exit code.
func Format(root string) Report {
	report := Report{Gate: "format"}
	rels, err := goFiles(root, true)
	if err != nil {
		report.Findings = append(report.Findings, Finding{Rule: RuleFormat, Message: "walk failed: " + err.Error()})
		return report
	}
	for _, rel := range rels {
		if strings.Contains(rel, "/testdata/") || strings.HasPrefix(rel, "testdata/") {
			continue
		}
		report.Checked++
		src, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if readErr != nil {
			report.Findings = append(report.Findings, Finding{Rule: RuleFormat, Path: rel, Message: "read failed: " + readErr.Error()})
			continue
		}
		formatted, fmtErr := format.Source(src)
		if fmtErr != nil {
			report.Findings = append(report.Findings, Finding{Rule: RuleFormat, Path: rel, Message: "parse failed: " + fmtErr.Error()})
			continue
		}
		if !bytes.Equal(src, formatted) {
			report.Findings = append(report.Findings, Finding{Rule: RuleFormat, Path: rel, Message: "file is not gofmt-clean"})
		}
	}
	return report
}
