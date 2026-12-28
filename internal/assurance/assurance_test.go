package assurance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test file")
	}
	root, err := filepath.Abs(filepath.Join(filepath.Dir(thisFile), "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repo root not found: %v", err)
	}
	return root
}

func hasRule(res gate.CheckResult, rule string) bool {
	for _, f := range res.Findings {
		if f.Rule == rule {
			return true
		}
	}
	return false
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// ---- format canary ----

func TestFormatCanary(t *testing.T) {
	root := writeTree(t, map[string]string{
		"cmd/sample/main.go": "package main\n\nfunc main() {\nx := 1\n_ = x\n}\n",
	})
	res := CheckFormat(context.Background(), root)
	if res.Status != gate.StatusFail || !hasRule(res, RuleFormatNotGofmt) {
		t.Fatalf("badly formatted source must fail the format gate: %+v", res)
	}
}

// ---- hygiene canaries ----

func TestHygieneCanaries(t *testing.T) {
	cfg := &Config{}
	cases := []struct {
		name  string
		files map[string]string
		rule  string
	}{
		{
			name: "init function",
			files: map[string]string{
				"pkg/a.go": "package pkg\n\nimport \"fmt\"\n\nfunc init() {\n\tfmt.Println(\"boot\")\n}\n",
			},
			rule: RuleHygieneInit,
		},
		{
			name: "globally written state",
			files: map[string]string{
				"pkg/a.go": "package pkg\n\nvar count int\n\nfunc bump() {\n\tcount++\n}\n",
			},
			rule: RuleHygieneGlobal,
		},
		{
			name: "assertion-free test",
			files: map[string]string{
				"pkg/a.go":      "package pkg\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n",
				"pkg/a_test.go": "package pkg\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tAdd(1, 2)\n\tt.Log(\"ran\")\n}\n",
			},
			rule: RuleHygieneTestAssert,
		},
		{
			name: "retired role name",
			files: map[string]string{
				// The fixture is assembled from pieces so this test file
				// itself never contains the contiguous retired term.
				"pkg/a.go": "package pkg\n\n// " + "Tea" + "che handles the old role.\nfunc Old() {}\n",
			},
			rule: RuleHygieneRetiredTerm,
		},
		{
			name: "testing import in production",
			files: map[string]string{
				"pkg/a.go": "package pkg\n\nimport \"testing\"\n\nfunc Short() bool {\n\treturn testing.Short()\n}\n",
			},
			rule: RuleHygieneTestingImport,
		},
		{
			name: "context not first",
			files: map[string]string{
				"pkg/a.go": "package pkg\n\nimport \"context\"\n\nfunc Work(name string, ctx context.Context) error {\n\treturn ctx.Err()\n}\n",
			},
			rule: RuleHygieneContextFirst,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			root := writeTree(t, tc.files)
			res := CheckHygiene(context.Background(), root, cfg)
			if res.Status != gate.StatusFail || !hasRule(res, tc.rule) {
				t.Fatalf("hygiene gate must catch %s: %+v", tc.rule, res)
			}
		})
	}
}

func TestHygieneCleanTreePasses(t *testing.T) {
	root := writeTree(t, map[string]string{
		"pkg/a.go":      "package pkg\n\nimport \"context\"\n\n// Add sums two ints.\nfunc Add(ctx context.Context, a, b int) int {\n\t_ = ctx\n\treturn a + b\n}\n",
		"pkg/a_test.go": "package pkg\n\nimport (\n\t\"context\"\n\t\"testing\"\n)\n\nfunc TestAdd(t *testing.T) {\n\tif got := Add(context.Background(), 1, 2); got != 3 {\n\t\tt.Fatalf(\"got %d\", got)\n\t}\n}\n",
	})
	res := CheckHygiene(context.Background(), root, &Config{})
	if res.Status != gate.StatusPass {
		t.Fatalf("clean tree must pass: %+v", res)
	}
}

// ---- architecture canary ----

func TestArchitectureCanaryUnclassified(t *testing.T) {
	root := writeTree(t, map[string]string{
		"cmd/sample/main.go": "// Package main is a sample.\npackage main\n\nfunc main() {}\n",
	})
	cfg := &Config{
		Packages:             map[string]string{"cmd/other": "command"},
		Embeds:               map[string]string{},
		ProvenanceAccessFile: ".wax/provenance-access.json",
	}
	res := CheckArchitecture(context.Background(), root, ModulePath, cfg)
	if res.Status != gate.StatusFail || !hasRule(res, RuleArchUnclassified) {
		t.Fatalf("unclassified package must fail the architecture gate: %+v", res)
	}
}

func TestArchitectureCanaryNoComment(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/sample/a.go": "package sample\n\nfunc A() {}\n",
	})
	cfg := &Config{
		Packages:             map[string]string{"internal/sample": "application"},
		Embeds:               map[string]string{},
		ProvenanceAccessFile: ".wax/provenance-access.json",
	}
	res := CheckArchitecture(context.Background(), root, ModulePath, cfg)
	if res.Status != gate.StatusFail || !hasRule(res, RuleArchNoComment) {
		t.Fatalf("package without comment must fail the architecture gate: %+v", res)
	}
}

func TestArchitectureCanaryExternalDep(t *testing.T) {
	root := writeTree(t, map[string]string{
		"internal/sample/a.go": "package sample\n\nimport \"golang.org/x/sync/errgroup\"\n\n// A is a sample.\nfunc A() error {\n\t_, err := errgroup.WithContext(nil), error(nil)\n\treturn err\n}\n",
	})
	cfg := &Config{
		Packages:             map[string]string{"internal/sample": "application"},
		Embeds:               map[string]string{},
		ProvenanceAccessFile: ".wax/provenance-access.json",
	}
	res := CheckArchitecture(context.Background(), root, ModulePath, cfg)
	if res.Status != gate.StatusFail || !hasRule(res, RuleArchExternalDep) {
		t.Fatalf("third-party import must fail the architecture gate: %+v", res)
	}
}

// depPolicyTree writes one module with a consumer, a permitted provider, a
// denied provider and an undeclared package, so the dependency-policy rules
// can be exercised against real production imports. Each variant prunes the
// tree to the case under test.
func depPolicyTree(t *testing.T, files map[string]string) string {
	t.Helper()
	fixture := map[string]string{
		"go.mod": "module " + ModulePath + "\n\ngo 1.27\n",
		"internal/consumer/consumer.go": `// Package consumer is a fixture consumer.
package consumer

import "` + ModulePath + `/internal/provider"

// Use exercises a permitted internal dependency.
func Use() string { return provider.Name() }
`,
		"internal/provider/provider.go": `// Package provider is a fixture provider.
package provider

// Name returns the fixture identity.
func Name() string { return "provider" }
`,
		"internal/denied/denied.go": `// Package denied is a fixture provider nobody may import.
package denied

// Name returns the fixture identity.
func Name() string { return "denied" }
`,
		"internal/undeclared/undeclared.go": `// Package undeclared is a fixture package without a policy declaration.
package undeclared

// Name returns the fixture identity.
func Name() string { return "undeclared" }
`,
	}
	for rel, content := range files {
		if content == "" {
			delete(fixture, rel)
			continue
		}
		fixture[rel] = content
	}
	return writeTree(t, fixture)
}

// depPolicyConfig classifies the fixture packages and declares the policy
// variants the dependency-policy tests need.
func depPolicyConfig(t *testing.T, deps map[string][]string) *Config {
	t.Helper()
	return &Config{
		Packages: map[string]string{
			"internal/consumer":   "application",
			"internal/provider":   "application",
			"internal/denied":     "application",
			"internal/undeclared": "application",
		},
		InternalDependencies: deps,
		Embeds:               map[string]string{},
		ProvenanceAccessFile: ".wax/provenance-access.json",
	}
}

// depFinding reports the finding of one rule, if any.
func depFinding(res gate.CheckResult, rule string) *gate.Finding {
	for i, f := range res.Findings {
		if f.Rule == rule {
			return &res.Findings[i]
		}
	}
	return nil
}

// TestArchitectureInternalDependencyPolicy proves the explicit internal
// dependency policy end to end on real production imports: a declared
// dependency passes, an undeclared import fails, a classified package with
// no declaration fails, an import of an executable fails with its own
// message, and the checker does not silently skip unexamined packages.
func TestArchitectureInternalDependencyPolicy(t *testing.T) {
	module := ModulePath

	t.Run("permitted import passes", func(t *testing.T) {
		root := depPolicyTree(t, nil)
		cfg := depPolicyConfig(t, map[string][]string{
			"internal/consumer":   {"internal/provider"},
			"internal/provider":   {},
			"internal/denied":     {},
			"internal/undeclared": {},
		})
		res := CheckArchitecture(context.Background(), root, module, cfg)
		if res.Status != gate.StatusPass {
			t.Fatalf("a declared internal dependency must pass the architecture gate: %+v", res)
		}
	})

	t.Run("undeclared import fails", func(t *testing.T) {
		root := depPolicyTree(t, map[string]string{
			"internal/consumer/consumer.go": `// Package consumer is a fixture consumer.
package consumer

import "` + ModulePath + `/internal/denied"

// Use exercises a dependency the policy does not permit.
func Use() string { return denied.Name() }
`,
		})
		cfg := depPolicyConfig(t, map[string][]string{
			"internal/consumer":   {"internal/provider"},
			"internal/provider":   {},
			"internal/denied":     {},
			"internal/undeclared": {},
		})
		res := CheckArchitecture(context.Background(), root, module, cfg)
		if res.Status != gate.StatusFail {
			t.Fatalf("an import outside the declared policy must fail: %+v", res)
		}
		f := depFinding(res, RuleArchDepDenied)
		if f == nil {
			t.Fatalf("the finding must carry %s: %+v", RuleArchDepDenied, res.Findings)
		}
		if f.Package != "internal/consumer" {
			t.Fatalf("the finding must name the importing package, got %q", f.Package)
		}
		if !strings.Contains(f.Message, "internal/denied") {
			t.Fatalf("the finding must name the denied target, got %q", f.Message)
		}
	})

	t.Run("package without declaration fails", func(t *testing.T) {
		root := depPolicyTree(t, nil)
		cfg := depPolicyConfig(t, map[string][]string{
			"internal/consumer": {"internal/provider"},
			"internal/provider": {},
			"internal/denied":   {},
			// internal/undeclared is classified but carries no declaration.
		})
		res := CheckArchitecture(context.Background(), root, module, cfg)
		if res.Status != gate.StatusFail {
			t.Fatalf("a classified package without a dependency declaration must fail: %+v", res)
		}
		f := depFinding(res, RuleArchDepUndeclared)
		if f == nil {
			t.Fatalf("the finding must carry %s: %+v", RuleArchDepUndeclared, res.Findings)
		}
		if f.Package != "internal/undeclared" {
			t.Fatalf("the finding must name the undeclared package, got %q", f.Package)
		}
		// An undeclared package also has no permits, so its own imports are
		// denied until the policy declares them.
	})

	t.Run("executable import fails", func(t *testing.T) {
		root := depPolicyTree(t, map[string]string{
			"internal/consumer/consumer.go": `// Package consumer is a fixture consumer.
package consumer

import _ "` + ModulePath + `/cmd/tool"

// Use exists so the import is exercised.
func Use() {}
`,
		})
		cfg := depPolicyConfig(t, map[string][]string{
			"internal/consumer":   {"internal/provider"},
			"internal/provider":   {},
			"internal/denied":     {},
			"internal/undeclared": {},
		})
		res := CheckArchitecture(context.Background(), root, module, cfg)
		if res.Status != gate.StatusFail {
			t.Fatalf("an import of a cmd package must fail: %+v", res)
		}
		f := depFinding(res, RuleArchDepDenied)
		if f == nil {
			t.Fatalf("the finding must carry %s: %+v", RuleArchDepDenied, res.Findings)
		}
		if !strings.Contains(f.Message, "cmd package") {
			t.Fatalf("an executable import must carry the executable message, got %q", f.Message)
		}
	})

	t.Run("no package is skipped", func(t *testing.T) {
		root := depPolicyTree(t, map[string]string{
			"internal/consumer/consumer.go": `// Package consumer is a fixture consumer.
package consumer

import "` + ModulePath + `/internal/provider"

// Use exercises the permitted dependency.
func Use() string { return provider.Name() }
`,
			"internal/provider/provider.go": `// Package provider is a fixture provider.
package provider

import "` + ModulePath + `/internal/denied"

// Name returns the fixture identity.
func Name() string { return "provider/" + denied.Name() }
`,
		})
		cfg := depPolicyConfig(t, map[string][]string{
			"internal/consumer":   {"internal/provider"},
			"internal/provider":   {},
			"internal/denied":     {},
			"internal/undeclared": {},
		})
		res := CheckArchitecture(context.Background(), root, module, cfg)
		f := depFinding(res, RuleArchDepDenied)
		if f == nil {
			t.Fatalf("the middle package's undeclared import must be a finding: %+v", res.Findings)
		}
		if f.Package != "internal/provider" {
			t.Fatalf("the finding must name the package that owns the violation, got %q", f.Package)
		}
		for _, finding := range res.Findings {
			if finding.Package != "internal/provider" {
				t.Fatalf("a clean package must not collect another package's finding: %+v", finding)
			}
		}
	})
}

// TestConfigInternalDependenciesValidation proves the dependency policy's
// strict configuration rules: every classified package needs an explicit
// declaration, and an invalid reference is a load fault, never a guess.
func TestConfigInternalDependenciesValidation(t *testing.T) {
	base := func(deps string) string {
		doc := `{
  "schemaVersion": 7,
  "requiredChecks": ["format", "hygiene"],
  "suites": {"ci": ["format", "hygiene"], "nightly": ["race"]},
  "protectedPaths": [{"path": ".wax/**", "reason": "governed"}],
  "packages": {"internal/a": "tooling", "internal/b": "tooling"},
  "coverage": {"internal/a": 50, "internal/b": 50},
  "mutation": {},
  "embeds": {},
  "provenanceAccessFile": ".wax/provenance-access.json",
  "transportPackages": [],
  "tableOwnership": {"probe_records": "internal/a"}, "studentTables": {},
  "internalDependencies": __DEPS__,
  "dependencies": {},
  "exceptions": [],
  "maxExceptions": 4
}`
		if deps == "" {
			// The absent-map case removes the field entirely: the document
			// must stay valid JSON while the policy declaration is missing.
			return strings.Replace(doc, "  \"internalDependencies\": __DEPS__,\n", "", 1)
		}
		return strings.Replace(doc, "__DEPS__", deps, 1)
	}
	cases := []struct {
		name string
		deps string
		want string
	}{
		{"valid declarations", `{"internal/a": [], "internal/b": ["internal/a"]}`, ""},
		{"absent map", "", "internalDependencies must not be empty"},
		{"empty map", `{}`, "no dependency declaration"},
		{"classified package missing", `{"internal/a": []}`, "no dependency declaration"},
		{"unclassified key", `{"internal/a": [], "internal/b": [], "internal/ghost": []}`, "package is not classified"},
		{"unclassified target", `{"internal/a": ["internal/ghost"], "internal/b": []}`, "not a classified package"},
		{"executable target", `{"internal/a": ["cmd/waxcheck"], "internal/b": []}`, "nothing may depend on a cmd package"},
		{"self reference", `{"internal/a": ["internal/a"], "internal/b": []}`, "never depends on itself"},
		{"duplicate target", `{"internal/a": ["internal/b", "internal/b"], "internal/b": []}`, "declared twice"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeConfig(strings.NewReader(base(tc.deps)))
			if tc.want == "" {
				if err != nil {
					t.Fatalf("a valid dependency policy must load: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("policy %s must fail with %q, got %v", tc.deps, tc.want, err)
			}
		})
	}
}

func coverageConfig() *Config {
	return &Config{
		Packages: map[string]string{
			"internal/good":    "tooling",
			"internal/low":     "tooling",
			"internal/gone":    "tooling",
			"internal/nofloor": "tooling",
		},
		Coverage: map[string]float64{
			"internal/good": 50,
			"internal/low":  90,
			"internal/gone": 50,
		},
	}
}

// ---- provenance boundary canaries ----

// plainContentConfig classifies internal/app with the given profile.
func plainContentConfig(t *testing.T, profile string) *Config {
	t.Helper()
	cfg, err := DecodeConfig(strings.NewReader(fmt.Sprintf(`{
  "schemaVersion": 7,
  "requiredChecks": ["format", "hygiene"],
  "suites": {"ci": ["format", "hygiene"], "nightly": ["race", "fuzz"]},
  "protectedPaths": [{"path": ".wax/**", "reason": "governed"}],
  "packages": {"internal/app": %q},
  "coverage": {"internal/app": 50},
  "mutation": {},
  "embeds": {},
  "provenanceAccessFile": ".wax/provenance-access.json",
  "transportPackages": [],
  "tableOwnership": {"probe_records": "internal/app"},
  "studentTables": {},
  "internalDependencies": {"internal/app": []},
  "dependencies": {},
  "exceptions": [],
  "maxExceptions": 4
}`, profile)))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// plainContentModule is a module whose application component mixes
// plain-string content parameter and struct field with declared types.
func plainContentModule(t *testing.T, withPlain bool) string {
	t.Helper()
	app := `// Package app is a fixture component for the boundary canaries.
package app

// ContentType is a declared distinct technical type.
type ContentType string

func HandleTyped(text ContentType) error { return nil }

type payload struct {
        Text ContentType
}
`
	if withPlain {
		app = `// Package app is a fixture component for the boundary canaries.
package app

// ContentType is a declared distinct technical type.
type ContentType string

func HandleTyped(text ContentType) error { return nil }

func Handle(msg string) error { return nil }

type payload struct {
        Text ContentType
        Message string
}
`
	}
	return writeTree(t, map[string]string{
		"go.mod":              "module tmpapp\n\ngo 1.27\n",
		"internal/app/app.go": app,
	})
}

// TestArchitecturePlainContentParams proves a component package that carries
// student content cannot receive it as a plain string: content-shaped
// parameter and struct-field names must use declared types, and the rule
// stays silent for tooling packages and for declared distinct types.
func TestArchitecturePlainContentParams(t *testing.T) {
	root := plainContentModule(t, true)

	res := CheckArchitecture(context.Background(), root, "tmpapp", plainContentConfig(t, "application"))
	if res.Status != gate.StatusFail || !hasRule(res, RuleArchPlainContent) {
		t.Fatalf("plain-string content parameters must fail in application packages: %+v", res)
	}

	res = CheckArchitecture(context.Background(), root, "tmpapp", plainContentConfig(t, "tooling"))
	if res.Status != gate.StatusPass {
		t.Fatalf("tooling packages handle technical strings and must stay clean: %+v", res)
	}

	clean := plainContentModule(t, false)
	res = CheckArchitecture(context.Background(), clean, "tmpapp", plainContentConfig(t, "application"))
	if res.Status != gate.StatusPass {
		t.Fatalf("declared distinct types are the sanctioned pattern and must pass: %+v", res)
	}
}

// ---- coverage canaries ----

func TestCoverageCanaries(t *testing.T) {
	profile := "mode: set\n" +
		"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/good/a.go:10.20,11.10 4 1\n" +
		"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/good/a.go:15.20,16.10 4 0\n" +
		"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/low/a.go:10.20,11.10 10 1\n" +
		"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/low/a.go:15.20,16.10 90 0\n"
	path := filepath.Join(t.TempDir(), "cover.out")
	if err := os.WriteFile(path, []byte(profile), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := coverageConfig()
	res := CheckCoverage(context.Background(), cfg, path)
	if res.Status != gate.StatusFail {
		t.Fatal("coverage gate must fail on a low floor")
	}
	if !hasRule(res, RuleCoverageFloor) {
		t.Fatalf("low coverage must fire COV-FLOOR: %+v", res)
	}
	if !hasRule(res, RuleCoverageMissing) {
		t.Fatalf("missing evidence must fire COV-MISSING: %+v", res)
	}
	if !hasRule(res, RuleCoverageNoFloor) {
		t.Fatalf("internal package without a floor must fire COV-NOFLOOR: %+v", res)
	}
}

func TestCoverageGoodProfilePasses(t *testing.T) {
	profile := "mode: set\n" +
		"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/good/a.go:10.20,11.10 8 1\n"
	path := filepath.Join(t.TempDir(), "cover.out")
	if err := os.WriteFile(path, []byte(profile), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{
		Packages: map[string]string{"internal/good": "tooling"},
		Coverage: map[string]float64{"internal/good": 50},
	}
	res := CheckCoverage(context.Background(), cfg, path)
	if res.Status != gate.StatusPass {
		t.Fatalf("coverage at or above floors must pass: %+v", res)
	}
}

// ---- ratchet canaries ----

func baseConfigForRatchet() *Config {
	return &Config{
		Contract: gate.Contract{
			SchemaVersion:  gate.SchemaVersion,
			RequiredChecks: []string{"format", "hygiene", "architecture"},
			ProtectedPaths: []gate.ProtectedPath{{Path: ".wax/**", Reason: "governed"}},
		},
		Packages:      map[string]string{"internal/a": "tooling"},
		Coverage:      map[string]float64{"internal/a": 80},
		Mutation:      map[string]float64{"internal/a": 50},
		MaxExceptions: 4,
	}
}

func TestRatchetCanaries(t *testing.T) {
	base := baseConfigForRatchet()
	cases := []struct {
		name string
		mut  func(c *Config)
		rule string
	}{
		{
			name: "coverage floor lowered",
			mut:  func(c *Config) { c.Coverage["internal/a"] = 70 },
			rule: RuleRatchetCoverageDown,
		},
		{
			name: "mutation floor lowered",
			mut:  func(c *Config) { c.Mutation["internal/a"] = 40 },
			rule: RuleRatchetMutationDown,
		},
		{
			name: "required check removed",
			mut:  func(c *Config) { c.RequiredChecks = []string{"format", "hygiene"} },
			rule: RuleRatchetCheckRemoved,
		},
		{
			name: "protected path removed",
			mut: func(c *Config) {
				c.ProtectedPaths = []gate.ProtectedPath{{Path: ".github/**", Reason: "governed"}}
			},
			rule: RuleRatchetPathRemoved,
		},
		{
			name: "classification removed",
			mut:  func(c *Config) { delete(c.Packages, "internal/a") },
			rule: RuleRatchetClassRemoved,
		},
		{
			name: "exceptions grew",
			mut: func(c *Config) {
				c.Exceptions = []Exception{
					{Rule: "X", Path: "a", Reason: "r", Owner: "o", Approved: "2026-01-01", Expires: "2099-01-01"},
					{Rule: "Y", Path: "b", Reason: "r", Owner: "o", Approved: "2026-01-01", Expires: "2099-01-01"},
				}
			},
			rule: RuleRatchetExceptionsGrew,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			current := baseConfigForRatchet()
			tc.mut(current)
			res := CheckRatchet(context.Background(), current, base)
			if res.Status != gate.StatusFail || !hasRule(res, tc.rule) {
				t.Fatalf("ratchet must catch %s: %+v", tc.rule, res)
			}
		})
	}
}

func TestRatchetRisingFloorsPass(t *testing.T) {
	base := baseConfigForRatchet()
	current := baseConfigForRatchet()
	current.Coverage["internal/a"] = 90
	current.Mutation["internal/a"] = 60
	res := CheckRatchet(context.Background(), current, base)
	if res.Status != gate.StatusPass {
		t.Fatalf("rising floors must pass: %+v", res)
	}
}

// ---- workflow canaries ----

const goodWorkflow = `name: assurance
on:
  pull_request:
  push:
    branches: [main]
permissions:
  contents: read
jobs:
  build:
    runs-on: ubuntu-latest
    timeout-minutes: 10
    steps:
      - name: Check out source
        uses: actions/checkout@11d5960a326750d5838078e36cf38b85af677262 # v4.4.0
        with:
          persist-credentials: false
      - name: Build
        run: |
          go build ./...
  test:
    runs-on: ubuntu-latest
    timeout-minutes: 10
    steps:
      - name: Check out source
        uses: actions/checkout@11d5960a326750d5838078e36cf38b85af677262 # v4.4.0
        with:
          persist-credentials: false
      - name: Test
        run: go test ./...
  lint:
    runs-on: ubuntu-latest
    timeout-minutes: 10
    steps:
      - name: Check out source
        uses: actions/checkout@11d5960a326750d5838078e36cf38b85af677262 # v4.4.0
        with:
          persist-credentials: false
      - name: Lint
        run: go vet ./...
  gate:
    name: gate
    runs-on: ubuntu-latest
    timeout-minutes: 5
    needs: [build, test, lint]
    if: always()
    steps:
      - name: Decide
        run: |
          echo deciding
`

func TestWorkflowGoodWorkflowPasses(t *testing.T) {
	root := writeTree(t, map[string]string{".github/workflows/ci.yml": goodWorkflow})
	res := CheckWorkflow(context.Background(), root)
	if res.Status != gate.StatusPass {
		t.Fatalf("clean workflow must pass: %+v", res)
	}
}

func TestWorkflowCanaries(t *testing.T) {
	mutate := func(f func(s string) string) string { return f(goodWorkflow) }
	cases := []struct {
		name     string
		workflow string
		rule     string
	}{
		{
			name: "unpinned action",
			workflow: mutate(func(s string) string {
				return strings.Replace(s, "checkout@11d5960a326750d5838078e36cf38b85af677262", "checkout@v4", 1)
			}),
			rule: RuleWorkflowPin,
		},
		{
			name:     "no timeout",
			workflow: mutate(func(s string) string { return strings.Replace(s, "    timeout-minutes: 10", "", 1) }),
			rule:     RuleWorkflowTimeout,
		},
		{
			name: "credentials persisted",
			workflow: mutate(func(s string) string {
				return strings.Replace(s, "persist-credentials: false", "persist-credentials: true", 1)
			}),
			rule: RuleWorkflowCred,
		},
		{
			name: "continue-on-error",
			workflow: mutate(func(s string) string {
				return strings.Replace(s, "  build:\n", "  build:\n    continue-on-error: true\n", 1)
			}),
			rule: RuleWorkflowNoCont,
		},
		{
			name: "pull_request_target",
			workflow: mutate(func(s string) string {
				return strings.Replace(s, "  pull_request:", "  pull_request_target:", 1)
			}),
			rule: RuleWorkflowNoPRT,
		},
		{
			name: "swallowed failure",
			workflow: mutate(func(s string) string {
				return strings.Replace(s, "go build ./...", "go build ./... || true", 1)
			}),
			rule: RuleWorkflowNoSwipe,
		},
		{
			name: "write permission",
			workflow: mutate(func(s string) string {
				return strings.Replace(s, "  contents: read", "  contents: write", 1)
			}),
			rule: RuleWorkflowPerms,
		},
		{
			name: "no aggregate gate",
			workflow: mutate(func(s string) string {
				return strings.Replace(s, "    if: always()", "    if: success()", 1)
			}),
			rule: RuleWorkflowGate,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			root := writeTree(t, map[string]string{".github/workflows/ci.yml": tc.workflow})
			res := CheckWorkflow(context.Background(), root)
			if res.Status != gate.StatusFail || !hasRule(res, tc.rule) {
				t.Fatalf("workflow audit must catch %s: %+v", tc.rule, res)
			}
		})
	}
}

// ---- asset canaries ----

func TestAssetCanaries(t *testing.T) {
	cases := []struct {
		name string
		path string
		data string
		rule string
	}{
		{
			name: "trigger rule in prompt",
			path: ".wax/prompt.txt",
			data: "If the student says confused, classify as needing patience.\n",
			rule: RuleAssetTriggerRule,
		},
		{
			name: "keyword map in config",
			path: ".wax/keywords.json",
			data: `{"rules": [{"trigger": "help me", "category": "support"}, {"trigger": "go faster", "category": "accelerate"}]}`,
			rule: RuleAssetKeywordMap,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			root := writeTree(t, map[string]string{tc.path: tc.data})
			res := CheckAssets(context.Background(), root, &Config{})
			if res.Status != gate.StatusFail || !hasRule(res, tc.rule) {
				t.Fatalf("asset scan must catch %s: %+v", tc.rule, res)
			}
		})
	}
}

func TestAssetLegitimateConfigPasses(t *testing.T) {
	root := writeTree(t, map[string]string{
		".wax/settings.json": `{"retry-count": 3, "timeout-seconds": 30, "pool/size": 8}`,
	})
	res := CheckAssets(context.Background(), root, &Config{})
	if res.Status != gate.StatusPass {
		t.Fatalf("technical configuration must pass: %+v", res)
	}
}

// ---- asset inspection fail-closed ----

// TestAssetInspectionFailsClosed proves an unreadable asset file and an
// unwalkable asset directory are explicit findings, never silent skips: an
// uninspectable implementation asset must not be counted as clean.
func TestAssetInspectionFailsClosed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permissions")
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads through mode bits; permission test is not meaningful")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".wax"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Unreadable file inside a registered root.
	unreadable := filepath.Join(root, ".wax", "sealed.json")
	if err := os.WriteFile(unreadable, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unreadable, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o644) })
	res := CheckAssets(context.Background(), root, &Config{})
	if res.Status != gate.StatusFail || !hasRule(res, RuleAssetInspectError) {
		t.Fatalf("unreadable asset file must fail closed: %+v", res)
	}

	// Unwalkable directory inside a registered root.
	vault := filepath.Join(root, ".wax", "vault")
	if err := os.MkdirAll(vault, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vault, "x.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unreadable, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(vault, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(vault, 0o755) })
	res = CheckAssets(context.Background(), root, &Config{})
	if res.Status != gate.StatusFail || !hasRule(res, RuleAssetInspectError) {
		t.Fatalf("unwalkable asset directory must fail closed: %+v", res)
	}
}

// TestAssetMalformedJSONFailsClosed proves a malformed JSON asset is
// reported instead of being silently downgraded to the text rules.
func TestAssetMalformedJSONFailsClosed(t *testing.T) {
	root := writeTree(t, map[string]string{
		".wax/rules.json": `{"broken": `,
	})
	res := CheckAssets(context.Background(), root, &Config{})
	if res.Status != gate.StatusFail || !hasRule(res, RuleAssetInspectError) {
		t.Fatalf("malformed JSON asset must fail closed: %+v", res)
	}
}

// TestAssetDiscoveryFindsUnregisteredLocations proves the scanner walks the
// whole repository tree, so an asset-like file outside every registered root
// is reported instead of being invisible, and a registered tree stays clean.
func TestAssetDiscoveryFindsUnregisteredLocations(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.mod":                         "module tm\n\ngo 1.27\n",
		"internal/app/seed/prompts.json": `[{"trigger": "a", "category": "b"}, {"trigger": "c", "category": "d"}]`,
	})
	res := CheckAssets(context.Background(), root, &Config{})
	if res.Status != gate.StatusFail || !hasRule(res, RuleAssetUnregistered) {
		t.Fatalf("asset outside the registered roots must be reported: %+v", res)
	}

	clean := writeTree(t, map[string]string{
		"go.mod":             "module tm\n\ngo 1.27\n",
		".wax/settings.json": `{"retry-count": 3}`,
		"README.md":          "# tm\n",
	})
	res = CheckAssets(context.Background(), clean, &Config{})
	if res.Status != gate.StatusPass {
		t.Fatalf("a tree with only registered assets must pass: %+v", res)
	}
}

// ---- config validation canaries ----

func validConfigJSON() string {
	return `{
  "schemaVersion": 7,
  "requiredChecks": ["format", "hygiene"],
  "suites": {"ci": ["format", "hygiene"], "nightly": ["race", "fuzz"]},
  "protectedPaths": [{"path": ".wax/**", "reason": "governed"}],
  "packages": {"internal/a": "tooling"},
  "coverage": {"internal/a": 50},
  "mutation": {},
  "embeds": {},
  "provenanceAccessFile": ".wax/provenance-access.json",
  "transportPackages": [],
  "tableOwnership": {"probe_records": "internal/a"}, "studentTables": {},
  "internalDependencies": {"internal/a": []},
  "dependencies": {},
  "exceptions": [],
  "maxExceptions": 4
}`
}

func TestConfigValidationCanaries(t *testing.T) {
	cases := []struct {
		name string
		json string
	}{
		{"wrong schema", strings.Replace(validConfigJSON(), `"schemaVersion": 7`, `"schemaVersion": 1`, 1)},
		{"unknown profile", strings.Replace(validConfigJSON(), `"internal/a": "tooling"`, `"internal/a": "mystery"`, 1)},
		{"unknown field", strings.Replace(validConfigJSON(), `"maxExceptions": 4`, `"maxExceptions": 4, "extra": true`, 1)},
		{"coverage for unclassified", strings.Replace(validConfigJSON(), `"coverage": {"internal/a": 50}`, `"coverage": {"internal/b": 50}`, 1)},
		{"expired exception", strings.Replace(validConfigJSON(), `"exceptions": []`, `"exceptions": [{"rule": "R", "path": "p", "reason": "r", "owner": "o", "approved": "2026-01-01", "expires": "2026-01-02"}]`, 1)},
		{"unapproved licence", strings.Replace(validConfigJSON(), `"dependencies": {}`, `"dependencies": {"example.invalid/dep": "GPL-3.0-only"}`, 1)},
		{
			"too many exceptions",
			strings.Replace(strings.Replace(validConfigJSON(), `"exceptions": []`,
				`"exceptions": [{"rule": "R", "path": "p", "reason": "r", "owner": "o", "approved": "2026-01-01", "expires": "2099-01-01"}]`, 1), `"maxExceptions": 4`, `"maxExceptions": 0`, 1),
		},
		{"trailing data", validConfigJSON() + "\n{}"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeConfig(strings.NewReader(tc.json)); err == nil {
				t.Fatal("invalid configuration must be rejected")
			}
		})
	}
}

func TestConfigValidDecodes(t *testing.T) {
	cfg, err := DecodeConfig(strings.NewReader(validConfigJSON()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SchemaVersion != SchemaVersion || len(cfg.Packages) != 1 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}

// ---- the repository self-check: every source gate passes on this repo ----

func TestSourceGatesOnRepository(t *testing.T) {
	if testing.Short() {
		t.Skip("repository self-check runs the full gate suite")
	}
	root := repoRoot(t)
	results, err := RunSourceGates(context.Background(), RunOptions{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	for _, res := range results {
		if res.Status != gate.StatusPass {
			t.Fatalf("gate %s failed on the repository:\n%s", res.Name, FormatResults([]gate.CheckResult{res}))
		}
	}
}

// ---- mutation locking, recovery and interruption ----

// mutationModule builds a tiny module whose four mutants are all killed by
// its tests, so a passing run also proves the engine executed end to end.
func mutationModule(t *testing.T) string {
	t.Helper()
	return writeTree(t, map[string]string{
		"go.mod": "module tmpmod\n\ngo 1.27\n\ntoolchain go1.27.5\n",
		"internal/decide/decide.go": `package decide

func Threshold(x int) bool { return x > 10 && x < 100 }

func Same(a, b string) bool { return a == b }
`,
		"internal/decide/decide_test.go": `package decide

import "testing"

func TestThreshold(t *testing.T) {
        cases := map[int]bool{10: false, 50: true, 100: false, 200: false}
        for x, want := range cases {
                if got := Threshold(x); got != want {
                        t.Fatalf("Threshold(%d) = %v, want %v", x, got, want)
                }
        }
}

func TestSame(t *testing.T) {
        if !Same("a", "a") || Same("a", "b") {
                t.Fatal("Same is wrong")
        }
}
`,
	})
}

// mutationConfig sets a floor the fully-killed module beats.
func mutationConfig() *Config {
	return &Config{Mutation: map[string]float64{"internal/decide": 50}}
}

// deadProcessPID returns the PID of a process that already exited, so lock
// files can simulate a crashed holder without PID reuse risk in practice.
func deadProcessPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("reaping helper: %v", err)
	}
	if cmd.Process == nil {
		t.Fatal("no process handle")
	}
	return cmd.Process.Pid
}

func writeMutationMarker(t *testing.T, root string, pid int) {
	t.Helper()
	marker := filepath.Join(root, filepath.FromSlash(mutationMarker))
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		t.Fatal(err)
	}
	lock, err := json.Marshal(mutationLock{PID: pid, Started: "2026-12-21T00:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, lock, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestMutationLockIsExclusive proves a live holder blocks a second run: the
// check-then-create race of the old marker is closed by atomic creation, and
// the second run reports a lock error instead of stacking runs.
func TestMutationLockIsExclusive(t *testing.T) {
	root := mutationModule(t)
	writeMutationMarker(t, root, os.Getpid())
	res := CheckMutation(context.Background(), mutationConfig(), MutationOptions{
		Root: root, MaxMutantsPerPackage: 4, TestTimeout: "2m",
	})
	if res.Status != gate.StatusError || !strings.Contains(res.Detail, "another mutation run holds the lock") {
		t.Fatalf("a live concurrent holder must refuse to run: %+v", res)
	}
}

// TestMutationRecoversInterruptedRun simulates a crash mid-mutant: a dead
// holder, a mutant left on disk, a manifest recording the original hash and
// a valid backup. The next run must restore the file, say so, run the
// mutation suite, pass, and leave no artifacts behind.
func TestMutationRecoversInterruptedRun(t *testing.T) {
	root := mutationModule(t)
	decide := filepath.Join(root, "internal", "decide", "decide.go")
	orig := []byte("package decide\n\nfunc Threshold(x int) bool { return x > 10 && x < 100 }\n\nfunc Same(a, b string) bool { return a == b }\n")
	mutated := []byte("package decide\n\nfunc Threshold(x int) bool { return x >= 10 && x < 100 }\n\nfunc Same(a, b string) bool { return a == b }\n")
	backupRel := mutationBackups + "/000-decide.go.orig"
	if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(mutationBackups)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(backupRel)), orig, 0o644); err != nil {
		t.Fatal(err)
	}
	manifest, err := json.Marshal(mutationManifestDoc{
		Schema: mutationSchema,
		Files:  []mutationFileRecord{{Path: "internal/decide/decide.go", SHA256: fileSHA256Bytes(orig), Backup: backupRel}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(mutationManifest)), manifest, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(decide, mutated, 0o644); err != nil {
		t.Fatal(err)
	}
	writeMutationMarker(t, root, deadProcessPID(t))

	res := CheckMutation(context.Background(), mutationConfig(), MutationOptions{
		Root: root, MaxMutantsPerPackage: 4, TestTimeout: "2m",
	})
	if res.Status != gate.StatusPass {
		t.Fatalf("a recoverable interruption must not fail the run: %+v", res)
	}
	if !strings.Contains(res.Detail, "recovered 1 file(s) from an interrupted run") {
		t.Fatalf("recovery must be reported in the detail: %s", res.Detail)
	}
	restored, err := os.ReadFile(decide)
	if err != nil {
		t.Fatal(err)
	}
	if string(restored) != string(orig) {
		t.Fatalf("tree not restored:\n%s", restored)
	}
	for _, leftover := range []string{mutationMarker, mutationManifest, mutationBackups} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(leftover))); err == nil {
			t.Fatalf("%s must not survive a successful run", leftover)
		}
	}
	_ = fmt.Sprintf
}

// TestMutationUnrecoverableRunFailsClosed proves a run whose interrupted
// state cannot be restored is reported as a failure, never as a successful
// mutation run: the backup is missing and the file is still mutated.
func TestMutationUnrecoverableRunFailsClosed(t *testing.T) {
	root := mutationModule(t)
	decide := filepath.Join(root, "internal", "decide", "decide.go")
	orig := []byte("package decide\n\nfunc Threshold(x int) bool { return x > 10 && x < 100 }\n\nfunc Same(a, b string) bool { return a == b }\n")
	mutated := []byte("package decide\n\nfunc Threshold(x int) bool { return x >= 10 && x < 100 }\n\nfunc Same(a, b string) bool { return a == b }\n")
	manifest, err := json.Marshal(mutationManifestDoc{
		Schema: mutationSchema,
		Files:  []mutationFileRecord{{Path: "internal/decide/decide.go", SHA256: fileSHA256Bytes(orig), Backup: mutationBackups + "/missing.orig"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".wax"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(mutationManifest)), manifest, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(decide, mutated, 0o644); err != nil {
		t.Fatal(err)
	}
	writeMutationMarker(t, root, deadProcessPID(t))

	res := CheckMutation(context.Background(), mutationConfig(), MutationOptions{
		Root: root, MaxMutantsPerPackage: 4, TestTimeout: "2m",
	})
	if res.Status != gate.StatusError || !strings.Contains(res.Detail, "recovery failed") {
		t.Fatalf("an unrestorable interruption must fail closed: %+v", res)
	}
}

// TestMutationStaleLockWithoutManifestIsHealed proves a holder that died
// before any mutation leaves a safe state: the next run removes the stale
// marker, needs no recovery note, and proceeds normally.
func TestMutationStaleLockWithoutManifestIsHealed(t *testing.T) {
	root := mutationModule(t)
	writeMutationMarker(t, root, deadProcessPID(t))
	res := CheckMutation(context.Background(), mutationConfig(), MutationOptions{
		Root: root, MaxMutantsPerPackage: 4, TestTimeout: "2m",
	})
	if res.Status != gate.StatusPass {
		t.Fatalf("a stale lock without a manifest must heal and run: %+v", res)
	}
	if strings.Contains(res.Detail, "recovered") {
		t.Fatalf("nothing was mutated, so nothing should be reported recovered: %s", res.Detail)
	}
}

// ---- supply-chain canaries ----

// TestSBOMZeroDependenciesPasses proves the supply-chain check passes on a
// dependency-free module, emits a valid SPDX 2.3 document and reports the
// module it described.
func TestSBOMZeroDependenciesPasses(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.mod":  "module tmpmod\n\ngo 1.27\n\ntoolchain go1.27.5\n",
		"LICENSE": "TBD by the owner\n",
	})
	res, err := RunSBOM(context.Background(), root, &Config{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Check.Status != gate.StatusPass {
		t.Fatalf("a dependency-free module must pass: %+v", res.Check)
	}
	if !strings.Contains(res.Check.Detail, "tmpmod") || !strings.Contains(res.Check.Detail, "SPDX-2.3") {
		t.Fatalf("unexpected detail: %s", res.Check.Detail)
	}
	var doc struct {
		SPDXVersion string `json:"spdxVersion"`
		DataLicense string `json:"dataLicense"`
		Name        string `json:"name"`
		Packages    []struct {
			Name             string `json:"name"`
			LicenseConcluded string `json:"licenseConcluded"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(res.Doc, &doc); err != nil {
		t.Fatalf("document is not valid JSON: %v", err)
	}
	if doc.SPDXVersion != "SPDX-2.3" || doc.DataLicense != "CC0-1.0" || doc.Name != "tmpmod" {
		t.Fatalf("unexpected SPDX document header: %+v", doc)
	}
	if len(doc.Packages) != 1 || doc.Packages[0].Name != "tmpmod" {
		t.Fatalf("the document must describe exactly the main module: %+v", doc.Packages)
	}
}

// TestSBOMUnapprovedRequireFailsClosed proves a go.mod require without a
// governed approval entry fails the check, and the reverse direction (a
// stale approval without a require) is reported too.
func TestSBOMUnapprovedRequireFailsClosed(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.mod": "module tmpmod\n\ngo 1.27\n\nrequire example.invalid/lib v1.2.3\n",
	})
	res, err := RunSBOM(context.Background(), root, &Config{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Check.Status != gate.StatusFail || !hasRule(res.Check, RuleSBOMUnapprovedRequire) {
		t.Fatalf("an unapproved require must fail closed: %+v", res.Check)
	}

	stale := writeTree(t, map[string]string{
		"go.mod": "module tmpmod\n\ngo 1.27\n",
	})
	res, err = RunSBOM(context.Background(), stale, &Config{Dependencies: map[string]string{"example.invalid/old": "MIT"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Check.Status != gate.StatusFail || !hasRule(res.Check, RuleSBOMStaleApproval) {
		t.Fatalf("a stale approval entry must be reported: %+v", res.Check)
	}
}

// TestSBOMLicencedDependencyPasses proves a governed, licensed dependency
// lands in the document with its approved licence.
func TestSBOMLicencedDependencyPasses(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.mod": "module tmpmod\n\ngo 1.27\n\nrequire (\n\texample.invalid/lib v1.2.3 // indirect\n)\n",
	})
	cfg := &Config{Dependencies: map[string]string{"example.invalid/lib": "BSD-3-Clause"}}
	res, err := RunSBOM(context.Background(), root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Check.Status != gate.StatusPass {
		t.Fatalf("a licensed approval must pass: %+v", res.Check)
	}
	var doc struct {
		Packages []struct {
			Name             string `json:"name"`
			VersionInfo      string `json:"versionInfo"`
			LicenseConcluded string `json:"licenseConcluded"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(res.Doc, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Packages) != 2 {
		t.Fatalf("expected the module and the dependency: %+v", doc.Packages)
	}
	found := false
	for _, pkg := range doc.Packages {
		if pkg.Name == "example.invalid/lib" {
			found = true
			if pkg.VersionInfo != "v1.2.3" || pkg.LicenseConcluded != "BSD-3-Clause" {
				t.Fatalf("dependency package record is wrong: %+v", pkg)
			}
		}
	}
	if !found {
		t.Fatalf("dependency missing from the document: %+v", doc.Packages)
	}
}

// ---- fuzz targets ----

// FuzzCoverageProfile verifies the profile parser never panics on arbitrary
// input.
func FuzzCoverageProfile(f *testing.F) {
	f.Add("mode: set\n")
	f.Add("mode: count\nx.go:1.1,2.2 3 1\n")
	f.Add("garbage")
	f.Add("mode: atomic\n\n\npath/file.go:1.2,3.4 10 0\nother.go:5.6,7.8 1 1\n")
	f.Fuzz(func(t *testing.T, data string) {
		_, _ = parseCoverProfile([]byte(data))
	})
}

// FuzzWorkflowYAML verifies the workflow parser never panics on arbitrary
// YAML-ish input.
func FuzzWorkflowYAML(f *testing.F) {
	f.Add("jobs:\n  a:\n    steps:\n      - run: |\n          go build\n")
	f.Add("on: [push]\njobs: {}")
	f.Add("\t tabbed: value")
	f.Add("- a\n- b\n")
	f.Fuzz(func(t *testing.T, data string) {
		_, _ = parseYAML(data)
	})
}

// FuzzAssetScan verifies the asset scanner never panics on arbitrary files.
func FuzzAssetScan(f *testing.F) {
	f.Add(`{"rules": [{"trigger": "x", "category": "y"}]}`)
	f.Add("if the student says hello")
	f.Add("plain text with no rules")
	f.Add("\x00\x01binary")
	f.Fuzz(func(t *testing.T, data string) {
		res := gate.CheckResult{}
		scanAssetFile(".wax/fuzz.json", []byte(data), nil, &res)
		scanAssetFile(".wax/fuzz.txt", []byte(data), nil, &res)
	})
}

// FuzzDecodeConfig verifies the strict assurance-contract decoder never
// panics on arbitrary input, and that anything it accepts satisfies the
// invariant its validation promises: every classified package carries an
// internal dependency declaration, so an accepted contract can never leave
// a package's dependency policy to guesswork.
func FuzzDecodeConfig(f *testing.F) {
	f.Add(validConfigJSON())
	f.Add(strings.Replace(validConfigJSON(), `"internal/a": []`, `"internal/a": ["internal/a"]`, 1))
	f.Add(strings.Replace(validConfigJSON(), `"internalDependencies": {"internal/a": []},\n  `, "", 1))
	f.Add(`{"schemaVersion": 7, "trailing`)
	f.Add("")
	f.Add("\x00\x01binary")
	f.Add(`{"schemaVersion": 7, "packages": {"internal/a": "tooling"}, "internalDependencies": {"internal/a": ["cmd/x"]}}`)
	f.Fuzz(func(t *testing.T, data string) {
		cfg, err := DecodeConfig(strings.NewReader(data))
		if err != nil {
			return
		}
		for dir := range cfg.Packages {
			if _, declared := cfg.InternalDependencies[dir]; !declared {
				t.Fatalf("an accepted contract must not leave %q without a dependency declaration", dir)
			}
		}
	})
}

// ---- job-level permission elevation canaries ----

// elevatedWorkflow carries the audited job-level permission grant: only the
// contents and pull-requests scopes may ever be elevated, and only to read
// or write. The gate's needs list grows to cover the appended job so the
// aggregate-gate rule stays satisfied.
func elevatedWorkflow() string {
	extended := strings.Replace(goodWorkflow,
		"    needs: [build, test, lint]",
		"    needs: [build, test, lint, release]", 1)
	return extended + `
  release:
    runs-on: ubuntu-latest
    timeout-minutes: 10
    permissions:
      contents: write
      pull-requests: write
    steps:
      - name: Publish
        run: echo publish
`
}

func TestWorkflowJobPermissionElevationPasses(t *testing.T) {
	root := writeTree(t, map[string]string{".github/workflows/bot.yml": elevatedWorkflow()})
	res := CheckWorkflow(context.Background(), root)
	for _, finding := range res.Findings {
		if finding.Rule == RuleWorkflowJobPerm {
			t.Fatalf("governed job elevation must pass, got finding: %+v", finding)
		}
	}
	if res.Status != gate.StatusPass {
		t.Fatalf("workflow with only governed elevation must pass: %+v", res)
	}
}

func TestWorkflowJobPermissionCanaries(t *testing.T) {
	mutate := func(replacement string) string {
		return strings.Replace(elevatedWorkflow(),
			"    permissions:\n      contents: write\n      pull-requests: write\n",
			replacement, 1)
	}
	cases := []struct {
		name     string
		workflow string
	}{
		{"secrets inherit", mutate("    permissions:\n      secrets: inherit\n")},
		{"packages write", mutate("    permissions:\n      packages: write\n")},
		{"admin scope", mutate("    permissions:\n      contents: admin\n")},
		{"deployments write", mutate("    permissions:\n      deployments: write\n")},
		{"id-token write", mutate("    permissions:\n      id-token: write\n")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := writeTree(t, map[string]string{".github/workflows/bot.yml": tc.workflow})
			res := CheckWorkflow(context.Background(), root)
			if res.Status != gate.StatusFail {
				t.Fatalf("ungoverned job elevation must fail")
			}
			found := false
			for _, finding := range res.Findings {
				if finding.Rule == RuleWorkflowJobPerm {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected an %s finding, got %+v", RuleWorkflowJobPerm, res.Findings)
			}
		})
	}
}

// ---- suite validation canaries ----

func suiteConfigJSON(suites string) string {
	return `{
  "schemaVersion": 7,
  "requiredChecks": ["format", "hygiene"],
  "suites": ` + suites + `,
  "protectedPaths": [{"path": ".wax/**", "reason": "governed"}],
  "packages": {"internal/a": "tooling"},
  "coverage": {"internal/a": 50},
  "mutation": {},
  "embeds": {},
  "provenanceAccessFile": ".wax/provenance-access.json",
  "transportPackages": [],
  "tableOwnership": {"probe_records": "internal/a"}, "studentTables": {},
  "internalDependencies": {"internal/a": []},
  "dependencies": {},
  "exceptions": [],
  "maxExceptions": 4
}`
}

func TestSuiteValidationPasses(t *testing.T) {
	cfg, err := DecodeConfig(strings.NewReader(suiteConfigJSON(
		`{"ci": ["format", "hygiene"], "nightly": ["race", "fuzz"]}`)))
	if err != nil {
		t.Fatal(err)
	}
	if checks, ok := cfg.Suite("nightly"); !ok || len(checks) != 2 {
		t.Fatalf("Suite(nightly) = %v, %v", checks, ok)
	}
	if _, ok := cfg.Suite("missing"); ok {
		t.Fatal("Suite must report a missing suite")
	}
}

func TestSuiteValidationCanaries(t *testing.T) {
	cases := []struct {
		name   string
		suites string
	}{
		{"no suites at all", `{}`},
		{"ci missing", `{"nightly": ["race"]}`},
		{"ci drift", `{"ci": ["format"], "nightly": ["race"]}`},
		{"ci superset", `{"ci": ["format", "hygiene", "extra"], "nightly": ["race"]}`},
		{"empty suite", `{"ci": ["format", "hygiene"], "nightly": []}`},
		{"invalid suite name", `{"ci": ["format", "hygiene"], "Nightly": ["race"]}`},
		{"invalid check name", `{"ci": ["format", "hygiene"], "nightly": ["Race"]}`},
		{"duplicate check in suite", `{"ci": ["format", "hygiene"], "nightly": ["race", "race"]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeConfig(strings.NewReader(suiteConfigJSON(tc.suites))); err == nil {
				t.Fatalf("suites %s must fail validation", tc.suites)
			}
		})
	}
}

// ---- governed import boundary canaries ----

func TestApprovedImportsPassArchitecture(t *testing.T) {
	cfg, err := DecodeConfig(strings.NewReader(`{
  "schemaVersion": 7,
  "requiredChecks": ["format", "hygiene"],
  "suites": {"ci": ["format", "hygiene"], "nightly": ["race"]},
  "protectedPaths": [{"path": ".wax/**", "reason": "governed"}],
  "packages": {"internal/app": "tooling"},
  "coverage": {"internal/app": 50},
  "mutation": {},
  "embeds": {},
  "provenanceAccessFile": ".wax/provenance-access.json",
  "transportPackages": [],
  "tableOwnership": {"probe_records": "internal/app"},
  "studentTables": {},
  "internalDependencies": {"internal/app": []},
  "dependencies": {"example.org/lib": "MIT"},
  "exceptions": [],
  "maxExceptions": 4
}`))
	if err != nil {
		t.Fatal(err)
	}
	root := writeTree(t, map[string]string{
		"go.mod": "module example.test/dep\n\ngo 1.27\n",
		"internal/app/app.go": `// Package app consumes an approved third-party module.
package app

import (
        _ "example.org/lib"
        _ "example.org/lib/subpkg"
)

var _ = true
`,
	})
	res := CheckArchitecture(context.Background(), root, "example.test/dep", cfg)
	for _, finding := range res.Findings {
		if finding.Rule == RuleArchExternalDep {
			t.Fatalf("an import of an approved module must not be a finding: %+v", finding)
		}
	}
	// And an unapproved import outside the map must still fail.
	root2 := writeTree(t, map[string]string{
		"go.mod": "module example.test/dep\n\ngo 1.27\n",
		"internal/app/app.go": `// Package app also imports something unapproved.
package app

import (
        _ "example.org/lib"
        _ "other.example.org/pkg"
)

var _ = true
`,
	})
	res2 := CheckArchitecture(context.Background(), root2, "example.test/dep", cfg)
	found := false
	for _, finding := range res2.Findings {
		if finding.Rule == RuleArchExternalDep {
			found = true
		}
	}
	if !found {
		t.Fatal("an unapproved third-party import must be a finding")
	}
}

func TestSchemaVersionMismatchIsTyped(t *testing.T) {
	_, err := DecodeConfig(strings.NewReader(`{"schemaVersion": 2, "requiredChecks": []}`))
	var schemaErr *SchemaVersionMismatch
	if !errors.As(err, &schemaErr) {
		t.Fatalf("decoding an older schema must surface the typed mismatch, got %v", err)
	}
	if schemaErr.Have != 2 || schemaErr.Want != SchemaVersion {
		t.Fatalf("mismatch fields = %d, %d", schemaErr.Have, schemaErr.Want)
	}
	if got := schemaErr.Error(); !strings.Contains(got, "schemaVersion 2") {
		t.Fatalf("error text changed and logs would lose their greppable shape: %q", got)
	}
	// A different load failure stays a plain error, not the tolerated case.
	if errors.As(fmt.Errorf("wrap: %w", errors.New("plain")), &schemaErr) {
		t.Fatal("unrelated errors must not match the typed mismatch")
	}
}
