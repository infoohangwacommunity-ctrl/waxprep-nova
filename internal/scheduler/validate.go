package scheduler

import (
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/recurrence"
)

// proposal is a validated schedule revision proposal: everything Preview
// answers with and Create and ChangeRules store, computed once by the checks
// the three operations share.
type proposal struct {
	// preview holds the first upcoming run times, ascending, bounded by the
	// preview count.
	preview []time.Time
	// nextDue is the first occurrence strictly after now, the instant the
	// schedule waits for.
	nextDue time.Time
	// window is the resolved usefulness window the revision carries.
	window time.Duration
	// missed and overlap are the resolved run policies; zero request values
	// selected the documented defaults.
	missed  MissedPolicy
	overlap OverlapPolicy
}

// grammarLimits maps the service's settings onto the grammar's own bounds:
// the rule cap and the horizon travel together, so the validation and every
// later derivation agree on what bounded means.
func (s *Service) grammarLimits() recurrence.Limits {
	return recurrence.Limits{
		MaxRules: s.settings.MaxRulesPerRevision,
		Horizon:  s.settings.Horizon,
	}
}

// validateProposal runs every check a proposed revision must pass: the
// instruction must exist — a missing instruction is a model defect, not a
// schedule — the rule count must sit inside the service's cap, the grammar
// itself must validate (zone and structure, with the grammar's own faults
// propagating unchanged), at least one future occurrence must exist, and no
// two preview times may fall within the minimum gap. It answers with the
// preview times, the next due derivation and the resolved run policies; it
// writes nothing, which is exactly why Preview can share it.
func (s *Service) validateProposal(rules recurrence.RuleSet,
	instruction provenance.ModelInterpretation, policies RevisionPolicies) (proposal, error) {
	if instruction.Bytes() == 0 {
		return proposal{}, faults.New(faults.CategoryValidation, codeInstructionEmpty, detailInstructionEmpty)
	}
	if len(rules.Rules) > s.settings.MaxRulesPerRevision {
		// The service's own cap is checked before the grammar's, so the
		// answer names the scheduler's limit, not the grammar's.
		return proposal{}, faults.New(faults.CategoryValidation, codeLimitRules, detailLimitRules)
	}
	limits := s.grammarLimits()
	if err := rules.Validate(limits); err != nil {
		return proposal{}, err
	}
	now := s.now()
	preview, err := rules.Preview(now, s.settings.PreviewCount, limits)
	if err != nil {
		return proposal{}, err
	}
	if len(preview) == 0 {
		return proposal{}, faults.New(faults.CategoryValidation, codeNoFutureRuns, detailNoFutureRuns)
	}
	if err := checkMinGap(preview, s.settings.MinGap); err != nil {
		return proposal{}, err
	}
	nextDue, ok, err := rules.NextAfter(now, limits)
	if err != nil {
		return proposal{}, err
	}
	if !ok {
		return proposal{}, faults.New(faults.CategoryValidation, codeNoFutureRuns, detailNoFutureRuns)
	}
	return proposal{
		preview: preview,
		nextDue: nextDue,
		window:  effectiveWindow(policies.UsefulnessWindow, s.settings.UsefulnessWindowDefault),
		missed:  defaultMissed(policies.Missed),
		overlap: defaultOverlap(policies.Overlap),
	}, nil
}

// checkMinGap proves no two consecutive preview times fall within the minimum
// firing gap: the preview is the union of every rule's upcoming occurrences in
// ascending order, so a violation inside it is a schedule that would fire
// twice within the configured minimum.
func checkMinGap(times []time.Time, minGap time.Duration) error {
	for i := 1; i < len(times); i++ {
		if times[i].Sub(times[i-1]) < minGap {
			return faults.New(faults.CategoryValidation, codeLimitGap, detailLimitGap)
		}
	}
	return nil
}

// defaultMissed resolves the missed-run policy: a zero value selects the
// documented default, run one occurrence late.
func defaultMissed(p MissedPolicy) MissedPolicy {
	if p == "" {
		return MissedRunOnceLate
	}
	return p
}

// defaultOverlap resolves the overlap policy: a zero value selects the
// documented default, skip behind the owner's active turn.
func defaultOverlap(p OverlapPolicy) OverlapPolicy {
	if p == "" {
		return OverlapSkip
	}
	return p
}
