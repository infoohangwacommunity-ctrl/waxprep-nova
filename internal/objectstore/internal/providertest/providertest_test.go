package providertest

import (
	"os"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/fsprovider"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/memprovider"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
)

// TestContractAgainstFilesystemProvider runs the full provider contract
// suite against the filesystem driver: a fresh root-confined tree per
// section, removed by the cleanup the factory registers.
func TestContractAgainstFilesystemProvider(t *testing.T) {
	RunContract(t, func(t TB) objectmodel.Provider {
		root, err := os.MkdirTemp("", "providertest-fs-")
		if err != nil {
			t.Fatalf("creating a fresh storage root failed: %v", err)
		}
		t.Cleanup(Cleanup(func() { _ = os.RemoveAll(root) }))
		driver, err := fsprovider.New(root)
		if err != nil {
			t.Fatalf("constructing the filesystem provider failed: %v", err)
		}
		return driver
	})
}

// TestContractAgainstMemoryProvider runs the full provider contract suite
// against the memory driver: a fresh driver per section, and the
// constructor's never-nil contract is the factory's own gate.
func TestContractAgainstMemoryProvider(t *testing.T) {
	RunContract(t, func(t TB) objectmodel.Provider {
		driver := memprovider.New()
		if driver == nil {
			t.Fatal("the memory provider constructor returned no driver")
		}
		return driver
	})
}
