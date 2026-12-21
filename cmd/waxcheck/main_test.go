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
  "schemaVersion": 3,
  "requiredChecks": ["format", "hygiene"],
  "suites": {"ci": ["format", "hygiene"], "nightly": ["race", "fuzz"]},
  "protectedPaths": [{"path": ".wax/**", "reason": "governed"}],
  "packages": {"internal/a": "tooling"},
  "coverage": {"internal/a": 50},
  "mutation": {},
  "embeds": {},
  "provenanceAccessFile": ".wax/provenance-access.json",
  "transportPackages": [],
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
