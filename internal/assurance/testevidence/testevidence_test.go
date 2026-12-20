package testevidence_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/testevidence"
)

// event builds one newline-delimited test2json event.
func event(t *testing.T, fields map[string]any) string {
	t.Helper()
	b, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	return string(b) + "\n"
}

func lines(evs ...string) string { return strings.Join(evs, "") }

func pkgEvent(t *testing.T, action, pkg string) string {
	t.Helper()
	return event(t, map[string]any{"Action": action, "Package": pkg})
}

func testEvent(t *testing.T, action, pkg, test string) string {
	t.Helper()
	return event(t, map[string]any{"Action": action, "Package": pkg, "Test": test})
}

func outputEvent(t *testing.T, pkg, text string) string {
	t.Helper()
	return event(t, map[string]any{"Action": "output", "Package": pkg, "Output": text})
}

// ruleSet indexes findings by rule for concise assertions.
func ruleSet(res gate.CheckResult) map[string]gate.Finding {
	out := make(map[string]gate.Finding, len(res.Findings))
	for _, f := range res.Findings {
		if _, ok := out[f.Rule]; !ok {
			out[f.Rule] = f
		}
	}
	return out
}

func rules(res gate.CheckResult) []string {
	out := make([]string, 0, len(res.Findings))
	for _, f := range res.Findings {
		out = append(out, f.Rule)
	}
	return out
}

func requireRule(t *testing.T, res gate.CheckResult, rule string, sev gate.Severity) {
	t.Helper()
	rs := ruleSet(res)
	f, ok := rs[rule]
	if !ok {
		t.Fatalf("expected rule %q, findings: %v", rule, rules(res))
	}
	if sev != "" && f.Severity != sev {
		t.Fatalf("rule %q severity = %q, want %q", rule, f.Severity, sev)
	}
}

func TestAuditCleanPass(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	stream := lines(
		pkgEvent(t, "start", pkg),
		testEvent(t, "run", pkg, "TestOne"),
		testEvent(t, "pass", pkg, "TestOne"),
		pkgEvent(t, "pass", pkg),
	)
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg}})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if len(rep.Packages) != 1 {
		t.Fatalf("packages = %d, want 1", len(rep.Packages))
	}
	got := rep.Packages[0]
	if got.ImportPath != pkg || got.Status != testevidence.PackagePassed || got.TestsRun != 1 || got.TestsPassed != 1 || got.TestsFailed != 0 || got.TestsSkipped != 0 {
		t.Fatalf("unexpected package evidence: %+v", got)
	}
	if rep.MissingFromStream != nil || rep.Unexpected != nil || rep.Incomplete != nil || rep.Truncated || rep.MalformedLines != 0 {
		t.Fatalf("unexpected report anomalies: %+v", rep)
	}
	res := rep.CheckResult("")
	if res.Name != "test-evidence" {
		t.Fatalf("default check name = %q", res.Name)
	}
	if res.Status != gate.StatusPass {
		t.Fatalf("status = %q, want pass; findings: %v; detail: %s", res.Status, rules(res), res.Detail)
	}
	if len(res.Findings) != 0 {
		t.Fatalf("expected no findings, got %v", rules(res))
	}
}

func TestAuditFailingTest(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	stream := lines(
		pkgEvent(t, "start", pkg),
		testEvent(t, "run", pkg, "TestBad"),
		testEvent(t, "fail", pkg, "TestBad"),
		pkgEvent(t, "fail", pkg),
	)
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg}, ExitCode: 1})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if len(rep.FailedTests) != 1 || rep.FailedTests[0] != pkg+"::TestBad" {
		t.Fatalf("FailedTests = %v", rep.FailedTests)
	}
	if rep.Packages[0].Status != testevidence.PackageFailed || rep.Packages[0].TestsFailed != 1 {
		t.Fatalf("package = %+v", rep.Packages[0])
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("status = %q, want fail", res.Status)
	}
	requireRule(t, res, "testevidence/test-failed", gate.SeverityHigh)
	requireRule(t, res, "testevidence/nonzero-exit", gate.SeverityHigh)
}

func TestAuditSkippedTestPolicy(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	stream := lines(
		pkgEvent(t, "start", pkg),
		testEvent(t, "run", pkg, "TestSlow"),
		testEvent(t, "skip", pkg, "TestSlow"),
		pkgEvent(t, "pass", pkg),
	)
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg}})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if rep.Packages[0].TestsSkipped != 1 || len(rep.SkippedTests) != 1 {
		t.Fatalf("skip accounting: %+v", rep.Packages[0])
	}
	res := rep.CheckResult("test-evidence")
	if res.Status != gate.StatusFail {
		t.Fatalf("disallowed skip should fail, status = %q", res.Status)
	}
	requireRule(t, res, "testevidence/test-skipped", gate.SeverityHigh)

	allowed, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg}, AllowSkippedTests: true})
	if err != nil {
		t.Fatalf("Audit allowed: %v", err)
	}
	res = allowed.CheckResult("test-evidence")
	if res.Status != gate.StatusPass {
		t.Fatalf("allowed skip status = %q, want pass; findings: %v", res.Status, rules(res))
	}
	requireRule(t, res, "testevidence/test-skipped", gate.SeverityLow)
}

func TestAuditPackageSkippedAlwaysFails(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	stream := lines(pkgEvent(t, "start", pkg), pkgEvent(t, "skip", pkg))
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg}, AllowSkippedTests: true})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("package skip must fail even when test skips are allowed, status = %q", res.Status)
	}
	requireRule(t, res, "testevidence/package-skipped", gate.SeverityHigh)
}

func TestAuditNoTestFilesPolicy(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	stream := lines(
		pkgEvent(t, "start", pkg),
		outputEvent(t, pkg, "?   \texample.com/a\t[no test files]\n"),
		pkgEvent(t, "skip", pkg),
	)
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg}})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if len(rep.Packages) != 1 || rep.Packages[0].Status != testevidence.PackageNoTests || !rep.Packages[0].NoTestFiles {
		t.Fatalf("package = %+v", rep.Packages)
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("untested package must fail, status = %q", res.Status)
	}
	requireRule(t, res, "testevidence/package-untested", gate.SeverityHigh)

	allowed, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg}, AllowNoTests: []string{pkg}})
	if err != nil {
		t.Fatalf("Audit allowed: %v", err)
	}
	res = allowed.CheckResult("")
	if res.Status != gate.StatusPass {
		t.Fatalf("allowed no-test package status = %q, want pass; findings: %v", res.Status, rules(res))
	}
	if len(res.Findings) != 0 {
		t.Fatalf("findings = %v", rules(res))
	}
}

func TestAuditStaleNoTestAllowanceIsReported(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	stream := lines(
		pkgEvent(t, "start", pkg),
		testEvent(t, "run", pkg, "TestOne"),
		testEvent(t, "pass", pkg, "TestOne"),
		pkgEvent(t, "pass", pkg),
	)
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{
		Inventory:    []string{pkg},
		AllowNoTests: []string{pkg, "example.com/gone"},
	})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusPass {
		t.Fatalf("status = %q, want pass", res.Status)
	}
	if !strings.Contains(res.Detail, "stale_no_test_allowances="+pkg) {
		t.Fatalf("detail missing stale allowance marker: %s", res.Detail)
	}
	if strings.Contains(res.Detail, "example.com/gone") {
		t.Fatalf("absent package should not be marked stale: %s", res.Detail)
	}
}

func TestAuditPackagePassWithoutTests(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	stream := lines(pkgEvent(t, "start", pkg), pkgEvent(t, "pass", pkg))
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg}})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if rep.Packages[0].Status != testevidence.PackagePassed || rep.Packages[0].TestsRun != 0 {
		t.Fatalf("package = %+v", rep.Packages[0])
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("zero-test pass must fail, status = %q", res.Status)
	}
	requireRule(t, res, "testevidence/no-tests-ran", gate.SeverityHigh)
}

func TestAuditEmptyStream(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(""), testevidence.Options{Inventory: []string{pkg}})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if len(rep.MissingFromStream) != 1 || rep.MissingFromStream[0] != pkg {
		t.Fatalf("MissingFromStream = %v", rep.MissingFromStream)
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("status = %q, want fail", res.Status)
	}
	requireRule(t, res, "testevidence/empty-output", gate.SeverityHigh)
	requireRule(t, res, "testevidence/package-missing", gate.SeverityHigh)
}

func TestAuditNoInventoryFailsClosed(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	stream := lines(
		pkgEvent(t, "start", pkg),
		testEvent(t, "run", pkg, "TestOne"),
		testEvent(t, "pass", pkg, "TestOne"),
		pkgEvent(t, "pass", pkg),
	)
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("status = %q, want fail", res.Status)
	}
	requireRule(t, res, "testevidence/no-inventory", gate.SeverityHigh)
}

func TestAuditTruncatedFinalLine(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	stream := pkgEvent(t, "start", pkg) +
		testEvent(t, "run", pkg, "TestOne") +
		testEvent(t, "pass", pkg, "TestOne") +
		pkgEvent(t, "pass", pkg) +
		`{"Action":"start","Package":"example.com/tru`
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg}})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if !rep.Truncated {
		t.Fatal("expected Truncated = true for partial final JSON line")
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("status = %q, want fail", res.Status)
	}
	requireRule(t, res, "testevidence/truncated", gate.SeverityHigh)
}

func TestAuditMalformedLines(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	stream := pkgEvent(t, "start", pkg) +
		"not json at all\n" +
		"\n" +
		`{"Action":"","Package":"example.com/a"}` + "\n" +
		testEvent(t, "run", pkg, "TestOne") +
		testEvent(t, "pass", pkg, "TestOne") +
		pkgEvent(t, "pass", pkg)
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg}})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if rep.MalformedLines != 3 {
		t.Fatalf("MalformedLines = %d, want 3", rep.MalformedLines)
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("status = %q, want fail", res.Status)
	}
	requireRule(t, res, "testevidence/malformed-output", gate.SeverityHigh)
}

func TestAuditIncompleteTestAndPackage(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	const pkg2 = "example.com/b"
	stream := lines(
		pkgEvent(t, "start", pkg),
		testEvent(t, "run", pkg, "TestHang"),
		pkgEvent(t, "start", pkg2),
	)
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg, pkg2}})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if len(rep.Incomplete) != 2 {
		t.Fatalf("Incomplete = %v", rep.Incomplete)
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("status = %q, want fail", res.Status)
	}
	requireRule(t, res, "testevidence/incomplete-test", gate.SeverityHigh)
	requireRule(t, res, "testevidence/incomplete-package", gate.SeverityHigh)
}

func TestAuditEventsWithoutStartAreIncomplete(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	stream := testEvent(t, "run", pkg, "TestOne")
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg}})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if len(rep.Incomplete) != 0 {
		t.Fatalf("unstarted package should not be in Incomplete: %v", rep.Incomplete)
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("status = %q, want fail", res.Status)
	}
	requireRule(t, res, "testevidence/incomplete-package", gate.SeverityHigh)
	requireRule(t, res, "testevidence/incomplete-test", gate.SeverityHigh)
}

func TestAuditDuplicateTerminal(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	stream := lines(
		pkgEvent(t, "start", pkg),
		testEvent(t, "run", pkg, "TestOne"),
		testEvent(t, "pass", pkg, "TestOne"),
		pkgEvent(t, "pass", pkg),
		pkgEvent(t, "pass", pkg),
	)
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg}})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if len(rep.DuplicateTerminal) != 1 || rep.DuplicateTerminal[0] != pkg {
		t.Fatalf("DuplicateTerminal = %v", rep.DuplicateTerminal)
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("status = %q, want fail", res.Status)
	}
	requireRule(t, res, "testevidence/duplicate-terminal", gate.SeverityHigh)
}

func TestAuditBuildFailure(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	stream := lines(
		pkgEvent(t, "start", pkg),
		outputEvent(t, pkg, "# example.com/a\n./a.go:1:1: syntax error\n"),
		outputEvent(t, pkg, "FAIL\texample.com/a [build failed]\n"),
		pkgEvent(t, "fail", pkg),
	)
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg}, ExitCode: 1})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if len(rep.BuildFailures) != 1 || rep.BuildFailures[0] != pkg {
		t.Fatalf("BuildFailures = %v", rep.BuildFailures)
	}
	if rep.Packages[0].Status != testevidence.PackageFailed {
		t.Fatalf("status = %q, want failed", rep.Packages[0].Status)
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("status = %q, want fail", res.Status)
	}
	requireRule(t, res, "testevidence/build-failed", gate.SeverityHigh)
}

func TestAuditFailedBuildField(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	const dep = "example.com/dep"
	stream := lines(
		pkgEvent(t, "start", pkg),
		event(t, map[string]any{"Action": "fail", "Package": pkg, "FailedBuild": dep}),
	)
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg}})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if len(rep.BuildFailures) != 1 || rep.BuildFailures[0] != pkg {
		t.Fatalf("BuildFailures = %v", rep.BuildFailures)
	}
	if rep.Packages[0].Status != testevidence.PackageFailed {
		t.Fatalf("status = %q, want failed", rep.Packages[0].Status)
	}
}

func TestAuditInconsistentPackageStatus(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	stream := lines(
		pkgEvent(t, "start", pkg),
		testEvent(t, "run", pkg, "TestBad"),
		testEvent(t, "fail", pkg, "TestBad"),
		pkgEvent(t, "pass", pkg),
	)
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg}})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if rep.Packages[0].Status != testevidence.PackageFailed {
		t.Fatalf("status = %q, want failed despite pass event", rep.Packages[0].Status)
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("status = %q, want fail", res.Status)
	}
	requireRule(t, res, "testevidence/inconsistent-status", gate.SeverityHigh)
	requireRule(t, res, "testevidence/test-failed", gate.SeverityHigh)
}

func TestAuditUnexpectedAndMissingPackages(t *testing.T) {
	t.Parallel()
	const a = "example.com/a"
	const b = "example.com/b"
	stream := lines(
		pkgEvent(t, "start", a),
		testEvent(t, "run", a, "TestOne"),
		testEvent(t, "pass", a, "TestOne"),
		pkgEvent(t, "pass", a),
		pkgEvent(t, "start", b),
		testEvent(t, "run", b, "TestTwo"),
		testEvent(t, "pass", b, "TestTwo"),
		pkgEvent(t, "pass", b),
	)
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{a, "example.com/c"}})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if len(rep.Unexpected) != 1 || rep.Unexpected[0] != b {
		t.Fatalf("Unexpected = %v", rep.Unexpected)
	}
	if len(rep.MissingFromStream) != 1 || rep.MissingFromStream[0] != "example.com/c" {
		t.Fatalf("MissingFromStream = %v", rep.MissingFromStream)
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("status = %q, want fail", res.Status)
	}
	requireRule(t, res, "testevidence/package-unexpected", gate.SeverityHigh)
	requireRule(t, res, "testevidence/package-missing", gate.SeverityHigh)
}

func TestAuditInventoryValidation(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	stream := lines(
		pkgEvent(t, "start", pkg),
		testEvent(t, "run", pkg, "TestOne"),
		testEvent(t, "pass", pkg, "TestOne"),
		pkgEvent(t, "pass", pkg),
	)
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{
		Inventory: []string{pkg, " " + pkg + " ", "", "   "},
	})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if len(rep.Inventory) != 1 || rep.Inventory[0] != pkg {
		t.Fatalf("Inventory = %v", rep.Inventory)
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("status = %q, want fail", res.Status)
	}
	requireRule(t, res, "testevidence/inventory-duplicate", gate.SeverityHigh)
	requireRule(t, res, "testevidence/invalid-inventory", gate.SeverityHigh)
}

func TestAuditSubtestsCounted(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	stream := lines(
		pkgEvent(t, "start", pkg),
		testEvent(t, "run", pkg, "TestGroup"),
		testEvent(t, "run", pkg, "TestGroup/sub"),
		testEvent(t, "pass", pkg, "TestGroup/sub"),
		testEvent(t, "pass", pkg, "TestGroup"),
		pkgEvent(t, "pass", pkg),
	)
	rep, err := testevidence.Audit(context.Background(), strings.NewReader(stream), testevidence.Options{Inventory: []string{pkg}})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if rep.Packages[0].TestsRun != 2 || rep.Packages[0].TestsPassed != 2 {
		t.Fatalf("package = %+v", rep.Packages[0])
	}
	if res := rep.CheckResult(""); res.Status != gate.StatusPass {
		t.Fatalf("status = %q, want pass; findings %v", res.Status, rules(res))
	}
}

func TestAuditRejectsNilAndCancelled(t *testing.T) {
	t.Parallel()
	if _, err := testevidence.Audit(context.Background(), nil, testevidence.Options{}); err == nil {
		t.Fatal("expected error for nil stream")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := testevidence.Audit(ctx, strings.NewReader(""), testevidence.Options{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled audit error = %v, want context.Canceled", err)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func TestAuditPropagatesReadErrors(t *testing.T) {
	t.Parallel()
	if _, err := testevidence.Audit(context.Background(), failingReader{}, testevidence.Options{}); err == nil || !strings.Contains(err.Error(), "read stream") {
		t.Fatalf("error = %v, want read stream error", err)
	}
}

func TestCheckResultManualReportIsCoherent(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/a"
	rep := testevidence.Report{
		Inventory: []string{pkg},
		Packages: []testevidence.Package{{
			ImportPath:  pkg,
			Status:      testevidence.PackagePassed,
			TestsRun:    3,
			TestsPassed: 3,
		}},
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusPass {
		t.Fatalf("status = %q, want pass; findings %v; detail %s", res.Status, rules(res), res.Detail)
	}
	if !strings.Contains(res.Detail, "tests=3") || !strings.Contains(res.Detail, "passed=1") {
		t.Fatalf("detail = %s", res.Detail)
	}
}

// ensureGoOnPath makes the go binary used to build the tests reachable for
// subprocesses, and pins the toolchain so fixtures never attempt a download.
func ensureGoOnPath(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		for _, candidate := range []string{"/opt/go/bin", "/usr/local/go/bin"} {
			if _, statErr := os.Stat(filepath.Join(candidate, "go")); statErr == nil {
				t.Setenv("PATH", candidate+string(os.PathListSeparator)+os.Getenv("PATH"))
				break
			}
		}
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go binary not available for subprocess fixture tests")
	}
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "")
}

func writeFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	return dir
}

func TestListInventoryAndRunPassingModule(t *testing.T) {
	ensureGoOnPath(t)
	dir := writeFixture(t, map[string]string{
		"go.mod":            "module example.com/fixture\n\ngo 1.21\n",
		"good/good.go":      "package good\n\nfunc Add(a, b int) int { return a + b }\n",
		"good/good_test.go": "package good\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) { if Add(1, 2) != 3 { t.Fatal(\"bad\") } }\n",
		"notest/notest.go":  "package notest\n\nconst Value = 1\n",
	})

	inv, err := testevidence.ListInventory(context.Background(), dir)
	if err != nil {
		t.Fatalf("ListInventory: %v", err)
	}
	wantInv := []string{"example.com/fixture/good", "example.com/fixture/notest"}
	if len(inv) != len(wantInv) {
		t.Fatalf("inventory = %v, want %v", inv, wantInv)
	}
	for i := range wantInv {
		if inv[i] != wantInv[i] {
			t.Fatalf("inventory = %v, want %v", inv, wantInv)
		}
	}

	rep, err := testevidence.Run(context.Background(), dir, testevidence.Options{AllowNoTests: []string{"example.com/fixture/notest"}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rep.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0", rep.ExitCode)
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusPass {
		t.Fatalf("status = %q, want pass; findings %v; detail %s", res.Status, rules(res), res.Detail)
	}
	if len(rep.Packages) != 2 {
		t.Fatalf("packages = %+v", rep.Packages)
	}

	// Without the allowance the untested package must fail the check.
	rep, err = testevidence.Run(context.Background(), dir, testevidence.Options{})
	if err != nil {
		t.Fatalf("Run without allowance: %v", err)
	}
	res = rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("status = %q, want fail without AllowNoTests", res.Status)
	}
	requireRule(t, res, "testevidence/package-untested", gate.SeverityHigh)
}

func TestRunFailingModuleReportsEvidenceNotError(t *testing.T) {
	ensureGoOnPath(t)
	dir := writeFixture(t, map[string]string{
		"go.mod":          "module example.com/fixture\n\ngo 1.21\n",
		"bad/bad.go":      "package bad\n\nfunc Sub(a, b int) int { return a - b }\n",
		"bad/bad_test.go": "package bad\n\nimport \"testing\"\n\nfunc TestSub(t *testing.T) { if Sub(2, 1) != 2 { t.Fatal(\"wrong\") } }\n",
	})

	rep, err := testevidence.Run(context.Background(), dir, testevidence.Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rep.ExitCode == 0 {
		t.Fatal("expected non-zero exit code for failing test")
	}
	if len(rep.FailedTests) != 1 || !strings.HasSuffix(rep.FailedTests[0], "::TestSub") {
		t.Fatalf("FailedTests = %v", rep.FailedTests)
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("status = %q, want fail", res.Status)
	}
	requireRule(t, res, "testevidence/test-failed", gate.SeverityHigh)
	requireRule(t, res, "testevidence/nonzero-exit", gate.SeverityHigh)
}

func TestRunBuildFailureModule(t *testing.T) {
	ensureGoOnPath(t)
	dir := writeFixture(t, map[string]string{
		"go.mod":      "module example.com/fixture\n\ngo 1.21\n",
		"broken/x.go": "package broken\n\nfunc Broken( {\n",
	})

	rep, err := testevidence.Run(context.Background(), dir, testevidence.Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rep.ExitCode == 0 {
		t.Fatal("expected non-zero exit for build failure")
	}
	res := rep.CheckResult("")
	if res.Status != gate.StatusFail {
		t.Fatalf("status = %q, want fail", res.Status)
	}
	requireRule(t, res, "testevidence/build-failed", gate.SeverityHigh)
}

func TestRunErrorsOnMissingDirectoryAndCancelledContext(t *testing.T) {
	ensureGoOnPath(t)
	if _, err := testevidence.Run(context.Background(), filepath.Join(t.TempDir(), "does-not-exist"), testevidence.Options{}); err == nil {
		t.Fatal("expected error for missing directory")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := testevidence.Run(ctx, t.TempDir(), testevidence.Options{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled run error = %v, want context.Canceled", err)
	}
}

// Compile-time assertion that the stream helpers stay compatible with io.Reader.
var _ io.Reader = strings.NewReader("")
