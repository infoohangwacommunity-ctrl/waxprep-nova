package assurance

import (
	"context"
	"os"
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

// ---- coverage canaries ----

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
  "schemaVersion": 2,
  "requiredChecks": ["format", "hygiene"],
  "protectedPaths": [{"path": ".wax/**", "reason": "governed"}],
  "packages": {"internal/a": "tooling"},
  "coverage": {"internal/a": 50},
  "mutation": {},
  "embeds": {},
  "provenanceAccessFile": ".wax/provenance-access.json",
  "transportPackages": [],
  "exceptions": [],
  "maxExceptions": 4
}`
}

func TestConfigValidationCanaries(t *testing.T) {
	cases := []struct {
		name string
		json string
	}{
		{"wrong schema", strings.Replace(validConfigJSON(), `"schemaVersion": 2`, `"schemaVersion": 1`, 1)},
		{"unknown profile", strings.Replace(validConfigJSON(), `"internal/a": "tooling"`, `"internal/a": "mystery"`, 1)},
		{"unknown field", strings.Replace(validConfigJSON(), `"maxExceptions": 4`, `"maxExceptions": 4, "extra": true`, 1)},
		{"coverage for unclassified", strings.Replace(validConfigJSON(), `"coverage": {"internal/a": 50}`, `"coverage": {"internal/b": 50}`, 1)},
		{"expired exception", strings.Replace(validConfigJSON(), `"exceptions": []`, `"exceptions": [{"rule": "R", "path": "p", "reason": "r", "owner": "o", "approved": "2026-01-01", "expires": "2026-01-02"}]`, 1)},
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
