package assurance

import (
	"bytes"
	"context"
	"fmt"
	"go/format"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

// RuleFormatNotGofmt: a file is not gofmt-formatted.
const RuleFormatNotGofmt = "FMT-NOTGOFMT"

// CheckFormat verifies that every non-testdata Go file in the module is
// gofmt-clean. It formats in process: the decision does not depend on an
// external command's exit code, and CI must never rewrite source to pass.
func CheckFormat(ctx context.Context, root string) gate.CheckResult {
	res := gate.CheckResult{Name: "format", Status: gate.StatusPass}
	checked := 0
	err := walkGoFiles(ctx, root, func(rel string, content []byte) {
		checked++
		formatted, err := format.Source(content)
		if err != nil {
			// A parse error is a build problem, reported by other checks;
			// format itself stays clean on unparseable files.
			return
		}
		if !bytes.Equal(formatted, content) {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleFormatNotGofmt,
				Severity: gate.SeverityMedium,
				File:     rel,
				Message:  "file is not gofmt-formatted; run gofmt -w and commit the result",
			})
		}
	})
	if err != nil {
		return errorResult("format", err)
	}
	res.Detail = fmt.Sprintf("checked %d files", checked)
	return res
}

// walkGoFiles visits every production Go file (testdata, vendor and hidden
// directories excluded) relative to root.
func walkGoFiles(ctx context.Context, root string, visit func(rel string, content []byte)) error {
	return walkFiles(ctx, root, func(path string, d fs.DirEntry) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		visit(filepath.ToSlash(rel), content)
		return nil
	})
}

// walkFiles walks the repository, skipping the directories the assurance
// system never inspects as production code.
// walkSkipSet is a distinct named type: the declared set of directories the
// walker never enters.
type walkSkipSet map[string]bool

func walkFiles(ctx context.Context, root string, visit func(path string, d fs.DirEntry) error) error {
	skip := walkSkipSet{
		".git": true, ".idea": true, ".vscode": true,
		"testdata": true, "vendor": true, "node_modules": true,
	}
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() && path != root {
			if skip[d.Name()] || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
		}
		return visit(path, d)
	})
}

func errorResult(name string, err error) gate.CheckResult {
	return gate.CheckResult{
		Name:   name,
		Status: gate.StatusError,
		Detail: err.Error(),
		Findings: []gate.Finding{{
			Rule:     "CHECK-ERROR",
			Severity: gate.SeverityHigh,
			Message:  fmt.Sprintf("%s: check could not run: %v", name, err),
		}},
	}
}

// sortedStrings returns a sorted copy.
func sortedStrings(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
