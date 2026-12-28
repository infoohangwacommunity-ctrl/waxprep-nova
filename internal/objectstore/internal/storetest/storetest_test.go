package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/memstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// now supplies the suite's reference clock.
func now() time.Time { return time.Now().UTC() }

// TestContractAgainstMemoryStore runs the full shared contract suite,
// isolation probes included, against the in-memory store: the memory model
// and the database are held to one contract on the one property where silent
// divergence would be a breach instead of a bug.
func TestContractAgainstMemoryStore(t *testing.T) {
	RunContract(t, func(TB) StorePair {
		store := memstore.New(now)
		if store == nil {
			t.Fatal("the memory store must construct")
		}
		return StorePair{
			Primary: store,
			Peer:    store,
			InTx: func(ctx context.Context, fn func(ctx context.Context, r persistence.Runner) error) error {
				return fn(ctx, nil)
			},
		}
	}, now)
}
