package assurance

import (
	"go/ast"
	"go/token"
	"strings"
)

// profileFor returns the configured profile for a repo-relative package dir.
func profileFor(cfg Config, dir string) (string, bool) {
	profile, ok := cfg.Packages[dir]
	return profile, ok
}

// bannedImports returns imports forbidden for a profile.
func bannedImports(profile string) []string {
	switch profile {
	case "contracts":
		return []string{"regexp", "reflect", "unsafe", "net", "net/http", "database/sql", "os", "os/exec", "io/ioutil", "encoding/base64", "encoding/hex"}
	case "intelligence":
		return []string{"regexp", "reflect", "unsafe", "net", "net/http", "database/sql", "os", "os/exec", "io/ioutil", "encoding/base64", "encoding/hex", "embed"}
	default:
		return nil
	}
}

// bannedStringFuncs are string functions forbidden in intelligence packages
// because content must stay opaque.
func bannedStringFuncs() []string {
	return []string{"Contains", "ContainsAny", "ContainsRune", "Count", "EqualFold", "Fields", "HasPrefix", "HasSuffix", "Index", "IndexAny", "LastIndex", "Replace", "ReplaceAll", "Split", "SplitAfter", "SplitN", "ToLower", "ToTitle", "ToUpper", "Trim", "TrimSpace"}
}

// intelligenceComponents are the components that must not import each other.
func intelligenceComponents() []string {
	return []string{"contextintelligence", "maintutor", "qualityjudge"}
}

// Architecture enforces package classification, import allow-lists and the
// component dependency matrix. Unknown packages fail closed.
func Architecture(root string, cfg Config) Report {
	report := Report{Gate: "architecture"}
	rels, err := goFiles(root, false)
	if err != nil {
		report.Findings = append(report.Findings, Finding{Rule: RuleArchUnclassified, Message: "walk failed: " + err.Error()})
		return report
	}
	dirs, err := goFiles(root, true)
	if err != nil {
		report.Findings = append(report.Findings, Finding{Rule: RuleArchUnclassified, Message: "walk failed: " + err.Error()})
		return report
	}
	allDirs := map[string]bool{}
	for _, rel := range dirs {
		if strings.HasPrefix(dirOf(rel), "testdata") || strings.Contains(rel, "/testdata/") {
			continue
		}
		allDirs[dirOf(rel)] = true
	}
	checked := map[string]bool{}
	for dir := range allDirs {
		profile, ok := profileFor(cfg, dir)
		if !ok {
			report.Findings = append(report.Findings, Finding{Rule: RuleArchUnclassified, Path: dir, Message: "new package is not classified in " + DefaultConfigPath})
			continue
		}
		checked[dir] = true
		_ = profile
	}
	for _, rel := range rels {
		if strings.HasPrefix(dirOf(rel), "testdata") || strings.Contains(rel, "/testdata/") {
			continue
		}
		dir := dirOf(rel)
		if !checked[dir] {
			continue
		}
		profile, _ := profileFor(cfg, dir)
		report.Checked++
		report.Findings = append(report.Findings, checkImports(root, rel, dir, profile)...)
	}
	return report
}

// checkImports checks one production file's imports against its profile.
func checkImports(root, rel, dir, profile string) []Finding {
	var findings []Finding
	fset, file, err := parseFile(root, rel)
	if err != nil {
		return []Finding{{Rule: RuleArchImport, Path: rel, Message: "parse failed: " + err.Error()}}
	}
	imports := map[string]bool{}
	for _, imp := range file.Imports {
		path := strings.Trim(imp.Path.Value, `"`)
		imports[path] = true
		line := lineOf(fset, imp.Pos())
		for _, banned := range bannedImports(profile) {
			if path == banned || strings.HasPrefix(path, banned+"/") {
				findings = append(findings, Finding{Rule: RuleArchCapability, Path: rel, Line: line, Message: "import " + path + " is forbidden in " + profile + " package"})
			}
		}
		if len(intelligenceComponents()) > 0 {
			short := path[strings.LastIndex(path, "/")+1:]
			for _, component := range intelligenceComponents() {
				if short == component && short != filepathBase(dir) {
					findings = append(findings, Finding{Rule: RuleArchMatrix, Path: rel, Line: line, Message: "intelligence component " + short + " may not be imported by " + filepathBase(dir)})
				}
			}
		}
	}
	if profile == "intelligence" {
		findings = append(findings, checkBannedStringCalls(fset, rel, file, imports)...)
	}
	return findings
}

// filepathBase returns the last path segment of a slash path.
func filepathBase(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i+1:]
	}
	return path
}

// checkBannedStringCalls flags string matching calls in intelligence files.
func checkBannedStringCalls(fset *token.FileSet, rel string, file *ast.File, imports map[string]bool) []Finding {
	var findings []Finding
	banned := map[string]bool{}
	for _, name := range bannedStringFuncs() {
		banned[name] = true
	}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok || (pkg.Name != "strings" && pkg.Name != "bytes") {
			return true
		}
		if !banned[sel.Sel.Name] {
			return true
		}
		if (pkg.Name == "strings" && imports["strings"]) || (pkg.Name == "bytes" && imports["bytes"]) {
			findings = append(findings, Finding{Rule: RuleArchCapability, Path: rel, Line: lineOf(fset, call.Pos()), Message: pkg.Name + "." + sel.Sel.Name + " is forbidden in intelligence packages"})
		}
		return true
	})
	return findings
}
