package assurance

import (
	"fmt"
	"io"
	"os"
	"time"
)

// PrintReport writes a gate report to w and returns the number of findings.
func PrintReport(w io.Writer, report Report) int {
	for _, f := range report.Findings {
		_, _ = fmt.Fprintln(w, f.String())
	}
	if len(report.Findings) == 0 {
		_, _ = fmt.Fprintf(w, "%s: OK (%d checked)\n", report.Gate, report.Checked)
	} else {
		_, _ = fmt.Fprintf(w, "%s: FAIL (%d findings, %d checked)\n", report.Gate, len(report.Findings), report.Checked)
	}
	return len(report.Findings)
}

// RunSourceGates runs all gates that need only the repository source.
func RunSourceGates(root string, cfg Config, now time.Time, w io.Writer) int {
	total := 0
	total += PrintReport(w, Format(root))
	total += PrintReport(w, Hygiene(root, cfg))
	total += PrintReport(w, Architecture(root, cfg))
	total += PrintReport(w, Detector(root, cfg, now))
	total += PrintReport(w, Workflows(root))
	ex := Report{Gate: "exceptions"}
	ex.Findings = ValidateExceptions(cfg, now)
	total += PrintReport(w, ex)
	return total
}

// ConfigFromFile loads a config from an explicit path or the repo default.
func ConfigFromFile(root, path string) (Config, error) {
	if path == "" {
		return LoadConfig(root)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	return ParseConfig(data)
}
