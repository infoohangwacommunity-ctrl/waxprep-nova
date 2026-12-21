package secrets

import (
	"errors"
	"strings"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// canaryMaterial is unmistakable test credential material. Every test that
// puts it into a file, an environment entry or a Secret asserts by substring
// search that it can never surface in an error or a rendered representation.
const canaryMaterial = "CANARY-9f3a71c4-material"

// requireFault asserts err carries a fault with the wanted code and
// category and returns it, so tests can inspect the detail further.
func requireFault(t *testing.T, err error, wantCode string, wantCategory faults.Category) *faults.Fault {
	t.Helper()
	if err == nil {
		t.Fatalf("expected fault %s, got success", wantCode)
	}
	var f *faults.Fault
	if !errors.As(err, &f) {
		t.Fatalf("expected a classified fault %s, got %T: %v", wantCode, err, err)
	}
	if f.Code() != wantCode {
		t.Fatalf("fault code = %q, want %q (rendered: %s)", f.Code(), wantCode, f.Error())
	}
	if f.Category() != wantCategory {
		t.Fatalf("fault %s category = %s, want %s", wantCode, f.Category(), wantCategory)
	}
	return f
}

// requireNoCanary fails when rendered carries the test canary material.
func requireNoCanary(t *testing.T, rendered string) {
	t.Helper()
	if strings.Contains(rendered, canaryMaterial) {
		t.Fatalf("rendered output leaks credential material: %s", rendered)
	}
}
