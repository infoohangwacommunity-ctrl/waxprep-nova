package secrets

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// stubSource is a recording Source for Resolve tests: it counts calls,
// returns a fixed result and error, and never touches a medium, so tests can
// prove Resolve refuses bad inputs before the source is ever consulted.
type stubSource struct {
	calls  int
	result map[string]Secret
	err    error
}

func (s *stubSource) Fetch(ctx context.Context, reqs []Requirement) (map[string]Secret, error) {
	s.calls++
	return s.result, s.err
}

// fixedEnviron yields one injected environment for env-source Resolve tests.
func fixedEnviron(entries ...string) func() []string {
	return func() []string { return entries }
}

func TestResolveEmptyRequirementList(t *testing.T) {
	vault, err := Resolve(context.Background(), nil, Policy{})
	if err != nil {
		t.Fatalf("an empty requirement set must resolve, got %v", err)
	}
	if vault == nil {
		t.Fatal("Resolve must return a Vault, not nil, for no requirements")
	}
	_, err = vault.For("runtime")
	f := requireFault(t, err, codeScopeUnknown, faults.CategoryAuthorization)
	if !strings.Contains(f.Error(), "no requirements") {
		t.Fatalf("empty vault must say it holds no requirements, got %s", f.Error())
	}
}

func TestResolveEnvForbiddenByPolicy(t *testing.T) {
	src := NewEnvSource(fixedEnviron("WAXPREP_SECRET_MODEL_GATEWAY_API_KEY=" + canaryMaterial))
	policy := Policy{AllowEnvironmentSource: false, StrictPermissions: true}
	_, err := Resolve(context.Background(), src, policy,
		Requirement{Name: "model-gateway-api-key", Consumer: "runtime"})
	f := requireFault(t, err, codeSecretEnvForbidden, faults.CategoryConfiguration)
	if !strings.Contains(f.Error(), "model-gateway-api-key") {
		t.Fatalf("SECRET-ENV-FORBIDDEN detail must carry the requirement name, got %s", f.Error())
	}
	requireNoCanary(t, f.Error())
	// A recording stub proves the policy is enforced before delegation: the
	// source is never consulted when the environment is forbidden.
	stub := &stubSource{}
	_, err = Resolve(context.Background(), stub, policy,
		Requirement{Name: "model-gateway-api-key", Consumer: "runtime"})
	requireFault(t, err, codeSecretEnvForbidden, faults.CategoryConfiguration)
	if stub.calls != 0 {
		t.Fatalf("source was consulted %d times despite the forbidden environment policy", stub.calls)
	}
}

func TestResolveEnvAllowedByPolicy(t *testing.T) {
	src := NewEnvSource(fixedEnviron("WAXPREP_SECRET_MODEL_GATEWAY_API_KEY=" + canaryMaterial))
	policy := Policy{AllowEnvironmentSource: true}
	vault, err := Resolve(context.Background(), src, policy,
		Requirement{Name: "model-gateway-api-key", Consumer: "runtime"})
	if err != nil {
		t.Fatalf("development policy must allow the environment source: %v", err)
	}
	scope, err := vault.For("runtime")
	if err != nil {
		t.Fatalf("consumer scope must resolve: %v", err)
	}
	secret, err := scope.Secret("model-gateway-api-key")
	if err != nil {
		t.Fatalf("granted secret must be reachable: %v", err)
	}
	useAll(t, secret, canaryMaterial)
}

func TestResolveDuplicatesRejectedBeforeSource(t *testing.T) {
	stub := &stubSource{}
	_, err := Resolve(context.Background(), stub, Policy{},
		Requirement{Name: "model-gateway-api-key", Consumer: "runtime", File: "a.pem"},
		Requirement{Name: "model-gateway-api-key", Consumer: "modelgateway", File: "b.pem"})
	requireFault(t, err, codeReqDuplicateName, faults.CategoryValidation)
	if stub.calls != 0 {
		t.Fatalf("source was consulted %d times despite duplicate requirements", stub.calls)
	}
}

func TestResolveInvalidRequirementRejectedBeforeSource(t *testing.T) {
	stub := &stubSource{}
	_, err := Resolve(context.Background(), stub, Policy{},
		Requirement{Name: "model-gateway-api-key", Consumer: "runtime", File: "../escape.pem"})
	requireFault(t, err, codeReqInvalidFile, faults.CategoryConfiguration)
	if stub.calls != 0 {
		t.Fatalf("source was consulted %d times despite an invalid requirement", stub.calls)
	}
	_, err = Resolve(context.Background(), stub, Policy{},
		Requirement{Name: " ", Consumer: "runtime", File: "a.pem"})
	requireFault(t, err, codeReqInvalidName, faults.CategoryConfiguration)
	if stub.calls != 0 {
		t.Fatalf("source was consulted %d times despite an invalid requirement", stub.calls)
	}
}

func TestResolveWrapsForeignErrorsWithoutLeaking(t *testing.T) {
	cause := errors.New("the medium said: " + canaryMaterial)
	stub := &stubSource{err: cause}
	_, err := Resolve(context.Background(), stub, Policy{},
		Requirement{Name: "model-gateway-api-key", Consumer: "runtime", File: "a.pem"})
	f := requireFault(t, err, codeSecretResolveFailed, faults.CategoryResource)
	requireNoCanary(t, f.Error())
	// The cause stays reachable for private diagnostics, never for text.
	if !errors.Is(err, cause) {
		t.Fatal("the wrapped cause must stay reachable through the chain")
	}
}

func TestResolvePassesClassifiedFaultsThrough(t *testing.T) {
	original := faults.New(faults.CategoryResource, codeSecretUnavailable, "medium unavailable")
	stub := &stubSource{err: original}
	_, err := Resolve(context.Background(), stub, Policy{},
		Requirement{Name: "model-gateway-api-key", Consumer: "runtime", File: "a.pem"})
	if !errors.Is(err, original) {
		t.Fatalf("a classified fault must pass through unchanged, got %v", err)
	}
	requireFault(t, err, codeSecretUnavailable, faults.CategoryResource)
}

func TestResolveRejectsIncompleteFetch(t *testing.T) {
	stub := &stubSource{result: map[string]Secret{}}
	_, err := Resolve(context.Background(), stub, Policy{},
		Requirement{Name: "model-gateway-api-key", Consumer: "runtime", File: "a.pem"})
	f := requireFault(t, err, codeSecretUnavailable, faults.CategoryResource)
	if !strings.Contains(f.Error(), "model-gateway-api-key") {
		t.Fatalf("detail must name the credential the source dropped, got %s", f.Error())
	}
}

func TestResolveRejectsUnrequestedSecrets(t *testing.T) {
	stub := &stubSource{result: map[string]Secret{
		"model-gateway-api-key": New("model-gateway-api-key", []byte(canaryMaterial)),
		"unrequested-token":     New("unrequested-token", []byte(canaryMaterial)),
	}}
	_, err := Resolve(context.Background(), stub, Policy{},
		Requirement{Name: "model-gateway-api-key", Consumer: "runtime", File: "a.pem"})
	f := requireFault(t, err, codeSecretUnexpected, faults.CategoryInternal)
	if !strings.Contains(f.Error(), "unrequested-token") {
		t.Fatalf("detail must name the credential nobody asked for, got %s", f.Error())
	}
}

func TestResolveNilSourceWithRequirements(t *testing.T) {
	_, err := Resolve(context.Background(), nil, Policy{},
		Requirement{Name: "model-gateway-api-key", Consumer: "runtime", File: "a.pem"})
	if err == nil {
		t.Fatal("resolving without a source must be refused")
	}
	requireFault(t, err, codeSecretResolveFailed, faults.CategoryInternal)
}

func TestResolveCancelledContext(t *testing.T) {
	stub := &stubSource{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Resolve(ctx, stub, Policy{},
		Requirement{Name: "model-gateway-api-key", Consumer: "runtime", File: "a.pem"})
	requireFault(t, err, codeSecretCancelled, faults.CategoryCancelled)
	if stub.calls != 0 {
		t.Fatalf("a cancelled context must stop resolution before the source, calls=%d", stub.calls)
	}
}

func TestResolveStrictPermissionsAudit(t *testing.T) {
	cases := []struct {
		label    string
		mode     os.FileMode
		strict   bool
		wantCode string
	}{
		{"strict rejects group and other readable", 0o644, true, codeSecretFilePermissions},
		{"strict rejects group readable", 0o640, true, codeSecretFilePermissions},
		{"strict rejects world writable", 0o602, true, codeSecretFilePermissions},
		{"strict accepts owner-only", 0o600, true, ""},
		{"strict accepts owner read-only", 0o400, true, ""},
		{"lenient policy accepts group readable", 0o644, false, ""},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		full := filepath.Join(dir, "k.pem")
		if err := os.WriteFile(full, []byte(canaryMaterial+"\n"), 0o600); err != nil {
			t.Fatalf("could not write secret file: %v", err)
		}
		if err := os.Chmod(full, tc.mode); err != nil {
			t.Fatalf("could not chmod the secret file to %o: %v", tc.mode, err)
		}
		src := NewFileSource(dir)
		policy := Policy{StrictPermissions: tc.strict}
		vault, err := Resolve(context.Background(), src, policy,
			Requirement{Name: "model-gateway-api-key", Consumer: "runtime", File: "k.pem"})
		if tc.wantCode == "" {
			if err != nil {
				t.Fatalf("%s: resolve must succeed, got %v", tc.label, err)
			}
			scope, scopeErr := vault.For("runtime")
			if scopeErr != nil {
				t.Fatalf("%s: scope failed: %v", tc.label, scopeErr)
			}
			secret, secretErr := scope.Secret("model-gateway-api-key")
			if secretErr != nil {
				t.Fatalf("%s: granted secret failed: %v", tc.label, secretErr)
			}
			useAll(t, secret, canaryMaterial)
			continue
		}
		f := requireFault(t, err, tc.wantCode, faults.CategoryResource)
		if !strings.Contains(f.Error(), "k.pem") {
			t.Fatalf("%s: detail must carry the audited path, got %s", tc.label, f.Error())
		}
		requireNoCanary(t, f.Error())
	}
}

func TestResolveStrictPermissionsMissingFile(t *testing.T) {
	dir := t.TempDir()
	src := NewFileSource(dir)
	_, err := Resolve(context.Background(), src, Policy{StrictPermissions: true},
		Requirement{Name: "model-gateway-api-key", Consumer: "runtime", File: "absent.pem"})
	f := requireFault(t, err, codeSecretUnavailable, faults.CategoryResource)
	if !strings.Contains(f.Error(), "absent.pem") {
		t.Fatalf("audit of a missing file must carry the path, got %s", f.Error())
	}
}

func TestResolveFileSourceEndToEnd(t *testing.T) {
	dir := t.TempDir()
	writeSecretFile(t, dir, "model-gateway-api-key.pem", canaryMaterial)
	writeSecretFile(t, dir, "service-token.pem", canaryMaterial+"\n")
	vault, err := Resolve(context.Background(), NewFileSource(dir),
		Policy{StrictPermissions: true},
		Requirement{Name: "model-gateway-api-key", Consumer: "runtime", File: "model-gateway-api-key.pem"},
		Requirement{Name: "service-token", Consumer: "modelgateway", File: "service-token.pem"},
	)
	if err != nil {
		t.Fatalf("end-to-end resolve failed: %v", err)
	}
	runtimeScope, err := vault.For("runtime")
	if err != nil {
		t.Fatalf("runtime scope failed: %v", err)
	}
	if names := runtimeScope.Names(); len(names) != 1 || names[0] != "model-gateway-api-key" {
		t.Fatalf("runtime scope names = %v", names)
	}
	gatewayScope, err := vault.For("modelgateway")
	if err != nil {
		t.Fatalf("modelgateway scope failed: %v", err)
	}
	if _, err := gatewayScope.Secret("model-gateway-api-key"); err == nil {
		t.Fatal("a scope must not reach another consumer's credential")
	} else {
		requireFault(t, err, codeSecretNotGranted, faults.CategoryAuthorization)
	}
	secret, err := gatewayScope.Secret("service-token")
	if err != nil {
		t.Fatalf("own credential must be reachable: %v", err)
	}
	useAll(t, secret, canaryMaterial)
}

func TestVaultForUnknownConsumerListsKnownConsumers(t *testing.T) {
	dir := t.TempDir()
	writeSecretFile(t, dir, "a.pem", canaryMaterial)
	writeSecretFile(t, dir, "b.pem", canaryMaterial)
	writeSecretFile(t, dir, "c.pem", canaryMaterial)
	vault, err := Resolve(context.Background(), NewFileSource(dir), Policy{},
		Requirement{Name: "model-gateway-api-key", Consumer: "modelgateway", File: "a.pem"},
		Requirement{Name: "service-token", Consumer: "runtime", File: "b.pem"},
		// A second requirement for the same consumer must not list that
		// consumer twice in a SCOPE-UNKNOWN detail.
		Requirement{Name: "another-token", Consumer: "runtime", File: "c.pem"},
	)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	_, err = vault.For("observability")
	f := requireFault(t, err, codeScopeUnknown, faults.CategoryAuthorization)
	for _, known := range []string{"modelgateway", "runtime"} {
		if !strings.Contains(f.Detail(), known) {
			t.Fatalf("SCOPE-UNKNOWN detail must list known consumer %q, got %q", known, f.Detail())
		}
	}
	if strings.Count(f.Detail(), "runtime") != 1 {
		t.Fatalf("SCOPE-UNKNOWN detail must list each consumer once, got %q", f.Detail())
	}
	// The empty consumer is also unknown, not an error path of its own.
	_, err = vault.For("")
	requireFault(t, err, codeScopeUnknown, faults.CategoryAuthorization)
}

func TestScopeSecretGrantsAndDenials(t *testing.T) {
	dir := t.TempDir()
	writeSecretFile(t, dir, "a.pem", canaryMaterial)
	writeSecretFile(t, dir, "b.pem", canaryMaterial)
	vault, err := Resolve(context.Background(), NewFileSource(dir), Policy{},
		Requirement{Name: "model-gateway-api-key", Consumer: "runtime", File: "a.pem"},
		Requirement{Name: "service-token", Consumer: "modelgateway", File: "b.pem"},
	)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	scope, err := vault.For("runtime")
	if err != nil {
		t.Fatalf("runtime scope failed: %v", err)
	}
	secret, err := scope.Secret("model-gateway-api-key")
	if err != nil {
		t.Fatalf("own grant must be reachable: %v", err)
	}
	useAll(t, secret, canaryMaterial)
	// Another consumer's credential is an authorization refusal even though
	// the vault holds it, and so is a name nobody declared.
	for _, absent := range []string{"service-token", "never-declared"} {
		_, err := scope.Secret(absent)
		f := requireFault(t, err, codeSecretNotGranted, faults.CategoryAuthorization)
		if !strings.Contains(f.Detail(), absent) || !strings.Contains(f.Detail(), "runtime") {
			t.Fatalf("SECRET-NOT-GRANTED detail must carry the name and the consumer, got %q", f.Detail())
		}
	}
}

func TestScopeNamesSorted(t *testing.T) {
	dir := t.TempDir()
	for _, leaf := range []string{"c.pem", "a.pem", "b.pem"} {
		writeSecretFile(t, dir, leaf, canaryMaterial)
	}
	vault, err := Resolve(context.Background(), NewFileSource(dir), Policy{},
		Requirement{Name: "z-key", Consumer: "runtime", File: "c.pem"},
		Requirement{Name: "a-key", Consumer: "runtime", File: "a.pem"},
		Requirement{Name: "m-key", Consumer: "runtime", File: "b.pem"},
	)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	scope, err := vault.For("runtime")
	if err != nil {
		t.Fatalf("runtime scope failed: %v", err)
	}
	want := []string{"a-key", "m-key", "z-key"}
	got := scope.Names()
	if len(got) != len(want) {
		t.Fatalf("Names = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Names = %v, want %v (sorted)", got, want)
		}
	}
}
