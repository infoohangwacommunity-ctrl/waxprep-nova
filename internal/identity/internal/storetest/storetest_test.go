package storetest

import (
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/memstore"
)

// now supplies the suite's reference clock.
func now() time.Time { return time.Now().UTC() }

// TestContractAgainstMemoryStore runs the full shared contract suite,
// isolation probes included, against the in-memory store.
func TestContractAgainstMemoryStore(t *testing.T) {
	RunContract(t, func(t TB) StorePair {
		store, err := memstore.New(now)
		if err != nil {
			t.Fatalf("memory store: %v", err)
		}
		return StorePair{Primary: store, Peer: store}
	}, now)
}
