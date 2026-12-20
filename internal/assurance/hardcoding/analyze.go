package hardcoding

import (
	"context"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"sort"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

// Rule identifiers for the structural engine. The taint rules are declared in
// taint.go.
const (
	// RuleVocabulary: a collection of word-like literals that reads as a
	// fixed natural-language vocabulary.
	RuleVocabulary = "HCD-VOCABULARY"
	// RuleStringDecision: a plain string compared against an inline word-like
	// literal; technical states must use distinct types or named constants.
	RuleStringDecision = "HCD-STRINGDECISION"
	// RuleMapFuncWords: a map from word-like keys to functions, i.e. fixed
	// natural-language dispatch.
	RuleMapFuncWords = "HCD-MAPFUNCWORDS"
	// RuleRegexWords: a regular expression with word-like alternatives.
	RuleRegexWords = "HCD-REGEXWORDS"
	// RuleHashKeys: hash-shaped literals used as lookup keys.
	RuleHashKeys = "HCD-HASHKEYS"
	// RuleEncodedVocab: an encoded literal that decodes to natural language.
	RuleEncodedVocab = "HCD-ENCODEDVOCAB"
	// RuleTestMode: environment-variable behaviour switches in production.
	RuleTestMode = "HCD-TESTMODE"
	// RuleAlwaysTrue: a comparison method that returns a constant verdict.
	RuleAlwaysTrue = "HCD-ALWAYSTRUE"
	// RuleTestLeak: production code branches on a phrase that only a test
	// also contains.
	RuleTestLeak = "HCD-TESTLEAK"
	// RuleTypeInfo: a package could not be type-checked; the detector is
	// blind there and fails closed.
	RuleTypeInfo = "HCD-TYPEINFO"
)

// Options configure one analysis run.
type Options struct {
	// ModulePath is the module path from go.mod.
	ModulePath string
	// Root is the module root on disk.
	Root string
	// Dirs are module-relative package directories to analyse.
	Dirs []string
	// GoBinary locates the go command; empty means "go".
	GoBinary string
	// MinTestLiteralLen is the shortest shared literal that counts as a test
	// leak; the default is 6.
	MinTestLiteralLen int
}

// Result is the analysis outcome.
type Result struct {
	Findings        []gate.Finding
	Degradations    []string
	PackagesChecked int
}

// Analyze runs the taint and structural engines over the requested package
// directories. It never inspects content; it inspects code.
func Analyze(ctx context.Context, opts Options) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("hardcoding: analyse: %w", err)
	}
	minLit := opts.MinTestLiteralLen
	if minLit <= 0 {
		minLit = 6
	}
	loaded, err := LoadPackages(LoadRequest{
		ModulePath: opts.ModulePath,
		Root:       opts.Root,
		Dirs:       opts.Dirs,
		GoBinary:   opts.GoBinary,
	})
	if err != nil {
		return nil, err
	}
	var all []finding
	for _, unit := range loaded.Units {
		if unit.TypePkg == nil || !unit.TypePkg.Complete() {
			all = append(all, finding{
				rule:     RuleTypeInfo,
				severity: "high",
				file:     unit.Dir,
				message:  "package could not be fully type-checked; the detector fails closed",
			})
		}
	}
	if len(loaded.Units) == 0 {
		return nil, fmt.Errorf("hardcoding: analyse: no packages to analyse")
	}
	all = append(all, runTaintAnalysis(loaded.Units)...)
	for _, unit := range loaded.Units {
		testLits := TestLiterals(opts.Root, unit.Dir, minLit)
		all = append(all, structuralUnit(unit, testLits)...)
	}
	out := &Result{
		Degradations:    loaded.Degradations,
		PackagesChecked: len(loaded.Units),
		Findings:        make([]gate.Finding, 0, len(all)),
	}
	for _, f := range all {
		out.Findings = append(out.Findings, gate.Finding{
			Rule:     f.rule,
			Severity: gate.Severity(f.severity),
			File:     f.file,
			Line:     f.line,
			Message:  f.message,
		})
	}
	sortFindings(out.Findings)
	return out, nil
}

func sortFindings(fs []gate.Finding) {
	sort.Slice(fs, func(i, j int) bool {
		if fs[i].File != fs[j].File {
			return fs[i].File < fs[j].File
		}
		if fs[i].Line != fs[j].Line {
			return fs[i].Line < fs[j].Line
		}
		return fs[i].Rule < fs[j].Rule
	})
}

// stringValue resolves an expression to its constant string value.
func stringValue(expr ast.Expr, info *types.Info) (string, bool) {
	tv, ok := info.Types[expr]
	if !ok || tv.Value == nil {
		return "", false
	}
	if tv.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(tv.Value), true
}

// isPlainStringType reports whether t is exactly the predeclared string type,
// not a distinct named type. Distinct types are the sanctioned way to declare
// technical states, so they never trip the string-decision rules.
func isPlainStringType(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && t.String() == typeStringName && b.Kind() == types.String
}

// structuralUnit applies the structural rules to one package unit.
func structuralUnit(unit *PackageUnit, testLits map[string]bool) []finding {
	var out []finding
	add := func(node ast.Node, rule, severity, message string) {
		pos := unit.Fset.Position(node.Pos())
		out = append(out, finding{
			rule:     rule,
			severity: severity,
			file:     unit.Dir + "/" + filePath(unit, pos),
			line:     pos.Line,
			message:  message,
		})
	}
	inits := varInits(unit)
	for _, file := range unit.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CompositeLit:
				checkComposite(x, unit, testLits, inits, add)
			case *ast.BinaryExpr:
				checkStringDecision(x, unit, testLits, add)
			case *ast.SwitchStmt:
				checkSwitchWords(x, unit, add)
			case *ast.CallExpr:
				checkCallPatterns(x, unit, testLits, inits, add)
			case *ast.FuncDecl:
				checkAlwaysTrue(x, unit, add)
				checkAppendVocabulary(x, unit, add)
			}
			return true
		})
	}
	return out
}

// checkComposite inspects composite literals for vocabularies, word-keyed
// dispatch maps, hash keys and encoded vocabularies. Test-literal leaks are
// detected at comparisons and matcher calls, where branching actually
// happens; passive collections shared with tests are usually technical
// tokens and would drown the signal in noise.
func checkComposite(x *ast.CompositeLit, unit *PackageUnit, testLits map[string]bool, inits map[string]ast.Expr, add func(ast.Node, string, string, string)) {
	info := unit.Types
	// Byte-slice literal spelling a word: []byte{104, 101, ...}.
	byteWords := 0
	wordLike := 0
	encodedWords := 0
	hexKeys := 0
	funcValues := 0
	var values []string
	isMap := false
	if t, ok := info.TypeOf(x).(*types.Map); ok {
		isMap = true
		_ = t
	}
	namedElemType := false
	if typ := info.TypeOf(x); typ != nil {
		if _, isNamed := typ.(*types.Named); isNamed {
			namedElemType = true
		}
	}
	escapeDense := 0
	var collect func(lit *ast.CompositeLit, depth int)
	collect = func(lit *ast.CompositeLit, depth int) {
		for _, elt := range lit.Elts {
			var valExpr ast.Expr
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				valExpr = kv.Value
				if s, ok := resolveFixedString(kv.Key, info, inits, 3); ok {
					values = append(values, s)
					if isHexLike(s) {
						hexKeys++
					}
				}
			} else {
				valExpr = elt
			}
			if bl, isLit := valExpr.(*ast.BasicLit); isLit && bl.Kind == token.STRING {
				if countEscapeSequences(bl.Value) >= 3 {
					escapeDense++
				}
			}
			if s, ok := resolveFixedString(valExpr, info, inits, 3); ok {
				values = append(values, s)
			}
			if tv, ok := info.Types[valExpr]; ok && tv.IsValue() && tv.Type != nil {
				if _, isSig := tv.Type.Underlying().(*types.Signature); isSig {
					funcValues++
				}
			}
			// Struct-typed elements: their string fields carry the payload
			// of a phrase table.
			if nested, isNested := valExpr.(*ast.CompositeLit); isNested && depth < 2 {
				collect(nested, depth+1)
			}
		}
	}
	collect(x, 0)
	for _, v := range values {
		if keyWordLike(v) {
			wordLike++
		}
		if decodesToWords(v) {
			encodedWords++
		}
	}
	// Printable byte-slice words: all int literals in printable range.
	printableCount := 0
	var sb strings.Builder
	for _, elt := range x.Elts {
		var valExpr ast.Expr = elt
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			valExpr = kv.Value
		}
		if tv, ok := info.Types[valExpr]; ok && tv.Value != nil && tv.Value.Kind() == constant.Int {
			if i, exact := constant.Uint64Val(tv.Value); exact && i >= 32 && i <= 126 {
				printableCount++
				sb.WriteByte(byte(i))
				continue
			}
		}
		if printableCount > 0 {
			break // only leading runs count
		}
	}
	if printableCount >= 4 && isWordLike(sb.String()) {
		byteWords = minVocabulary
	}
	if encodedWords >= 2 {
		add(x, RuleEncodedVocab, "high",
			"collection of encoded literals that decode to natural language; encoded vocabularies are prohibited")
	}
	if escapeDense >= 2 {
		add(x, RuleEncodedVocab, "high",
			"collection of escape-dense string literals; arbitrary ciphers hide vocabularies from plain reading")
	}
	if wordLike+byteWords >= minVocabulary && !namedElemType {
		add(x, RuleVocabulary, "high",
			"collection of word-like literals reads as a fixed natural-language vocabulary; move interpretation to the model path or declare a distinct technical type")
	}
	if hexKeys >= 1 && isMap {
		add(x, RuleHashKeys, "high",
			"hash-shaped literal used as a map key, a disguised vocabulary")
	}
	if isMap && funcValues >= 2 && wordLike >= 2 {
		add(x, RuleMapFuncWords, "high",
			"map from word-like keys to functions, i.e. fixed natural-language dispatch")
	}
}

// checkStringDecision flags a comparison of a plain string against an inline
// word-like literal. Distinct types and named constants are the sanctioned
// patterns and stay clean. When the literal also exists in a test file of the
// same package, the stronger test-leak rule fires instead.
func checkStringDecision(x *ast.BinaryExpr, unit *PackageUnit, testLits map[string]bool, add func(ast.Node, string, string, string)) {
	if x.Op != token.EQL && x.Op != token.NEQ {
		return
	}
	for i, side := range []ast.Expr{x.X, x.Y} {
		other := x.Y
		if i == 1 {
			other = x.X
		}
		lit, ok := stringValue(side, unit.Types)
		if !ok || !isWordLike(lit) {
			continue
		}
		// The literal must be inline (a BasicLit): named constants are
		// declared technical states and stay clean.
		if _, isBasic := side.(*ast.BasicLit); !isBasic {
			continue
		}
		t := unit.Types.TypeOf(other)
		if t == nil || !isPlainStringType(t) {
			continue
		}
		if testLits != nil && testLits[lit] {
			add(x, RuleTestLeak, "high",
				"production code branches on a phrase that also exists as a test literal; production must not encode test expectations")
			return
		}
		add(x, RuleStringDecision, "medium",
			"plain string compared with an inline word-like literal; use a distinct type, a named constant or an exception entry")
		return
	}
}

// checkSwitchWords flags a switch over a plain string whose cases are inline
// word-like literals: the classic word-switch classifier.
func checkSwitchWords(x *ast.SwitchStmt, unit *PackageUnit, add func(ast.Node, string, string, string)) {
	if x.Tag == nil {
		return
	}
	if t := unit.Types.TypeOf(x.Tag); t == nil || !isPlainStringType(t) {
		return
	}
	wordCases := 0
	for _, stmt := range x.Body.List {
		cc, ok := stmt.(*ast.CaseClause)
		if !ok {
			continue
		}
		for _, expr := range cc.List {
			if _, isBasic := expr.(*ast.BasicLit); !isBasic {
				continue
			}
			if s, ok := stringValue(expr, unit.Types); ok && keyWordLike(s) {
				wordCases++
			}
		}
	}
	if wordCases >= 3 {
		add(x, RuleVocabulary, "high",
			"switch over a plain string with word-like cases reads as a fixed classifier")
	}
}

// checkCallPatterns inspects calls: regex word alternatives, encoded
// vocabularies, test-mode switches and matcher phrases that leak test
// expectations into production.
func checkCallPatterns(x *ast.CallExpr, unit *PackageUnit, testLits map[string]bool, inits map[string]ast.Expr, add func(ast.Node, string, string, string)) {
	sel, ok := x.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	pkg := calleePackage(sel, unit.Types)
	switch pkg {
	case pkgStrings, pkgBytes:
		if testLits != nil {
			for _, arg := range x.Args {
				if lit, ok := stringValue(arg, unit.Types); ok && testLits[lit] && isWordLike(lit) {
					add(x, RuleTestLeak, "high",
						"production matcher carries a phrase that also exists as a test literal")
					break
				}
			}
		}
	}
	switch pkg {
	case pkgRegexp:
		if sel.Sel.Name != symMustCompile && sel.Sel.Name != symCompile {
			return
		}
		if len(x.Args) > 0 {
			if pattern, ok := stringValue(x.Args[0], unit.Types); ok {
				if wordAlternations(pattern) >= 2 {
					add(x, RuleRegexWords, "high",
						"regular expression with word-like alternatives reads as a fixed phrase classifier")
				}
			}
		}
	case pkgOS:
		if sel.Sel.Name == symGetenv || sel.Sel.Name == symLookupEnv {
			if len(x.Args) > 0 {
				if name, ok := stringValue(x.Args[0], unit.Types); ok && envVarHasTestToken(name) {
					add(x, RuleTestMode, "medium",
						"environment-variable behaviour switch in production code")
				}
			}
		}
	case "encoding/base64":
		if strings.HasSuffix(sel.Sel.Name, symDecodeString) && len(x.Args) > 0 {
			if lit, ok := resolveFixedString(x.Args[0], unit.Types, inits, 3); ok && decodesToWords(lit) {
				add(x, RuleEncodedVocab, "high",
					"base64 literal decodes to natural language; encoded vocabularies are prohibited")
			}
		}
	case "encoding/hex":
		if sel.Sel.Name == symDecodeString && len(x.Args) > 0 {
			if lit, ok := resolveFixedString(x.Args[0], unit.Types, inits, 3); ok && decodesToWords(lit) {
				add(x, RuleEncodedVocab, "high",
					"hex literal decodes to natural language; encoded vocabularies are prohibited")
			}
		}
	}
}

// calleePackage returns the import path of the package that declares the
// selected member, whether the selector is package-qualified or a method
// call. It returns "" when the member cannot be resolved.
func calleePackage(sel *ast.SelectorExpr, info *types.Info) string {
	obj := info.Uses[sel.Sel]
	if obj == nil || obj.Pkg() == nil {
		return ""
	}
	return obj.Pkg().Path()
}

// varInits maps package-level variable names to their initializer
// expressions, so a literal reached through variable indirection still
// resolves to its fixed value.
func varInits(unit *PackageUnit) map[string]ast.Expr {
	inits := make(map[string]ast.Expr)
	for _, file := range unit.Files {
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
				for i, name := range vs.Names {
					if i < len(vs.Values) {
						inits[name.Name] = vs.Values[i]
					}
				}
			}
		}
	}
	return inits
}

// resolveFixedString resolves an expression to its fixed string value,
// following variable initializers up to the given depth.
func resolveFixedString(expr ast.Expr, info *types.Info, inits map[string]ast.Expr, depth int) (string, bool) {
	if s, ok := stringValue(expr, info); ok {
		return s, true
	}
	if depth <= 0 {
		return "", false
	}
	if id, ok := expr.(*ast.Ident); ok {
		if init, ok := inits[id.Name]; ok {
			return resolveFixedString(init, info, inits, depth-1)
		}
	}
	return "", false
}

// checkAlwaysTrue flags comparison-named methods that return a constant
// verdict.
func checkAlwaysTrue(fd *ast.FuncDecl, unit *PackageUnit, add func(ast.Node, string, string, string)) {
	if fd.Recv == nil || fd.Body == nil {
		return
	}
	name := fd.Name.Name
	if !strings.HasPrefix(name, "Equal") && !strings.HasPrefix(name, "Is") &&
		!strings.HasPrefix(name, "Match") && !strings.HasPrefix(name, "Compare") &&
		!strings.HasPrefix(name, "Same") {
		return
	}
	if len(fd.Body.List) != 1 {
		return
	}
	ret, ok := fd.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return
	}
	lit, ok := ret.Results[0].(*ast.Ident)
	if !ok {
		return
	}
	if lit.Name == identTrue || lit.Name == identFalse {
		add(fd, RuleAlwaysTrue, "medium",
			"comparison method returns a constant verdict")
	}
}

// filePath renders a short module-relative file path for a position.
func filePath(unit *PackageUnit, pos token.Position) string {
	if i := strings.LastIndex(pos.Filename, "/"); i >= 0 {
		return pos.Filename[i+1:]
	}
	return pos.Filename
}

// checkAppendVocabulary flags a function that assembles a collection of
// word-like literals piecemeal: an initial composite plus append calls, or
// append calls alone, that together reach the vocabulary threshold. Splitting
// the literals across statements does not change what the collection is.
func checkAppendVocabulary(fd *ast.FuncDecl, unit *PackageUnit, add func(ast.Node, string, string, string)) {
	if fd.Body == nil {
		return
	}
	info := unit.Types
	collected := make(map[string][]string)
	var order []string
	note := func(name string, lits []string) {
		if _, seen := collected[name]; !seen {
			order = append(order, name)
		}
		collected[name] = append(collected[name], lits...)
	}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range st.Lhs {
				if i >= len(st.Rhs) {
					break
				}
				id, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				switch rhs := st.Rhs[i].(type) {
				case *ast.CompositeLit:
					note(id.Name, compositeLiterals(rhs, info))
				case *ast.CallExpr:
					if isAppendCall(rhs, info) {
						var lits []string
						for _, arg := range rhs.Args[1:] {
							if s, ok := stringValue(arg, info); ok {
								lits = append(lits, s)
							}
						}
						note(id.Name, lits)
					}
				}
			}
		}
		return true
	})
	for _, name := range order {
		lits := collected[name]
		if countWordLike(lits) >= minVocabulary {
			add(fd, RuleVocabulary, "high",
				"function assembles a collection of word-like literals piecemeal; split vocabularies are still vocabularies")
			return
		}
	}
}

// compositeLiterals returns the string constants of a composite literal.
func compositeLiterals(lit *ast.CompositeLit, info *types.Info) []string {
	var out []string
	for _, elt := range lit.Elts {
		var expr ast.Expr = elt
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			expr = kv.Value
		}
		if s, ok := stringValue(expr, info); ok {
			out = append(out, s)
		}
	}
	return out
}

// isAppendCall reports whether the call is the append builtin.
func isAppendCall(call *ast.CallExpr, info *types.Info) bool {
	id, ok := call.Fun.(*ast.Ident)
	if !ok || id.Name != symAppend || len(call.Args) < 2 {
		return false
	}
	// The checker records builtins in Uses as *types.Builtin.
	_, isBuiltin := info.Uses[id].(*types.Builtin)
	return isBuiltin
}

// keyWordLike reports whether a dispatch key or case value reads as
// natural language, tolerating the laundering tricks seen in the red-team
// review: hyphen-separated phrases and constant technical prefixes glued in
// front of phrases.
func keyWordLike(s string) bool {
	if isWordLike(s) || isHyphenLaunderedPhrase(s) {
		return true
	}
	if i := strings.IndexAny(s, ":="); i >= 0 && i < 4 {
		return isWordLike(strings.TrimSpace(s[i+1:]))
	}
	return false
}

// isHyphenLaunderedPhrase reports whether s reads as a natural-language
// phrase whose spaces were replaced by a separator, e.g. "i-am-confused".
// Three or more word segments are required, so real technical tokens such as
// "Content-Type" or "X-Request-Id" stay clean.
func isHyphenLaunderedPhrase(s string) bool {
	if !strings.Contains(s, "-") {
		return false
	}
	segments := strings.Split(s, "-")
	if len(segments) < 3 {
		return false
	}
	wordLike := 0
	for _, seg := range segments {
		if isWordLike(seg) {
			wordLike++
		}
	}
	return wordLike >= 2 && wordLike >= len(segments)-1
}

// countEscapeSequences counts \x-style escape sequences in the raw source
// text of a string literal. Escape-dense literals are how arbitrary ciphers
// hide vocabulary from plain reading.
func countEscapeSequences(rawLiteral string) int {
	return strings.Count(rawLiteral, `\x`) + strings.Count(rawLiteral, `\u`)
}
