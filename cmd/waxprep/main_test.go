package main

import "testing"

func TestSmokeRunExitsSuccessfully(t *testing.T) {
	if got := run(); got != 0 {
		t.Fatalf("run() = %d, want 0", got)
	}
}
