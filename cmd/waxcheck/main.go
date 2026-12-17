// Command waxcheck runs the WaxPrep engineering gates. It owns pass or fail
// decisions for hygiene, format, architecture, hardcoding detection,
// workflows, tests, coverage and threshold ratchets.
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		return usage()
	}
	cmd := args[0]
	rest := args[1:]
	now := time.Now().UTC()
	switch cmd {
	case "all":
		return runAll(rest, now)
	case "format":
		root, _, ok := loadCommon(rest)
		if !ok {
			return 2
		}
		return exitCode(assurance.PrintReport(os.Stdout, assurance.Format(root)))
	case "hygiene":
		root, cfg, ok := loadCommon(rest)
		if !ok {
			return 2
		}
		return exitCode(assurance.PrintReport(os.Stdout, assurance.Hygiene(root, cfg)))
	case "arch":
		root, cfg, ok := loadCommon(rest)
		if !ok {
			return 2
		}
		return exitCode(assurance.PrintReport(os.Stdout, assurance.Architecture(root, cfg)))
	case "detector":
		root, cfg, ok := loadCommon(rest)
		if !ok {
			return 2
		}
		return exitCode(assurance.PrintReport(os.Stdout, assurance.Detector(root, cfg, now)))
	case "workflow":
		root, _, ok := loadCommon(rest)
		if !ok {
			return 2
		}
		return exitCode(assurance.PrintReport(os.Stdout, assurance.Workflows(root)))
	case "testaudit":
		return runTestAudit(rest, now)
	case "coverage":
		return runCoverage(rest)
	case "ratchet":
		return runRatchet(rest)
	default:
		return usage()
	}
}

// commonFlags are shared by every subcommand.
type commonFlags struct {
	root   string
	config string
}

func addCommonFlags(set *flag.FlagSet) *commonFlags {
	cf := &commonFlags{}
	set.StringVar(&cf.root, "root", ".", "repository root")
	set.StringVar(&cf.config, "config", "", "config path (default .wax/assurance.json)")
	return cf
}

func loadCommon(args []string) (string, assurance.Config, bool) {
	set := flag.NewFlagSet("waxcheck", flag.ContinueOnError)
	cf := addCommonFlags(set)
	if err := set.Parse(args); err != nil {
		return "", assurance.Config{}, false
	}
	cfg, err := assurance.ConfigFromFile(cf.root, cf.config)
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck config error:", err)
		return "", assurance.Config{}, false
	}
	return cf.root, cfg, true
}

func runAll(args []string, now time.Time) int {
	set := flag.NewFlagSet("all", flag.ContinueOnError)
	cf := addCommonFlags(set)
	testReport := set.String("test-report", "", "path to go test -json output")
	coverageProfile := set.String("coverage", "", "path to coverage profile")
	cfgPath := set.String("base-config", "", "path to base branch config for ratchet")
	if err := set.Parse(args); err != nil {
		return 2
	}
	cfg, err := assurance.ConfigFromFile(cf.root, cf.config)
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck config error:", err)
		return 2
	}
	root := cf.root
	total := assurance.RunSourceGates(root, cfg, now, os.Stdout)
	if *testReport != "" {
		f, openErr := os.Open(*testReport)
		if openErr != nil {
			fmt.Fprintln(os.Stderr, "open test report:", openErr)
			return 1
		}
		report := assurance.TestAudit(f, cfg, now)
		_ = f.Close()
		total += assurance.PrintReport(os.Stdout, report)
	} else {
		fmt.Fprintln(os.Stderr, "waxcheck: no --test-report supplied; test audit skipped")
		total++
	}
	if *coverageProfile != "" {
		f, openErr := os.Open(*coverageProfile)
		if openErr != nil {
			fmt.Fprintln(os.Stderr, "open coverage profile:", openErr)
			return 1
		}
		report := assurance.Coverage(f, cfg)
		_ = f.Close()
		total += assurance.PrintReport(os.Stdout, report)
	} else {
		fmt.Fprintln(os.Stderr, "waxcheck: no --coverage supplied; coverage gate skipped")
		total++
	}
	if *cfgPath != "" {
		base, baseErr := assurance.ConfigFromFile(root, *cfgPath)
		if baseErr != nil {
			fmt.Fprintln(os.Stderr, "load base config:", baseErr)
			return 1
		}
		total += assurance.PrintReport(os.Stdout, assurance.Ratchet(base, cfg))
	}
	if total > 0 {
		return 1
	}
	return 0
}

func runTestAudit(args []string, now time.Time) int {
	set := flag.NewFlagSet("testaudit", flag.ContinueOnError)
	cf := addCommonFlags(set)
	report := set.String("report", "", "path to go test -json output")
	if err := set.Parse(args); err != nil {
		return 2
	}
	cfg, err := assurance.ConfigFromFile(cf.root, cf.config)
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck config error:", err)
		return 2
	}
	if *report == "" {
		fmt.Fprintln(os.Stderr, "testaudit needs --report")
		return 2
	}
	f, err := os.Open(*report)
	if err != nil {
		fmt.Fprintln(os.Stderr, "open report:", err)
		return 1
	}
	defer func() { _ = f.Close() }()
	return exitCode(assurance.PrintReport(os.Stdout, assurance.TestAudit(f, cfg, now)))
}

func runCoverage(args []string) int {
	set := flag.NewFlagSet("coverage", flag.ContinueOnError)
	cf := addCommonFlags(set)
	profile := set.String("profile", "", "path to coverage profile")
	if err := set.Parse(args); err != nil {
		return 2
	}
	cfg, err := assurance.ConfigFromFile(cf.root, cf.config)
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck config error:", err)
		return 2
	}
	if *profile == "" {
		fmt.Fprintln(os.Stderr, "coverage needs --profile")
		return 2
	}
	f, err := os.Open(*profile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "open profile:", err)
		return 1
	}
	defer func() { _ = f.Close() }()
	return exitCode(assurance.PrintReport(os.Stdout, assurance.Coverage(f, cfg)))
}

func runRatchet(args []string) int {
	set := flag.NewFlagSet("ratchet", flag.ContinueOnError)
	cf := addCommonFlags(set)
	basePath := set.String("base", "", "path to base branch config")
	if err := set.Parse(args); err != nil {
		return 2
	}
	cfg, err := assurance.ConfigFromFile(cf.root, cf.config)
	if err != nil {
		fmt.Fprintln(os.Stderr, "waxcheck config error:", err)
		return 2
	}
	if *basePath == "" {
		fmt.Fprintln(os.Stderr, "ratchet needs --base")
		return 2
	}
	data, err := os.ReadFile(*basePath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "read base config:", err)
		return 1
	}
	base, err := assurance.ParseConfig(data)
	if err != nil {
		fmt.Fprintln(os.Stderr, "parse base config:", err)
		return 1
	}
	return exitCode(assurance.PrintReport(os.Stdout, assurance.Ratchet(base, cfg)))
}

func exitCode(findings int) int {
	if findings > 0 {
		return 1
	}
	return 0
}

func usage() int {
	fmt.Fprintln(os.Stderr, "usage: waxcheck <all|format|hygiene|arch|detector|workflow|testaudit|coverage|ratchet> [flags]")
	return 2
}
