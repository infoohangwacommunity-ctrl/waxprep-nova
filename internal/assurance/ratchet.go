package assurance

import "fmt"

// Ratchet compares a base config to the current config. Thresholds may only
// rise and the exception count may only fall.
func Ratchet(base, current Config) Report {
	report := Report{Gate: "ratchet", Checked: 1}
	if current.Thresholds.TestMin < base.Thresholds.TestMin {
		report.Findings = append(report.Findings, Finding{Rule: RuleRatchet, Message: fmt.Sprintf("test_min decreased from %d to %d", base.Thresholds.TestMin, current.Thresholds.TestMin)})
	}
	if current.Thresholds.CoverageMin < base.Thresholds.CoverageMin {
		report.Findings = append(report.Findings, Finding{Rule: RuleRatchet, Message: fmt.Sprintf("coverage_min decreased from %d to %d", base.Thresholds.CoverageMin, current.Thresholds.CoverageMin)})
	}
	if current.Thresholds.MutationMin < base.Thresholds.MutationMin {
		report.Findings = append(report.Findings, Finding{Rule: RuleRatchet, Message: fmt.Sprintf("mutation_min decreased from %d to %d", base.Thresholds.MutationMin, current.Thresholds.MutationMin)})
	}
	if len(current.Exceptions) > len(base.Exceptions) {
		report.Findings = append(report.Findings, Finding{Rule: RuleRatchet, Message: fmt.Sprintf("exception count increased from %d to %d", len(base.Exceptions), len(current.Exceptions))})
	}
	for dir, baseMin := range base.Coverage.PerPackage {
		if curMin, ok := current.Coverage.PerPackage[dir]; !ok || curMin < baseMin {
			report.Findings = append(report.Findings, Finding{Rule: RuleRatchet, Path: dir, Message: "package coverage minimum was lowered or removed"})
		}
	}
	for dir, profile := range base.Packages {
		if curProfile, ok := current.Packages[dir]; !ok {
			report.Findings = append(report.Findings, Finding{Rule: RuleRatchet, Path: dir, Message: "package classification was removed"})
		} else if curProfile != profile && profile == "intelligence" {
			report.Findings = append(report.Findings, Finding{Rule: RuleRatchet, Path: dir, Message: "intelligence package classification changed"})
		}
	}
	return report
}
