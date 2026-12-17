package assurance

import (
	"go/ast"
	"go/token"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Detector runs the static layers of the universal hardcoding detector.
func Detector(root string, cfg Config, now time.Time) Report {
	report := Report{Gate: "detector"}
	testLits, err := collectTestLiterals(root)
	if err != nil {
		report.Findings = append(report.Findings, Finding{Rule: RuleDetList, Message: "walk test literals: " + err.Error()})
		return report
	}
	prodFiles, err := goFiles(root, false)
	if err != nil {
		report.Findings = append(report.Findings, Finding{Rule: RuleDetList, Message: "walk failed: " + err.Error()})
		return report
	}
	for _, rel := range prodFiles {
		if strings.Contains(rel, "/testdata/") || strings.HasPrefix(rel, "testdata/") {
			continue
		}
		profile, ok := profileFor(cfg, dirOf(rel))
		if !ok || profile == "tooling" {
			continue
		}
		report.Checked++
		report.Findings = append(report.Findings, scanDetectorFile(root, rel, testLits)...)
	}
	report.Findings = append(report.Findings, scanEmbedDirectives(root, prodFiles, cfg)...)
	report.Findings = ApplyExceptions(cfg, report.Findings, now)
	return report
}

// collectTestLiterals gathers distinctive literal strings from test files.
func collectTestLiterals(root string) (map[string]bool, error) {
	literals := map[string]bool{}
	rels, err := goFiles(root, true)
	if err != nil {
		return nil, err
	}
	for _, rel := range rels {
		if !isTestFile(rel) || strings.Contains(rel, "/testdata/") || strings.HasPrefix(rel, "testdata/") {
			continue
		}
		fset, file, parseErr := parseFile(root, rel)
		if parseErr != nil {
			continue
		}
		_ = fset
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			value, unquoteErr := strconv.Unquote(lit.Value)
			if unquoteErr == nil && len(value) >= 6 {
				literals[value] = true
			}
			return true
		})
	}
	return literals, nil
}

// scanDetectorFile runs all static detector rules on one production file.
func scanDetectorFile(root, rel string, testLits map[string]bool) []Finding {
	fset, file, err := parseFile(root, rel)
	if err != nil {
		return []Finding{{Rule: RuleDetList, Path: rel, Message: "parse failed: " + err.Error()}}
	}
	var findings []Finding
	add := func(rule RuleID, pos token.Pos, msg string) {
		findings = append(findings, Finding{Rule: rule, Path: rel, Line: lineOf(fset, pos), Message: msg})
	}

	imports := map[string]bool{}
	for _, imp := range file.Imports {
		path := strings.Trim(imp.Path.Value, `"`)
		imports[path] = true
		switch path {
		case "encoding/base64", "encoding/hex":
			add(RuleDetEncoding, imp.Pos(), "encoding package used in application code")
		case "testing":
			add(RuleDetTestMode, imp.Pos(), "testing package imported in production code")
		}
	}

	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CompositeLit:
			findings = append(findings, checkComposite(fset, rel, node, testLits)...)
		case *ast.SwitchStmt:
			findings = append(findings, checkSwitch(fset, rel, node)...)
		case *ast.BinaryExpr:
			if node.Op == token.EQL || node.Op == token.NEQ {
				for _, side := range []ast.Expr{node.X, node.Y} {
					if litText, ok := stringLiteralValue(side); ok && testLits[litText] {
						add(RuleDetTestLeak, node.Pos(), "test literal used in production comparison")
					}
				}
			}
		case *ast.CallExpr:
			findings = append(findings, checkCall(fset, rel, node, testLits)...)
		case *ast.FuncDecl:
			findings = append(findings, checkAlwaysTrue(fset, rel, node)...)
			findings = append(findings, checkComparisonCluster(fset, rel, node, testLits)...)
		}
		return true
	})
	return findings
}

// stringLiteralValue returns a basic string literal's value.
func stringLiteralValue(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return value, true
}

// wordLiteral returns the string value of a basic string literal if it looks
// like natural-language text.
func wordLiteral(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)
	if err != nil || !isWordLike(value) {
		return "", false
	}
	return value, true
}

// isWordLike reports whether a string looks like a plain word or phrase
// rather than a technical literal such as a path, identifier or format.
func isWordLike(s string) bool {
	s = strings.TrimSpace(s)
	if len([]rune(s)) < 2 {
		return false
	}
	letters := 0
	for _, r := range s {
		switch {
		case unicode.IsLetter(r):
			letters++
		case r == ' ', r == '\'':
		default:
			return false
		}
	}
	return letters >= 2
}

// stringCollection extracts all string literal values from a composite.
func stringCollection(lit *ast.CompositeLit) []string {
	var out []string
	for _, elt := range lit.Elts {
		switch e := elt.(type) {
		case *ast.BasicLit:
			if e.Kind == token.STRING {
				if value, err := strconv.Unquote(e.Value); err == nil {
					out = append(out, value)
				}
			}
		case *ast.KeyValueExpr:
			if k, ok := e.Key.(*ast.BasicLit); ok && k.Kind == token.STRING {
				if value, err := strconv.Unquote(k.Value); err == nil {
					out = append(out, value)
				}
			}
		}
	}
	return out
}

// checkComposite checks string lists, maps of functions, hash tables and
// byte-code blobs in composite literals.
func checkComposite(fset *token.FileSet, rel string, lit *ast.CompositeLit, testLits map[string]bool) []Finding {
	var findings []Finding
	values := stringCollection(lit)
	wordCount := 0
	hasFuncValue := false
	hasHexKey := false
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			if _, isFunc := kv.Value.(*ast.FuncLit); isFunc {
				hasFuncValue = true
			}
			if key, ok := kv.Key.(*ast.BasicLit); ok && key.Kind == token.STRING {
				if looksLikeHash(strings.Trim(key.Value, `"`)) {
					hasHexKey = true
				}
			}
		}
	}
	line := lineOf(fset, lit.Pos())
	for _, v := range values {
		if isWordLike(v) {
			wordCount++
		}
		if testLits[v] && len(v) >= 6 {
			findings = append(findings, Finding{Rule: RuleDetTestLeak, Path: rel, Line: line, Message: "test literal appears in production data structure"})
		}
	}
	if wordCount >= 4 {
		findings = append(findings, Finding{Rule: RuleDetList, Path: rel, Line: line, Message: "collection of " + strconv.Itoa(wordCount) + " natural-language strings"})
	}
	if wordCount >= 8 && vocabularyScore(values) >= 2 {
		findings = append(findings, Finding{Rule: RuleDetVocab, Path: rel, Line: line, Message: "vocabulary-density signals point to a word list"})
	}
	if hasFuncValue && wordCount >= 2 {
		findings = append(findings, Finding{Rule: RuleDetMapFunc, Path: rel, Line: line, Message: "word-keyed lookup table of functions"})
	}
	if hasHexKey {
		findings = append(findings, Finding{Rule: RuleDetHash, Path: rel, Line: line, Message: "map keyed by hash-like hex strings"})
	}
	if array, ok := lit.Type.(*ast.ArrayType); ok && array.Len == nil {
		if ident, ok := array.Elt.(*ast.Ident); ok && ident.Name == "byte" {
			if len(lit.Elts) >= 4 && allPrintableInts(lit.Elts) {
				findings = append(findings, Finding{Rule: RuleDetEncoding, Path: rel, Line: line, Message: "byte slice spells printable text"})
			}
		}
	}
	return findings
}

// vocabularyScore combines weak signals into a small score.
func vocabularyScore(values []string) int {
	if len(values) == 0 {
		return 0
	}
	score := 0
	wordLike := 0
	totalLen := 0
	seen := map[string]bool{}
	dupes := 0
	for _, v := range values {
		if isWordLike(v) {
			wordLike++
			totalLen += len([]rune(v))
		}
		if seen[v] {
			dupes++
		}
		seen[v] = true
	}
	if wordLike*10 >= len(values)*9 {
		score++
	}
	if wordLike > 0 {
		avg := totalLen / wordLike
		if avg >= 3 && avg <= 12 {
			score++
		}
	}
	if len(values) >= 8 && (dupes > 0 || sort.StringsAreSorted(values)) {
		score++
	}
	return score
}

// looksLikeHash reports whether a string is a long hex digest.
func looksLikeHash(s string) bool {
	if len(s) != 32 && len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}

// allPrintableInts reports whether every element is an integer literal in
// printable ASCII range.
func allPrintableInts(elts []ast.Expr) bool {
	for _, elt := range elts {
		lit, ok := elt.(*ast.BasicLit)
		if !ok || lit.Kind != token.INT {
			return false
		}
		value, err := strconv.Atoi(lit.Value)
		if err != nil || value < 32 || value > 126 {
			return false
		}
	}
	return true
}

// checkSwitch flags switches with several natural-language string cases.
func checkSwitch(fset *token.FileSet, rel string, sw *ast.SwitchStmt) []Finding {
	if sw.Body == nil {
		return nil
	}
	words := 0
	for _, stmt := range sw.Body.List {
		clause, ok := stmt.(*ast.CaseClause)
		if !ok {
			continue
		}
		for _, expr := range clause.List {
			if _, ok := wordLiteral(expr); ok {
				words++
			}
		}
	}
	if words >= 4 {
		return []Finding{{Rule: RuleDetSwitch, Path: rel, Line: lineOf(fset, sw.Pos()), Message: "switch on " + strconv.Itoa(words) + " natural-language cases"}}
	}
	return nil
}

// matchFuncNames returns string matching functions.
func matchFuncNames() map[string]bool {
	return map[string]bool{
		"Contains": true, "ContainsAny": true, "ContainsRune": true,
		"HasPrefix": true, "HasSuffix": true, "EqualFold": true,
		"Index": true, "IndexAny": true, "LastIndex": true,
		"ToLower": true, "ToUpper": true, "ToTitle": true,
		"Split": true, "SplitN": true, "Fields": true,
		"Replace": true, "ReplaceAll": true,
	}
}

// checkCall checks regex, string matching, encoding and test-mode calls.
func checkCall(fset *token.FileSet, rel string, call *ast.CallExpr, testLits map[string]bool) []Finding {
	var findings []Finding
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		// Flag functions whose name suggests obfuscation.
		if ident, isIdent := call.Fun.(*ast.Ident); isIdent {
			lower := strings.ToLower(ident.Name)
			if strings.Contains(lower, "rot13") || strings.Contains(lower, "deobfusc") {
				findings = append(findings, Finding{Rule: RuleDetEncoding, Path: rel, Line: lineOf(fset, call.Pos()), Message: "obfuscation helper call"})
			}
		}
		return findings
	}
	pkgIdent, ok := sel.X.(*ast.Ident)
	if !ok {
		return findings
	}
	name := sel.Sel.Name
	switch pkgIdent.Name {
	case "regexp":
		if name == "Compile" || name == "MustCompile" {
			for _, arg := range call.Args {
				lit, isLit := arg.(*ast.BasicLit)
				if !isLit || lit.Kind != token.STRING {
					continue
				}
				pattern, err := strconv.Unquote(lit.Value)
				if err != nil {
					continue
				}
				if regexHasWords(pattern) {
					findings = append(findings, Finding{Rule: RuleDetRegex, Path: rel, Line: lineOf(fset, call.Pos()), Message: "regular expression with word alternatives"})
				}
			}
		}
	case "strings", "bytes":
		if matchFuncNames()[name] {
			for _, arg := range call.Args {
				if value, ok := wordLiteral(arg); ok && len(value) >= 2 {
					findings = append(findings, Finding{Rule: RuleDetMatchCall, Path: rel, Line: lineOf(fset, call.Pos()), Message: "string matching call with literal pattern"})
					break
				}
			}
		}
	case "base64", "hex":
		findings = append(findings, Finding{Rule: RuleDetEncoding, Path: rel, Line: lineOf(fset, call.Pos()), Message: "encoded data handling call"})
	case "os":
		if name == "Getenv" && len(call.Args) == 1 {
			if lit, isLit := call.Args[0].(*ast.BasicLit); isLit && lit.Kind == token.STRING {
				value, _ := strconv.Unquote(lit.Value)
				upper := strings.ToUpper(value)
				if strings.Contains(upper, "TEST") || strings.Contains(upper, "CI") {
					findings = append(findings, Finding{Rule: RuleDetTestMode, Path: rel, Line: lineOf(fset, call.Pos()), Message: "production code checks test-mode environment"})
				}
			}
		}
	}
	// Flag test literals passed into decision calls.
	for _, arg := range call.Args {
		if lit, isLit := arg.(*ast.BasicLit); isLit && lit.Kind == token.STRING {
			if value, err := strconv.Unquote(lit.Value); err == nil && testLits[value] && len(value) >= 6 && pkgIdent.Name != "errors" && pkgIdent.Name != "fmt" {
				findings = append(findings, Finding{Rule: RuleDetTestLeak, Path: rel, Line: lineOf(fset, call.Pos()), Message: "test literal passed to a production call"})
			}
		}
	}
	return findings
}

// regexHasWords reports whether a pattern has word alternatives.
func regexHasWords(pattern string) bool {
	if !strings.Contains(pattern, "|") {
		return false
	}
	for _, part := range strings.Split(pattern, "|") {
		part = strings.Trim(part, "()[]^$.*+?\\")
		if isWordLike(part) && len(part) >= 2 {
			return true
		}
	}
	return false
}

// checkAlwaysTrue flags Equal/Is/Compare methods that always return true.
func checkAlwaysTrue(fset *token.FileSet, rel string, fn *ast.FuncDecl) []Finding {
	switch fn.Name.Name {
	case "Equal", "Is", "Compare":
	default:
		return nil
	}
	if fn.Body == nil || len(fn.Body.List) != 1 {
		return nil
	}
	ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil
	}
	if ident, ok := ret.Results[0].(*ast.Ident); ok && ident.Name == "true" {
		return []Finding{{Rule: RuleDetAlwaysTrue, Path: rel, Line: lineOf(fset, fn.Pos()), Message: "comparator always returns true"}}
	}
	return nil
}

// checkComparisonCluster flags functions that compare against several
// natural-language literals.
func checkComparisonCluster(fset *token.FileSet, rel string, fn *ast.FuncDecl, testLits map[string]bool) []Finding {
	if fn.Body == nil {
		return nil
	}
	count := 0
	for _, stmt := range fn.Body.List {
		ast.Inspect(stmt, func(n ast.Node) bool {
			bin, ok := n.(*ast.BinaryExpr)
			if !ok || (bin.Op != token.EQL && bin.Op != token.NEQ) {
				return true
			}
			if left, ok := wordLiteral(bin.X); ok && len(left) >= 2 {
				count++
			}
			if right, ok := wordLiteral(bin.Y); ok && len(right) >= 2 {
				count++
			}
			return true
		})
	}
	if count >= 3 {
		return []Finding{{Rule: RuleDetMatchCall, Path: rel, Line: lineOf(fset, fn.Pos()), Message: "function compares against " + strconv.Itoa(count) + " literal words"}}
	}
	return nil
}

// scanEmbedDirectives flags go:embed in non-tooling packages and checks for
// test-mode file references.
func scanEmbedDirectives(root string, prodFiles []string, cfg Config) []Finding {
	var findings []Finding
	for _, rel := range prodFiles {
		if strings.Contains(rel, "/testdata/") || strings.HasPrefix(rel, "testdata/") {
			continue
		}
		profile, ok := profileFor(cfg, dirOf(rel))
		if !ok || profile == "tooling" {
			continue
		}
		fset, file, err := parseFile(root, rel)
		if err != nil {
			continue
		}
		for _, group := range file.Comments {
			for _, comment := range group.List {
				text := comment.Text
				if strings.HasPrefix(text, "//go:embed") {
					findings = append(findings, Finding{Rule: RuleDetEmbed, Path: rel, Line: lineOf(fset, comment.Pos()), Message: "embed directive is not allowed in this package"})
				}
				if strings.Contains(text, "go:build ignore") {
					findings = append(findings, Finding{Rule: RuleDetEmbed, Path: rel, Line: lineOf(fset, comment.Pos()), Message: "build tag outside the approved set"})
				}
			}
		}
	}
	return findings
}
