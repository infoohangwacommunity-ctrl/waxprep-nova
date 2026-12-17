package main

import (
	"testing"
	"time"
)

// TestMainReturns is a smoke check that the placeholder entry point returns
// cleanly. Stage 03 replaces it with real startup tests.
func TestMainReturns(t *testing.T) {
	t.Parallel()
	done := make(chan struct{})
	go func() {
		main()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("main did not return")
	}
}
