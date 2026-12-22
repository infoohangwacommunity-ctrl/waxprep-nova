// memstore_test proves the in-memory schedule store against the shared
// contract suite and adds the facts only this store's own tests can see: the
// construction gate, and that a real rule grammar and a real instruction
// survive storage byte for byte without anything ever revealing them. The
// tests live outside the package under test so they may only exercise the
// public contract, exactly the way the service consumes it.
package memstore_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/recurrence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/schedmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/storetest"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/memstore"
)

// TestContractAgainstMemoryStore runs the full schedule store contract suite
// against a fresh memory store per section. The peer is the store itself: the
// memory store is single-instance, so the suite's cross-instance checks prove
// single-instance semantics here.
func TestContractAgainstMemoryStore(t *testing.T) {
	now := func() time.Time { return time.Now().UTC() }
	storetest.RunContract(t, func(t storetest.TB) storetest.StorePair {
		store, err := memstore.New(now)
		if err != nil {
			t.Fatalf("construct memory store: %v", err)
		}
		return storetest.StorePair{Primary: store, Peer: store}
	}, now)
}

// TestNewRejectsMissingClock proves the construction gate: record timestamps
// and the revision change window are judged by the store's own clock, so a
// missing clock cannot be guessed and construction must fail closed.
func TestNewRejectsMissingClock(t *testing.T) {
	if _, err := memstore.New(nil); err == nil {
		t.Fatal("the memory store must reject a nil clock")
	}
}

// TestRealRulesAndInstructionRoundTrip proves a real grammar and a real
// instruction survive storage exactly: the encoded rule sets are byte-identical
// and the instruction's byte length is unchanged, while nothing in this test
// ever reveals the instruction — the memory store holds the opaque value and
// has no reveal path at all.
func TestRealRulesAndInstructionRoundTrip(t *testing.T) {
	ctx := context.Background()
	now := func() time.Time { return time.Now().UTC() }
	store, err := memstore.New(now)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	rules := recurrence.RuleSet{
		Zone: "Europe/Berlin",
		Rules: []recurrence.Rule{
			{
				Start: recurrence.LocalDateTime{Date: recurrence.LocalDate{Year: 2027, Month: time.March, Day: 28}, Clock: recurrence.LocalClock{Hour: 2, Minute: 30}},
				Step:  recurrence.Step{Count: 1, Unit: recurrence.UnitDays},
			},
		},
	}
	if err := rules.Validate(recurrence.Limits{MaxRules: 4, Horizon: 24 * time.Hour}); err != nil {
		t.Fatalf("fixture rules must be valid: %v", err)
	}
	instruction := provenance.NewModelInterpretation("check the_parlour_plan for the quiz on friday")
	id := newScheduleID(t)
	at := now().UTC()
	schedule := schedmodel.Schedule{
		ID: id, Owner: "owner-roundtrip", State: schedmodel.ScheduleActive,
		RevisionNumber: 1, NextDue: at.Add(time.Hour), CreatedAt: at, UpdatedAt: at,
	}
	revision := schedmodel.Revision{
		ScheduleID: id, Number: 1, Rules: rules, Instruction: instruction,
		MissedPolicy: schedmodel.MissedRunOnceLate, OverlapPolicy: schedmodel.OverlapQueueOne,
		UsefulnessWindow: time.Hour,
	}
	if err := store.Create(ctx, schedule, revision); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := store.GetRevision(ctx, id, 1)
	if err != nil {
		t.Fatalf("get revision: %v", err)
	}
	if got.Rules.Zone != rules.Zone || len(got.Rules.Rules) != len(rules.Rules) {
		t.Fatalf("the stored grammar must keep its zone and rule count, got zone %v rules %d", got.Rules.Zone, len(got.Rules.Rules))
	}
	wantJSON, err := json.Marshal(mustEncode(t, rules))
	if err != nil {
		t.Fatalf("encode wanted: %v", err)
	}
	gotJSON, err := json.Marshal(mustEncode(t, got.Rules))
	if err != nil {
		t.Fatalf("encode stored: %v", err)
	}
	if string(wantJSON) != string(gotJSON) {
		t.Fatal("the encoded rule set must survive storage byte for byte")
	}
	if got.Instruction.Bytes() != instruction.Bytes() {
		t.Fatalf("the instruction's byte length must be unchanged, got %d want %d",
			got.Instruction.Bytes(), instruction.Bytes())
	}
	if got.MissedPolicy != revision.MissedPolicy || got.OverlapPolicy != revision.OverlapPolicy {
		t.Fatal("the revision's policies must survive storage")
	}
}

// mustEncode converts a rule set through the grammar's own versioned encoding,
// failing the test when the grammar refuses it.
func mustEncode(t *testing.T, rules recurrence.RuleSet) recurrence.StoredRuleSet {
	t.Helper()
	stored, err := rules.Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return stored
}

// newScheduleID builds one fixture identifier.
func newScheduleID(t *testing.T) schedmodel.ScheduleID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("fixture id: %v", err)
	}
	return schedmodel.ScheduleID(id)
}
