package jobs

import (
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Policy is one job kind's execution contract: which queue claims it, how it
// is ordered, how long a run may take, how many attempts its retry budget
// holds, how retries back off and what a repeated run means for its effects.
// It is the engine's policy half of the registration; the engine never
// invents policy of its own.
type Policy struct {
	// Queue is the fixed technical name of the worker pool that claims jobs
	// of this kind.
	Queue Queue
	// Priority orders claims within the queue; a higher value is claimed
	// first.
	Priority Priority
	// Timeout bounds one handler run; it must be positive.
	Timeout time.Duration
	// MaxAttempts is the retry budget spent attempts may not exceed.
	MaxAttempts int
	// BackoffBase is the first retry's ceiling, before the exponential
	// growth applies.
	BackoffBase time.Duration
	// BackoffCap bounds every retry delay, however large the exponent grows.
	BackoffCap time.Duration
	// Effect declares, from the kind's owner, what a repeated run means.
	Effect EffectSafety
}

// Fault code and details for policy validation, fixed technical strings.
const (
	codeInvalidPolicy = "JOBS-INVALID-POLICY"

	detailPolicyQueue        = "a policy must name the queue its jobs run in"
	detailPolicyTimeout      = "a policy timeout must be positive; an unbounded run cannot be leased safely"
	detailPolicyMaxAttempts  = "a policy retry budget must hold at least one attempt"
	detailPolicyBackoff      = "retry backoff must be positive with a ceiling no smaller than its base"
	detailPolicyEffectSafety = "a policy must declare one of the three effect-safety values"
)

// Validate proves the policy is internally consistent. An invalid policy is
// a construction defect, so registration fails closed with a
// JOBS-INVALID-POLICY fault instead of guessing defaults at run time.
func (p Policy) Validate() error {
	if p.Queue == "" {
		return faults.New(faults.CategoryValidation, codeInvalidPolicy, detailPolicyQueue)
	}
	if p.Timeout <= 0 {
		return faults.New(faults.CategoryValidation, codeInvalidPolicy, detailPolicyTimeout)
	}
	if p.MaxAttempts < 1 {
		return faults.New(faults.CategoryValidation, codeInvalidPolicy, detailPolicyMaxAttempts)
	}
	if p.BackoffBase <= 0 || p.BackoffCap < p.BackoffBase {
		return faults.New(faults.CategoryValidation, codeInvalidPolicy, detailPolicyBackoff)
	}
	if !effectSafetyValid(p.Effect) {
		return faults.New(faults.CategoryValidation, codeInvalidPolicy, detailPolicyEffectSafety)
	}
	return nil
}

// effectSafetyValid reports whether the declaration is one of the three
// fixed values; the engine must never guess a meaning for anything else.
func effectSafetyValid(safety EffectSafety) bool {
	switch safety {
	case EffectRepeatable, EffectKeyed, EffectOnceOnly:
		return true
	default:
		return false
	}
}
