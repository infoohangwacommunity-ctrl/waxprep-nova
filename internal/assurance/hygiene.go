package assurance

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// allowedMarkdown reports whether a markdown path is part of the exact
// seven-file project guide.
func allowedMarkdown(rel string) bool {
	switch rel {
	case "README.md", "AGENTS.md",
		"docs/PRODUCT.md", "docs/ROADMAP.md", "docs/ARCHITECTURE.md",
		"docs/ENGINEERING.md", "docs/STATUS.md":
		return true
	default:
		return false
	}
}

// bannedExtensions returns the file extensions of languages the owner
// excluded everywhere.
func bannedExtensions() []string {
	return []string{".py", ".ts", ".tsx", ".js", ".jsx", ".pyc"}
}

// retiredTerms returns the names the project retired. The parts are joined
// so this checker does not flag its own source.
func retiredTerms() []string {
	return []string{"E" + "CI", "C" + "MT", "Tea" + "cher"}
}

// Hygiene runs the repository hygiene gates.
func Hygiene(root string, cfg Config) Report {
	report := Report{Gate: "hygiene"}
	files, err := walkFiles(root, func(string, string) bool { return true })
	if err != nil {
		report.Findings = append(report.Findings, Finding{Rule: RuleHygieneDoc, Message: "walk failed: " + err.Error()})
		return report
	}
	report.Checked = len(files)
	for _, rel := range files {
		name := filepath.Base(rel)
		report.Findings = append(report.Findings, checkFileSet(rel, name)...)
		report.Findings = append(report.Findings, checkRetiredInText(root, rel)...)
	}
	report.Findings = append(report.Findings, checkGoModule(root, cfg)...)
	report.Findings = append(report.Findings, checkGoSources(root)...)
	return report
}

// checkFileSet checks markdown count and banned languages for one path.
func checkFileSet(rel, name string) []Finding {
	var findings []Finding
	lower := strings.ToLower(name)
	for _, ext := range bannedExtensions() {
		if strings.HasSuffix(lower, ext) {
			findings = append(findings, Finding{Rule: RuleHygieneLanguage, Path: rel, Message: "banned language file " + ext})
		}
	}
	if strings.HasSuffix(lower, ".md") && !allowedMarkdown(rel) {
		findings = append(findings, Finding{Rule: RuleHygieneDoc, Path: rel, Message: "markdown file outside the seven-file guide"})
	}
	return findings
}

// checkRetiredInText scans a file for retired terms.
func checkRetiredInText(root, rel string) []Finding {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return nil
	}
	return retiredFindings(rel, string(data))
}

// retiredFindings finds retired terms, with word boundaries, in text.
func retiredFindings(rel, text string) []Finding {
	var findings []Finding
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if strings.Contains(line, "retired terms") {
			continue
		}
		for _, term := range retiredTerms() {
			re := regexp.MustCompile(`\b` + term + `\b`)
			if re.MatchString(line) {
				findings = append(findings, Finding{Rule: RuleHygieneRetired, Path: rel, Line: i + 1, Message: "retired term " + term + " must not appear"})
			}
		}
	}
	return findings
}

// checkGoModule enforces approved dependencies and toolchain pins.
func checkGoModule(root string, cfg Config) []Finding {
	var findings []Finding
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return []Finding{{Rule: RuleHygieneDeps, Path: "go.mod", Message: "missing go.mod"}}
	}
	text := string(data)
	lines := strings.Split(text, "\n")
	inRequire := false
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "require (") {
			inRequire = true
			findings = append(findings, Finding{Rule: RuleHygieneDeps, Path: "go.mod", Line: i + 1, Message: "third-party dependencies need owner approval"})
			continue
		}
		if inRequire {
			if line == ")" {
				inRequire = false
				continue
			}
			if line != "" && !strings.HasPrefix(line, "//") {
				findings = append(findings, Finding{Rule: RuleHygieneDeps, Path: "go.mod", Line: i + 1, Message: "third-party dependencies need owner approval"})
			}
			continue
		}
		if strings.HasPrefix(line, "require ") {
			findings = append(findings, Finding{Rule: RuleHygieneDeps, Path: "go.mod", Line: i + 1, Message: "third-party dependencies need owner approval"})
		}
	}
	if cfg.GoVersion != "" && !strings.Contains(text, "go "+cfg.GoVersion) {
		findings = append(findings, Finding{Rule: RuleHygieneDeps, Path: "go.mod", Message: "go line must match config version " + cfg.GoVersion})
	}
	if cfg.Toolchain != "" && !strings.Contains(text, "toolchain "+cfg.Toolchain) {
		findings = append(findings, Finding{Rule: RuleHygieneDeps, Path: "go.mod", Message: "toolchain must match config " + cfg.Toolchain})
	}
	return findings
}

// checkGoSources runs AST hygiene checks on all Go files.
func checkGoSources(root string) []Finding {
	var findings []Finding
	rels, err := goFiles(root, true)
	if err != nil {
		return []Finding{{Rule: RuleHygieneComment, Message: "walk go files: " + err.Error()}}
	}
	for _, rel := range rels {
		if strings.HasPrefix(dirOf(rel), "testdata") || strings.Contains(rel, "/testdata/") {
			continue
		}
		findings = append(findings, checkOneGoFile(root, rel)...)
	}
	byDir := map[string][]string{}
	for _, rel := range rels {
		if strings.Contains(rel, "/testdata/") || strings.HasPrefix(rel, "testdata/") {
			continue
		}
		byDir[dirOf(rel)] = append(byDir[dirOf(rel)], rel)
	}
	for dir, dirFiles := range byDir {
		findings = append(findings, checkPackageDir(root, dir, dirFiles)...)
	}
	return findings
}

// checkOneGoFile checks one file's AST for hygiene rules.
func checkOneGoFile(root, rel string) []Finding {
	var findings []Finding
	fset, file, err := parseFile(root, rel)
	if err != nil {
		return []Finding{{Rule: RuleHygieneComment, Path: rel, Message: "parse failed: " + err.Error()}}
	}
	isTest := isTestFile(rel)
	for _, imp := range file.Imports {
		path := strings.Trim(imp.Path.Value, `"`)
		if path == "C" {
			findings = append(findings, Finding{Rule: RuleHygieneCgo, Path: rel, Line: lineOf(fset, imp.Pos()), Message: "cgo is off for production"})
		}
		if path == "testing" && !isTest {
			findings = append(findings, Finding{Rule: RuleHygieneTestProd, Path: rel, Line: lineOf(fset, imp.Pos()), Message: "testing package in production code"})
		}
	}
	for _, decl := range file.Decls {
		switch node := decl.(type) {
		case *ast.FuncDecl:
			if node.Name.Name == "init" && node.Recv == nil && !isTest {
				findings = append(findings, Finding{Rule: RuleHygieneInit, Path: rel, Line: lineOf(fset, node.Pos()), Message: "init functions are not allowed"})
			}
			findings = append(findings, checkContextFirst(fset, rel, node)...)
			if isTest && strings.HasPrefix(node.Name.Name, "Test") && node.Recv == nil {
				if !hasAssertion(node.Body) {
					findings = append(findings, Finding{Rule: RuleHygieneAssert, Path: rel, Line: lineOf(fset, node.Pos()), Message: "test has no failure path"})
				}
			}
		case *ast.GenDecl:
			if node.Tok == token.VAR && !isTest && !isSentinelErrorDecl(node) {
				findings = append(findings, Finding{Rule: RuleHygieneGlobal, Path: rel, Line: lineOf(fset, node.Pos()), Message: "package-level var is global mutable state"})
			}
		}
	}
	return findings
}

// isSentinelErrorDecl reports whether a var block only declares immutable
// error sentinels with errors.New.
func isSentinelErrorDecl(decl *ast.GenDecl) bool {
	if len(decl.Specs) == 0 {
		return false
	}
	for _, spec := range decl.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok || len(vs.Values) == 0 {
			return false
		}
		for _, value := range vs.Values {
			call, ok := value.(*ast.CallExpr)
			if !ok {
				return false
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "New" {
				return false
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok || pkg.Name != "errors" {
				return false
			}
		}
	}
	return true
}

// checkContextFirst requires context.Context to be the first parameter.
func checkContextFirst(fset *token.FileSet, rel string, fn *ast.FuncDecl) []Finding {
	if fn.Type.Params == nil {
		return nil
	}
	for i, field := range fn.Type.Params.List {
		sel, ok := field.Type.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		pkg, ok := sel.X.(*ast.Ident)
		if ok && pkg.Name == "context" && sel.Sel.Name == "Context" && i != 0 {
			return []Finding{{Rule: RuleHygieneContext, Path: rel, Line: lineOf(fset, fn.Pos()), Message: "context.Context must be the first parameter"}}
		}
	}
	return nil
}

// hasAssertion reports whether a test body calls a failure helper.
func hasAssertion(body *ast.BlockStmt) bool {
	if body == nil {
		return true
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := ""
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			name = fn.Sel.Name
		case *ast.Ident:
			name = fn.Name
		}
		switch name {
		case "Error", "Errorf", "Fatal", "Fatalf", "Fail", "FailNow":
			found = true
			return false
		}
		for _, prefix := range []string{"assert", "require", "must", "check", "expect", "fail"} {
			if strings.HasPrefix(strings.ToLower(name), prefix) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// checkPackageDir checks package comments and empty placeholder packages.
func checkPackageDir(root, dir string, dirFiles []string) []Finding {
	var findings []Finding
	hasNonTest := false
	hasDoc := false
	hasDecl := false
	packageName := ""
	for _, rel := range dirFiles {
		if isTestFile(rel) {
			continue
		}
		hasNonTest = true
		_, file, err := parseFile(root, rel)
		if err != nil {
			continue
		}
		if packageName == "" {
			packageName = file.Name.Name
		}
		if file.Doc != nil && strings.TrimSpace(file.Doc.Text()) != "" {
			hasDoc = true
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Name.Name != "init" {
					hasDecl = true
				}
			case *ast.GenDecl:
				hasDecl = true
			}
		}
	}
	if hasNonTest && !hasDoc {
		findings = append(findings, Finding{Rule: RuleHygieneComment, Path: dir, Message: "package " + packageName + " has no package comment"})
	}
	if hasNonTest && !hasDecl {
		findings = append(findings, Finding{Rule: RuleHygieneEmpty, Path: dir, Message: "package " + packageName + " is an empty placeholder"})
	}
	return findings
}
