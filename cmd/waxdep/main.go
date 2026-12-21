// Command waxdep is the governed operator behind the repository's automated
// dependency maintenance: it reports the module updates the go tool can see
// and applies patch-level updates, but only for modules carrying a governed,
// licensed approval in the dependencies map of .wax/assurance.json. It is
// the Go logic the dependency-bot workflow drives, and it runs identically
// when an operator invokes it by hand.
//
// The tool does not own the approval decision. Approvals live in the
// assurance contract, waxcheck sbom verifies them against go.mod, and
// waxdep only obeys the contract it reads: a module without an approved,
// licensed entry is reported as unapproved and is never updated. The tool
// likewise owns no CI policy, no scheduling and no student content: it reads
// go.mod and the contract, writes module files when told to, and prints
// machine-greppable reports.
//
// Subcommands:
//
//	outdated [--count]        list modules with newer versions,
//	                          direct and indirect
//	update [--patch] [--dry-run] [--root DIR]
//	                          apply governed updates
//
// Exit codes: 0 for every reportable outcome (including zero updates), 1
// when a fault stopped the tool, 2 for usage errors.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Subcommand names, declared as named constants: the tool's technical
// command vocabulary.
const (
	subOutdated = "outdated"
	subUpdate   = "update"
)

// Flag names of the subcommands.
const (
	flagCount  = "count"
	flagPatch  = "patch"
	flagDryRun = "dry-run"
	flagRoot   = "root"
)

// Process exit codes, the dispositions the workflow greps for.
const (
	exitOK    = 0 // the report or the update run completed
	exitFault = 1 // a fault stopped the tool
	exitUsage = 2 // usage error
)

// Output markers, fixed technical strings of the operator interface.
const (
	toolPrefix           = "waxdep"
	markerUnknownCommand = "unknown command"
)

// go tool invocation fragments, declared as named constants: the technical
// vocabulary of every command the tool runs.
const (
	toolGo      = "go"
	verbList    = "list"
	verbGet     = "get"
	verbMod     = "mod"
	verbTidy    = "tidy"
	verbVerify  = "verify"
	flagModules = "-m"
	flagUpdates = "-u"
	flagJSON    = "-json"
	targetAll   = "all"
)

// main runs the command line and exits with its code.
func main() {
	os.Exit(run(os.Args[1:]))
}

// run executes one command line and returns the process exit code. A fault
// returned by a command is reported as its stable identity, never as the
// wrapped cause's own text.
func run(args []string) int {
	code, err := runCommand(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, toolPrefix+":", faults.Summarise(err))
	}
	return code
}

// runCommand dispatches one command line, returning the exit code and the
// fault, if any, that the caller must report.
func runCommand(args []string) (int, error) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage())
		return exitUsage, nil
	}
	root, err := os.Getwd()
	if err != nil {
		return exitFault, faults.Wrap(err, faults.CategoryResource, codeWorkingDir,
			"the working directory could not be resolved")
	}
	ctx := context.Background()
	switch args[0] {
	case subOutdated:
		count, err := parseOutdatedFlags(args[1:])
		if err != nil {
			fmt.Fprintln(os.Stderr, toolPrefix+":", err)
			fmt.Fprintln(os.Stderr, usage())
			return exitUsage, nil
		}
		return runOutdated(ctx, root, count, listOutdated)
	case subUpdate:
		opts, err := parseUpdateFlags(args[1:], root)
		if err != nil {
			fmt.Fprintln(os.Stderr, toolPrefix+":", err)
			fmt.Fprintln(os.Stderr, usage())
			return exitUsage, nil
		}
		return runUpdate(ctx, opts, listOutdated, execCommand, os.Stdout)
	default:
		fmt.Fprintln(os.Stderr, toolPrefix+":", markerUnknownCommand, args[0])
		fmt.Fprintln(os.Stderr, usage())
		return exitUsage, nil
	}
}

// parseOutdatedFlags parses the outdated subcommand's flags. Unknown flags
// and stray positional arguments are usage errors: a bot-driven command
// line must not be interpreted loosely. The flag set's output is captured
// and discarded because the set's own error text is returned to the caller,
// which reports it once, prefixed.
func parseOutdatedFlags(args []string) (bool, error) {
	var suppressed bytes.Buffer
	fs := flag.NewFlagSet(subOutdated, flag.ContinueOnError)
	fs.SetOutput(&suppressed)
	fs.Usage = func() {} // the caller prints the tool usage
	count := fs.Bool(flagCount, false, "print only the number of governed updates")
	if err := fs.Parse(args); err != nil {
		return false, err
	}
	if fs.NArg() > 0 {
		return false, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return *count, nil
}

// parseUpdateFlags parses the update subcommand's flags. The root flag
// defaults to defaultRoot, the caller's working directory. The flag set's
// output is captured and discarded because the set's own error text is
// returned to the caller, which reports it once, prefixed.
func parseUpdateFlags(args []string, defaultRoot string) (updateOptions, error) {
	var suppressed bytes.Buffer
	fs := flag.NewFlagSet(subUpdate, flag.ContinueOnError)
	fs.SetOutput(&suppressed)
	fs.Usage = func() {} // the caller prints the tool usage
	var opts updateOptions
	fs.BoolVar(&opts.Patch, flagPatch, false, "apply only patch-level version steps")
	fs.BoolVar(&opts.DryRun, flagDryRun, false, "report decisions without changing any file")
	fs.StringVar(&opts.Root, flagRoot, defaultRoot, "module root directory")
	if err := fs.Parse(args); err != nil {
		return opts, err
	}
	if fs.NArg() > 0 {
		return opts, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return opts, nil
}

// usage returns the fixed help text: the two subcommands, their flags and
// the exit-code contract the workflow depends on.
func usage() string {
	return strings.TrimSpace(`
waxdep — WaxPrep governed dependency maintenance

The dependencies map of .wax/assurance.json governs every update: a module
without an approved, licensed entry is reported but never updated. The
approval decision lives in the assurance contract; waxcheck sbom enforces it.

Usage:
  waxdep outdated [--count]
  waxdep update [--patch] [--dry-run] [--root DIR]

Exit codes:
  0  the run completed; see the printed lines and counts
  1  a fault stopped the tool
  2  usage error
`)
}
