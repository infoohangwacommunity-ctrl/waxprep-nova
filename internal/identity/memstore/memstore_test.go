package memstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/storetest"
)

// now supplies the suite's reference clock.
func now() time.Time { return time.Now().UTC() }

// TestContractAgainstMemoryStore runs the full shared contract suite,
// isolation probes included, against the in-memory store: the memory model
// and the database are held to one contract on the one property where silent
// divergence would be a breach instead of a bug.
func TestContractAgainstMemoryStore(t *testing.T) {
	storetest.RunContract(t, func(t storetest.TB) storetest.StorePair {
		store, err := New(now)
		if err != nil {
			t.Fatalf("memory store: %v", err)
		}
		return storetest.StorePair{Primary: store, Peer: store}
	}, now)
}

// TestNewRejectsNilClock proves the construction gate.
func TestNewRejectsNilClock(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("a nil clock must be rejected at construction")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeNilClock {
		t.Fatalf("expected %s, got %v", codeNilClock, err)
	}
}

// TestNoContextIsAFault proves the store refuses unauthenticated calls with
// the fixed fault before any map is touched.
func TestNoContextIsAFault(t *testing.T) {
	store, err := New(now)
	if err != nil {
		t.Fatalf("memory store: %v", err)
	}
	if _, err := store.Principal(context.Background(), identitymodel.NewPrincipalID()); err == nil {
		t.Fatal("a contextless read must be refused")
	} else {
		var fault *faults.Fault
		if !errors.As(err, &fault) || fault.Code() != codeNoContext || fault.Category() != faults.CategoryAuthorization {
			t.Fatalf("expected the no-context authorization fault, got %v", err)
		}
	}
}

// TestSeededSurfaceMatchesTheModel proves the in-memory store is born with
// the same platform tenant and day-one grants the migrations seed.
func TestSeededSurfaceMatchesTheModel(t *testing.T) {
	store, err := New(now)
	if err != nil {
		t.Fatalf("memory store: %v", err)
	}
	sec, err := identitymodel.NewSecurityContext(
		identitymodel.NewPrincipalID(), identitymodel.KindService,
		identitymodel.PlatformTenantID, identitymodel.SessionID{},
		identitymodel.TrustService, identitymodel.BasisVaultCredential)
	if err != nil {
		t.Fatalf("service context: %v", err)
	}
	ctx := identitymodel.WithContext(context.Background(), sec)
	tenant, err := store.Tenant(ctx, identitymodel.PlatformTenantID)
	if err != nil {
		t.Fatalf("platform tenant: %v", err)
	}
	if tenant != identitymodel.PlatformTenantRecord() {
		t.Fatalf("the seeded tenant drifted: %+v", tenant)
	}
	grants, err := store.Grants(ctx, identitymodel.PlatformTenantID)
	if err != nil {
		t.Fatalf("day-one grants: %v", err)
	}
	if len(grants) != len(identitymodel.DayOneGrantRecords()) {
		t.Fatalf("the seeded grant set drifted: %d grants", len(grants))
	}
}
