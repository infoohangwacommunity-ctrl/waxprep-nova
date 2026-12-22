// Package jobmodel_test proves the record layer's zero-value helpers and the
// sentinel error identities the engine and both stores branch on. The tests
// live outside the package under test so they may only exercise the public
// contract, exactly the way the engine consumes it.
package jobmodel_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
)

// TestJobIDIsZero proves the identifier's zero-value oracle: the zero value
// reports zero, and any byte set outside the zero value reports non-zero, so
// callers can never mistake a missing identifier for a real one.
func TestJobIDIsZero(t *testing.T) {
	var zero jobmodel.JobID
	if !zero.IsZero() {
		t.Fatal("expected the zero job identifier to report IsZero")
	}
	present := jobmodel.JobID{0x0f}
	if present.IsZero() {
		t.Fatal("expected a set job identifier to report non-zero")
	}
}

// TestSentinelIdentity proves each sentinel is itself, survives wrapping,
// and is distinct from every other sentinel: the engine and the stores
// branch on these identities, never on message text, so a collapsed or
// renamed sentinel would silently change engine behaviour.
func TestSentinelIdentity(t *testing.T) {
	sentinels := map[string]error{
		"not-found":     jobmodel.ErrNotFound,
		"idempotency":   jobmodel.ErrIdempotencyConflict,
		"fence":         jobmodel.ErrFenceConflict,
		"already-final": jobmodel.ErrAlreadyFinal,
	}
	seen := make(map[error]bool, len(sentinels))
	for name, sentinel := range sentinels {
		if sentinel == nil {
			t.Fatalf("sentinel %s is nil", name)
		}
		if seen[sentinel] {
			t.Fatalf("sentinel %s aliases an earlier sentinel", name)
		}
		seen[sentinel] = true
		wrapped := fmt.Errorf("wrapped: %w", sentinel)
		if !errors.Is(wrapped, sentinel) {
			t.Fatalf("sentinel %s is not reachable through a wrapped error", name)
		}
		for otherName, other := range sentinels {
			if errors.Is(sentinel, other) && name != otherName {
				t.Fatalf("sentinel %s matches sentinel %s", name, otherName)
			}
		}
	}
}

// TestStateVocabularyDistinct proves every fixed technical vocabulary in the
// record layer declares pairwise-distinct values, so a store that persists a
// state can never read back a different state with the same spelling, and a
// typed switch in the engine is total over distinct cases.
func TestStateVocabularyDistinct(t *testing.T) {
	states := []jobmodel.State{
		jobmodel.StatePending,
		jobmodel.StateRunning,
		jobmodel.StateSucceeded,
		jobmodel.StateFailed,
		jobmodel.StateCancelled,
		jobmodel.StateExpired,
		jobmodel.StateUncertain,
	}
	safety := []jobmodel.EffectSafety{
		jobmodel.EffectRepeatable,
		jobmodel.EffectKeyed,
		jobmodel.EffectOnceOnly,
	}
	causes := []jobmodel.CancelCause{
		jobmodel.CancelTimeout,
		jobmodel.CancelShutdown,
		jobmodel.CancelLostLease,
		jobmodel.CancelRequested,
	}
	outcomes := []jobmodel.AttemptOutcome{
		jobmodel.AttemptSucceeded,
		jobmodel.AttemptRetried,
		jobmodel.AttemptFailed,
		jobmodel.AttemptSnoozed,
		jobmodel.AttemptCancelled,
		jobmodel.AttemptTimedOut,
		jobmodel.AttemptLostLease,
		jobmodel.AttemptShutdown,
	}
	checkDistinct := func(name string, values []string) {
		t.Helper()
		seen := make(map[string]bool, len(values))
		for _, value := range values {
			if value == "" {
				t.Fatalf("%s declares an empty value", name)
			}
			if seen[value] {
				t.Fatalf("%s declares the value %q twice", name, value)
			}
			seen[value] = true
		}
	}
	asStrings := func(states []jobmodel.State) []string {
		out := make([]string, 0, len(states))
		for _, state := range states {
			out = append(out, string(state))
		}
		return out
	}
	checkDistinct("state", asStrings(states))
	safetyStrings := make([]string, 0, len(safety))
	for _, value := range safety {
		safetyStrings = append(safetyStrings, string(value))
	}
	checkDistinct("effect safety", safetyStrings)
	causeStrings := make([]string, 0, len(causes))
	for _, value := range causes {
		causeStrings = append(causeStrings, string(value))
	}
	checkDistinct("cancel cause", causeStrings)
	outcomeStrings := make([]string, 0, len(outcomes))
	for _, value := range outcomes {
		outcomeStrings = append(outcomeStrings, string(value))
	}
	checkDistinct("attempt outcome", outcomeStrings)
}

// TestClaimRequestDefaults documents the claim request's empty-filter
// meaning through its round shape: an empty kinds list means "no kind
// filter" and an empty queues list means "no queue is served", so the
// engine must always pass both explicitly.
func TestClaimRequestDefaults(t *testing.T) {
	req := jobmodel.ClaimRequest{}
	if len(req.Kinds) != 0 || len(req.Queues) != 0 {
		t.Fatal("expected the zero claim request to carry no filters")
	}
	if req.LeaseDuration != 0 {
		t.Fatalf("expected the zero claim request to carry no lease, got %v", req.LeaseDuration)
	}
}
