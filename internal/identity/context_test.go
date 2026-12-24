package identity

import (
	"context"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// TestContextConstructorsValidate proves the exported construction surface
// validates its inputs: the monopoly is not a comment, it is the only door.
func TestContextConstructorsValidate(t *testing.T) {
	principal := NewPrincipalID()
	tenant := PlatformTenantID
	if _, err := NewServiceContext(PrincipalID{}, tenant); err == nil {
		t.Error("a zero principal must be refused")
	}
	if _, err := NewServiceContext(principal, TenantID{}); err == nil {
		t.Error("a zero tenant must be refused")
	}
	if _, err := NewWorkerContext(PrincipalID{}, tenant); err == nil {
		t.Error("a zero worker must be refused")
	}
	if _, err := NewRehydratedContext(PrincipalID{}, tenant); err == nil {
		t.Error("a zero subject must be refused")
	}
	service, err := NewServiceContext(principal, tenant)
	if err != nil {
		t.Fatalf("service context: %v", err)
	}
	if service.Kind() != identitymodel.KindService || service.Trust() != identitymodel.TrustService {
		t.Fatalf("the service context must carry the service kind and trust: %+v", service)
	}
	worker, err := NewWorkerContext(principal, tenant)
	if err != nil {
		t.Fatalf("worker context: %v", err)
	}
	if worker.Kind() != identitymodel.KindWorker || worker.Basis() != identitymodel.BasisConstruction {
		t.Fatalf("the worker context must carry the worker kind and construction basis: %+v", worker)
	}
	subject, err := NewRehydratedContext(principal, tenant)
	if err != nil {
		t.Fatalf("rehydrated context: %v", err)
	}
	if subject.Kind() != identitymodel.KindStudent || subject.Basis() != identitymodel.BasisRehydratedPayload {
		t.Fatalf("the rehydrated context must carry the student kind and payload basis: %+v", subject)
	}
	system, err := NewSystemContext(tenant)
	if err != nil {
		t.Fatalf("system context: %v", err)
	}
	if system.Kind() != identitymodel.KindSystem || system.Trust() != identitymodel.TrustBreakGlass {
		t.Fatalf("the system context must carry the system kind and break-glass trust: %+v", system)
	}
}

// TestWithContextCarriesBothHalves proves one attach carries the security
// context and the row-level security stamp together: authentication's
// answer and the database's wall, one handshake.
func TestWithContextCarriesBothHalves(t *testing.T) {
	principal := NewPrincipalID()
	sec, err := NewServiceContext(principal, PlatformTenantID)
	if err != nil {
		t.Fatalf("service context: %v", err)
	}
	ctx := WithContext(context.Background(), sec)
	loaded, ok := FromContext(ctx)
	if !ok || loaded != sec {
		t.Fatalf("the context must carry the security context")
	}
	stamp, ok := persistence.StampFrom(ctx)
	if !ok {
		t.Fatal("the context must carry the persistence stamp")
	}
	want := persistence.Stamp{
		TenantID:    PlatformTenantID.String(),
		PrincipalID: principal.String(),
		ActorKind:   string(identitymodel.KindService),
	}
	if stamp != want {
		t.Fatalf("the stamp must render the security context's identifiers: %+v", stamp)
	}
	if err := stamp.Validate(); err != nil {
		t.Fatalf("the rendered stamp must validate: %v", err)
	}
}

// TestStampOfRendersTheBridge proves the stamp conversion is the identity
// side of the owner bridge: technical identifiers only, never content.
func TestStampOfRendersTheBridge(t *testing.T) {
	sec, err := NewRehydratedContext(NewPrincipalID(), PlatformTenantID)
	if err != nil {
		t.Fatalf("rehydrated context: %v", err)
	}
	stamp := StampOf(sec)
	if stamp.PrincipalID != sec.Principal().String() || stamp.TenantID != sec.Tenant().String() {
		t.Fatalf("the stamp must render the context's own identifiers")
	}
	if stamp.ActorKind != string(identitymodel.KindStudent) {
		t.Fatalf("the stamp must carry the acting kind")
	}
}
