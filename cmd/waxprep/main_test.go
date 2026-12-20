package main

import (
	"runtime"
	"strings"
	"testing"
)

// TestToolchain asserts the pinned toolchain family so a toolchain drift is
// caught by the test suite, not by a surprising build cache. The go.mod pins
// the exact patch version; this check verifies the major.minor family.
func TestToolchain(t *testing.T) {
	version := runtime.Version()
	if !strings.HasPrefix(version, "go1.27") {
		t.Fatalf("toolchain is %s; the module pins the Go 1.27 family", version)
	}
}
