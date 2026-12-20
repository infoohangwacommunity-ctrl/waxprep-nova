package hardcoding

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"testing"
)

// FuzzDetectorSource verifies the detector's parsing and analysis never
// panic on arbitrary Go-ish source text.
func FuzzDetectorSource(f *testing.F) {
	f.Add("package p\n\nvar x = []string{\"a\"}\n")
	f.Add("package p\n\nfunc f(s string) bool {\n\treturn s == \"hello\"\n}\n")
	f.Add("not go source at all")
	f.Add("package p\n\nimport (\n\t\"encoding/base64\"\n)\n\nvar _, _ = base64.StdEncoding.DecodeString(\"!!!\")\n")
	f.Add("package p\nfunc Ω() { switch {\ncase true:\n}\n}")
	f.Fuzz(func(t *testing.T, data string) {
		if unit := parseFixturePackage(data); unit != nil {
			_ = structuralUnit(unit, nil)
		}
	})
}

// parseFixturePackage parses arbitrary text as one type-tolerant package so
// the structural rules run on whatever could be parsed at all.
func parseFixturePackage(data string) *PackageUnit {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "fixture.go", data, parser.ParseComments)
	if err != nil {
		return nil
	}
	info := &types.Info{
		Types:      make(map[ast.Expr]types.TypeAndValue),
		Defs:       make(map[*ast.Ident]types.Object),
		Uses:       make(map[*ast.Ident]types.Object),
		Selections: make(map[*ast.SelectorExpr]*types.Selection),
		Implicits:  make(map[ast.Node]types.Object),
		Scopes:     make(map[ast.Node]*types.Scope),
	}
	conf := types.Config{
		Importer:         importer.Default(),
		Error:            func(error) {},
		FakeImportC:      true,
		IgnoreFuncBodies: false,
	}
	pkg, _ := conf.Check("fixture", fset, []*ast.File{file}, info)
	return &PackageUnit{
		ImportPath: "fixture",
		Dir:        "fixture",
		Files:      []*ast.File{file},
		Fset:       fset,
		Types:      info,
		TypePkg:    pkg,
	}
}
