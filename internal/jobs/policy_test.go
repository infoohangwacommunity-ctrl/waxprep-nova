// The policy tests prove the per-kind execution contract validates closed:
// queue, timeout, retry budget and backoff bounds, and the effect-safety
// declaration. The backoff ceiling growth is proven directly because the
// retry state machine depends on its exact shape.

package jobs

import (
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// TestPolicyValidateAcceptsValid proves the reference policy the engine tests
// run with is a valid execution contract.
func TestPolicyValidateAcceptsValid(t *testing.T) {
	if err := technicalPolicy().Validate(); err != nil {
		t.Fatalf("engine test policy must validate, got %v", err)
	}
}

// TestPolicyValidateRejectsInvalid proves each inconsistent field fails with
// the engine's stable policy fault code.
func TestPolicyValidateRejectsInvalid(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Policy)
	}{
		{"empty queue", func(p *Policy) { p.Queue = "" }},
		{"zero timeout", func(p *Policy) { p.Timeout = 0 }},
		{"zero max attempts", func(p *Policy) { p.MaxAttempts = 0 }},
		{"zero backoff base", func(p *Policy) { p.BackoffBase = 0 }},
		{"cap below base", func(p *Policy) { p.BackoffCap = p.BackoffBase - time.Millisecond }},
		{"empty effect safety", func(p *Policy) { p.Effect = "" }},
		{"undeclared effect safety", func(p *Policy) { p.Effect = EffectSafety("sometimes") }},
	}
	for _, c := range cases {
		policy := technicalPolicy()
		c.mutate(&policy)
		err := policy.Validate()
		if code, ok := faults.CodeOf(err); !ok || code != "JOBS-INVALID-POLICY" {
			t.Fatalf("policy must reject %s with JOBS-INVALID-POLICY, got (%q, %v)", c.name, code, err)
		}
	}
}

// TestBackoffCeilingGrowsAndCaps proves the retry ceiling is exactly
// min(cap, base * 2^(spent-1)): exponential growth from the base, clamped by
// the cap, with the refunded first attempt clamped to the base and the
// overflow guard falling back to the cap.
func TestBackoffCeilingGrowsAndCaps(t *testing.T) {
	policy := technicalPolicy()
	policy.BackoffBase = time.Second
	policy.BackoffCap = 10 * time.Second
	registration := Registration{Policy: policy}
	want := []time.Duration{
		time.Second,      // spent 1: base * 2^0
		2 * time.Second,  // spent 2: base * 2^1
		4 * time.Second,  // spent 3
		8 * time.Second,  // spent 4
		10 * time.Second, // spent 5: clamped at the cap
		10 * time.Second, // spent 6: still clamped
	}
	for spent, expected := range want {
		if got := backoffCeiling(registration, spent+1); got != expected {
			t.Fatalf("backoff ceiling for spent %d = %s, want %s", spent+1, got, expected)
		}
	}
	// A refunded first attempt (spent zero) clamps its shift to zero, so the
	// base is still the first ceiling.
	if got := backoffCeiling(registration, 0); got != time.Second {
		t.Fatalf("backoff ceiling for spent 0 = %s, want the base", got)
	}
	// Far past the overflow guard the cap wins without wrapping.
	if got := backoffCeiling(registration, 1<<20); got != 10*time.Second {
		t.Fatalf("backoff ceiling for a huge spent count = %s, want the cap", got)
	}
}
