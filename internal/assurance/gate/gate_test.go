package gate_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

func testContract(t *testing.T) *gate.Contract {
	t.Helper()
	return &gate.Contract{
		SchemaVersion:  gate.SchemaVersion,
		RequiredChecks: []string{"test-evidence", "architecture"},
		ProtectedPaths: []gate.ProtectedPath{
			{Path: ".github/workflows/**", Reason: "CI definitions govern every gate"},
			{Path: ".wax/assurance.json", Reason: "assurance contract"},
			{Path: "internal/assurance/hardcoding/**", Reason: "detector implementation"},
		},
	}
}

func pass(name string) gate.CheckResult {
	return gate.CheckResult{Name: name, Status: gate.StatusPass}
}

func TestEvaluatePassesWhenEveryRequiredCheckPasses(t *testing.T) {
	t.Parallel()
	c := testContract(t)
	got, err := gate.Evaluate(context.Background(), c, []gate.CheckResult{pass("test-evidence"), pass("architecture")})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if !got.Passed {
		t.Fatalf("want pass, got %+v", got)
	}
	if len(got.Missing) != 0 || len(got.Failed) != 0 || len(got.Reasons) != 0 {
		t.Fatalf("unexpected failures: %+v", got)
	}
}

func TestEvaluateIgnoresExtraResults(t *testing.T) {
	t.Parallel()
	c := testContract(t)
	got, err := gate.Evaluate(context.Background(), c, []gate.CheckResult{
		pass("test-evidence"),
		pass("architecture"),
		{Name: "not-required", Status: gate.StatusFail},
	})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if !got.Passed {
		t.Fatalf("non-required failure must not fail the gate: %+v", got)
	}
}

func TestEvaluateFailsOnMissingRequiredCheck(t *testing.T) {
	t.Parallel()
	got, err := gate.Evaluate(context.Background(), testContract(t), []gate.CheckResult{pass("test-evidence")})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if got.Passed {
		t.Fatal("missing required check must fail closed")
	}
	if len(got.Missing) != 1 || got.Missing[0] != "architecture" {
		t.Fatalf("missing = %v, want [architecture]", got.Missing)
	}
}

func TestEvaluateFailsOnEveryNonPassStatus(t *testing.T) {
	t.Parallel()
	for _, status := range []gate.Status{gate.StatusFail, gate.StatusError, gate.StatusSkipped, gate.StatusCancelled, "", gate.Status("undocumented")} {
		status := status
		t.Run("status="+string(status), func(t *testing.T) {
			t.Parallel()
			got, err := gate.Evaluate(context.Background(), testContract(t), []gate.CheckResult{
				pass("test-evidence"),
				{Name: "architecture", Status: status},
			})
			if err != nil {
				t.Fatalf("Evaluate: %v", err)
			}
			if got.Passed {
				t.Fatalf("status %q must fail the gate", status)
			}
			if len(got.Failed) != 1 || got.Failed[0] != "architecture" {
				t.Fatalf("failed = %v", got.Failed)
			}
		})
	}
}

func TestEvaluateFailsOnDuplicateResults(t *testing.T) {
	t.Parallel()
	got, err := gate.Evaluate(context.Background(), testContract(t), []gate.CheckResult{
		pass("test-evidence"),
		pass("test-evidence"),
		pass("architecture"),
	})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if got.Passed {
		t.Fatal("duplicate result must fail closed: a check cannot pass by reporting twice")
	}
}

func TestEvaluateFindingsOverridePassStatus(t *testing.T) {
	t.Parallel()
	c := testContract(t)
	got, err := gate.Evaluate(context.Background(), c, []gate.CheckResult{
		pass("test-evidence"),
		{Name: "architecture", Status: gate.StatusPass, Findings: []gate.Finding{
			{Rule: "architecture/unregistered-package", Severity: gate.SeverityHigh, Package: "internal/x", Message: "package is not registered"},
		}},
	})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if got.Passed {
		t.Fatal("a high finding must fail the gate even when the check claims pass")
	}
}

func TestEvaluateSeverityThreshold(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		threshold gate.Severity
		severity  gate.Severity
		wantPass  bool
	}{
		{"default-high-rejects-high", "", gate.SeverityHigh, false},
		{"default-high-rejects-critical", "", gate.SeverityCritical, false},
		{"default-high-allows-medium", "", gate.SeverityMedium, true},
		{"default-high-allows-low", "", gate.SeverityLow, true},
		{"empty-severity-is-high", "", "", false},
		{"low-threshold-rejects-low", gate.SeverityLow, gate.SeverityLow, false},
		{"critical-threshold-allows-high", gate.SeverityCritical, gate.SeverityHigh, true},
		{"critical-threshold-rejects-critical", gate.SeverityCritical, gate.SeverityCritical, false},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := testContract(t)
			c.FailureOnSeverity = tc.threshold
			got, err := gate.Evaluate(context.Background(), c, []gate.CheckResult{
				pass("test-evidence"),
				{Name: "architecture", Status: gate.StatusPass, Findings: []gate.Finding{
					{Rule: "r", Severity: tc.severity, Message: "m"},
				}},
			})
			if err != nil {
				t.Fatalf("Evaluate: %v", err)
			}
			if got.Passed != tc.wantPass {
				t.Fatalf("passed = %v, want %v (reasons: %v)", got.Passed, tc.wantPass, got.Reasons)
			}
		})
	}
}

func TestEvaluateUnknownSeverityFails(t *testing.T) {
	t.Parallel()
	got, err := gate.Evaluate(context.Background(), testContract(t), []gate.CheckResult{
		pass("test-evidence"),
		{Name: "architecture", Status: gate.StatusPass, Findings: []gate.Finding{
			{Rule: "r", Severity: gate.Severity("bogus"), Message: "m"},
		}},
	})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if got.Passed {
		t.Fatal("unknown severity must fail closed")
	}
}

func TestEvaluateEmptyResultsFails(t *testing.T) {
	t.Parallel()
	got, err := gate.Evaluate(context.Background(), testContract(t), nil)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if got.Passed || len(got.Missing) != 2 {
		t.Fatalf("empty results must fail with every check missing: %+v", got)
	}
}

func TestEvaluateRejectsNilContract(t *testing.T) {
	t.Parallel()
	if _, err := gate.Evaluate(context.Background(), nil, nil); err == nil {
		t.Fatal("nil contract must be an error")
	}
}

func TestEvaluateHonoursCancelledContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := gate.Evaluate(ctx, testContract(t), []gate.CheckResult{pass("test-evidence"), pass("architecture")}); err == nil {
		t.Fatal("cancelled context must be an error")
	}
}

func TestDecisionIsDeterministic(t *testing.T) {
	t.Parallel()
	c := testContract(t)
	results := []gate.CheckResult{
		{Name: "architecture", Status: gate.StatusFail},
		{Name: "test-evidence", Status: gate.StatusSkipped},
	}
	first, err := gate.Evaluate(context.Background(), c, results)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	for i := 0; i < 20; i++ {
		next, err := gate.Evaluate(context.Background(), c, results)
		if err != nil {
			t.Fatalf("Evaluate: %v", err)
		}
		if next.Passed != first.Passed || strings.Join(next.Failed, ",") != strings.Join(first.Failed, ",") ||
			strings.Join(next.Reasons, "|") != strings.Join(first.Reasons, "|") {
			t.Fatalf("non-deterministic decision: %+v vs %+v", first, next)
		}
	}
}

func TestContractValidateRejectsMalformedContracts(t *testing.T) {
	t.Parallel()
	mutate := []struct {
		name string
		fn   func(*gate.Contract)
	}{
		{"wrong schema", func(c *gate.Contract) { c.SchemaVersion = 2 }},
		{"no checks", func(c *gate.Contract) { c.RequiredChecks = nil }},
		{"duplicate check", func(c *gate.Contract) { c.RequiredChecks = append(c.RequiredChecks, "architecture") }},
		{"bad check name", func(c *gate.Contract) { c.RequiredChecks = []string{"Test_Evidence"} }},
		{"below minimum checks", func(c *gate.Contract) { c.MinimumRequiredChecks = 5 }},
		{"unknown threshold", func(c *gate.Contract) { c.FailureOnSeverity = "severe" }},
		{"no protected paths", func(c *gate.Contract) { c.ProtectedPaths = nil }},
		{"protected path without reason", func(c *gate.Contract) { c.ProtectedPaths[0].Reason = " " }},
		{"protected path blank", func(c *gate.Contract) { c.ProtectedPaths[0].Path = "" }},
	}
	for _, tc := range mutate {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := testContract(t)
			tc.fn(c)
			if err := c.Validate(); err == nil {
				t.Fatalf("Validate accepted invalid contract: %+v", c)
			}
		})
	}
}

func TestDecodeIsStrict(t *testing.T) {
	t.Parallel()
	valid := `{"schemaVersion":1,"requiredChecks":["architecture"],"protectedPaths":[{"path":".wax/**","reason":"policy"}]}`
	if _, err := gate.Decode(strings.NewReader(valid)); err != nil {
		t.Fatalf("valid contract rejected: %v", err)
	}
	cases := map[string]string{
		"unknown field":   `{"schemaVersion":1,"requiredChecks":["architecture"],"protectedPaths":[{"path":".wax/**","reason":"policy"}],"allowBypass":true}`,
		"trailing data":   valid + `{}`,
		"truncated":       `{"schemaVersion":1,"requiredChecks":["architecture"]`,
		"empty":           ``,
		"unknown version": `{"schemaVersion":9,"requiredChecks":["architecture"],"protectedPaths":[{"path":".wax/**","reason":"policy"}]}`,
	}
	for name, doc := range cases {
		if _, err := gate.Decode(strings.NewReader(doc)); err == nil {
			t.Errorf("%s: expected decode error", name)
		}
	}
}

func TestLoadFS(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"assurance.json": &fstest.MapFile{Data: []byte(`{"schemaVersion":1,"requiredChecks":["architecture"],"protectedPaths":[{"path":".wax/**","reason":"policy"}]}`)},
		"empty.json":     &fstest.MapFile{Data: []byte(``)},
	}
	c, err := gate.LoadFS(context.Background(), fsys, "assurance.json")
	if err != nil {
		t.Fatalf("LoadFS: %v", err)
	}
	if len(c.RequiredChecks) != 1 {
		t.Fatalf("unexpected contract: %+v", c)
	}
	if _, err := gate.LoadFS(context.Background(), fsys, "empty.json"); err == nil {
		t.Fatal("empty file must fail to decode")
	}
	if _, err := gate.LoadFS(context.Background(), fsys, "absent.json"); err == nil {
		t.Fatal("absent file must fail")
	}
}

func TestProtects(t *testing.T) {
	t.Parallel()
	c := testContract(t)
	for _, path := range []string{
		".github/workflows/ci.yml",
		".wax/assurance.json",
		"internal/assurance/hardcoding/detector.go",
		"./internal/assurance/hardcoding/nested/x.go",
	} {
		if !c.Protects(path) {
			t.Errorf("Protects(%q) = false, want true", path)
		}
	}
	for _, path := range []string{
		"internal/provenance/provenance.go",
		".waxish/assurance.json",
		".github/workflows-other/ci.yml",
		"README.md",
		"internal/assurance/gate/gate.go",
		"",
	} {
		if c.Protects(path) {
			t.Errorf("Protects(%q) = true, want false", path)
		}
	}
}

func TestProtectsSingleSegmentGlob(t *testing.T) {
	t.Parallel()
	c := testContract(t)
	c.ProtectedPaths = append(c.ProtectedPaths, gate.ProtectedPath{Path: "docs/*.md", Reason: "docs"})
	if !c.Protects("docs/STATUS.md") {
		t.Error("single-segment glob should match a file in docs/")
	}
	if c.Protects("docs/sub/STATUS.md") {
		t.Error("single-segment glob must not cross a directory boundary")
	}
	if c.Protects("docs/STATUS.md.bak") {
		t.Error("glob must match the whole segment")
	}
}

func TestLoadFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := dir + "/assurance.json"
	if err := os.WriteFile(path, []byte(`{"schemaVersion":1,"requiredChecks":["architecture"],"protectedPaths":[{"path":".wax/**","reason":"policy"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := gate.LoadFile(context.Background(), path)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if len(c.RequiredChecks) != 1 {
		t.Fatalf("unexpected contract: %+v", c)
	}
	if _, err := gate.LoadFile(context.Background(), dir+"/missing.json"); err == nil {
		t.Fatal("missing file must fail")
	}
}
