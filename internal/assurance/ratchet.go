package assurance

import (
	"context"
	"fmt"
	"sort"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

// Ratchet rule identifiers.
const (
	RuleRatchetCoverageDown   = "RATCHET-COVERAGE-DOWN"
	RuleRatchetMutationDown   = "RATCHET-MUTATION-DOWN"
	RuleRatchetCheckRemoved   = "RATCHET-CHECK-REMOVED"
	RuleRatchetPathRemoved    = "RATCHET-PATH-REMOVED"
	RuleRatchetExceptionUp    = "RATCHET-EXCEPTION-UP"
	RuleRatchetClassRemoved   = "RATCHET-CLASS-REMOVED"
	RuleRatchetExceptionsGrew = "RATCHET-EXCEPTIONS-GREW"
)

// CheckRatchet compares the current configuration against the base (main
// branch) configuration. Quality floors may only rise, required checks and
// protected paths may only be added, the exception ledger may only shrink,
// and package classifications may only be added. A lowering anywhere is a
// finding, so quality cannot silently deteriorate through a pull request.
func CheckRatchet(ctx context.Context, current, base *Config) gate.CheckResult {
	res := gate.CheckResult{Name: "ratchet", Status: gate.StatusPass}
	if current == nil {
		return errorResult("ratchet", fmt.Errorf("current configuration is required"))
	}
	if base == nil {
		// Without a base there is nothing to compare; the caller decides
		// whether that is acceptable. CI always supplies the base.
		res.Detail = "no base configuration supplied; ratchet skipped"
		return res
	}
	if err := ctx.Err(); err != nil {
		return errorResult("ratchet", err)
	}
	for dir, floor := range base.Coverage {
		if now, ok := current.Coverage[dir]; ok && now < floor {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleRatchetCoverageDown,
				Severity: gate.SeverityHigh,
				Package:  dir,
				Message:  fmt.Sprintf("coverage floor for %s dropped from %.1f%% to %.1f%%; floors may only rise", dir, floor, now),
			})
		}
	}
	for dir, floor := range base.Mutation {
		if now, ok := current.Mutation[dir]; ok && now < floor {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleRatchetMutationDown,
				Severity: gate.SeverityHigh,
				Package:  dir,
				Message:  fmt.Sprintf("mutation floor for %s dropped from %.1f%% to %.1f%%; floors may only rise", dir, floor, now),
			})
		}
	}
	baseChecks := make(map[string]bool, len(base.RequiredChecks))
	for _, name := range base.RequiredChecks {
		baseChecks[name] = true
	}
	var removedChecks []string
	for _, name := range base.RequiredChecks {
		if !contains(current.RequiredChecks, name) {
			removedChecks = append(removedChecks, name)
		}
	}
	sort.Strings(removedChecks)
	for _, name := range removedChecks {
		res.Status = gate.StatusFail
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     RuleRatchetCheckRemoved,
			Severity: gate.SeverityHigh,
			Message:  fmt.Sprintf("required check %q was removed; checks may only be added", name),
		})
	}
	basePaths := make(map[string]bool, len(base.ProtectedPaths))
	for _, p := range base.ProtectedPaths {
		basePaths[p.Path] = true
	}
	for _, p := range base.ProtectedPaths {
		if !current.Protects(p.Path) {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleRatchetPathRemoved,
				Severity: gate.SeverityHigh,
				Message:  fmt.Sprintf("protected path %q is no longer protected", p.Path),
			})
		}
	}
	for dir := range base.Packages {
		if _, ok := current.Packages[dir]; !ok {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleRatchetClassRemoved,
				Severity: gate.SeverityMedium,
				Package:  dir,
				Message:  "classified package was removed from the configuration; removal must be explicit and reviewed",
			})
		}
	}
	if len(current.Exceptions) > len(base.Exceptions) {
		res.Status = gate.StatusFail
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     RuleRatchetExceptionsGrew,
			Severity: gate.SeverityHigh,
			Message: fmt.Sprintf("exception ledger grew from %d to %d entries; exceptions may only shrink or be renewed",
				len(base.Exceptions), len(current.Exceptions)),
		})
	}
	if current.MaxExceptions > base.MaxExceptions {
		res.Status = gate.StatusFail
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     RuleRatchetExceptionUp,
			Severity: gate.SeverityMedium,
			Message:  fmt.Sprintf("maxExceptions rose from %d to %d; the cap may only shrink", base.MaxExceptions, current.MaxExceptions),
		})
	}
	res.Detail = fmt.Sprintf("base checks %d, current checks %d, base exceptions %d, current exceptions %d",
		len(base.RequiredChecks), len(current.RequiredChecks), len(base.Exceptions), len(current.Exceptions))
	return res
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}
