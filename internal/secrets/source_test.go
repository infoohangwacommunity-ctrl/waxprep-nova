package secrets

import (
	"bytes"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

func TestValidateRequirementsDetectsDuplicates(t *testing.T) {
	err := validateRequirements([]Requirement{
		{Name: "model-gateway-api-key", Consumer: "runtime", File: "a.pem"},
		{Name: "service-token", Consumer: "modelgateway", File: "b.pem"},
		{Name: "model-gateway-api-key", Consumer: "modelgateway", File: "c.pem"},
	})
	f := requireFault(t, err, codeReqDuplicateName, faults.CategoryValidation)
	if !bytes.Contains([]byte(f.Detail()), []byte("model-gateway-api-key")) {
		t.Fatalf("duplicate fault must name the duplicated credential: %q", f.Detail())
	}
}

func TestValidateRequirementsAcceptsCleanSet(t *testing.T) {
	err := validateRequirements([]Requirement{
		{Name: "model-gateway-api-key", Consumer: "runtime", File: "a.pem"},
		{Name: "service-token", Consumer: "runtime"},
	})
	if err != nil {
		t.Fatalf("a clean requirement set must validate, got %v", err)
	}
	if err := validateRequirements(nil); err != nil {
		t.Fatalf("an empty requirement set must validate, got %v", err)
	}
}

func TestValidateRequirementsReportsInvalidFirst(t *testing.T) {
	err := validateRequirements([]Requirement{
		{Name: "model-gateway-api-key", Consumer: "runtime", File: "../escape.pem"},
		{Name: "model-gateway-api-key", Consumer: "modelgateway", File: "b.pem"},
	})
	// The invalid path outranks the duplicate: validation runs before the
	// identity scan, and both run before any I/O.
	if err == nil {
		t.Fatal("an invalid requirement must be refused before any duplicate is considered")
	}
	requireFault(t, err, codeReqInvalidFile, faults.CategoryConfiguration)
}

func TestHasParentSegment(t *testing.T) {
	escaping := []string{"..", "../x", "a/../b", "a/..", "./..", "a//../b"}
	for _, candidate := range escaping {
		if !hasParentSegment(candidate) {
			t.Fatalf("hasParentSegment(%q) = false, want true", candidate)
		}
	}
	// A backslash is a plain filename byte on Linux (the production target),
	// so it must not be treated as a parent escape there.
	safe := []string{"", "k.pem", "a/b.pem", "./k.pem", "a//b.pem", "..k.pem", "a..b", "a/...", `a\..\b`}
	for _, candidate := range safe {
		if hasParentSegment(candidate) {
			t.Fatalf("hasParentSegment(%q) = true, want false", candidate)
		}
	}
}

func TestTrimOneTrailingNewline(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"abc", "abc"},
		{"abc\n", "abc"},
		{"abc\r\n", "abc"},
		{"\n", ""},
		{"\r\n", ""},
		{"abc\n\n", "abc\n"},
		{"abc\r\n\r\n", "abc\r\n"},
		{"abc\r", "abc\r"},
		{"a\nb\n", "a\nb"},
	}
	for _, tc := range cases {
		got := trimOneTrailingNewline([]byte(tc.in))
		if !bytes.Equal(got, []byte(tc.want)) {
			t.Fatalf("trimOneTrailingNewline(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestEnvVarNameMapping(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"model-gateway-api-key", "WAXPREP_SECRET_MODEL_GATEWAY_API_KEY"},
		{"runtime", "WAXPREP_SECRET_RUNTIME"},
		{"service.token", "WAXPREP_SECRET_SERVICE.TOKEN"},
		{"Mixed-Case-Name", "WAXPREP_SECRET_MIXED_CASE_NAME"},
	}
	for _, tc := range cases {
		if got := envVarName(tc.name); got != tc.want {
			t.Fatalf("envVarName(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}
