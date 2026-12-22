// storetest_test runs the shared contract suite once against the in-memory
// store, so the suite itself is executed by this package's own tests exactly
// the way the stores' test files run it. The suite's deep persistence proofs
// live in the stores' own test files; this run proves the suite against a
// single-instance pair.
package storetest_test

import (
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/storetest"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/memstore"
)

// TestContractAgainstMemoryStore runs the full schedule store contract suite
// against a fresh memory store per section. The peer is the store itself: the
// memory store is single-instance, so the suite's cross-instance checks prove
// single-instance semantics here; the same suite proves the cross-server
// guarantees when the PostgreSQL package runs it with two stores over one pool.
func TestContractAgainstMemoryStore(t *testing.T) {
	// The suite and the store share one clock, so the store's own timestamp
	// bookkeeping agrees with the suite's reference time.
	now := func() time.Time { return time.Now().UTC() }
	storetest.RunContract(t, func(t storetest.TB) storetest.StorePair {
		store, err := memstore.New(now)
		if err != nil {
			t.Fatalf("construct memory store: %v", err)
		}
		return storetest.StorePair{Primary: store, Peer: store}
	}, now)
}
