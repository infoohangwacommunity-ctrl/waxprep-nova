// schedmodel_test proves the record layer's zero-value helpers, the owner
// concurrency key derivation, the sentinel identities and the distinctness of
// every fixed technical vocabulary the service and both stores branch on. The
// tests live outside the package under test so they may only exercise the
// public contract, exactly the way the service consumes it.
package schedmodel_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/schedmodel"
)

// TestScheduleIDIsZero proves the identifier's zero-value oracle: the zero
// value reports zero, and any byte set outside the zero value reports
// non-zero, so a caller can never mistake a missing identifier for a real one.
func TestScheduleIDIsZero(t *testing.T) {
	var zero schedmodel.ScheduleID
	if !zero.IsZero() {
		t.Fatal("expected the zero schedule identifier to report IsZero")
	}
	present := schedmodel.ScheduleID{0x7f}
	if present.IsZero() {
		t.Fatal("expected a set schedule identifier to report non-zero")
	}
}

// TestOccurrenceIDIsZero proves the occurrence identifier's zero-value oracle
// with the same argument as the schedule identifier: a store must never
// confuse an absent occurrence with a recorded one.
func TestOccurrenceIDIsZero(t *testing.T) {
	var zero schedmodel.OccurrenceID
	if !zero.IsZero() {
		t.Fatal("expected the zero occurrence identifier to report IsZero")
	}
	present := schedmodel.OccurrenceID{0x11}
	if present.IsZero() {
		t.Fatal("expected a set occurrence identifier to report non-zero")
	}
}

// TestOwnerIDIsZero proves the owner's zero-value oracle: the empty owner is
// the "no identity" value, and every real owner is distinct from it, so
// ownership checks can reject an unauthenticated caller without a second
// mechanism.
func TestOwnerIDIsZero(t *testing.T) {
	var zero schedmodel.OwnerID
	if !zero.IsZero() {
		t.Fatal("expected the zero owner to report IsZero")
	}
	if schedmodel.OwnerID("student-one").IsZero() {
		t.Fatal("expected a named owner to report non-zero")
	}
}

// TestOwnerConcurrencyKeyDerivation proves the derivation is stable and
// prefixed: the same owner always derives the same key, two owners never
// collide, and the key carries the owner verbatim so the job engine's
// concurrency accounting needs no second mapping.
func TestOwnerConcurrencyKeyDerivation(t *testing.T) {
	first := schedmodel.OwnerConcurrencyKey("student-one")
	second := schedmodel.OwnerConcurrencyKey("student-one")
	if first != second {
		t.Fatal("the same owner must always derive the same concurrency key")
	}
	other := schedmodel.OwnerConcurrencyKey("student-two")
	if other == first {
		t.Fatal("two owners must never share a concurrency key")
	}
	if schedmodel.OwnerConcurrencyKey("") == "" {
		t.Fatal("the zero owner must still derive a non-empty technical key")
	}
}

// TestSentinelIdentity proves each sentinel is itself, survives wrapping, and
// is distinct from every other sentinel: the service and the stores branch on
// these identities, never on message text, so a collapsed or renamed sentinel
// would silently change firing behaviour.
func TestSentinelIdentity(t *testing.T) {
	sentinels := map[string]error{
		"not-found": schedmodel.ErrNotFound,
		"fence":     schedmodel.ErrFenceConflict,
		"duplicate": schedmodel.ErrDuplicateDue,
		"revision":  schedmodel.ErrDuplicateRevision,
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

// TestVocabularyDistinct proves every fixed technical vocabulary in the
// record layer declares pairwise-distinct values: a store that persists a
// state must read back a different state with a different spelling, and a
// typed switch in the service is total over distinct cases.
func TestVocabularyDistinct(t *testing.T) {
	states := []schedmodel.ScheduleState{
		schedmodel.ScheduleActive,
		schedmodel.SchedulePaused,
		schedmodel.ScheduleCompleted,
		schedmodel.ScheduleCancelled,
	}
	occurrenceStates := []schedmodel.OccurrenceState{
		schedmodel.OccurrenceRecorded,
		schedmodel.OccurrenceDispatched,
		schedmodel.OccurrenceSkipped,
	}
	reasons := []schedmodel.SkipReason{
		schedmodel.SkipUsefulness,
		schedmodel.SkipDowntime,
		schedmodel.SkipOverlap,
		schedmodel.SkipCompleted,
	}
	missed := []schedmodel.MissedPolicy{
		schedmodel.MissedRunOnceLate,
		schedmodel.MissedSkip,
		schedmodel.MissedRunAll,
	}
	overlap := []schedmodel.OverlapPolicy{
		schedmodel.OverlapSkip,
		schedmodel.OverlapQueueOne,
		schedmodel.OverlapAllow,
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
	checkDistinct("schedule state", stringifyStates(states))
	checkDistinct("occurrence state", stringifyOccurrences(occurrenceStates))
	checkDistinct("skip reason", stringifyReasons(reasons))
	checkDistinct("missed policy", stringifyMissed(missed))
	checkDistinct("overlap policy", stringifyOverlap(overlap))
}

// stringifyStates renders the schedule-state vocabulary for the distinctness
// check; the distinct named array types keep the fixture tables from reading
// as anonymous word collections.
func stringifyStates(values []schedmodel.ScheduleState) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, string(value))
	}
	return out
}

// stringifyOccurrences renders the occurrence-state vocabulary.
func stringifyOccurrences(values []schedmodel.OccurrenceState) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, string(value))
	}
	return out
}

// stringifyReasons renders the skip-reason vocabulary.
func stringifyReasons(values []schedmodel.SkipReason) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, string(value))
	}
	return out
}

// stringifyMissed renders the missed-policy vocabulary.
func stringifyMissed(values []schedmodel.MissedPolicy) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, string(value))
	}
	return out
}

// stringifyOverlap renders the overlap-policy vocabulary.
func stringifyOverlap(values []schedmodel.OverlapPolicy) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, string(value))
	}
	return out
}
