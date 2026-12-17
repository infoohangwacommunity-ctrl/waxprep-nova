package assurance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testConfig() Config {
	return Config{
		Module:    "github.com/infoohangwacommunity-ctrl/waxprep-nova",
		GoVersion: "1.27.0",
		Toolchain: "go1.27.5",
		Thresholds: Thresholds{
			TestMin:       1,
			ExceptionsMax: 2,
		},
		Coverage: CoverageConfig{PerPackage: map[string]int{
			"internal/contracts":          100,
			"internal/assurance/behavior": 100,
		}},
		Packages: map[string]string{
			"internal/contracts":          "contracts",
			"internal/assurance/behavior": "tooling",
		},
	}
}

func hasRule(findings []Finding, rule RuleID) bool {
	for _, f := range findings {
		if f.Rule == rule {
			return true
		}
	}
	return false
}

func fixture(t *testing.T, parts ...string) string {
	t.Helper()
	root, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	args := append([]string{root}, parts...)
	return filepath.Join(args...)
}

func TestNegativeControlsDetector(t *testing.T) {
	t.Parallel()
	cases := []struct {
		file string
		rule RuleID
	}{
		{"vocab_list.go", RuleDetList},
		{"switch_words.go", RuleDetSwitch},
		{"regex_words.go", RuleDetRegex},
		{"mapfunc.go", RuleDetMapFunc},
		{"encoding_words.go", RuleDetEncoding},
		{"hash_words.go", RuleDetHash},
		{"always_true.go", RuleDetAlwaysTrue},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()
			rel := "internal/assurance/testdata/detector/" + tc.file
			findings := scanDetectorFile(fixture(t, "..", ".."), rel, map[string]bool{})
			if !hasRule(findings, tc.rule) {
				t.Fatalf("expected %s, got %v", tc.rule, findings)
			}
		})
	}
}

func TestNegativeControlTestLeak(t *testing.T) {
	t.Parallel()
	root := fixture(t, "..", "..")
	lits := map[string]bool{"secretphrase": true}
	findings := scanDetectorFile(root, "internal/assurance/testdata/detector/leak/prod.go", lits)
	if !hasRule(findings, RuleDetTestLeak) {
		t.Fatalf("expected test leak finding, got %v", findings)
	}
	findings = scanDetectorFile(root, "internal/assurance/testdata/detector/leak/prod.go", map[string]bool{})
	if len(findings) != 0 {
		t.Fatalf("test file must not be scanned: %v", findings)
	}
}

func TestLegitimateFixtureIsClean(t *testing.T) {
	t.Parallel()
	root := fixture(t, "..", "..")
	findings := scanDetectorFile(root, "internal/assurance/testdata/detector/legit.go", map[string]bool{})
	if len(findings) != 0 {
		t.Fatalf("legitimate fixture flagged: %v", findings)
	}
}

func TestDetectorSelfCheck(t *testing.T) {
	t.Parallel()
	root := fixture(t, "..", "..")
	cfg, err := LoadConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	report := Detector(root, cfg, time.Now().UTC())
	if !report.OK() {
		t.Fatalf("detector flags the project itself: %v", report.Findings)
	}
}

func TestHygieneNegativeControls(t *testing.T) {
	t.Parallel()
	root := fixture(t, "..", "..")
	findings := checkOneGoFile(root, "internal/assurance/testdata/hygiene/init_func.go")
	if !hasRule(findings, RuleHygieneInit) || !hasRule(findings, RuleHygieneGlobal) {
		t.Fatalf("expected init and global findings, got %v", findings)
	}
	findings = checkOneGoFile(root, "internal/assurance/testdata/hygiene/weak_test.go")
	if !hasRule(findings, RuleHygieneAssert) {
		t.Fatalf("expected assertion finding, got %v", findings)
	}
	if got := checkFileSet("script.py", "script.py"); !hasRule(got, RuleHygieneLanguage) {
		t.Fatalf("expected banned language, got %v", got)
	}
	if got := checkFileSet("notes/extra.md", "extra.md"); !hasRule(got, RuleHygieneDoc) {
		t.Fatalf("expected extra doc finding, got %v", got)
	}
	if got := checkFileSet("docs/STATUS.md", "STATUS.md"); len(got) != 0 {
		t.Fatalf("guide file flagged: %v", got)
	}
	if got := retiredFindings("x.go", "the Tea"+"cher is here"); !hasRule(got, RuleHygieneRetired) {
		t.Fatalf("expected retired term finding, got %v", got)
	}
	if got := retiredFindings("x.go", "The retired terms list is defined by the checker"); len(got) != 0 {
		t.Fatalf("rule sentence was flagged: %v", got)
	}
}

func TestFormatNegativeControl(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := "package sample\nfunc  f( ) {}\n"
	if err := os.WriteFile(filepath.Join(dir, "bad.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	report := Format(dir)
	if !hasRule(report.Findings, RuleFormat) {
		t.Fatalf("unformatted file passed: %v", report.Findings)
	}
}

func TestArchitectureFailsClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pkgDir := filepath.Join(dir, "internal", "newpkg")
	if err := os.MkdirAll(pkgDir, 0o750); err != nil {
		t.Fatal(err)
	}
	src := "package newpkg\n\nimport _ \"regexp\"\n"
	if err := os.WriteFile(filepath.Join(pkgDir, "main.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	report := Architecture(dir, cfg)
	if !hasRule(report.Findings, RuleArchUnclassified) {
		t.Fatalf("unclassified package passed: %v", report.Findings)
	}
	cfg.Packages["internal/newpkg"] = "intelligence"
	report = Architecture(dir, cfg)
	if !hasRule(report.Findings, RuleArchCapability) {
		t.Fatalf("forbidden import passed: %v", report.Findings)
	}
}

func TestArchitectureCrossComponent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pkgDir := filepath.Join(dir, "internal", "contextintelligence")
	if err := os.MkdirAll(pkgDir, 0o750); err != nil {
		t.Fatal(err)
	}
	src := "package contextintelligence\n\nimport _ \"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/maintutor\"\n"
	if err := os.WriteFile(filepath.Join(pkgDir, "main.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.Packages["internal/contextintelligence"] = "intelligence"
	cfg.Packages["internal/maintutor"] = "intelligence"
	report := Architecture(dir, cfg)
	if !hasRule(report.Findings, RuleArchMatrix) {
		t.Fatalf("cross-component import passed: %v", report.Findings)
	}
}

func TestTestAudit(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	passStream := `{"Action":"run","Package":"p","Test":"TestA"}` + "\n" +
		`{"Action":"pass","Package":"p","Test":"TestA"}` + "\n" +
		`{"Action":"pass","Package":"p"}` + "\n"
	if report := TestAudit(strings.NewReader(passStream), cfg, now); !report.OK() || report.Checked != 1 {
		t.Fatalf("passing stream failed: %v", report.Findings)
	}
	failCases := map[string]string{
		"empty":         "",
		"truncated":     `{"Action":"run","Package":"p","Test":"TestA"}` + "\n",
		"no tests":      `{"Action":"output","Package":"p","Output":"testing: warning: no tests to run\n"}` + "\n" + `{"Action":"pass","Package":"p"}` + "\n",
		"skipped":       `{"Action":"run","Package":"p","Test":"TestA"}` + "\n" + `{"Action":"skip","Package":"p","Test":"TestA"}` + "\n" + `{"Action":"pass","Package":"p"}` + "\n",
		"failed":        `{"Action":"run","Package":"p","Test":"TestA"}` + "\n" + `{"Action":"fail","Package":"p","Test":"TestA"}` + "\n" + `{"Action":"fail","Package":"p"}` + "\n",
		"invalid json":  "not json\n",
		"zero packages": `{"Action":"output","Output":"hi"}` + "\n",
	}
	for name, stream := range failCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if report := TestAudit(strings.NewReader(stream), cfg, now); report.OK() {
				t.Fatal("bad stream passed")
			}
		})
	}
	cfg.Thresholds.TestMin = 5
	if report := TestAudit(strings.NewReader(passStream), cfg, now); !hasRule(report.Findings, RuleTestCount) {
		t.Fatalf("count ratchet did not fire: %v", report.Findings)
	}
}

func TestCoverageGate(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	okProfile := "mode: set\ninternal/contracts/content.go:1.1,2.1 1 1\ninternal/assurance/behavior/behavior.go:1.1,2.1 1 1\n"
	if report := Coverage(strings.NewReader(okProfile), cfg); !report.OK() {
		t.Fatalf("covered package failed: %v", report.Findings)
	}
	badProfile := "mode: set\ninternal/contracts/content.go:1.1,2.1 1 0\ninternal/assurance/behavior/behavior.go:1.1,2.1 1 0\n"
	if report := Coverage(strings.NewReader(badProfile), cfg); !hasRule(report.Findings, RuleCoverage) {
		t.Fatalf("uncovered package passed: %v", report.Findings)
	}
	if report := Coverage(strings.NewReader(""), cfg); report.OK() {
		t.Fatal("empty profile passed")
	}
	if report := Coverage(strings.NewReader("mode: set\n\nmalformed\n"), cfg); report.OK() {
		t.Fatal("malformed profile passed")
	}
}

func TestRatchet(t *testing.T) {
	t.Parallel()
	base := testConfig()
	base.Thresholds.TestMin = 10
	base.Thresholds.CoverageMin = 50
	base.Thresholds.MutationMin = 40
	current := base
	if report := Ratchet(base, current); !report.OK() {
		t.Fatalf("unchanged config failed: %v", report.Findings)
	}
	current.Thresholds.TestMin = 5
	if report := Ratchet(base, current); !hasRule(report.Findings, RuleRatchet) {
		t.Fatal("lowered test_min passed")
	}
	current = base
	current.Exceptions = append(current.Exceptions, Exception{Rule: RuleCoverage, Path: "x"})
	if report := Ratchet(base, current); !hasRule(report.Findings, RuleRatchet) {
		t.Fatal("added exception passed")
	}
	current = base
	current.Coverage.PerPackage = map[string]int{"internal/contracts": 50}
	current.Coverage.PerPackage["internal/assurance/behavior"] = 50
	if report := Ratchet(base, current); !hasRule(report.Findings, RuleRatchet) {
		t.Fatal("lowered package coverage passed")
	}
}

func TestExceptionsExpire(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	cfg.Exceptions = []Exception{{Rule: RuleCoverage, Path: "x", Reason: "r", Owner: "o", Expires: "2026-01-01"}}
	if got := ValidateExceptions(cfg, now); !hasRule(got, RuleException) {
		t.Fatalf("expired exception passed: %v", got)
	}
	cfg.Exceptions[0].Expires = "2027-01-01"
	if got := ValidateExceptions(cfg, now); len(got) != 0 {
		t.Fatalf("valid exception failed: %v", got)
	}
	findings := []Finding{{Rule: RuleCoverage, Path: "x"}}
	if kept := ApplyExceptions(cfg, findings, now); len(kept) != 0 {
		t.Fatalf("exception not applied: %v", kept)
	}
	cfg.Exceptions[0].Owner = ""
	if got := ValidateExceptions(cfg, now); !hasRule(got, RuleException) {
		t.Fatalf("exception without owner passed: %v", got)
	}
}

func TestConfigParsing(t *testing.T) {
	t.Parallel()
	if _, err := ParseConfig([]byte("not json")); err == nil {
		t.Fatal("bad json accepted")
	}
	if _, err := ParseConfig([]byte(`{}`)); err == nil {
		t.Fatal("config without module accepted")
	}
	cfg, err := ParseConfig([]byte(`{"module":"m"}`))
	if err != nil || cfg.Packages == nil {
		t.Fatalf("minimal config failed: %v", err)
	}
	if _, err := LoadConfig(t.TempDir()); err == nil {
		t.Fatal("missing config accepted")
	}
}

func TestWorkflowNegativeControls(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	wfDir := filepath.Join(dir, ".github", "workflows")
	if err := os.MkdirAll(wfDir, 0o750); err != nil {
		t.Fatal(err)
	}
	bad := `name: bad
on: [pull_request]
permissions:
  contents: read
concurrency: x
timeout-minutes: 5
jobs:
  a:
    steps:
      - uses: actions/checkout@v4
        with:
          persist-credentials: false
      - run: echo hi || true
      - run: echo hi
        continue-on-error: true
      - run: set +e; echo hi
`
	if err := os.WriteFile(filepath.Join(wfDir, "ci.yml"), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	report := Workflows(dir)
	for _, want := range []RuleID{RuleWorkflow} {
		if !hasRule(report.Findings, want) {
			t.Fatalf("bad workflow passed: %v", report.Findings)
		}
	}
	good := `name: CI
on: [pull_request]
permissions:
  contents: read
concurrency: x
jobs:
  gate:
    if: always()
    timeout-minutes: 5
    steps:
      - uses: actions/checkout@11d5960a326750d5838078e36cf38b85af677262 # v4.4.0
        with:
          persist-credentials: false
`
	if err := os.WriteFile(filepath.Join(wfDir, "ci.yml"), []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if report := Workflows(dir); !report.OK() {
		t.Fatalf("good workflow failed: %v", report.Findings)
	}
}

func TestSourceGatesOnRepository(t *testing.T) {
	t.Parallel()
	root := fixture(t, "..", "..")
	cfg, err := LoadConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	for _, report := range []Report{
		Format(root),
		Hygiene(root, cfg),
		Architecture(root, cfg),
		Workflows(root),
		Detector(root, cfg, now),
	} {
		if !report.OK() {
			t.Errorf("%s failed on repository: %v", report.Gate, report.Findings)
		}
	}
}

func TestRetiredTermsOnRepository(t *testing.T) {
	t.Parallel()
	root := fixture(t, "..", "..")
	report := Hygiene(root, testConfig())
	for _, f := range report.Findings {
		if f.Rule == RuleHygieneRetired {
			t.Errorf("retired term finding: %v", f)
		}
	}
}
