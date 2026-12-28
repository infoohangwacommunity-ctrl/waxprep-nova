package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

// withArgs runs the CLI entry with arguments, capturing output and
// restoring the working directory.
func withArgs(t *testing.T, dir string, args ...string) (exitCode int, out string) {
	t.Helper()
	oldArgs := os.Args
	oldStdout := os.Stdout
	oldStderr := os.Stderr
	defer func() {
		os.Args = oldArgs
		os.Stdout = oldStdout
		os.Stderr = oldStderr
	}()
	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = wOut
	os.Stderr = wOut
	os.Args = append([]string{"waxcheck"}, args...)
	code := runFrom(dir, args)
	_ = oldArgs
	wOut.Close()
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, rOut); err != nil {
		t.Fatal(err)
	}
	return code, buf.String()
}

func TestUnknownCommandFails(t *testing.T) {
	code, out := withArgs(t, repoRoot(t), "not-a-command")
	if code != 2 || !strings.Contains(out, "unknown command") {
		t.Fatalf("exit %d, out %q", code, out)
	}
}

func TestNoArgumentsShowsUsage(t *testing.T) {
	code, out := withArgs(t, t.TempDir())
	if code != 2 || !strings.Contains(out, "waxcheck") {
		t.Fatalf("exit %d, out %q", code, out)
	}
}

func TestGateFailsOnMissingCheck(t *testing.T) {
	cfg, err := assurance.DecodeConfig(strings.NewReader(minimalConfig))
	if err != nil {
		t.Fatal(err)
	}
	decision, err := gate.Evaluate(context.Background(), cfg.GateContract(), []gate.CheckResult{
		{Name: "format", Status: gate.StatusPass},
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Passed {
		t.Fatal("a missing required check must fail the gate")
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return wd + "/../.."
}

func TestGateCommandPassesWhenAllChecksPass(t *testing.T) {
	code, out := withArgs(t, repoRoot(t), "gate",
		"--check", "format=pass",
		"--check", "hygiene=pass",
		"--check", "architecture=pass",
		"--check", "hardcoding=pass",
		"--check", "migrations=pass",
		"--check", "test-evidence=pass",
		"--check", "coverage=pass",
		"--check", "assets=pass",
		"--check", "workflow=pass",
		"--check", "build=pass",
		"--check", "supply-chain=pass",
	)
	if code != 0 || !strings.Contains(out, "PASS") {
		t.Fatalf("exit %d, out %q", code, out)
	}
}

func TestGateCommandFailsOnSkippedCheck(t *testing.T) {
	code, out := withArgs(t, repoRoot(t), "gate",
		"--check", "format=pass",
		"--check", "hygiene=pass",
		"--check", "architecture=pass",
		"--check", "hardcoding=pass",
		"--check", "test-evidence=skipped",
		"--check", "coverage=pass",
		"--check", "assets=pass",
		"--check", "workflow=pass",
		"--check", "build=pass",
		"--check", "supply-chain=pass",
	)
	if code != 1 || !strings.Contains(out, "skipped") {
		t.Fatalf("a skipped required check must fail the gate: exit %d, out %q", code, out)
	}
}

func TestGateCommandFailsOnMissingResult(t *testing.T) {
	code, _ := withArgs(t, repoRoot(t), "gate",
		"--check", "format=pass",
	)
	if code != 1 {
		t.Fatalf("missing check results must fail the gate: exit %d", code)
	}
}

func TestGateCommandRequireAddsChecks(t *testing.T) {
	// The nightly contract extension: --require adds a check that must
	// then be present; omitting it fails.
	code, _ := withArgs(t, repoRoot(t), "gate",
		"--require", "nightly-extra",
		"--check", "format=pass",
		"--check", "hygiene=pass",
		"--check", "architecture=pass",
		"--check", "hardcoding=pass",
		"--check", "migrations=pass",
		"--check", "test-evidence=pass",
		"--check", "coverage=pass",
		"--check", "assets=pass",
		"--check", "workflow=pass",
		"--check", "build=pass",
		"--check", "supply-chain=pass",
	)
	if code != 1 {
		t.Fatalf("--require without the result must fail: exit %d", code)
	}
}

// TestSBOMCommandOnRepository runs the supply-chain check against the real
// repository: it must pass, and the written document must be SPDX 2.3 JSON.
func TestSBOMCommandOnRepository(t *testing.T) {
	out := filepath.Join(t.TempDir(), "sbom.spdx.json")
	code, outText := withArgs(t, repoRoot(t), "sbom", "--out", out)
	if code != 0 {
		t.Fatalf("sbom must pass on the repository: exit %d, out %q", code, outText)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"spdxVersion": "SPDX-2.3"`) {
		t.Fatalf("document is not SPDX 2.3:\n%s", data[:200])
	}
}

const minimalConfig = `{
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

func TestGateSuiteNightlyPasses(t *testing.T) {
	code, out := withArgs(t, repoRoot(t), "gate",
		"--suite", "nightly",
		"--check", "race=pass",
		"--check", "fuzz=pass",
		"--check", "mutation=pass",
		"--check", "vuln=pass",
		"--check", "sbom=pass",
		"--check", "secrets=pass",
	)
	if code != 0 || !strings.Contains(out, "PASS") {
		t.Fatalf("nightly suite with all results passing must pass: exit %d, out %q", code, out)
	}
}

func TestGateSuiteNightlyMissingResultFails(t *testing.T) {
	code, out := withArgs(t, repoRoot(t), "gate",
		"--suite", "nightly",
		"--check", "race=pass",
		"--check", "fuzz=pass",
		"--check", "mutation=pass",
		"--check", "vuln=pass",
		"--check", "sbom=pass",
	)
	if code != 1 {
		t.Fatalf("a missing nightly result must fail the suite gate: exit %d", code)
	}
	if !strings.Contains(out, "did not report a result") {
		t.Fatalf("the gate must name the missing check: %q", out)
	}
}

func TestGateSuiteUnknownFails(t *testing.T) {
	code, out := withArgs(t, repoRoot(t), "gate",
		"--suite", "weekly",
		"--check", "race=pass",
	)
	if code != 2 || !strings.Contains(out, "unknown check suite") {
		t.Fatalf("an unknown suite must be a usage error: exit %d, out %q", code, out)
	}
}

// TestCoverageRatchetToleratesOlderBaseSchema is the regression test for the
// hosted defect Stage 04's first pull-request run caught: the CI coverage
// job loads main's contract as its ratchet base, and a base branch still
// carrying the previous assurance schema — schema 3, without the required
// internalDependencies map — must be tolerated with an explicit notice
// while the floors themselves stay enforced. A same-schema base that
// violates the contract stays fatal: tolerance covers exactly one case.
func TestCoverageRatchetToleratesOlderBaseSchema(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".wax"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".wax", "assurance.json"), []byte(minimalConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(dir, "coverage.out")
	profileLine := "mode: set\n" + assurance.ModulePath + "/internal/a/a.go:1.10,2.20 1 1\n"
	if err := os.WriteFile(profile, []byte(profileLine), 0o644); err != nil {
		t.Fatal(err)
	}

	olderBase := filepath.Join(dir, "base-old.json")
	olderSchema := strings.Replace(minimalConfig, `"schemaVersion": 7`, `"schemaVersion": 3`, 1)
	if err := os.WriteFile(olderBase, []byte(olderSchema), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := withArgs(t, dir, "coverage", "--profile", profile, "--base-config", olderBase)
	if code != 0 || !strings.Contains(out, "ratchet skipped") {
		t.Fatalf("a base carrying the previous schema must be tolerated with a notice: exit %d, out %q", code, out)
	}

	invalidBase := filepath.Join(dir, "base-invalid.json")
	missingPolicy := strings.Replace(minimalConfig, `"internalDependencies": {"internal/a": []},`, "", 1)
	if err := os.WriteFile(invalidBase, []byte(missingPolicy), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out = withArgs(t, dir, "coverage", "--profile", profile, "--base-config", invalidBase)
	if code == 0 || !strings.Contains(out, "internalDependencies") {
		t.Fatalf("a same-schema base that violates the contract must stay fatal: exit %d, out %q", code, out)
	}
}
