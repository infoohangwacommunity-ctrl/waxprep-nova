package secrets

import (
	"strings"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

func TestRequirementValidateAcceptsFileAndEnvForms(t *testing.T) {
	fileReq := Requirement{Name: "model-gateway-api-key", Consumer: "runtime", File: "model-gateway-api-key.pem"}
	if err := fileReq.Validate(); err != nil {
		t.Fatalf("file-backed requirement must validate: %v", err)
	}
	envReq := Requirement{Name: "model-gateway-api-key", Consumer: "runtime"}
	if err := envReq.Validate(); err != nil {
		t.Fatalf("environment requirement (empty File) must validate: %v", err)
	}
	nested := Requirement{Name: "service-token", Consumer: "modelgateway", File: "secrets/nested/service-token.pem"}
	if err := nested.Validate(); err != nil {
		t.Fatalf("nested relative file must validate: %v", err)
	}
}

func TestRequirementValidateRejectsMissingIdentity(t *testing.T) {
	cases := []struct {
		label      string
		req        Requirement
		wantDetail string
	}{
		{"empty name", Requirement{Name: "", Consumer: "runtime", File: "k.pem"}, ""},
		{"whitespace name", Requirement{Name: "   \t", Consumer: "runtime", File: "k.pem"}, ""},
		{"empty consumer", Requirement{Name: "model-gateway-api-key", Consumer: "", File: "k.pem"}, "model-gateway-api-key"},
		{"whitespace consumer", Requirement{Name: "model-gateway-api-key", Consumer: " \n ", File: "k.pem"}, "model-gateway-api-key"},
	}
	for _, tc := range cases {
		err := tc.req.Validate()
		f := requireFault(t, err, codeReqInvalidName, faults.CategoryConfiguration)
		if tc.wantDetail != "" && !strings.Contains(f.Detail(), tc.wantDetail) {
			t.Fatalf("%s: REQ-INVALID-NAME detail must carry the name %q, got %q",
				tc.label, tc.wantDetail, f.Detail())
		}
	}
}

func TestRequirementValidateRejectsUnsafePaths(t *testing.T) {
	cases := []struct {
		label string
		file  string
		echo  bool
	}{
		{"absolute path", "/etc/passwd", true},
		{"parent escape", "../outside-root.pem", true},
		{"hidden parent segment", "a/../b.pem", true},
		{"trailing parent", "secrets/..", true},
		{"dot-dot alone", "..", true},
		// A whitespace-only location is not echoed: rendering blank bytes in
		// an operational detail says nothing the code does not already say.
		{"whitespace-only file", "   ", false},
	}
	for _, tc := range cases {
		req := Requirement{Name: "model-gateway-api-key", Consumer: "runtime", File: tc.file}
		err := req.Validate()
		f := requireFault(t, err, codeReqInvalidFile, faults.CategoryConfiguration)
		if tc.echo && !strings.Contains(f.Error(), tc.file) {
			t.Fatalf("%s: REQ-INVALID-FILE detail must carry the rejected path %q, got %s",
				tc.label, tc.file, f.Error())
		}
	}
}
