package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// fixtureContract is the minimal assurance contract fixture, the same shape
// cmd/waxcheck's tests use, governing the example.org modules the update
// tests report on — including an indirect module carrying a governed
// approval, the x/net shape the nightly scan exercised for GO-2026-7051.
const fixtureContract = `{
  "schemaVersion": 6,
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
  "dependencies": {
    "example.org/mod": "MIT",
    "example.org/minor": "MIT",
    "example.org/pre": "MIT",
    "example.org/pseudo": "MIT",
    "example.org/indirect": "MIT"
  },
  "exceptions": [],
  "maxExceptions": 4
}`

// contractFileName is the assurance contract's file name inside .wax.
const contractFileName = "assurance.json"

// goListFixture is the module stream a fake lister decodes: a governed
// patch step, a governed minor step, a governed prerelease, a governed
// pseudo-version, an unapproved module and an indirect module carrying a
// governed approval — which the report and the update strategy must treat
// exactly like a direct one.
const goListFixture = `
{"Path": "example.org/mod", "Version": "v1.0.0", "Update": {"Path": "example.org/mod", "Version": "v1.0.1"}}
{"Path": "example.org/minor", "Version": "v1.0.0", "Update": {"Version": "v1.9.0"}}
{"Path": "example.org/pre", "Version": "v1.0.0", "Update": {"Version": "v1.0.0-rc1"}}
{"Path": "example.org/pseudo", "Version": "v0.0.0-20261202194610-22e8acf14972", "Update": {"Version": "v0.0.0-20261202194700-22e8acf14972"}}
{"Path": "example.org/ghost", "Version": "v2.0.0", "Update": {"Version": "v2.1.0"}}
{"Path": "example.org/indirect", "Indirect": true, "Version": "v1.0.0", "Update": {"Version": "v1.0.9"}}
`

// repoRoot returns the repository root for the tests that exercise the real
// module through the go tool.
func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(filepath.Dir(wd))
}

// writeContract writes the minimal assurance contract fixture into root's
// .wax directory, so a temporary root is governed exactly like the
// repository.
func writeContract(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, ".wax")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, contractFileName), []byte(fixtureContract), 0o644); err != nil {
		t.Fatal(err)
	}
}

// captureStdout swaps os.Stdout for a pipe, runs fn and returns what
// printOutdated wrote plus fn's error.
func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = old }()
	fnErr := fn()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(data), fnErr
}

// runCaptured runs the CLI entry with the standard streams captured and
// returns the exit code and the combined output.
func runCaptured(t *testing.T, args ...string) (int, string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = w, w
	defer func() { os.Stdout, os.Stderr = oldOut, oldErr }()
	code := run(args)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return code, string(data)
}

// fixtureLister lists from the fixture stream, governed by the contract at
// root: the same pipeline listOutdated runs, without the go tool.
func fixtureLister(ctx context.Context, root string) ([]OutdatedReport, error) {
	cfg, err := assurance.LoadConfigOrDefault(ctx, root)
	if err != nil {
		return nil, err
	}
	mods, err := decodeModules(strings.NewReader(goListFixture))
	if err != nil {
		return nil, err
	}
	return filterOutdated(mods, cfg.Dependencies), nil
}

// recordedCall is one command a fake runner saw.
type recordedCall struct {
	name string
	args []string
}

// recordingRunner builds a fake runner that records every call; failingOn,
// when not empty, makes the call whose joined arguments equal failingOn
// fail.
func recordingRunner(calls *[]recordedCall, failingOn string) cmdRunner {
	return func(ctx context.Context, dir string, name string, args ...string) error {
		*calls = append(*calls, recordedCall{name: name, args: append([]string(nil), args...)})
		if failingOn != "" && strings.Join(args, " ") == failingOn {
			return errors.New("simulated command failure")
		}
		return nil
	}
}

func TestPatchEligible(t *testing.T) {
	cases := []struct {
		current string
		update  string
		want    bool
	}{
		// The required table: patch steps pass, minor and major steps fail.
		{"v1.48.0", "v1.48.1", true},
		{"v1.48.0", "v1.49.0", false},
		{"v1.48.0", "v2.0.0", false},
		{"v0.58.0", "v0.58.3", true},
		// A prerelease on either side is not a safe step.
		{"v1.1.0", "v1.1.0-rc1", false},
		{"v1.1.0-rc1", "v1.1.0", false},
		// A pseudo-version on either side is never a patch step.
		{"v0.0.0-20261202194610-22e8acf14972", "v1.0.0", false},
		{"v1.0.0", "v0.0.0-20261202194610-22e8acf14972", false},
		// The timestamp segment identifies a pseudo-version even away from
		// the v0.0.0- base.
		{"v1.2.3-0.20240101123456-abcdefabcdef", "v1.2.4", false},
		// Equal versions are a valid no-op step.
		{"v1.48.0", "v1.48.0", true},
		// Garbage on either side never passes.
		{"banana", "v1.2.3", false},
		{"v1.2.3", "banana", false},
		{"banana", "banana", false},
		{"", "", false},
		{"v1", "v1.2.3", false},
		{"v1.2", "v1.2.3", false},
		{"v1.2.3.4", "v1.2.3", false},
		// A version without the v prefix is not a Go module version.
		{"1.48.0", "v1.48.1", false},
	}
	for _, tc := range cases {
		if got := patchEligible(tc.current, tc.update); got != tc.want {
			t.Errorf("patchEligible(%q, %q) = %v, want %v", tc.current, tc.update, got, tc.want)
		}
	}
}

func TestSemverMajorMinor(t *testing.T) {
	cases := []struct {
		version   string
		wantMajor int
		wantMinor int
		wantOK    bool
	}{
		{"v1.48.0", 1, 48, true},
		{"v0.58.3", 0, 58, true},
		{"v2.0.0", 2, 0, true},
		// Prereleases and pseudo-versions still parse into a shape: the
		// eligibility rules judge them separately.
		{"v1.1.0-rc1", 1, 1, true},
		{"v0.0.0-20261202194610-22e8acf14972", 0, 0, true},
		// Build metadata is not part of the shape.
		{"v1.2.3+build.7", 1, 2, true},
		// Non-canonical versions do not parse.
		{"banana", 0, 0, false},
		{"", 0, 0, false},
		{"v1", 0, 0, false},
		{"v1.2", 0, 0, false},
		{"v1.2.3.4", 0, 0, false},
		{"1.2.3", 0, 0, false},
		{"v-1.2.3", 0, 0, false},
		{"v1.2.x", 0, 0, false},
		// A non-numeric major or minor component is not a shape either.
		{"v1a.2.3", 0, 0, false},
		{"v1.2a.3", 0, 0, false},
	}
	for _, tc := range cases {
		major, minor, ok := semverMajorMinor(tc.version)
		if major != tc.wantMajor || minor != tc.wantMinor || ok != tc.wantOK {
			t.Errorf("semverMajorMinor(%q) = (%d, %d, %v), want (%d, %d, %v)",
				tc.version, major, minor, ok, tc.wantMajor, tc.wantMinor, tc.wantOK)
		}
	}
}

func TestHasPrerelease(t *testing.T) {
	cases := []struct {
		version string
		want    bool
	}{
		{"v1.1.0", false},
		{"v1.1.0-rc1", true},
		// Build metadata is not a prerelease, and it can hide a hyphen.
		{"v1.2.3+build.7", false},
		{"v1.2.3+build-1", false},
		{"v1.1.0-rc1+meta", true},
	}
	for _, tc := range cases {
		if got := hasPrerelease(tc.version); got != tc.want {
			t.Errorf("hasPrerelease(%q) = %v, want %v", tc.version, got, tc.want)
		}
	}
}

func TestIsLowerHex(t *testing.T) {
	cases := []struct {
		s    string
		want bool
	}{
		{"", false},
		{"0123456789abc", true},
		{"abcdefabcdef", true},
		{"ABCDEFabcdef", false},
		{"20261202194610", true},
		{"go", false},
	}
	for _, tc := range cases {
		if got := isLowerHex(tc.s); got != tc.want {
			t.Errorf("isLowerHex(%q) = %v, want %v", tc.s, got, tc.want)
		}
	}
}

func TestIsPseudoVersion(t *testing.T) {
	cases := []struct {
		version string
		want    bool
	}{
		{"v0.0.0-20261202194610-22e8acf14972", true},
		{"v1.2.3-0.20240101123456-abcdefabcdef", true},
		{"v1.2.3-20261202194610-abcdefabcdef", true},
		{"v1.48.0", false},
		{"v0.58.3", false},
		// A 12-hex commit fragment alone does not identify a pseudo-version.
		{"v1.2.3-abcdefabcdef", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isPseudoVersion(tc.version); got != tc.want {
			t.Errorf("isPseudoVersion(%q) = %v, want %v", tc.version, got, tc.want)
		}
	}
}

func TestDecodeModules(t *testing.T) {
	cases := []struct {
		name    string
		stream  string
		want    []moduleInfo
		wantErr bool
	}{
		{
			name:   "empty stream",
			stream: "",
			want:   []moduleInfo{},
		},
		{
			name:   "single record",
			stream: `{"Path": "example.org/a", "Version": "v1.0.0"}`,
			want:   []moduleInfo{{Path: "example.org/a", Version: "v1.0.0"}},
		},
		{
			name: "direct, indirect and update-less records",
			stream: `
{"Path": "github.com/infoohangwacommunity-ctrl/waxprep-nova", "Main": true, "GoVersion": "1.27.0"}
{"Path": "example.org/direct", "Version": "v1.0.0", "Update": {"Path": "example.org/direct", "Version": "v1.0.1"}}
{"Path": "example.org/stale", "Version": "v2.0.0"}
{"Path": "example.org/indirect", "Indirect": true, "Version": "v1.2.0", "Update": {"Version": "v1.3.0"}}
`,
			want: []moduleInfo{
				{Path: "github.com/infoohangwacommunity-ctrl/waxprep-nova", Main: true},
				{Path: "example.org/direct", Version: "v1.0.0", Update: &moduleUpdate{Path: "example.org/direct", Version: "v1.0.1"}},
				{Path: "example.org/stale", Version: "v2.0.0"},
				{Path: "example.org/indirect", Indirect: true, Version: "v1.2.0", Update: &moduleUpdate{Version: "v1.3.0"}},
			},
		},
		{
			name:   "record fields beyond the subset are tolerated",
			stream: `{"Path": "example.org/extra", "Dir": "/tmp/x", "GoMod": "/tmp/x/go.mod", "Time": "2026-07-01T00:00:00Z", "Sum": "h1:abc", "Indirect": false, "Version": "v3.1.4"}`,
			want:   []moduleInfo{{Path: "example.org/extra", Version: "v3.1.4"}},
		},
		{
			name:    "malformed JSON",
			stream:  `{"Path": "example.org/a"`,
			want:    nil,
			wantErr: true,
		},
		{
			name:    "trailing garbage after valid records",
			stream:  `{"Path": "example.org/a"} not-json`,
			want:    nil,
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mods, err := decodeModules(strings.NewReader(tc.stream))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("stream %q must fail, decoded %d records", tc.stream, len(mods))
				}
				return
			}
			if err != nil {
				t.Fatalf("decode %q: %v", tc.stream, err)
			}
			if !reflect.DeepEqual(mods, tc.want) {
				t.Fatalf("decoded %+v, want %+v", mods, tc.want)
			}
		})
	}
}

func TestDecodeModulesMalformedIsValidationFault(t *testing.T) {
	_, err := decodeModules(strings.NewReader("{"))
	if err == nil {
		t.Fatal("a malformed module stream must fail, never decode to nothing")
	}
	var f *faults.Fault
	if !errors.As(err, &f) {
		t.Fatalf("decode error must be a fault, got %T: %v", err, err)
	}
	if f.Category() != faults.CategoryValidation {
		t.Fatalf("fault category %q, want %q", f.Category(), faults.CategoryValidation)
	}
	if got, isFault := faults.CodeOf(err); !isFault || got != codeDecodeStream {
		t.Fatalf("fault code %q, want %q", got, codeDecodeStream)
	}
}

func TestFilterOutdated(t *testing.T) {
	mods := []moduleInfo{
		{Path: "example.org/zeta", Version: "v1.0.0", Update: &moduleUpdate{Version: "v1.0.1"}},
		{Path: "example.org/alpha", Version: "v2.0.0", Update: &moduleUpdate{Version: "v2.1.0"}},
		{Path: "example.org/indirect", Indirect: true, Version: "v1.0.0", Update: &moduleUpdate{Version: "v1.0.9"}},
		{Path: "example.org/current", Version: "v3.0.0"},
		{Path: "example.org/broken", Version: "v1.0.0", Update: &moduleUpdate{}},
		{Path: "example.org/main", Main: true},
	}
	dependencies := map[string]string{"example.org/alpha": "MIT"}
	want := []OutdatedReport{
		{Module: "example.org/alpha", Current: "v2.0.0", Update: "v2.1.0", Approved: true},
		{Module: "example.org/indirect", Current: "v1.0.0", Update: "v1.0.9", Indirect: true},
		{Module: "example.org/zeta", Current: "v1.0.0", Update: "v1.0.1"},
	}
	reports := filterOutdated(mods, dependencies)
	if !reflect.DeepEqual(reports, want) {
		t.Fatalf("filterOutdated = %+v, want %+v", reports, want)
	}
}

// TestGoListStreamParsesAndFilters is the one exec-based test: it runs
// `go list -m -json all` — without -u, so no update lookups and no network —
// against the real repository, asserting the stream parses and the filter
// keeps nothing when go list carries no Update fields.
func TestGoListStreamParsesAndFilters(t *testing.T) {
	ctx := context.Background()
	cmd := exec.CommandContext(ctx, toolGo, verbList, flagModules, flagJSON, targetAll)
	cmd.Dir = repoRoot(t)
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -m -json all must succeed in the repository: %v", err)
	}
	mods, err := decodeModules(bytes.NewReader(stdout))
	if err != nil {
		t.Fatalf("decode module stream: %v", err)
	}
	if len(mods) < 2 {
		t.Fatalf("expected the repository module graph, got %d records", len(mods))
	}
	mainSeen := false
	directSeen := false
	for _, mod := range mods {
		if mod.Main {
			if mod.Path != assurance.ModulePath {
				t.Fatalf("main module %q, want %q", mod.Path, assurance.ModulePath)
			}
			mainSeen = true
		}
		if !mod.Main && !mod.Indirect && mod.Version != "" {
			directSeen = true
		}
	}
	if !mainSeen {
		t.Fatal("the main module record is missing from the stream")
	}
	if !directSeen {
		t.Fatal("no direct dependency record found in the stream")
	}
	reports := filterOutdated(mods, map[string]string{})
	if len(reports) != 0 {
		t.Fatalf("without -u no Update fields exist, got %d reports", len(reports))
	}
}

func TestExecCommandRunner(t *testing.T) {
	// The production runner executes the sanctioned listing command and
	// must succeed against the real repository.
	if err := execCommand(context.Background(), repoRoot(t), toolGo, verbList, flagModules, flagJSON, targetAll); err != nil {
		t.Fatalf("execCommand of the sanctioned go list must succeed: %v", err)
	}
	// The same command outside a module fails fast and offline; the failure
	// must carry the command and its captured diagnosis.
	err := execCommand(context.Background(), t.TempDir(), toolGo, verbList, flagModules, flagJSON, targetAll)
	if err == nil {
		t.Fatal("go list outside a module must fail")
	}
	if !strings.Contains(err.Error(), toolGo) {
		t.Fatalf("failure must name the command: %v", err)
	}
	if !strings.Contains(err.Error(), "go.mod") {
		t.Fatalf("failure must keep the captured diagnosis: %v", err)
	}
}

func TestOutputTail(t *testing.T) {
	// diagnosisTail is the trailing line a failing command usually ends
	// with; the tail keeps it and drops the leading noise.
	const diagnosisTail = "go.mod file not found"
	cases := []struct {
		name string
		out  []byte
		want string
	}{
		{name: "empty", out: nil, want: ""},
		{name: "short", out: []byte("go: boom"), want: "go: boom"},
		{
			name: "long output keeps the diagnosis tail on one line",
			out:  []byte(strings.Repeat("x", maxOutputTail+40) + " " + diagnosisTail),
			want: strings.Repeat("x", maxOutputTail-len(diagnosisTail)-1) + " " + diagnosisTail,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := outputTail(tc.out); got != tc.want {
				t.Fatalf("outputTail = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPrintOutdated(t *testing.T) {
	reports := []OutdatedReport{
		{Module: "example.org/governed", Current: "v1.0.0", Update: "v1.0.2", Approved: true},
		{Module: "example.org/stranger", Current: "v2.0.0", Update: "v2.1.0"},
		{Module: "example.org/second", Current: "v0.5.0", Update: "v0.5.1", Approved: true},
		{Module: "example.org/through-graph", Current: "v3.0.0", Update: "v3.0.1", Approved: true, Indirect: true},
	}
	cases := []struct {
		name         string
		reports      []OutdatedReport
		count        bool
		wantOut      string
		wantGoverned int
	}{
		{
			name:    "listing marks unapproved and indirect updates",
			reports: reports,
			count:   false,
			wantOut: "example.org/governed v1.0.0 -> v1.0.2\n" +
				"example.org/stranger v2.0.0 -> v2.1.0 (unapproved)\n" +
				"example.org/second v0.5.0 -> v0.5.1\n" +
				"example.org/through-graph v3.0.0 -> v3.0.1 (indirect)\n",
			wantGoverned: 3,
		},
		{
			name:         "count prints the governed gate value",
			reports:      reports,
			count:        true,
			wantOut:      "3\n",
			wantGoverned: 3,
		},
		{
			name:         "count with no governed updates",
			reports:      []OutdatedReport{{Module: "example.org/stranger", Current: "v2.0.0", Update: "v2.1.0"}},
			count:        true,
			wantOut:      "0\n",
			wantGoverned: 0,
		},
		{
			name:         "empty listing",
			reports:      nil,
			count:        false,
			wantOut:      "",
			wantGoverned: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var governed int
			out, err := captureStdout(t, func() error {
				var printErr error
				governed, printErr = printOutdated(tc.reports, tc.count)
				return printErr
			})
			if err != nil {
				t.Fatalf("printOutdated: %v", err)
			}
			if out != tc.wantOut {
				t.Fatalf("output %q, want %q", out, tc.wantOut)
			}
			if governed != tc.wantGoverned {
				t.Fatalf("governed count %d, want %d", governed, tc.wantGoverned)
			}
		})
	}
}

func TestDecideUpdate(t *testing.T) {
	cases := []struct {
		name       string
		report     OutdatedReport
		patchOnly  bool
		wantReason string
	}{
		{
			name:       "unapproved is skipped even without patch mode",
			report:     OutdatedReport{Module: "example.org/ghost", Current: "v2.0.0", Update: "v2.1.0"},
			patchOnly:  false,
			wantReason: skipUnapproved,
		},
		{
			name:       "unapproved is skipped in patch mode",
			report:     OutdatedReport{Module: "example.org/ghost", Current: "v1.0.0", Update: "v1.0.1"},
			patchOnly:  true,
			wantReason: skipUnapproved,
		},
		{
			name:       "governed patch step is eligible",
			report:     OutdatedReport{Module: "example.org/mod", Current: "v1.0.0", Update: "v1.0.1", Approved: true},
			patchOnly:  true,
			wantReason: reasonEligible,
		},
		{
			name:       "governed minor step is not a patch",
			report:     OutdatedReport{Module: "example.org/minor", Current: "v1.0.0", Update: "v1.9.0", Approved: true},
			patchOnly:  true,
			wantReason: skipNotPatch,
		},
		{
			name:       "governed prerelease is skipped in patch mode",
			report:     OutdatedReport{Module: "example.org/pre", Current: "v1.0.0", Update: "v1.0.0-rc1", Approved: true},
			patchOnly:  true,
			wantReason: skipPrerelease,
		},
		{
			name:       "governed prerelease is applied without patch mode",
			report:     OutdatedReport{Module: "example.org/pre", Current: "v1.0.0", Update: "v1.0.0-rc1", Approved: true},
			patchOnly:  false,
			wantReason: reasonEligible,
		},
		{
			name:       "governed pseudo-version is skipped in patch mode",
			report:     OutdatedReport{Module: "example.org/pseudo", Current: "v0.0.0-20261202194610-22e8acf14972", Update: "v0.0.0-20261202194700-22e8acf14972", Approved: true},
			patchOnly:  true,
			wantReason: skipPseudo,
		},
		{
			name:       "equal versions are a valid no-op step",
			report:     OutdatedReport{Module: "example.org/mod", Current: "v1.0.0", Update: "v1.0.0", Approved: true},
			patchOnly:  true,
			wantReason: reasonEligible,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decision := decideUpdate(tc.report, tc.patchOnly)
			if decision.Reason != tc.wantReason {
				t.Fatalf("reason %q, want %q", decision.Reason, tc.wantReason)
			}
			if decision.Applied {
				t.Fatal("deciding never applies anything")
			}
			if decision.Report != tc.report {
				t.Fatalf("decision carries %+v, want %+v", decision.Report, tc.report)
			}
		})
	}
}

func TestRunUpdatePatchModeAppliesOnlyGovernedPatches(t *testing.T) {
	root := t.TempDir()
	writeContract(t, root)
	var calls []recordedCall
	var out bytes.Buffer
	code, err := runUpdate(context.Background(), updateOptions{Patch: true, Root: root},
		fixtureLister, recordingRunner(&calls, ""), &out)
	if err != nil || code != exitOK {
		t.Fatalf("exit %d, err %v; every reportable outcome must exit 0", code, err)
	}
	text := out.String()
	for _, wantLine := range []string{
		"example.org/ghost v2.0.0 -> v2.1.0 skipped " + skipUnapproved,
		"example.org/indirect v1.0.0 -> v1.0.9 applied",
		"example.org/minor v1.0.0 -> v1.9.0 skipped " + skipNotPatch,
		"example.org/mod v1.0.0 -> v1.0.1 applied",
		"example.org/pre v1.0.0 -> v1.0.0-rc1 skipped " + skipPrerelease,
		"example.org/pseudo v0.0.0-20261202194610-22e8acf14972 -> v0.0.0-20261202194700-22e8acf14972 skipped " + skipPseudo,
		"applied 2 updates",
	} {
		if !strings.Contains(text, wantLine+"\n") {
			t.Errorf("decision line missing: %q, have:\n%s", wantLine, text)
		}
	}
	wantCalls := []recordedCall{
		{name: toolGo, args: []string{verbGet, "example.org/indirect@v1.0.9"}},
		{name: toolGo, args: []string{verbMod, verbTidy}},
		{name: toolGo, args: []string{verbMod, verbVerify}},
		{name: toolGo, args: []string{verbGet, "example.org/mod@v1.0.1"}},
		{name: toolGo, args: []string{verbMod, verbTidy}},
		{name: toolGo, args: []string{verbMod, verbVerify}},
	}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("runner calls %+v, want %+v", calls, wantCalls)
	}
}

func TestRunUpdateDryRunCallsNothing(t *testing.T) {
	root := t.TempDir()
	writeContract(t, root)
	var calls []recordedCall
	var out bytes.Buffer
	code, err := runUpdate(context.Background(), updateOptions{Patch: true, DryRun: true, Root: root},
		fixtureLister, recordingRunner(&calls, ""), &out)
	if err != nil || code != exitOK {
		t.Fatalf("exit %d, err %v; a dry run is a reportable outcome and must exit 0", code, err)
	}
	if len(calls) != 0 {
		t.Fatalf("a dry run must execute nothing, got %+v", calls)
	}
	text := out.String()
	if !strings.Contains(text, "example.org/mod v1.0.0 -> v1.0.1 would-apply\n") {
		t.Errorf("dry-run decision line missing, have:\n%s", text)
	}
	if !strings.Contains(text, "example.org/indirect v1.0.0 -> v1.0.9 would-apply\n") {
		t.Errorf("the governed indirect module's dry-run decision line missing, have:\n%s", text)
	}
	if !strings.Contains(text, "example.org/ghost v2.0.0 -> v2.1.0 skipped "+skipUnapproved+"\n") {
		t.Errorf("unapproved skip line missing, have:\n%s", text)
	}
	if !strings.Contains(text, "dry run: 2 updates would be applied\n") {
		t.Errorf("dry-run summary line missing, have:\n%s", text)
	}
	if strings.Contains(text, "applied 2 updates") {
		t.Error("a dry run must not print the applied summary")
	}
}

func TestRunUpdateWithoutPatchAppliesEveryApprovedUpdate(t *testing.T) {
	root := t.TempDir()
	writeContract(t, root)
	var calls []recordedCall
	var out bytes.Buffer
	code, err := runUpdate(context.Background(), updateOptions{Patch: false, Root: root},
		fixtureLister, recordingRunner(&calls, ""), &out)
	if err != nil || code != exitOK {
		t.Fatalf("exit %d, err %v; every reportable outcome must exit 0", code, err)
	}
	text := out.String()
	for _, wantLine := range []string{
		"example.org/ghost v2.0.0 -> v2.1.0 skipped " + skipUnapproved,
		"example.org/indirect v1.0.0 -> v1.0.9 applied",
		"example.org/minor v1.0.0 -> v1.9.0 applied",
		"example.org/mod v1.0.0 -> v1.0.1 applied",
		"example.org/pre v1.0.0 -> v1.0.0-rc1 applied",
		"applied 5 updates",
	} {
		if !strings.Contains(text, wantLine+"\n") {
			t.Errorf("decision line missing: %q, have:\n%s", wantLine, text)
		}
	}
	for _, blocked := range []string{skipNotPatch, skipPrerelease, skipPseudo} {
		if strings.Contains(text, blocked) {
			t.Errorf("without --patch a governed update is applied, not skipped with %q", blocked)
		}
	}
	gets, tidys, verifies := 0, 0, 0
	for _, call := range calls {
		joined := strings.Join(call.args, " ")
		switch {
		case strings.HasPrefix(joined, verbGet+" "):
			gets++
		case joined == verbMod+" "+verbTidy:
			tidys++
		case joined == verbMod+" "+verbVerify:
			verifies++
		}
		if strings.Contains(joined, "example.org/ghost") {
			t.Errorf("an unapproved module must never reach the runner: %s", joined)
		}
	}
	if gets != 5 || tidys != 5 || verifies != 5 {
		t.Fatalf("each applied update runs the three-step pipeline; got %d gets, %d tidys, %d verifies", gets, tidys, verifies)
	}
}

func TestRunUpdateReportsListerFault(t *testing.T) {
	failing := func(ctx context.Context, root string) ([]OutdatedReport, error) {
		return nil, faults.New(faults.CategoryDependency, codeListUpdates, "simulated listing failure")
	}
	var out bytes.Buffer
	code, err := runUpdate(context.Background(), updateOptions{Root: t.TempDir()},
		failing, recordingRunner(nil, ""), &out)
	if err == nil {
		t.Fatal("a listing fault must stop the run")
	}
	if code != exitFault {
		t.Fatalf("exit %d, want %d", code, exitFault)
	}
	if got, isFault := faults.CodeOf(err); !isFault || got != codeListUpdates {
		t.Fatalf("fault code %q, want %q", got, codeListUpdates)
	}
	if out.Len() != 0 {
		t.Fatalf("no decision may be printed before the listing, got:\n%s", out.String())
	}
}

func TestRunUpdateReportsPipelineFaults(t *testing.T) {
	approvedPatch := func(ctx context.Context, root string) ([]OutdatedReport, error) {
		return []OutdatedReport{{Module: "example.org/mod", Current: "v1.0.0", Update: "v1.0.1", Approved: true}}, nil
	}
	cases := []struct {
		name      string
		failingOn string
		wantCode  string
		wantCalls int
	}{
		{name: "go get fails", failingOn: verbGet + " example.org/mod@v1.0.1", wantCode: codeGetUpdate, wantCalls: 1},
		{name: "go mod tidy fails", failingOn: verbMod + " " + verbTidy, wantCode: codeTidyModules, wantCalls: 2},
		{name: "go mod verify fails", failingOn: verbMod + " " + verbVerify, wantCode: codeVerifyMods, wantCalls: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls []recordedCall
			var out bytes.Buffer
			code, err := runUpdate(context.Background(), updateOptions{Patch: true, Root: t.TempDir()},
				approvedPatch, recordingRunner(&calls, tc.failingOn), &out)
			if err == nil {
				t.Fatal("a pipeline fault must stop the run")
			}
			if code != exitFault {
				t.Fatalf("exit %d, want %d", code, exitFault)
			}
			if got, isFault := faults.CodeOf(err); !isFault || got != tc.wantCode {
				t.Fatalf("fault code %q, want %q", got, tc.wantCode)
			}
			if len(calls) != tc.wantCalls {
				t.Fatalf("runner saw %d calls, want %d", len(calls), tc.wantCalls)
			}
			if out.Len() != 0 {
				t.Fatalf("no summary may follow a fault, got:\n%s", out.String())
			}
		})
	}
}

func TestListOutdatedFailsWithoutContract(t *testing.T) {
	_, err := listOutdated(context.Background(), t.TempDir())
	if err == nil {
		t.Fatal("a root without the assurance contract must fail, never report nothing")
	}
	var f *faults.Fault
	if !errors.As(err, &f) {
		t.Fatalf("want a fault, got %T: %v", err, err)
	}
	if f.Category() != faults.CategoryConfiguration {
		t.Fatalf("fault category %q, want %q", f.Category(), faults.CategoryConfiguration)
	}
	if got, isFault := faults.CodeOf(err); !isFault || got != codeConfigLoad {
		t.Fatalf("fault code %q, want %q", got, codeConfigLoad)
	}
}

// TestListOutdatedFailsHonestlyWithoutGoMod asserts the honest-failure
// contract: `go list -m -u` in a root that is not a module fails fast and
// offline, and the exec error must become a dependency fault — never an
// empty success.
func TestListOutdatedFailsHonestlyWithoutGoMod(t *testing.T) {
	root := t.TempDir()
	writeContract(t, root)
	_, err := listOutdated(context.Background(), root)
	if err == nil {
		t.Fatal("go list -u without go.mod must fail, never return an empty success")
	}
	var f *faults.Fault
	if !errors.As(err, &f) {
		t.Fatalf("want a fault, got %T: %v", err, err)
	}
	if f.Category() != faults.CategoryDependency {
		t.Fatalf("fault category %q, want %q", f.Category(), faults.CategoryDependency)
	}
	if got, isFault := faults.CodeOf(err); !isFault || got != codeListUpdates {
		t.Fatalf("fault code %q, want %q", got, codeListUpdates)
	}
}

func TestRunUnknownSubcommandExitsTwo(t *testing.T) {
	code, out := runCaptured(t, "definitely-not-a-subcommand")
	if code != exitUsage {
		t.Fatalf("exit %d, want %d", code, exitUsage)
	}
	if !strings.Contains(out, markerUnknownCommand) {
		t.Fatalf("output must carry the unknown-command marker: %q", out)
	}
	if !strings.Contains(out, "definitely-not-a-subcommand") {
		t.Fatalf("output must name the rejected command: %q", out)
	}
	if !strings.Contains(out, subOutdated) || !strings.Contains(out, subUpdate) {
		t.Fatalf("usage must list both subcommands: %q", out)
	}
}

func TestRunNoArgumentsShowsUsage(t *testing.T) {
	code, out := runCaptured(t)
	if code != exitUsage {
		t.Fatalf("exit %d, want %d", code, exitUsage)
	}
	if !strings.Contains(out, toolPrefix) {
		t.Fatalf("usage must name the tool: %q", out)
	}
}

func TestRunUnknownFlagExitsTwo(t *testing.T) {
	for _, args := range [][]string{{subOutdated, "--nope"}, {subUpdate, "--nope"}} {
		code, out := runCaptured(t, args...)
		if code != exitUsage {
			t.Fatalf("%v: exit %d, want %d", args, code, exitUsage)
		}
		if !strings.Contains(out, "-nope") || !strings.Contains(out, "not defined") {
			t.Fatalf("%v: the diagnosis must name the rejected flag: %q", args, out)
		}
		if !strings.Contains(out, toolPrefix) {
			t.Fatalf("%v: usage must be printed: %q", args, out)
		}
	}
}

func TestRunOutdatedListsGovernedUpdates(t *testing.T) {
	root := t.TempDir()
	writeContract(t, root)
	ctx := context.Background()
	var code int
	out, err := captureStdout(t, func() error {
		var runErr error
		code, runErr = runOutdated(ctx, root, false, fixtureLister)
		return runErr
	})
	if err != nil || code != exitOK {
		t.Fatalf("exit %d, err %v; a completed listing is a reportable outcome", code, err)
	}
	if !strings.Contains(out, "example.org/mod v1.0.0 -> v1.0.1\n") {
		t.Errorf("governed update line missing, have:\n%s", out)
	}
	if !strings.Contains(out, "example.org/ghost v2.0.0 -> v2.1.0 (unapproved)\n") {
		t.Errorf("unapproved marker missing, have:\n%s", out)
	}
	if !strings.Contains(out, "example.org/indirect v1.0.0 -> v1.0.9 (indirect)\n") {
		t.Errorf("indirect marker missing, have:\n%s", out)
	}
	counted, err := captureStdout(t, func() error {
		var runErr error
		code, runErr = runOutdated(ctx, root, true, fixtureLister)
		return runErr
	})
	if err != nil || code != exitOK {
		t.Fatalf("count exit %d, err %v; a completed listing is a reportable outcome", code, err)
	}
	// The fixture approves five modules — the indirect one included — and
	// leaves the ghost unapproved.
	if counted != "5\n" {
		t.Fatalf("governed gate value %q, want \"5\\n\"", counted)
	}
}

func TestRunOutdatedFaultPathExitsOne(t *testing.T) {
	// The test working directory (cmd/waxdep) carries no .wax contract, so
	// the listing fails before any command runs and the fault reaches the
	// operator as text with its stable code.
	code, out := runCaptured(t, subOutdated)
	if code != exitFault {
		t.Fatalf("exit %d, want %d", code, exitFault)
	}
	if !strings.Contains(out, codeConfigLoad) {
		t.Fatalf("fault code missing from output: %q", out)
	}
	if !strings.Contains(out, string(faults.CategoryConfiguration)) {
		t.Fatalf("fault category missing from output: %q", out)
	}
}

func TestRunUpdateWiringFaultExitsOne(t *testing.T) {
	// The update subcommand's wiring runs the real listOutdated against the
	// requested root; a root without the contract fails before any command
	// executes, offline and deterministic.
	code, out := runCaptured(t, subUpdate, "--"+flagRoot, t.TempDir(), "--"+flagDryRun)
	if code != exitFault {
		t.Fatalf("exit %d, want %d", code, exitFault)
	}
	if !strings.Contains(out, codeConfigLoad) {
		t.Fatalf("fault code missing from output: %q", out)
	}
}

func TestParseOutdatedFlags(t *testing.T) {
	if count, err := parseOutdatedFlags(nil); err != nil || count {
		t.Fatalf("no flags: count %v, err %v; want false, nil", count, err)
	}
	if count, err := parseOutdatedFlags([]string{"--" + flagCount}); err != nil || !count {
		t.Fatalf("--count: count %v, err %v; want true, nil", count, err)
	}
	if _, err := parseOutdatedFlags([]string{"stray"}); err == nil {
		t.Fatal("a stray positional argument must be a usage error")
	}
	if _, err := parseOutdatedFlags([]string{"--nope"}); err == nil {
		t.Fatal("an unknown flag must be a usage error")
	}
	if _, err := parseOutdatedFlags([]string{"-h"}); err == nil {
		t.Fatal("the help request must be handled as a usage stop, not a run")
	}
}

func TestParseUpdateFlags(t *testing.T) {
	opts, err := parseUpdateFlags(nil, "default-root")
	if err != nil {
		t.Fatalf("no flags: %v", err)
	}
	if opts.Patch || opts.DryRun || opts.Root != "default-root" {
		t.Fatalf("defaults: %+v, want patch and dry-run off, root default-root", opts)
	}
	opts, err = parseUpdateFlags([]string{"--" + flagPatch, "--" + flagDryRun, "--" + flagRoot, "/tmp/wax"}, "default-root")
	if err != nil {
		t.Fatalf("flags: %v", err)
	}
	if !opts.Patch || !opts.DryRun || opts.Root != "/tmp/wax" {
		t.Fatalf("parsed %+v, want patch and dry-run on, root /tmp/wax", opts)
	}
	if _, err := parseUpdateFlags([]string{"stray"}, "default-root"); err == nil {
		t.Fatal("a stray positional argument must be a usage error")
	}
}
