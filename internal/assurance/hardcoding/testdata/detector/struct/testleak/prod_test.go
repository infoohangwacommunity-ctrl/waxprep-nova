package structleak

import "testing"

func TestEvaluate(t *testing.T) {
	if got := Evaluate("expected magic phrase"); got != "special" {
		t.Fatalf("got %q", got)
	}
}
