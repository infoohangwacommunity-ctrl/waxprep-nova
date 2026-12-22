// storetest_test runs the shared contract suite once against the in-memory
// store so this package itself carries passing tests, exactly the way the
// engine and the PostgreSQL store consume it. The PostgreSQL run lives in
// the pgstore package's own tests, where per-test databases exist.
package storetest

import (
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/memstore"
)

// TestContractAgainstMemoryStore runs the full suite against a fresh memory
// store per test. The peer is the store itself: the memory store is
// single-instance, so the suite's cross-instance tests prove single-instance
// semantics here; the same suite proves the cross-server guarantees when the
// PostgreSQL package runs it with two stores over one pool.
func TestContractAgainstMemoryStore(t *testing.T) {
	// The suite and the store share one clock, so the store's own lease
	// judgements agree with the suite's reference time.
	now := func() time.Time { return time.Now().UTC() }
	factory := func(t *testing.T) StorePair {
		t.Helper()
		store, err := memstore.New(now)
		if err != nil {
			t.Fatalf("construct memory store: %v", err)
		}
		return StorePair{Primary: store, Peer: store}
	}
	RunContract(t, factory, now)
	// A real assertion of this package's own construction path: the memory
	// store rejects a missing clock, the same fault every store rejects
	// missing injected time with.
	if _, err := memstore.New(nil); err == nil {
		t.Fatal("the memory store must reject a nil clock")
	}
}
