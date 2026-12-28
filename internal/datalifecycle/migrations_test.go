package datalifecycle

import (
	"errors"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// TestMigrationsReExportTheSchemaSteps proves the consumer surface carries
// exactly the lifecycle's four schema steps, in version order, with the
// owner and declared compatibility the registry and the runner both read.
func TestMigrationsReExportTheSchemaSteps(t *testing.T) {
	steps := Migrations()
	want := []persistence.Migration{
		{Version: 17, Name: "datalifecycle-v1-policies", Owner: "internal/datalifecycle", Compatibility: persistence.CompatibilityCompatible},
		{Version: 18, Name: "datalifecycle-v2-records-events", Owner: "internal/datalifecycle", Compatibility: persistence.CompatibilityCompatible},
		{Version: 19, Name: "datalifecycle-v3-lineage", Owner: "internal/datalifecycle", Compatibility: persistence.CompatibilityCompatible},
		{Version: 20, Name: "datalifecycle-v4-recovery", Owner: "internal/datalifecycle", Compatibility: persistence.CompatibilityCompatible},
	}
	if len(steps) != len(want) {
		t.Fatalf("the lifecycle declares %d schema steps, want %d", len(steps), len(want))
	}
	for i, step := range steps {
		if step.Version != want[i].Version || step.Name != want[i].Name ||
			step.Owner != want[i].Owner || step.Compatibility != want[i].Compatibility {
			t.Fatalf("schema step %d drifted: got %+v, want %+v", i, step, want[i])
		}
		if step.SQL == "" {
			t.Fatalf("schema step %d must carry its SQL", step.Version)
		}
	}
}

// TestNewPostgresStoreRejectsNilPool proves the re-exported constructor
// carries the construction fault the store declares, never a nil dereference
// later: a missing pool is a configuration fault with its fixed detail.
func TestNewPostgresStoreRejectsNilPool(t *testing.T) {
	_, err := NewPostgresStore(nil)
	if err == nil {
		t.Fatal("the nil pool must be refused at construction")
	}
	var fault *faults.Fault
	if !errors.As(err, &fault) {
		t.Fatalf("the construction refusal must be a fault, got %T %v", err, err)
	}
	if fault.Code() != "LIFECYCLE-NIL-POOL" || fault.Category() != faults.CategoryConfiguration {
		t.Fatalf("the construction refusal drifted: %q %q", fault.Code(), fault.Category())
	}
}

// TestShippedEventTypesReExportTheFreezeSurface proves the consumer surface
// carries exactly the seventeen event types shipped code paths may emit, in
// the vocabulary's declared order — the freeze proof surface the review
// round holds the emitted set to.
func TestShippedEventTypesReExportTheFreezeSurface(t *testing.T) {
	shipped := ShippedEventTypes()
	if len(shipped) != 17 {
		t.Fatalf("the shipped event surface carries %d types, want exactly 17", len(shipped))
	}
	for _, eventType := range shipped {
		if !eventType.Shipped() || !eventType.Valid() {
			t.Fatalf("the shipped surface drifted: %q", eventType)
		}
	}
	if EventObjectCommitted != "object.committed" || EventQuotaExceeded != "quota.exceeded" {
		t.Fatal("the re-exported event values must be the vocabulary's own")
	}
}
