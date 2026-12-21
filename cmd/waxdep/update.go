package main

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Skip reason tokens, named constants: the machine-greppable reasons an
// update was not applied.
const (
	skipUnapproved = "skip-unapproved"
	skipNotPatch   = "skip-not-patch"
	skipPseudo     = "skip-pseudo"
	skipPrerelease = "skip-prerelease"
)

// reasonEligible is the empty reason token: no rule blocks the step.
const reasonEligible = ""

// Fault codes of the update pipeline.
const (
	codeWorkingDir  = "DEP-CWD-FAILED"
	codeGetUpdate   = "DEP-GET-FAILED"
	codeTidyModules = "DEP-TIDY-FAILED"
	codeVerifyMods  = "DEP-VERIFY-FAILED"
)

// Disposition markers of the decision lines.
const (
	dispositionApplied    = "applied"
	dispositionWouldApply = "would-apply"
	dispositionSkipped    = "skipped"
)

// Line formats of the decision report and the summary.
const (
	formatDecisionLine   = "%s %s" + arrow + "%s %s"
	formatSummaryApplied = "applied %d updates"
	formatSummaryDryRun  = "dry run: %d updates would be applied"
)

// versionSeparator joins a module path and a version for go get.
const versionSeparator = "@"

// maxOutputTail caps the captured command output kept in an error's cause.
const maxOutputTail = 512

// UpdateDecision is one module's patch-update disposition.
type UpdateDecision struct {
	Report  OutdatedReport
	Applied bool
	Reason  string // why it was skipped, when it was: one of the skip reason tokens
}

// updateOptions carries the update subcommand's configuration.
type updateOptions struct {
	Patch  bool
	DryRun bool
	Root   string
}

// outdatedLister reports the available module updates for a module root;
// the production implementation is listOutdated.
type outdatedLister func(ctx context.Context, root string) ([]OutdatedReport, error)

// cmdRunner runs one external command in a directory. The production
// implementation is execCommand; tests inject fakes so the pipeline can be
// verified without executing the go tool.
type cmdRunner func(ctx context.Context, dir string, name string, args ...string) error

// runUpdate lists the available updates, decides each one and applies the
// governed ones. With Patch set only approved patch-level steps are
// applied; without it every approved update is, whatever its shape.
// DryRun decides and reports without executing anything. Every decision
// prints one line and the run ends with the summary "applied N updates" or
// "dry run: N updates would be applied". The exit code is zero for every
// reportable outcome — including zero updates — and non-zero only when a
// fault stopped the tool.
func runUpdate(ctx context.Context, opts updateOptions, list outdatedLister, run cmdRunner, out io.Writer) (int, error) {
	reports, err := list(ctx, opts.Root)
	if err != nil {
		return exitFault, err
	}
	applied := 0
	for _, report := range reports {
		decision := decideUpdate(report, opts.Patch)
		if decision.Reason == reasonEligible {
			if opts.DryRun {
				applied++
			} else {
				if err := applyUpdate(ctx, run, opts.Root, decision.Report.Module, decision.Report.Update); err != nil {
					return exitFault, err
				}
				decision.Applied = true
				applied++
			}
		}
		printDecision(out, decision)
	}
	if opts.DryRun {
		fmt.Fprintf(out, formatSummaryDryRun+"\n", applied)
	} else {
		fmt.Fprintf(out, formatSummaryApplied+"\n", applied)
	}
	return exitOK, nil
}

// decideUpdate classifies one report under the subcommand's flags without
// executing anything: the reason is the empty token exactly when the update
// is approved and, with patchOnly, a safe patch-level step.
func decideUpdate(report OutdatedReport, patchOnly bool) UpdateDecision {
	if !report.Approved {
		return UpdateDecision{Report: report, Reason: skipUnapproved}
	}
	if patchOnly {
		return UpdateDecision{Report: report, Reason: patchSkipReason(report.Current, report.Update)}
	}
	return UpdateDecision{Report: report}
}

// printDecision writes one decision line: the module, both versions and the
// disposition, where a skip disposition carries the reason token and an
// eligible update that was not executed is a dry-run step.
func printDecision(out io.Writer, decision UpdateDecision) {
	disposition := dispositionWouldApply
	switch {
	case decision.Reason != reasonEligible:
		disposition = dispositionSkipped + " " + decision.Reason
	case decision.Applied:
		disposition = dispositionApplied
	}
	fmt.Fprintf(out, formatDecisionLine+"\n",
		decision.Report.Module, decision.Report.Current, decision.Report.Update, disposition)
}

// applyUpdate applies one module update in root through the command runner:
// `go get MODULE@VERSION`, then `go mod tidy`, then `go mod verify`. A
// failed step is a dependency fault naming the step; the commands' captured
// output stays in the fault's cause chain, never streamed to the operator.
func applyUpdate(ctx context.Context, run cmdRunner, root, module, version string) error {
	target := module + versionSeparator + version
	if err := run(ctx, root, toolGo, verbGet, target); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeGetUpdate,
			"go get failed for "+target)
	}
	if err := run(ctx, root, toolGo, verbMod, verbTidy); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeTidyModules,
			"go mod tidy failed after the update")
	}
	if err := run(ctx, root, toolGo, verbMod, verbVerify); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeVerifyMods,
			"go mod verify failed after the update")
	}
	return nil
}

// execCommand is the production command runner: it runs one command in dir
// with the output captured, so nothing a subcommand prints is streamed to
// the operator unreviewed. On failure the captured tail stays in the error
// chain, where the fault model keeps it out of rendered text.
func execCommand(ctx context.Context, dir string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, outputTail(out))
	}
	return nil
}

// outputTail returns at most maxOutputTail trailing bytes of a command's
// captured output — the part that usually carries the diagnosis — collapsed
// to one line.
func outputTail(out []byte) string {
	tail := out
	if len(tail) > maxOutputTail {
		tail = tail[len(tail)-maxOutputTail:]
	}
	return strings.Join(strings.Fields(string(tail)), " ")
}
