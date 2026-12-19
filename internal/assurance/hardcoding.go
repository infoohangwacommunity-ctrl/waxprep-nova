// Package assurance implements repository assurance: structural source checks and test evidence audits. It does not decide student meaning or certify that code is free of hardcoding.
package assurance

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Finding is a structural candidate for fixed-content decision logic.
type Finding struct {
	File string
	Rule string
	Line int
	Message string
}

// AnalyzeSource reports string literals used as decision operands. It uses Go syntax, not a vocabulary list.
// This conservative tripwire may report legitimate technical comparisons and is not a semantic proof.
func AnalyzeSource(filename string, source []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, source, parser.ParseComments|parser.AllErrors)
	if err != nil { return nil, fmt.Errorf("parse Go source: %w", err) }
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
	conf := types.Config{Error: func(error) {}}
	_, _ = conf.Check("source", fset, []*ast.File{file}, info)
	var findings []Finding
	add := func(pos token.Pos, message string) {
		for _, existing := range findings {
			if existing.Line == fset.Position(pos).Line && existing.Message == message { return }
		}
		findings = append(findings, Finding{File: filename, Rule: "HCD001", Line: fset.Position(pos).Line, Message: message})
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.BinaryExpr:
			if node.Op != token.EQL && node.Op != token.NEQ { break }
			if isStringLiteral(node.X) && !isStringLiteral(node.Y) && !isProtocolComparison(info, node.X, node.Y) { add(node.X.Pos(), "string literal participates in a value comparison") }
			if isStringLiteral(node.Y) && !isStringLiteral(node.X) && !isProtocolComparison(info, node.Y, node.X) { add(node.Y.Pos(), "string literal participates in a value comparison") }
		case *ast.CompositeLit:
			if mt, ok := node.Type.(*ast.MapType); ok && isStringType(info, mt.Key) {
				for _, elt := range node.Elts {
					kv, ok := elt.(*ast.KeyValueExpr); if !ok { continue }
					if isStringLiteral(kv.Key) && !isTechnicalProtocolField(kv.Key) { add(kv.Key.Pos(), "string literal is a key in a string-keyed map") }
					if isStringLiteral(kv.Value) && !isTechnicalProtocolField(kv.Key) { add(kv.Value.Pos(), "string literal is a value in a string-keyed map") }
				}
			}
		case *ast.SwitchStmt:
			if node.Tag == nil { break }
			for _, stmt := range node.Body.List {
				clause, ok := stmt.(*ast.CaseClause); if !ok { continue }
				for _, expr := range clause.List { if isStringLiteral(expr) { add(expr.Pos(), "string literal is a case in a value-dependent switch") } }
			}
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok && len(node.Args) > 0 && isStringLiteral(node.Args[0]) {
				switch sel.Sel.Name {
				case "Contains", "HasPrefix", "HasSuffix", "EqualFold", "Index":
					add(node.Args[0].Pos(), "string literal is passed to a matcher-like function")
				}
			}
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "MustCompile" && len(node.Args) > 0 && isStringLiteral(node.Args[0]) {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "regexp" { add(node.Args[0].Pos(), "regular-expression literal may encode a matcher") }
			}
		}
		return true
	})
	return findings, nil
}

// AnalyzeDir analyzes non-test Go source files under all supplied roots without package registration.
func AnalyzeDir(roots ...string) ([]Finding, error) {
	var paths []string
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil { return err }
			if entry.IsDir() && (entry.Name() == ".git" || path == filepath.Join("cmd", "waxcheck") || path == filepath.Join("internal", "assurance")) { return filepath.SkipDir }
			if !entry.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") { paths = append(paths, path) }
			return nil
		})
		if err != nil { return nil, fmt.Errorf("walk Go source: %w", err) }
	}
	sort.Strings(paths)
	var findings []Finding
	for _, path := range paths {
		source, err := os.ReadFile(path)
		if err != nil { return nil, fmt.Errorf("read %s: %w", path, err) }
		found, err := AnalyzeSource(path, source)
		if err != nil { return nil, fmt.Errorf("analyze %s: %w", path, err) }
		findings = append(findings, found...)
	}
	return findings, nil
}

func isTechnicalProtocolField(expr ast.Expr) bool {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING { return false }
	value, err := strconv.Unquote(literal.Value)
	if err != nil { return false }
	switch value {
	case "Content-Type", "Content-Length", "Authorization", "Accept", "User-Agent", "Host", "Method", "Path", "status", "type", "id":
		return true
	default:
		return false
	}
}

func isProtocolComparison(info *types.Info, literal, compared ast.Expr) bool {
	selector, ok := compared.(*ast.SelectorExpr)
	if !ok { return false }
	selection := info.Selections[selector]
	if selection == nil || selection.Obj() == nil || selection.Obj().Pkg() == nil { return false }
	return selection.Obj().Pkg().Path() == "net/http"
}

func isStringType(info *types.Info, expr ast.Expr) bool {
	typeAndValue, ok := info.Types[expr]
	return ok && typeAndValue.Type != nil && types.Identical(typeAndValue.Type, types.Typ[types.String])
}

func isStringLiteral(expr ast.Expr) bool {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING { return false }
	value, err := strconv.Unquote(lit.Value)
	return err == nil && strings.TrimSpace(value) != ""
}
