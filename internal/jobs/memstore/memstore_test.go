// memstore_test proves the in-memory job store against the shared contract
// suite, so the engine's development store is held to exactly the behaviour
// the PostgreSQL store must implement, and adds the construction gate the
// store owns itself. The tests live outside the package under test so they
// may only exercise the public contract, exactly the way the engine consumes
// it.
package memstore_test

import (
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/storetest"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/memstore"
)

// TestContractAgainstMemoryStore runs the full store contract suite against a
// fresh memory store per test. The peer is the store itself: the memory store
// is single-instance, so the suite's cross-instance tests prove single-instance
// semantics here; the same suite proves the cross-server guarantees when the
// PostgreSQL package runs it with two stores over one pool.
func TestContractAgainstMemoryStore(t *testing.T) {
	// The suite and the store share one clock, so the store's own lease
	// judgements agree with the suite's reference time.
	now := func() time.Time { return time.Now().UTC() }
	storetest.RunContract(t, func(t storetest.TB) storetest.StorePair {
		store, err := memstore.New(now)
		if err != nil {
			t.Fatalf("construct memory store: %v", err)
		}
		return storetest.StorePair{Primary: store, Peer: store}
	}, now)
}

// TestNewRejectsMissingClock proves the construction gate: lease expiry and
// claim eligibility are judged by the store's own clock, so a missing clock
// cannot be guessed and construction must fail closed.
func TestNewRejectsMissingClock(t *testing.T) {
	if _, err := memstore.New(nil); err == nil {
		t.Fatal("the memory store must reject a nil clock")
	}
}
