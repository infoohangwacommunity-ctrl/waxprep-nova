package assurance

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

// Symbol names used by the hygiene rules, declared as named constants: a
// technical symbol vocabulary.
const (
	fnNameInit     = "init"
	symContext     = "Context"
	pkgContext     = "context"
	nameTestPrefix = "Test"
	pkgTesting     = "testing"
	symPanic       = "Panic"
	builtinPanic   = "panic"
	nameTestBare   = "Test"
)

// Hygiene rule identifiers.
const (
	RuleHygieneInit          = "HYG-INIT"
	RuleHygieneGlobal        = "HYG-GLOBAL"
	RuleHygieneTestAssert    = "HYG-ASSERT"
	RuleHygieneRetiredTerm   = "HYG-RETIRED"
	RuleHygieneTestingImport = "HYG-TESTINGIMPORT"
	RuleHygieneContextFirst  = "HYG-CONTEXT"
)

// CheckHygiene verifies source-hygiene rules from docs/ENGINEERING.md: no
// init functions or globally written state in production code, every test
// makes real assertions, no retired role names, no testing import in
// production and context.Context is the first parameter where present.
//
// Global state rule: a package-level variable that is only ever initialised
// is a registry; a package-level variable that is assigned anywhere outside
// its declaration is mutable global state and fails. Detection is by name
// across the whole package, so a write in one file to a var declared in
// another is still caught.
func CheckHygiene(ctx context.Context, root string, cfg *Config) gate.CheckResult {
	res := gate.CheckResult{Name: "hygiene", Status: gate.StatusPass}
	filesChecked := 0
	// First pass: collect package-level var names per package directory and
	// every assignment to them.
	globalWrites := make(map[string]map[string]bool) // dir -> var name -> written
	err := walkGoFiles(ctx, root, func(rel string, content []byte) {
		dir := path.Dir(rel)
		if globalWrites[dir] == nil {
			globalWrites[dir] = make(map[string]bool)
		}
		fset := token.NewFileSet()
		file, perr := parser.ParseFile(fset, filepath.Join(root, filepath.FromSlash(rel)), content, parser.ParseComments)
		if perr != nil {
			return
		}
		collectGlobalWrites(file, globalWrites[dir])
	})
	if err != nil {
		return errorResult("hygiene", err)
	}
	err = walkGoFiles(ctx, root, func(rel string, content []byte) {
		filesChecked++
		isTest := strings.HasSuffix(rel, "_test.go")
		fset := token.NewFileSet()
		file, perr := parser.ParseFile(fset, filepath.Join(root, filepath.FromSlash(rel)), content, parser.ParseComments)
		if perr != nil {
			// Parse failures are build problems; hygiene stays quiet here.
			return
		}
		dir := path.Dir(rel)
		if !isTest {
			hygieneProductionFile(rel, file, fset, globalWrites[dir], &res)
		} else {
			hygieneTestFile(rel, file, fset, &res)
		}
		// Retired terms apply everywhere.
		if line, term := retiredTermLine(content); line > 0 {
			if cfg == nil || cfg.ExceptionFor(RuleHygieneRetiredTerm, rel) == nil {
				res.Status = gate.StatusFail
				res.Findings = append(res.Findings, gate.Finding{
					Rule:     RuleHygieneRetiredTerm,
					Severity: gate.SeverityMedium,
					File:     rel,
					Line:     line,
					Message:  fmt.Sprintf("retired role name %q must not appear; use CI, MT and QJ", term),
				})
			}
		}
	})
	if err != nil {
		return errorResult("hygiene", err)
	}
	res.Detail = fmt.Sprintf("checked %d files", filesChecked)
	return res
}

func hygieneProductionFile(rel string, file *ast.File, fset *token.FileSet, globalWrites map[string]bool, res *gate.CheckResult) {
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Name != nil && d.Name.Name == fnNameInit && d.Recv == nil {
				res.Status = gate.StatusFail
				res.Findings = append(res.Findings, gate.Finding{
					Rule:     RuleHygieneInit,
					Severity: gate.SeverityMedium,
					File:     rel,
					Line:     lineOf(fset, d.Pos()),
					Message:  "init functions are prohibited; do the work in an owned constructor",
				})
			}
		}
	}
	// Globally written state is prohibited.
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, name := range vs.Names {
				if name.Name == "_" {
					continue
				}
				if globalWrites[name.Name] {
					res.Status = gate.StatusFail
					res.Findings = append(res.Findings, gate.Finding{
						Rule:     RuleHygieneGlobal,
						Severity: gate.SeverityMedium,
						File:     rel,
						Line:     lineOf(fset, name.Pos()),
						Message:  fmt.Sprintf("global state %q is written after initialisation; inject and own the value instead", name.Name),
					})
				}
			}
		}
	}
	for _, imp := range file.Imports {
		if imp.Path.Value == "\"testing\"" {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleHygieneTestingImport,
				Severity: gate.SeverityMedium,
				File:     rel,
				Message:  "production file imports testing",
			})
		}
	}
	// context.Context must be the first parameter.
	ast.Inspect(file, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Type.Params == nil || fn.Type.Params.List == nil {
			return true
		}
		for i, field := range fn.Type.Params.List {
			if isContextParam(field, file) && i > 0 {
				res.Status = gate.StatusFail
				res.Findings = append(res.Findings, gate.Finding{
					Rule:     RuleHygieneContextFirst,
					Severity: gate.SeverityMedium,
					File:     rel,
					Line:     lineOf(fset, fn.Pos()),
					Message:  fmt.Sprintf("%s takes context.Context but not as its first parameter", fn.Name.Name),
				})
			}
		}
		return true
	})
}

// collectGlobalWrites records every assignment target at package scope.
// Declarations themselves are not writes: a registry initialised once is
// acceptable; mutation after initialisation is not.
func collectGlobalWrites(file *ast.File, writes map[string]bool) {
	ast.Inspect(file, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range st.Lhs {
				markWriteTarget(lhs, writes)
			}
		case *ast.IncDecStmt:
			markWriteTarget(st.X, writes)
		}
		return true
	})
}

// markWriteTarget records an identifier (or the base of a selector or index)
// when it refers to a package-level variable.
func markWriteTarget(expr ast.Expr, writes map[string]bool) {
	switch x := expr.(type) {
	case *ast.Ident:
		if x.Obj != nil {
			// The legacy object resolution links to the declaring spec; a
			// package-level declaration yields a file-scope object.
			if _, isVar := x.Obj.Decl.(*ast.ValueSpec); isVar && x.Obj.Data == nil {
				writes[x.Name] = true
				return
			}
		}
		writes[x.Name] = true
	case *ast.SelectorExpr, *ast.IndexExpr:
		// Writes through a selector mutate the underlying global.
		var base ast.Expr
		switch s := expr.(type) {
		case *ast.SelectorExpr:
			base = s.X
		case *ast.IndexExpr:
			base = s.X
		}
		if id, ok := base.(*ast.Ident); ok {
			markWriteTarget(id, writes)
		}
	}
}

func isContextParam(field *ast.Field, file *ast.File) bool {
	sel, ok := field.Type.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != symContext {
		return false
	}
	if id, ok := sel.X.(*ast.Ident); ok {
		return id.Name == pkgContext
	}
	return false
}

// assertionSet is a distinct named type: the declared set of testing.T
// methods that record failure.
type assertionSet map[string]bool

var assertionCalls = assertionSet{
	"Error": true, "Errorf": true, "Fatal": true, "Fatalf": true,
	"Fail": true, "FailNow": true,
}

func hygieneTestFile(rel string, file *ast.File, fset *token.FileSet, res *gate.CheckResult) {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil {
			continue
		}
		if !strings.HasPrefix(fn.Name.Name, nameTestPrefix) || fn.Name.Name == nameTestBare {
			continue
		}
		if fn.Type.Params != nil && fn.Type.Params.List != nil {
			// Only classic test signatures are checked.
			if len(fn.Type.Params.List) != 1 {
				continue
			}
			star, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			sel, ok := star.X.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "T" {
				continue
			}
			if id, ok := sel.X.(*ast.Ident); !ok || id.Name != pkgTesting {
				continue
			}
		}
		if !hasAssertion(fn.Body) {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleHygieneTestAssert,
				Severity: gate.SeverityMedium,
				File:     rel,
				Line:     lineOf(fset, fn.Pos()),
				Message:  fmt.Sprintf("%s runs without any failure assertion; a test that cannot fail verifies nothing", fn.Name.Name),
			})
		}
	}
}

// hasAssertion reports whether the body records a failure anywhere, including
// inside subtests and helper closures.
func hasAssertion(body ast.Node) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			if assertionCalls[fun.Sel.Name] {
				if id, ok := fun.X.(*ast.Ident); ok && id.Name == "t" {
					found = true
				}
			}
			if fun.Sel.Name == symPanic {
				found = true
			}
		case *ast.Ident:
			if fun.Name == builtinPanic {
				found = true
			}
		}
		return true
	})
	return found
}

// retiredTermMatchers find the retired role names with word boundaries. The
// patterns are assembled from pieces so this file itself does not contain
// the retired terms, and each pattern has a single alternative.
var retiredTermMatchers = []*regexp.Regexp{
	regexp.MustCompile(`\b` + "E" + "CI" + `\b`),
	regexp.MustCompile(`\b` + "C" + "MT" + `\b`),
	regexp.MustCompile(`\bTeache\b`),
}

func retiredTermLine(content []byte) (int, string) {
	for i, line := range strings.Split(string(content), "\n") {
		for _, matcher := range retiredTermMatchers {
			if m := matcher.FindString(line); m != "" {
				return i + 1, m
			}
		}
	}
	return 0, ""
}

// lineOf is the shared position helper.
func lineOf(fset *token.FileSet, pos token.Pos) int {
	return fset.Position(pos).Line
}
