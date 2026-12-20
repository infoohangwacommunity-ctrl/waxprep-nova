// Package testevidence audits the newline-delimited JSON event stream produced
// by `go test -json` and turns it into test evidence for the assurance gate. It
// owns event parsing, completeness checks, inventory comparison and the
// pass/fail policy for test outcomes. It does not own build orchestration,
// explore source code, judge code quality or read student-authored content.
package testevidence

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

const (
	defaultCheckName = "test-evidence"
	rulePrefix       = "testevidence/"

	// test2json stream actions, declared as named constants: the technical
	// vocabulary of the go test protocol.
	actionStart       = "start"
	actionRun         = "run"
	actionOutput      = "output"
	actionPass        = "pass"
	actionFail        = "fail"
	actionSkip        = "skip"
	actionPause       = "pause"
	actionCont        = "cont"
	actionBuildFail   = "build-fail"
	actionBuildOutput = "build-output"

	// maxStderrBytes bounds the stderr captured from a child go command for
	// infrastructure error detail only. It is never placed in findings.
	maxStderrBytes = 64 * 1024
)

// Options controls how a test event stream is verified.
type Options struct {
	// Inventory is the expected set of package import paths, for example the
	// output of `go list ./...`. An empty inventory fails the check because
	// evidence cannot be verified without a baseline.
	Inventory []string
	// AllowNoTests lists package import paths explicitly allowed to have no
	// test files. Any other package with no test files is a failure.
	AllowNoTests []string
	// AllowSkippedTests downgrades skipped-test findings to low severity
	// instead of failing. Skipped counts are still reported and the low
	// findings remain visible. A package-level skip is always a failure.
	AllowSkippedTests bool
	// ExitCode is the process exit code of `go test`. Any non-zero value is a
	// failure. Run overwrites this with the real exit code.
	ExitCode int
}

// PackageStatus is the outcome recorded for one package in an audited stream.
type PackageStatus string

// Package outcomes produced by the auditor.
const (
	PackagePassed  PackageStatus = "passed"
	PackageFailed  PackageStatus = "failed"
	PackageSkipped PackageStatus = "skipped"
	PackageNoTests PackageStatus = "no_tests"
)

// Package is the test evidence collected for one import path.
//
// TestsRun, TestsPassed, TestsFailed and TestsSkipped count unique test-level
// terminal events, including subtests, exactly as reported by go test -json.
// A package with a failed test or a failed build is reported as failed even if
// its terminal package event claimed pass; that inconsistency is also a
// finding.
type Package struct {
	ImportPath   string
	Status       PackageStatus
	TestsRun     int
	TestsPassed  int
	TestsFailed  int
	TestsSkipped int
	Skipped      []string
	Failed       []string
	NoTestFiles  bool
}

// Report is the complete audit of one `go test -json` event stream. Slices are
// sorted where their order is not an observed sequence.
type Report struct {
	Packages          []Package
	Inventory         []string
	MissingFromStream []string
	Unexpected        []string
	Incomplete        []string
	DuplicateTerminal []string
	FailedTests       []string
	SkippedTests      []string
	BuildFailures     []string
	Truncated         bool
	MalformedLines    int
	ExitCode          int

	state reportState
}

// inconsistentStatus records a package terminal event that contradicts the
// test or build evidence seen alongside it.
type inconsistentStatus struct {
	pkg     string
	message string
}

// policy is the normalized test-skip and no-tests policy used by CheckResult.
type policy struct {
	allowSkipped      bool
	allowNoTests      map[string]struct{}
	allowNoTestsOrder []string
}

// reportState keeps information that cannot be reconstructed from the exported
// Report fields alone. It is populated only by Audit.
type reportState struct {
	audited             bool
	policy              policy
	inventoryDuplicates []string
	inventoryInvalid    int
	emptyOutput         bool
	sawTerminal         bool
	noTerminalPackages  []string
	incompleteTests     []string
	inconsistent        []inconsistentStatus
}

// rawEvent is the subset of a test2json event this package interprets. Unknown
// fields are ignored because go test may add new ones.
type rawEvent struct {
	Action      string  `json:"Action"`
	Package     string  `json:"Package"`
	Test        string  `json:"Test"`
	Output      string  `json:"Output"`
	Elapsed     float64 `json:"Elapsed"`
	FailedBuild string  `json:"FailedBuild"`
	ImportPath  string  `json:"ImportPath"`
}

// pkgState accumulates events for one package while the stream is read.
type pkgState struct {
	started         bool
	terminalCount   int
	terminal        PackageStatus
	noTestFilesSeen bool
	buildFailed     bool
	tests           map[string]*testState
}

// testState tracks one test name within a package.
type testState struct {
	running bool
	status  PackageStatus
}

func testRank(s PackageStatus) int {
	switch s {
	case PackageFailed:
		return 3
	case PackageSkipped:
		return 2
	case PackagePassed:
		return 1
	default:
		return 0
	}
}

func packageName(ev rawEvent) string {
	if ev.Package != "" {
		return ev.Package
	}
	return ev.ImportPath
}

func getPkg(pkgs map[string]*pkgState, name string) *pkgState {
	p, ok := pkgs[name]
	if !ok {
		p = &pkgState{tests: make(map[string]*testState)}
		pkgs[name] = p
	}
	return p
}

func getTest(p *pkgState, name string) *testState {
	ts, ok := p.tests[name]
	if !ok {
		ts = &testState{}
		p.tests[name] = ts
	}
	return ts
}

// Audit reads a `go test -json` event stream and returns its evidence report.
// It does not return an error for a failing test or a malformed event stream;
// those conditions are represented in the report and become findings through
// CheckResult. It returns an error only for context cancellation, a nil or
// unreadable stream.
func Audit(ctx context.Context, stream io.Reader, opts Options) (Report, error) {
	if err := ctx.Err(); err != nil {
		return Report{}, fmt.Errorf("testevidence: audit: %w", err)
	}
	if stream == nil {
		return Report{}, errors.New("testevidence: audit: stream is nil")
	}

	inventory, inventoryDuplicates, inventoryInvalid := normalizeInventory(opts.Inventory)
	noTestsOrder, noTestsSet := normalizeSet(opts.AllowNoTests)

	pkgs := make(map[string]*pkgState)
	buildFailures := make(map[string]struct{})
	var order []string
	relation := func(name string) *pkgState {
		p, ok := pkgs[name]
		if !ok {
			p = &pkgState{tests: make(map[string]*testState)}
			pkgs[name] = p
			order = append(order, name)
		}
		return p
	}

	var (
		malformed int
		truncated bool
		sawBytes  bool
	)

	apply := func(ev rawEvent) {
		pkg := packageName(ev)
		if pkg == "" {
			malformed++
			return
		}
		switch ev.Action {
		case actionStart:
			relation(pkg).started = true
		case actionRun:
			p := relation(pkg)
			if ev.Test != "" {
				getTest(p, ev.Test).running = true
			}
		case actionOutput:
			p := relation(pkg)
			if strings.Contains(ev.Output, "[no test files]") {
				p.noTestFilesSeen = true
			}
			if strings.Contains(ev.Output, "[build failed]") {
				p.buildFailed = true
				buildFailures[pkg] = struct{}{}
			}
		case actionBuildFail:
			p := relation(pkg)
			p.buildFailed = true
			buildFailures[pkg] = struct{}{}
		case actionBuildOutput:
			relation(pkg)
		case actionPass, actionFail, actionSkip:
			p := relation(pkg)
			if ev.FailedBuild != "" {
				p.buildFailed = true
				buildFailures[pkg] = struct{}{}
			}
			st := statusForAction(ev.Action)
			if ev.Test != "" {
				ts := getTest(p, ev.Test)
				ts.running = false
				if testRank(st) > testRank(ts.status) {
					ts.status = st
				}
				return
			}
			p.terminalCount++
			if p.terminalCount == 1 || testRank(st) > testRank(p.terminal) {
				p.terminal = st
			}
		case actionPause, actionCont:
			// Pause and continue events carry no outcome information.
		default:
			// Unknown actions are tolerated because go test may add new event
			// kinds; the package is still registered so it is accounted for.
			relation(pkg)
		}
	}

	reader := bufio.NewReaderSize(stream, 64*1024)
	for {
		if err := ctx.Err(); err != nil {
			return Report{}, fmt.Errorf("testevidence: audit: %w", err)
		}
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			hasNewline := line[len(line)-1] == '\n'
			content := bytes.TrimSpace(line)
			if len(content) == 0 {
				// Blank lines are not valid NDJSON events.
				if hasNewline {
					malformed++
				}
			} else {
				sawBytes = true
				ev, ok := parseEvent(content)
				switch {
				case !ok && !hasNewline:
					// The producer stopped in the middle of a JSON value.
					truncated = true
				case !ok:
					malformed++
				default:
					// A valid event; a missing trailing newline on the final
					// line still describes a complete event.
					apply(ev)
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return Report{}, fmt.Errorf("testevidence: audit: read stream: %w", readErr)
		}
	}

	report := Report{
		Inventory:      inventory,
		Truncated:      truncated,
		MalformedLines: malformed,
		ExitCode:       opts.ExitCode,
		state: reportState{
			audited:             true,
			policy:              policy{allowSkipped: opts.AllowSkippedTests, allowNoTests: noTestsSet, allowNoTestsOrder: noTestsOrder},
			inventoryDuplicates: inventoryDuplicates,
			inventoryInvalid:    inventoryInvalid,
			emptyOutput:         !sawBytes,
		},
	}

	sort.Strings(order)
	for _, name := range order {
		p := pkgs[name]
		pkg := Package{ImportPath: name}

		testNames := make([]string, 0, len(p.tests))
		for tn := range p.tests {
			testNames = append(testNames, tn)
		}
		sort.Strings(testNames)
		anyFailed := false
		for _, tn := range testNames {
			ts := p.tests[tn]
			if ts.status == "" {
				if ts.running {
					report.state.incompleteTests = append(report.state.incompleteTests, name+"::"+tn)
				}
				continue
			}
			pkg.TestsRun++
			switch ts.status {
			case PackagePassed:
				pkg.TestsPassed++
			case PackageFailed:
				pkg.TestsFailed++
				anyFailed = true
				pkg.Failed = append(pkg.Failed, tn)
			case PackageSkipped:
				pkg.TestsSkipped++
				pkg.Skipped = append(pkg.Skipped, tn)
			}
		}
		for _, tn := range pkg.Failed {
			report.FailedTests = append(report.FailedTests, name+"::"+tn)
		}
		for _, tn := range pkg.Skipped {
			report.SkippedTests = append(report.SkippedTests, name+"::"+tn)
		}

		if p.terminalCount == 0 {
			if p.started {
				report.Incomplete = append(report.Incomplete, name)
			} else {
				report.state.noTerminalPackages = append(report.state.noTerminalPackages, name)
			}
			continue
		}
		if p.terminalCount > 1 {
			report.DuplicateTerminal = append(report.DuplicateTerminal, name)
		}

		status := p.terminal
		switch {
		case p.noTestFilesSeen && status != PackageFailed:
			status = PackageNoTests
			pkg.NoTestFiles = true
		case anyFailed || p.buildFailed:
			if status == PackagePassed {
				report.state.inconsistent = append(report.state.inconsistent, inconsistentStatus{
					pkg:     name,
					message: fmt.Sprintf("package %q reported pass but contains failing tests or a build failure", name),
				})
			}
			status = PackageFailed
		}
		pkg.Status = status
		report.Packages = append(report.Packages, pkg)
	}

	for name := range buildFailures {
		report.BuildFailures = append(report.BuildFailures, name)
	}
	sort.Strings(report.BuildFailures)
	sort.Strings(report.FailedTests)
	sort.Strings(report.SkippedTests)
	sort.Strings(report.Incomplete)
	sort.Strings(report.DuplicateTerminal)
	sort.Strings(report.state.incompleteTests)
	sort.Strings(report.state.noTerminalPackages)
	sort.Slice(report.state.inconsistent, func(i, j int) bool {
		return report.state.inconsistent[i].pkg < report.state.inconsistent[j].pkg
	})
	report.state.sawTerminal = len(report.Packages) > 0

	present := make(map[string]struct{}, len(report.Packages))
	for _, pkg := range report.Packages {
		present[pkg.ImportPath] = struct{}{}
	}
	for _, inv := range inventory {
		if _, ok := present[inv]; !ok {
			report.MissingFromStream = append(report.MissingFromStream, inv)
		}
	}
	if len(inventory) > 0 {
		invSet := make(map[string]struct{}, len(inventory))
		for _, inv := range inventory {
			invSet[inv] = struct{}{}
		}
		for _, pkg := range report.Packages {
			if _, ok := invSet[pkg.ImportPath]; !ok {
				report.Unexpected = append(report.Unexpected, pkg.ImportPath)
			}
		}
	}
	return report, nil
}

// statusForAction maps a terminal test2json action to a package status.
func statusForAction(action string) PackageStatus {
	switch action {
	case actionPass:
		return PackagePassed
	case actionFail:
		return PackageFailed
	case actionSkip:
		return PackageSkipped
	default:
		return ""
	}
}

// parseEvent decodes one JSON line. A line is malformed when it is not valid
// JSON or does not carry a non-empty Action.
func parseEvent(line []byte) (rawEvent, bool) {
	var ev rawEvent
	if err := json.Unmarshal(bytes.TrimSpace(line), &ev); err != nil {
		return rawEvent{}, false
	}
	ev.Action = strings.TrimSpace(ev.Action)
	if ev.Action == "" {
		return rawEvent{}, false
	}
	return ev, true
}

func normalizeInventory(in []string) ([]string, []string, int) {
	seen := make(map[string]struct{}, len(in))
	duplicateSeen := make(map[string]struct{})
	var out []string
	var duplicates []string
	invalid := 0
	for _, raw := range in {
		p := strings.TrimSpace(raw)
		if p == "" {
			invalid++
			continue
		}
		if _, ok := seen[p]; ok {
			if _, already := duplicateSeen[p]; !already {
				duplicateSeen[p] = struct{}{}
				duplicates = append(duplicates, p)
			}
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	sort.Strings(out)
	sort.Strings(duplicates)
	return out, duplicates, invalid
}

func normalizeSet(in []string) ([]string, map[string]struct{}) {
	set := make(map[string]struct{}, len(in))
	var out []string
	for _, raw := range in {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if _, ok := set[p]; ok {
			continue
		}
		set[p] = struct{}{}
		out = append(out, p)
	}
	sort.Strings(out)
	return out, set
}

// CheckResult converts the report into the gate's per-check result. An empty
// name defaults to "test-evidence". The check fails closed: it passes only when
// there are no findings at high severity or above and the report is internally
// coherent.
func (r Report) CheckResult(name string) gate.CheckResult {
	name = strings.TrimSpace(name)
	if name == "" {
		name = defaultCheckName
	}

	findings := make([]gate.Finding, 0, 8)
	add := func(rule string, sev gate.Severity, pkg, message string) {
		findings = append(findings, gate.Finding{
			Rule:     rulePrefix + rule,
			Severity: sev,
			Package:  pkg,
			Message:  message,
		})
	}

	st := r.state
	if st.audited {
		for _, dup := range st.inventoryDuplicates {
			add("inventory-duplicate", gate.SeverityHigh, dup,
				fmt.Sprintf("package inventory lists package %q more than once", dup))
		}
		if st.inventoryInvalid > 0 {
			add("invalid-inventory", gate.SeverityHigh, "",
				fmt.Sprintf("package inventory contains %d empty entries", st.inventoryInvalid))
		}
		if st.emptyOutput {
			add("empty-output", gate.SeverityHigh, "", "test event stream was empty")
		} else if !st.sawTerminal {
			add("no-terminal-events", gate.SeverityHigh, "",
				"test event stream contained no terminal package event")
		}
		for _, id := range st.incompleteTests {
			pkg, test, ok := splitTestID(id)
			if !ok {
				continue
			}
			add("incomplete-test", gate.SeverityHigh, pkg,
				fmt.Sprintf("test %q in package %q did not report a terminal event", test, pkg))
		}
		for _, inc := range st.inconsistent {
			add("inconsistent-status", gate.SeverityHigh, inc.pkg, inc.message)
		}
	}

	if len(r.Inventory) == 0 {
		add("no-inventory", gate.SeverityHigh, "",
			"package inventory is empty; test evidence cannot be verified")
	}

	if r.Truncated {
		add("truncated", gate.SeverityHigh, "", "test event stream ended with an incomplete JSON line")
	}
	if r.MalformedLines > 0 {
		add("malformed-output", gate.SeverityHigh, "",
			fmt.Sprintf("test event stream contained %d malformed line(s)", r.MalformedLines))
	}
	if r.ExitCode != 0 {
		add("nonzero-exit", gate.SeverityHigh, "",
			fmt.Sprintf("go test exited with code %d", r.ExitCode))
	}

	incompleteSet := make(map[string]struct{}, len(r.Incomplete))
	for _, pkg := range r.Incomplete {
		incompleteSet[pkg] = struct{}{}
		add("incomplete-package", gate.SeverityHigh, pkg,
			fmt.Sprintf("package %q started but did not report a terminal event", pkg))
	}
	if st.audited {
		for _, pkg := range st.noTerminalPackages {
			if _, started := incompleteSet[pkg]; started {
				continue
			}
			add("incomplete-package", gate.SeverityHigh, pkg,
				fmt.Sprintf("package %q reported events but did not report a terminal event", pkg))
		}
	}
	for _, pkg := range r.DuplicateTerminal {
		add("duplicate-terminal", gate.SeverityHigh, pkg,
			fmt.Sprintf("package %q reported more than one terminal event", pkg))
	}

	pkgSet := make(map[string]struct{}, len(r.Packages))
	for _, p := range r.Packages {
		if p.ImportPath != "" {
			pkgSet[p.ImportPath] = struct{}{}
		}
	}
	for _, inv := range r.Inventory {
		if _, ok := pkgSet[inv]; !ok {
			add("package-missing", gate.SeverityHigh, inv,
				fmt.Sprintf("package %q is in the inventory but absent from the test stream", inv))
		}
	}
	if len(r.Inventory) > 0 {
		invSet := make(map[string]struct{}, len(r.Inventory))
		for _, inv := range r.Inventory {
			invSet[inv] = struct{}{}
		}
		for _, p := range r.Packages {
			if p.ImportPath == "" {
				continue
			}
			if _, ok := invSet[p.ImportPath]; !ok {
				add("package-unexpected", gate.SeverityHigh, p.ImportPath,
					fmt.Sprintf("package %q is not in the inventory", p.ImportPath))
			}
		}
	}
	if !st.audited {
		for _, inv := range r.MissingFromStream {
			if _, present := pkgSet[inv]; !present {
				continue
			}
			if _, incomplete := incompleteSet[inv]; incomplete {
				continue
			}
			add("package-missing", gate.SeverityHigh, inv,
				fmt.Sprintf("package %q never reported a terminal event", inv))
		}
	}

	for _, pkg := range r.BuildFailures {
		add("build-failed", gate.SeverityHigh, pkg,
			fmt.Sprintf("package %q failed to build", pkg))
	}

	skipSeverity := gate.SeverityHigh
	if st.policy.allowSkipped {
		skipSeverity = gate.SeverityLow
	}

	for _, id := range r.FailedTests {
		pkg, test, ok := splitTestID(id)
		if !ok {
			add("test-failed", gate.SeverityHigh, "", fmt.Sprintf("test id %q failed", id))
			continue
		}
		add("test-failed", gate.SeverityHigh, pkg,
			fmt.Sprintf("test %q failed in package %q", test, pkg))
	}
	for _, id := range r.SkippedTests {
		pkg, test, ok := splitTestID(id)
		if !ok {
			add("test-skipped", skipSeverity, "", fmt.Sprintf("test id %q skipped", id))
			continue
		}
		add("test-skipped", skipSeverity, pkg,
			fmt.Sprintf("test %q skipped in package %q", test, pkg))
	}

	for _, p := range r.Packages {
		for _, test := range p.Failed {
			add("test-failed", gate.SeverityHigh, p.ImportPath,
				fmt.Sprintf("test %q failed in package %q", test, p.ImportPath))
		}
		for _, test := range p.Skipped {
			add("test-skipped", skipSeverity, p.ImportPath,
				fmt.Sprintf("test %q skipped in package %q", test, p.ImportPath))
		}

		switch p.Status {
		case PackageFailed:
			if len(p.Failed) == 0 {
				if _, incomplete := incompleteSet[p.ImportPath]; incomplete {
					break
				}
				add("test-failed", gate.SeverityHigh, p.ImportPath,
					fmt.Sprintf("package %q failed", p.ImportPath))
			}
		case PackageSkipped:
			add("package-skipped", gate.SeverityHigh, p.ImportPath,
				fmt.Sprintf("package %q was skipped", p.ImportPath))
		case PackageNoTests:
			if _, allowed := st.policy.allowNoTests[p.ImportPath]; !allowed {
				add("package-untested", gate.SeverityHigh, p.ImportPath,
					fmt.Sprintf("package %q has no test files and is not allowed to be untested", p.ImportPath))
			}
		case PackagePassed:
			if p.TestsRun == 0 {
				add("no-tests-ran", gate.SeverityHigh, p.ImportPath,
					fmt.Sprintf("package %q passed with zero tests run", p.ImportPath))
			}
		default:
			add("invalid-package-status", gate.SeverityHigh, p.ImportPath,
				fmt.Sprintf("package %q has unrecognized status %q", p.ImportPath, string(p.Status)))
		}
	}

	findings = dedupeFindings(findings)

	hardFailure := false
	for _, f := range findings {
		if f.Severity == gate.SeverityCritical || f.Severity == gate.SeverityHigh || f.Severity == "" {
			hardFailure = true
			break
		}
	}

	consistent := !r.Truncated &&
		r.MalformedLines == 0 &&
		r.ExitCode == 0 &&
		len(r.Inventory) > 0 &&
		len(r.FailedTests) == 0 &&
		len(r.BuildFailures) == 0 &&
		len(r.MissingFromStream) == 0 &&
		len(r.Unexpected) == 0 &&
		len(r.Incomplete) == 0 &&
		len(r.DuplicateTerminal) == 0
	for _, p := range r.Packages {
		switch p.Status {
		case PackagePassed:
			if p.TestsRun == 0 {
				consistent = false
			}
		case PackageNoTests:
			if _, allowed := st.policy.allowNoTests[p.ImportPath]; !allowed {
				consistent = false
			}
		default:
			consistent = false
		}
	}

	status := gate.StatusFail
	if consistent && !hardFailure {
		status = gate.StatusPass
	}

	counts := make(map[PackageStatus]int)
	totalTests := 0
	for _, p := range r.Packages {
		counts[p.Status]++
		totalTests += p.TestsRun
	}
	stale := staleAllowances(st.policy, r.Packages)
	detail := fmt.Sprintf(
		"packages=%d inventory=%d passed=%d failed=%d skipped=%d no_tests=%d tests=%d failed_tests=%d skipped_tests=%d missing=%d unexpected=%d incomplete=%d duplicates=%d build_failures=%d malformed=%d exit=%d truncated=%t findings=%d",
		len(r.Packages), len(r.Inventory), counts[PackagePassed], counts[PackageFailed],
		counts[PackageSkipped], counts[PackageNoTests], totalTests, len(r.FailedTests),
		len(r.SkippedTests), len(r.MissingFromStream), len(r.Unexpected), len(r.Incomplete),
		len(r.DuplicateTerminal), len(r.BuildFailures), r.MalformedLines, r.ExitCode,
		r.Truncated, len(findings),
	)
	if len(stale) > 0 {
		detail += " stale_no_test_allowances=" + strings.Join(stale, ",")
	}

	var out []gate.Finding
	if len(findings) > 0 {
		out = findings
	}
	return gate.CheckResult{
		Name:     name,
		Status:   status,
		Detail:   detail,
		Findings: out,
	}
}

func staleAllowances(p policy, packages []Package) []string {
	if len(p.allowNoTestsOrder) == 0 {
		return nil
	}
	withTests := make(map[string]struct{})
	for _, pkg := range packages {
		if pkg.TestsRun > 0 {
			withTests[pkg.ImportPath] = struct{}{}
		}
	}
	var stale []string
	for _, allowed := range p.allowNoTestsOrder {
		if _, ok := withTests[allowed]; ok {
			stale = append(stale, allowed)
		}
	}
	return stale
}

func splitTestID(id string) (pkg, test string, ok bool) {
	i := strings.Index(id, "::")
	if i <= 0 || i+2 >= len(id) {
		return "", "", false
	}
	return id[:i], id[i+2:], true
}

// dedupeFindings sorts findings by rule, package, message and severity and
// removes exact duplicates. The result is deterministic.
func dedupeFindings(findings []gate.Finding) []gate.Finding {
	sort.Slice(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if a.Rule != b.Rule {
			return a.Rule < b.Rule
		}
		if a.Package != b.Package {
			return a.Package < b.Package
		}
		if a.Message != b.Message {
			return a.Message < b.Message
		}
		return a.Severity < b.Severity
	})
	type key struct {
		rule, pkg, message string
		severity           gate.Severity
	}
	seen := make(map[key]struct{}, len(findings))
	out := findings[:0]
	for _, f := range findings {
		k := key{rule: f.Rule, pkg: f.Package, message: f.Message, severity: f.Severity}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, f)
	}
	return out
}

// ListInventory returns the sorted, de-duplicated import paths reported by
// `go list -f {{.ImportPath}} ./...` in dir. It fails on a non-zero exit and
// ignores stderr noise.
func ListInventory(ctx context.Context, dir string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("testevidence: list inventory: %w", err)
	}
	cmd := exec.CommandContext(ctx, "go", "list", "-f", "{{.ImportPath}}", "./...")
	cmd.Dir = dir
	cmd.Env = os.Environ()
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("testevidence: list inventory: %w", ctxErr)
		}
		return nil, fmt.Errorf("testevidence: list inventory: %w", err)
	}
	seen := make(map[string]struct{})
	var inventory []string
	for _, line := range strings.Split(stdout.String(), "\n") {
		p := strings.TrimSpace(line)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		inventory = append(inventory, p)
	}
	sort.Strings(inventory)
	return inventory, nil
}

// Run executes `go test -json -count=1 <extraArgs> ./...` in dir and audits the
// stream. When opts.Inventory is empty it is filled from ListInventory first.
// A non-zero test exit is evidence recorded in the report, not an error; Run
// returns an error only when the command cannot be started, the context is
// cancelled or the stream cannot be read.
func Run(ctx context.Context, dir string, opts Options, extraArgs ...string) (Report, error) {
	if err := ctx.Err(); err != nil {
		return Report{}, fmt.Errorf("testevidence: run: %w", err)
	}
	if len(opts.Inventory) == 0 {
		inventory, err := ListInventory(ctx, dir)
		if err != nil {
			return Report{}, err
		}
		opts.Inventory = inventory
	}

	args := []string{"test", "-json", "-count=1"}
	args = append(args, extraArgs...)
	args = append(args, "./...")

	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Report{}, fmt.Errorf("testevidence: run: stdout pipe: %w", err)
	}
	stderr := &boundedBuffer{limit: maxStderrBytes}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Report{}, fmt.Errorf("testevidence: run: %w", ctxErr)
		}
		return Report{}, fmt.Errorf("testevidence: run: start go test: %w", err)
	}

	auditOpts := opts
	auditOpts.ExitCode = 0
	report, auditErr := Audit(ctx, stdout, auditOpts)
	if auditErr != nil {
		// Stop the child so a blocked writer cannot keep the process alive, then
		// reap it before returning the audit error.
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Report{}, fmt.Errorf("testevidence: run: %w", ctxErr)
		}
		detail := stderr.detail()
		if detail != "" {
			return Report{}, fmt.Errorf("testevidence: run: audit stream: %w: %s", auditErr, detail)
		}
		return Report{}, fmt.Errorf("testevidence: run: audit stream: %w", auditErr)
	}

	waitErr := cmd.Wait()
	if waitErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Report{}, fmt.Errorf("testevidence: run: %w", ctxErr)
		}
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			report.ExitCode = exitErr.ExitCode()
			return report, nil
		}
		detail := stderr.detail()
		if detail != "" {
			return Report{}, fmt.Errorf("testevidence: run: wait for go test: %w: %s", waitErr, detail)
		}
		return Report{}, fmt.Errorf("testevidence: run: wait for go test: %w", waitErr)
	}
	report.ExitCode = 0
	return report, nil
}

// boundedBuffer keeps at most limit bytes written to it and silently discards
// the rest, always reporting the full write length so io.Copy never stalls.
type boundedBuffer struct {
	limit int
	buf   []byte
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if len(b.buf) < b.limit {
		remaining := b.limit - len(b.buf)
		if remaining > len(p) {
			remaining = len(p)
		}
		b.buf = append(b.buf, p[:remaining]...)
	}
	return len(p), nil
}

func (b *boundedBuffer) detail() string {
	text := strings.TrimSpace(string(b.buf))
	if text == "" {
		return ""
	}
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 512 {
		text = text[:512] + "..."
	}
	return text
}
