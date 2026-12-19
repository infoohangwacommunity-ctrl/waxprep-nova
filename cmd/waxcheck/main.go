// Command waxcheck runs repository assurance checks and audits Go test JSON evidence.
package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "audit-tests" {
		if err := assurance.AuditTestStream(stdin); err != nil {
			fmt.Fprintln(stderr, "waxcheck:", err)
			return 1
		}
		return 0
	}
	if len(args) == 1 && args[0] == "run-tests" {
		cmd := exec.CommandContext(context.Background(), "go", "test", "-json", "-count=1", "./...")
		var evidence bytes.Buffer
		cmd.Stdout = &evidence
		cmd.Stderr = stderr
		testErr := cmd.Run()
		if _, err := io.Copy(stdout, bytes.NewReader(evidence.Bytes())); err != nil {
			fmt.Fprintln(stderr, "waxcheck: write test evidence:", err)
			return 1
		}
		auditErr := assurance.AuditTestStream(bytes.NewReader(evidence.Bytes()))
		if auditErr != nil {
			fmt.Fprintln(stderr, "waxcheck: test evidence:", auditErr)
			return 1
		}
		if testErr != nil {
			fmt.Fprintln(stderr, "waxcheck: go test failed:", testErr)
			return 1
		}
		return 0
	}
	if len(args) >= 2 && args[0] == "source" {
		findings, err := assurance.AnalyzeDir(args[1:]...)
		if err != nil {
			fmt.Fprintln(stderr, "waxcheck:", err)
			return 1
		}
		for _, finding := range findings {
			fmt.Fprintf(stdout, "%s:%d: %s: %s\n", finding.File, finding.Line, finding.Rule, finding.Message)
		}
		if len(findings) > 0 {
			return 1
		}
		return 0
	}
	fmt.Fprintln(stderr, "usage: waxcheck run-tests | audit-tests < evidence | source <directory> [directory ...]")
	return 2
}
