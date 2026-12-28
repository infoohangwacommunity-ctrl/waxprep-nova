package objectstore

import (
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// TestMigrationsReExportTheSchemaSteps proves the consumer surface carries
// exactly the substrate's four schema steps, in version order, with the
// owner and declared compatibility the registry and the runner both read.
func TestMigrationsReExportTheSchemaSteps(t *testing.T) {
	steps := Migrations()
	want := []persistence.Migration{
		{Version: 13, Name: "objectstore-v1-kinds-blobs", Owner: "internal/objectstore", Compatibility: persistence.CompatibilityCompatible},
		{Version: 14, Name: "objectstore-v2-objects-versions", Owner: "internal/objectstore", Compatibility: persistence.CompatibilityCompatible},
		{Version: 15, Name: "objectstore-v3-attachments-transfers", Owner: "internal/objectstore", Compatibility: persistence.CompatibilityCompatible},
		{Version: 16, Name: "objectstore-v4-integrity", Owner: "internal/objectstore", Compatibility: persistence.CompatibilityCompatible},
	}
	if len(steps) != len(want) {
		t.Fatalf("the substrate declares %d schema steps, want %d", len(steps), len(want))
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
