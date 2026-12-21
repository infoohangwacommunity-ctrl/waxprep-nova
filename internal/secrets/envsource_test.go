package secrets

import (
	"context"
	"strings"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

func TestEnvSourceLoadsMappedVariable(t *testing.T) {
	environ := func() []string {
		return []string{
			"PATH=/usr/bin:/bin",
			"WAXPREP_SECRET_MODEL_GATEWAY_API_KEY=" + canaryMaterial + "\n",
			"UNRELATED=setting",
		}
	}
	src := NewEnvSource(environ)
	fetched, err := src.Fetch(context.Background(),
		[]Requirement{{Name: "model-gateway-api-key", Consumer: "runtime"}})
	if err != nil {
		t.Fatalf("mapped variable must load: %v", err)
	}
	secret, ok := fetched["model-gateway-api-key"]
	if !ok {
		t.Fatal("fetched set missing the requested name")
	}
	if secret.Size() != len(canaryMaterial) {
		t.Fatalf("Size = %d, want %d (one trailing newline trimmed)", secret.Size(), len(canaryMaterial))
	}
	useAll(t, secret, canaryMaterial)
}

func TestEnvSourceMissingVariable(t *testing.T) {
	environ := func() []string { return []string{"UNRELATED=setting"} }
	_, err := NewEnvSource(environ).Fetch(context.Background(),
		[]Requirement{{Name: "model-gateway-api-key", Consumer: "runtime"}})
	f := requireFault(t, err, codeSecretUnavailable, faults.CategoryResource)
	if !strings.Contains(f.Error(), "WAXPREP_SECRET_MODEL_GATEWAY_API_KEY") {
		t.Fatalf("SECRET-UNAVAILABLE detail must carry the variable name, got %s", f.Error())
	}
	requireNoCanary(t, f.Error())
}

func TestEnvSourceEmptyVariable(t *testing.T) {
	cases := []struct {
		label string
		entry string
	}{
		{"empty value", "WAXPREP_SECRET_MODEL_GATEWAY_API_KEY="},
		{"only a newline", "WAXPREP_SECRET_MODEL_GATEWAY_API_KEY=\n"},
		{"only a carriage return and newline", "WAXPREP_SECRET_MODEL_GATEWAY_API_KEY=\r\n"},
	}
	for _, tc := range cases {
		environ := func() []string { return []string{tc.entry} }
		_, err := NewEnvSource(environ).Fetch(context.Background(),
			[]Requirement{{Name: "model-gateway-api-key", Consumer: "runtime"}})
		f := requireFault(t, err, codeSecretEmpty, faults.CategoryResource)
		requireNoCanary(t, f.Error())
		if !strings.Contains(f.Error(), "WAXPREP_SECRET_MODEL_GATEWAY_API_KEY") {
			t.Fatalf("%s: SECRET-EMPTY detail must carry the variable name, got %s", tc.label, f.Error())
		}
	}
}

func TestEnvSourceOversizedVariable(t *testing.T) {
	oversized := strings.Repeat(canaryMaterial+"_", (maxMaterialSize/len(canaryMaterial))+2)
	environ := func() []string {
		return []string{"WAXPREP_SECRET_MODEL_GATEWAY_API_KEY=" + oversized}
	}
	_, err := NewEnvSource(environ).Fetch(context.Background(),
		[]Requirement{{Name: "model-gateway-api-key", Consumer: "runtime"}})
	if err == nil {
		t.Fatal("an oversized environment value must be refused")
	}
	f := requireFault(t, err, codeSecretOversized, faults.CategoryResource)
	requireNoCanary(t, f.Error())
}

func TestEnvSourceIgnoresMalformedEntries(t *testing.T) {
	environ := func() []string {
		return []string{
			"malformed-entry-without-a-separator",
			"WAXPREP_SECRET_MODEL_GATEWAY_API_KEY=first-value",
			"WAXPREP_SECRET_MODEL_GATEWAY_API_KEY=" + canaryMaterial,
			"",
		}
	}
	fetched, err := NewEnvSource(environ).Fetch(context.Background(),
		[]Requirement{{Name: "model-gateway-api-key", Consumer: "runtime"}})
	if err != nil {
		t.Fatalf("malformed neighbours and later duplicate keys must not break loading: %v", err)
	}
	useAll(t, fetched["model-gateway-api-key"], canaryMaterial)
}

func TestEnvSourceNilEnviron(t *testing.T) {
	src := NewEnvSource(nil)
	_, err := src.Fetch(context.Background(),
		[]Requirement{{Name: "model-gateway-api-key", Consumer: "runtime"}})
	if err == nil {
		t.Fatal("a source without an environment function must refuse to fetch")
	}
	requireFault(t, err, codeSecretEnvNil, faults.CategoryInternal)
}

func TestEnvSourceDuplicateRequirements(t *testing.T) {
	environ := func() []string { return []string{"WAXPREP_SECRET_MODEL_GATEWAY_API_KEY=" + canaryMaterial} }
	_, err := NewEnvSource(environ).Fetch(context.Background(), []Requirement{
		{Name: "model-gateway-api-key", Consumer: "runtime"},
		{Name: "model-gateway-api-key", Consumer: "modelgateway"},
	})
	if err == nil {
		t.Fatal("duplicate requirement names must be refused")
	}
	requireFault(t, err, codeReqDuplicateName, faults.CategoryValidation)
}

func TestEnvSourceInvalidRequirement(t *testing.T) {
	environ := func() []string { return nil }
	_, err := NewEnvSource(environ).Fetch(context.Background(),
		[]Requirement{{Name: "", Consumer: "runtime"}})
	if err == nil {
		t.Fatal("an unnamed requirement must be refused")
	}
	requireFault(t, err, codeReqInvalidName, faults.CategoryConfiguration)
}

func TestEnvSourceCancelledContext(t *testing.T) {
	environ := func() []string { return nil }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := NewEnvSource(environ).Fetch(ctx,
		[]Requirement{{Name: "model-gateway-api-key", Consumer: "runtime"}})
	if err == nil {
		t.Fatal("a cancelled context must stop the fetch")
	}
	requireFault(t, err, codeSecretCancelled, faults.CategoryCancelled)
}
