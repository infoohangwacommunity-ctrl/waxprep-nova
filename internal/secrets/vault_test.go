package secrets

import (
	"context"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// resolveVaultForClose builds one resolved vault through the environment
// source, the shape Close is meant to destroy.
func resolveVaultForClose(t *testing.T) *Vault {
	t.Helper()
	vault, err := Resolve(context.Background(),
		NewEnvSource(fixedEnviron("WAXPREP_SECRET_K="+canaryMaterial)),
		Policy{AllowEnvironmentSource: true},
		Requirement{Name: "k", Consumer: "runtime"})
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	return vault
}

// TestVaultCloseDestroysSecretsAndRefusesFurtherUse pins the aggregate
// cleanup the vault was missing: Close wipes every secret the vault holds,
// refuses later scopes and grants with SECRET-VAULT-CLOSED, and clears the
// backing buffer of a Secret value already handed to a consumer — the wipe
// reaches what a consumer still holds, to the limit Go's memory model allows.
func TestVaultCloseDestroysSecretsAndRefusesFurtherUse(t *testing.T) {
	vault := resolveVaultForClose(t)
	scope, err := vault.For("runtime")
	if err != nil {
		t.Fatalf("scope claim failed: %v", err)
	}
	held, err := scope.Secret("k")
	if err != nil {
		t.Fatalf("grant failed: %v", err)
	}
	size := held.Size()

	if err := vault.Close(); err != nil {
		t.Fatalf("Close must return nil, got %v", err)
	}
	if _, err := vault.For("runtime"); err == nil {
		t.Fatal("a closed vault must refuse new scopes")
	} else {
		requireFault(t, err, codeVaultClosed, faults.CategoryShutdown)
	}
	if _, err := scope.Secret("k"); err == nil {
		t.Fatal("a closed vault must refuse grants through pre-existing scopes")
	} else {
		requireFault(t, err, codeVaultClosed, faults.CategoryShutdown)
	}
	// The value the consumer already holds points at the wiped buffer: the
	// material it can still read through Use is zeroed, not the canary.
	var material []byte
	if err := held.Use(func(buf []byte) error {
		material = append(material, buf...)
		return nil
	}); err != nil {
		t.Fatalf("Use on a wiped-out secret failed: %v", err)
	}
	if len(material) != size {
		t.Fatalf("wiped material kept its length %d, want %d", len(material), size)
	}
	for _, b := range material {
		if b != 0 {
			t.Fatal("the backing buffer of an outstanding secret must be zeroed by Close")
		}
	}
	requireNoCanary(t, string(material))
	// A second Close is a clean no-op.
	if err := vault.Close(); err != nil {
		t.Fatalf("second Close must return nil, got %v", err)
	}
}

// TestVaultCloseOnEmptyVaultIsClean pins the empty shape: a vault that holds
// no requirements still closes, and answers closed ever after.
func TestVaultCloseOnEmptyVaultIsClean(t *testing.T) {
	vault, err := Resolve(context.Background(), NewEnvSource(fixedEnviron()), Policy{})
	if err != nil {
		t.Fatalf("empty resolve failed: %v", err)
	}
	if err := vault.Close(); err != nil {
		t.Fatalf("empty Close failed: %v", err)
	}
	if _, err := vault.For("runtime"); err == nil {
		t.Fatal("a closed empty vault must refuse scopes")
	} else {
		requireFault(t, err, codeVaultClosed, faults.CategoryShutdown)
	}
}

// TestVaultCloseHonoursRuntimeCleanupContract documents the lifecycle rule
// the interface makes explicit: Close implements io.Closer, so the component
// that owns a vault can hand it to its Stop, exactly like every other
// resource it owns.
func TestVaultCloseHonoursRuntimeCleanupContract(t *testing.T) {
	vault := resolveVaultForClose(t)
	var asCloser interface{ Close() error } = vault
	if err := asCloser.Close(); err != nil {
		t.Fatalf("the vault could not be closed through io.Closer: %v", err)
	}
}
