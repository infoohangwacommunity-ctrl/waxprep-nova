package secrets

import (
	"context"
	"log/slog"
	"os"
	"sync"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/config"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// TestPolicyForDerivesClosedProductionPolicy pins the one authoritative
// policy-construction mechanism: production runs closed on both counts, and
// development and test keep both conveniences. A developer cannot forget a
// boolean, because there is no boolean to remember here.
func TestPolicyForDerivesClosedProductionPolicy(t *testing.T) {
	production := PolicyFor(config.EnvironmentProduction)
	if production.AllowEnvironmentSource {
		t.Fatal("production policy must forbid the environment source")
	}
	if !production.StrictPermissions {
		t.Fatal("production policy must demand strict permissions")
	}
	development := PolicyFor(config.EnvironmentDevelopment)
	if !development.AllowEnvironmentSource {
		t.Fatal("development policy must allow the environment source")
	}
	if development.StrictPermissions {
		t.Fatal("development policy must not demand strict permissions")
	}
	test := PolicyFor(config.EnvironmentTest)
	if !test.AllowEnvironmentSource {
		t.Fatal("test policy must allow the environment source")
	}
	if test.StrictPermissions {
		t.Fatal("test policy must not demand strict permissions")
	}
}

// TestFileSourceForMatchesPolicyStrictness pins the derived wiring: the
// source a policy resolves through enforces permissions exactly when the
// policy demands it, so the audit Resolve runs and the read-time check
// cannot disagree.
func TestFileSourceForMatchesPolicyStrictness(t *testing.T) {
	dir := t.TempDir()
	permissive := writeSecretFile(t, dir, "permissive.pem", canaryMaterial)
	if err := os.Chmod(permissive, 0o644); err != nil {
		t.Fatalf("could not make the file group-readable: %v", err)
	}
	reqs := []Requirement{{Name: "k", Consumer: "runtime", File: "permissive.pem"}}

	_, err := FileSourceFor(dir, PolicyFor(config.EnvironmentProduction)).Fetch(context.Background(), reqs)
	requireFault(t, err, codeSecretFilePermissions, faults.CategoryResource)

	fetched, err := FileSourceFor(dir, PolicyFor(config.EnvironmentDevelopment)).Fetch(context.Background(), reqs)
	if err != nil {
		t.Fatalf("the development source must load the permissive file: %v", err)
	}
	useAll(t, fetched["k"], canaryMaterial)
}

// TestConfiguredEnvironmentServesSecretsEndToEnd is the two-subsystem
// integration test the reviewer demanded: one shared environment source
// carrying normal application settings AND a reserved credential variable
// loads cleanly through configuration, and the same pairs resolve the
// credential through the environment source under the policy the validated
// environment derives.
func TestConfiguredEnvironmentServesSecretsEndToEnd(t *testing.T) {
	src := config.Map{
		"WAXPREP_ENV":                          "development",
		"WAXPREP_LOG_LEVEL":                    "debug",
		"WAXPREP_SECRET_MODEL_GATEWAY_API_KEY": canaryMaterial,
	}
	cfg, err := config.Load(context.Background(), src)
	if err != nil {
		t.Fatalf("the configuration must accept a source that also carries a reserved credential variable: %v", err)
	}
	if got := cfg.Logging().Level; got != slog.LevelDebug {
		t.Fatalf("the normal setting must still apply through the shared source, log level = %v", got)
	}
	policy := PolicyFor(cfg.Env())
	if !policy.AllowEnvironmentSource {
		t.Fatal("the policy derived from the validated development environment must allow the environment source")
	}
	vault, err := Resolve(context.Background(), NewEnvSource(src.Environ), policy,
		Requirement{Name: "model-gateway-api-key", Consumer: "modelgateway"})
	if err != nil {
		t.Fatalf("the environment source must resolve the credential from the same pairs: %v", err)
	}
	scope, err := vault.For("modelgateway")
	if err != nil {
		t.Fatalf("the consumer scope must be claimable: %v", err)
	}
	secret, err := scope.Secret("model-gateway-api-key")
	if err != nil {
		t.Fatalf("the grant must be answerable: %v", err)
	}
	useAll(t, secret, canaryMaterial)
	if err := vault.Close(); err != nil {
		t.Fatalf("vault close failed: %v", err)
	}
}

// TestProductionPolicyRefusesEnvironmentRequirements pins the closed half
// of the same integration: a production environment loads, and the policy it
// derives refuses the environment source before the source is ever consulted.
func TestProductionPolicyRefusesEnvironmentRequirements(t *testing.T) {
	src := config.Map{
		"WAXPREP_ENV":                          "production",
		"WAXPREP_SECRET_MODEL_GATEWAY_API_KEY": canaryMaterial,
	}
	cfg, err := config.Load(context.Background(), src)
	if err != nil {
		t.Fatalf("production configuration with a reserved credential variable must load: %v", err)
	}
	policy := PolicyFor(cfg.Env())
	_, err = Resolve(context.Background(), NewEnvSource(src.Environ), policy,
		Requirement{Name: "model-gateway-api-key", Consumer: "modelgateway"})
	f := requireFault(t, err, codeSecretEnvForbidden, faults.CategoryConfiguration)
	requireNoCanary(t, f.Error())
}

// TestConcurrentCloseAndScopeNeverPanics exercises the vault's closing edge
// against concurrent scope claims and grants: Close must be safe to race,
// and once every Close has finished, the vault answers closed to everyone.
func TestConcurrentCloseAndScopeNeverPanics(t *testing.T) {
	vault, err := Resolve(context.Background(), NewEnvSource(fixedEnviron(
		"WAXPREP_SECRET_K="+canaryMaterial,
	)), Policy{AllowEnvironmentSource: true},
		Requirement{Name: "k", Consumer: "runtime"})
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	scope, err := vault.For("runtime")
	if err != nil {
		t.Fatalf("scope claim failed: %v", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = vault.Close()
		}()
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = vault.For("runtime")
			_, _ = scope.Secret("k")
			_ = vault.Close()
		}()
	}
	wg.Wait()
	if err := vault.Close(); err != nil {
		t.Fatalf("closing an already-closed vault must return nil, got %v", err)
	}
	if _, err := scope.Secret("k"); err == nil {
		t.Fatal("a closed vault must refuse grants through pre-existing scopes")
	} else {
		requireFault(t, err, codeVaultClosed, faults.CategoryShutdown)
	}
	if _, err := vault.For("runtime"); err == nil {
		t.Fatal("a closed vault must refuse new scopes")
	} else {
		requireFault(t, err, codeVaultClosed, faults.CategoryShutdown)
	}
}
