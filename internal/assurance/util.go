package assurance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// skipDir reports directories that are never scanned as project source.
func skipDir(name string) bool {
	switch name {
	case ".git", "testdata", "vendor", "node_modules", "bin", "dist":
		return true
	default:
		return false
	}
}

// walkFiles returns repo-relative paths of files under root that pass keep,
// sorted for deterministic output.
func walkFiles(root string, keep func(rel, name string) bool) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != root && skipDir(name) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if keep(rel, name) {
			out = append(out, rel)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

// goFiles returns repo-relative paths of all .go files outside ignored dirs.
func goFiles(root string, includeTests bool) ([]string, error) {
	return walkFiles(root, func(_, name string) bool {
		if !strings.HasSuffix(name, ".go") {
			return false
		}
		if !includeTests && strings.HasSuffix(name, "_test.go") {
			return false
		}
		return true
	})
}

// parseFile parses one Go file with comments.
func parseFile(root, rel string) (*token.FileSet, *ast.File, error) {
	fset := token.NewFileSet()
	path := filepath.Join(root, filepath.FromSlash(rel))
	file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return nil, nil, err
	}
	return fset, file, nil
}

// lineOf returns the line number for a token position.
func lineOf(fset *token.FileSet, pos token.Pos) int {
	if !pos.IsValid() {
		return 0
	}
	return fset.Position(pos).Line
}

// isTestFile reports whether the path is a Go test file.
func isTestFile(rel string) bool {
	return strings.HasSuffix(rel, "_test.go")
}

// dirOf returns the slash-separated directory of a repo-relative path.
func dirOf(rel string) string {
	dir := filepath.ToSlash(filepath.Dir(rel))
	if dir == "." {
		return ""
	}
	return dir
}
