package composition

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// TestIdentitySettingsMapTheSection proves the composition's settings
// mapping: the two budgets the configuration validated are the two budgets
// the service receives, and nothing else crosses the boundary.
func TestIdentitySettingsMapTheSection(t *testing.T) {
	cfg := developmentConfig(t, map[string]string{
		"WAXPREP_IDENTITY_SESSION_TTL":              "6h",
		"WAXPREP_IDENTITY_SECURITY_EVENT_RETENTION": "72h",
	})
	mapped := identitySettings(cfg)
	want := identity.Settings{SessionTTL: 6 * time.Hour, EventRetention: 72 * time.Hour}
	if mapped != want {
		t.Fatalf("identitySettings = %+v, want %+v", mapped, want)
	}
}

// TestIdentityRequirementsCarryFileLocations proves both key requirements
// are completed with their file locations, so one requirement value serves
// both acquisition policies — the same discipline the pool's requirement
// follows.
func TestIdentityRequirementsCarryFileLocations(t *testing.T) {
	kek := identityKERequirement()
	if kek.Name != identity.KERequirementName || kek.Consumer != identity.Consumer || kek.File != identity.KERequirementName {
		t.Fatalf("the KEK requirement drifted from its completion: %+v", kek)
	}
	pepper := identityPepperRequirement()
	if pepper.Name != identity.PepperRequirementName || pepper.Consumer != identity.Consumer || pepper.File != identity.PepperRequirementName {
		t.Fatalf("the pepper requirement drifted from its completion: %+v", pepper)
	}
	var _ secrets.Requirement = kek
}

// TestComposeFailsWhenTheIdentityScopeCannotBeClaimed proves the identity
// wiring's own fail-closed path: a vault resolved without the identity key
// requirements cannot hand out the identity consumer's scope, and the
// composition fails exactly there — after the pool, with everything
// registered so far released.
func TestComposeFailsWhenTheIdentityScopeCannotBeClaimed(t *testing.T) {
	cfg := backgroundConfig(t)
	b := defaultBuilders()
	b.newVault = func(ctx context.Context, src secrets.Source, policy secrets.Policy, reqs ...secrets.Requirement) (*secrets.Vault, error) {
		environ := func() []string {
			return []string{testSecretDatabaseURL + "=" + testDatabaseURLUnused}
		}
		return secrets.Resolve(ctx, secrets.NewEnvSource(environ), policy, databaseRequirement())
	}
	app, err := compose(context.Background(), Settings{Config: cfg, LogWriter: io.Discard}, b)
	if app != nil || err == nil {
		t.Fatalf("a vault without the identity requirements must fail the composition, got app=%v err=%v", app, err)
	}
	if code, ok := faults.CodeOf(err); !ok || code != scopeUnknownCode {
		t.Fatalf("the identity scope's absence must surface the scope fault, got %v", err)
	}
}

// scopeUnknownCode is the secrets scope fault's fixed code, duplicated as a
// literal because the constants of another package's taxonomy stay
// unexported: the test asserts the rendered code, not a shared constant.
const scopeUnknownCode = "SCOPE-UNKNOWN"
