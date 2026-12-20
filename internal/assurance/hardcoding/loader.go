package hardcoding

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// PackageUnit is one loaded package: its syntax trees, full type information
// and source positions.
type PackageUnit struct {
	ImportPath string
	Dir        string // module-relative, slash-separated
	Files      []*ast.File
	Fset       *token.FileSet
	Types      *types.Info
	TypePkg    *types.Package
}

// LoadRequest describes what to load and how.
type LoadRequest struct {
	// ModulePath is the module's path from go.mod.
	ModulePath string
	// Root is the module root directory on disk.
	Root string
	// Dirs are module-relative package directories to load, e.g.
	// "internal/assurance/hardcoding". Nested testdata directories are never
	// loaded.
	Dirs []string
	// GoBinary is the go command used to obtain standard-library export data.
	// When empty, "go" is used. When no go command is available the loader
	// falls back to type-checking the standard library from source.
	GoBinary string
}

// LoadResult carries the loaded units and any degradation that happened.
type LoadResult struct {
	Units        []*PackageUnit
	Env          *types.Package // the provenance package, when present
	EnvFound     bool
	Degradations []string
}

// loader type-checks module packages from source and imports everything else
// through the go command's export data, falling back to source import.
type loader struct {
	req      LoadRequest
	fset     *token.FileSet
	units    map[string]*PackageUnit // by import path
	external types.ImporterFrom
	degrade  []string
	// exportMemo caches `go list -export` results within one analysis run so
	// repeated imports of the same package do not re-run the go command. It
	// is instance state, not global state, per the engineering rules.
	exportMemo map[string]string // import path -> export file ("" = none)
}

// LoadPackages parses and type-checks the requested package directories and
// everything they import inside the module, as one program.
func LoadPackages(req LoadRequest) (*LoadResult, error) {
	if req.ModulePath == "" || req.Root == "" {
		return nil, fmt.Errorf("hardcoding: load: module path and root are required")
	}
	l := &loader{
		req:        req,
		fset:       token.NewFileSet(),
		units:      make(map[string]*PackageUnit),
		exportMemo: make(map[string]string),
	}
	l.external = l.newExternalImporter()
	// Load in dependency-tolerant order; loadUnit recurses into imports and
	// caches, so order does not matter for correctness.
	sorted := append([]string(nil), req.Dirs...)
	sort.Strings(sorted)
	for _, dir := range sorted {
		if _, err := l.loadUnit(dir); err != nil {
			return nil, fmt.Errorf("hardcoding: load %s: %w", dir, err)
		}
	}
	res := &LoadResult{Units: make([]*PackageUnit, 0, len(l.units)), Degradations: l.degrade}
	paths := make([]string, 0, len(l.units))
	for p := range l.units {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		res.Units = append(res.Units, l.units[p])
	}
	envPath := req.ModulePath + "/internal/assurance/provenance"
	if u, ok := l.units[envPath]; ok {
		res.Env, res.EnvFound = u.TypePkg, true
	}
	return res, nil
}

// loadUnit loads one module package by module-relative directory.
func (l *loader) loadUnit(relDir string) (*PackageUnit, error) {
	importPath := l.req.ModulePath + "/" + filepath.ToSlash(relDir)
	if u, ok := l.units[importPath]; ok {
		return u, nil
	}
	absDir := filepath.Join(l.req.Root, filepath.FromSlash(relDir))
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return nil, err
	}
	unit := &PackageUnit{
		ImportPath: importPath,
		Dir:        relDir,
		Fset:       l.fset,
		Types: &types.Info{
			Types:      make(map[ast.Expr]types.TypeAndValue),
			Defs:       make(map[*ast.Ident]types.Object),
			Uses:       make(map[*ast.Ident]types.Object),
			Selections: make(map[*ast.SelectorExpr]*types.Selection),
			Implicits:  make(map[ast.Node]types.Object),
			Scopes:     make(map[ast.Node]*types.Scope),
		},
	}
	l.units[importPath] = unit // register before recursion; cycles error below.
	var files []*ast.File
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		match, err := build.Default.MatchFile(absDir, name)
		if err != nil || !match {
			continue
		}
		file, err := parser.ParseFile(l.fset, filepath.Join(absDir, name), nil, parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no buildable Go files in %s", relDir)
	}
	unit.Files = files
	conf := types.Config{
		Importer:         l,
		Error:            func(error) {},
		FakeImportC:      true,
		IgnoreFuncBodies: false,
	}
	typePkg, _ := conf.Check(importPath, l.fset, files, unit.Types)
	if typePkg == nil {
		return nil, fmt.Errorf("type-checking failed for %s", relDir)
	}
	unit.TypePkg = typePkg
	return unit, nil
}

// Import satisfies types.Importer.
func (l *loader) Import(path string) (*types.Package, error) {
	return l.ImportFrom(path, "", 0)
}

// ImportFrom satisfies types.ImporterFrom: module packages load from source,
// everything else through export data.
func (l *loader) ImportFrom(path, dir string, mode types.ImportMode) (*types.Package, error) {
	if path == pkgUnsafe {
		return types.Unsafe, nil
	}
	if path == l.req.ModulePath || strings.HasPrefix(path, l.req.ModulePath+"/") {
		rel := strings.TrimPrefix(path, l.req.ModulePath+"/")
		if path == l.req.ModulePath {
			rel = "."
		}
		if u, ok := l.units[path]; ok {
			return u.TypePkg, nil
		}
		if rel == "." {
			return nil, fmt.Errorf("hardcoding: root package not supported")
		}
		u, err := l.loadUnit(rel)
		if err != nil {
			return nil, err
		}
		return u.TypePkg, nil
	}
	return l.external.ImportFrom(path, dir, mode)
}

// newExternalImporter builds the importer for packages outside the module:
// export data via the go command when available, source import otherwise.
func (l *loader) newExternalImporter() types.ImporterFrom {
	goBin := l.req.GoBinary
	if goBin == "" {
		goBin = "go"
	}
	if _, err := exec.LookPath(goBin); err != nil {
		l.degrade = append(l.degrade,
			"go command unavailable; standard library type-checked from source (slower)")
		return importer.ForCompiler(l.fset, "source", nil).(types.ImporterFrom)
	}
	lookup := func(path string) (io.ReadCloser, error) {
		export, cached := l.exportMemo[path]
		if !cached {
			cmd := exec.Command(goBin, "list", "-export", "-f", "{{.Export}}", "--", path)
			cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local")
			out, err := cmd.Output()
			if err == nil {
				export = strings.TrimSpace(string(out))
			}
			if export == "" || strings.HasPrefix(export, "-") {
				export = ""
			}
			l.exportMemo[path] = export
		}
		if export == "" {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		return os.Open(export)
	}
	gc := importer.ForCompiler(l.fset, "gc", lookup)
	return gc.(types.ImporterFrom)
}

// DiscoverPackages walks the module and returns every package directory
// relative to the root, excluding vendor, testdata and hidden directories.
func DiscoverPackages(root string) ([]string, error) {
	var dirs []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		name := d.Name()
		if path != root && (name == dirTestdata || name == dirVendor || strings.HasPrefix(name, ".") || name == dirNodeModules) {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		has, err := dirHasGoFiles(path)
		if err != nil {
			return err
		}
		if has {
			dirs = append(dirs, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("hardcoding: discover: %w", err)
	}
	sort.Strings(dirs)
	return dirs, nil
}

func dirHasGoFiles(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
			return true, nil
		}
	}
	return false, nil
}

// TestLiterals parses the _test.go files of a package directory and returns
// every string literal of at least minLen runes. These feed the test-literal
// leak rule: production code that branches on a phrase a test also hard-codes
// is suspect.
func TestLiterals(root, relDir string, minLen int) map[string]bool {
	absDir := filepath.Join(root, filepath.FromSlash(relDir))
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return nil
	}
	lits := make(map[string]bool)
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(absDir, name), nil, 0)
		if err != nil {
			continue
		}
		// Import paths are string literals but they are the language's
		// plumbing, not test expectations; skip them.
		importPaths := make(map[*ast.BasicLit]bool)
		for _, spec := range file.Imports {
			importPaths[spec.Path] = true
		}
		ast.Inspect(file, func(n ast.Node) bool {
			bl, ok := n.(*ast.BasicLit)
			if !ok || bl.Kind != token.STRING || importPaths[bl] {
				return true
			}
			value := strings.Trim(bl.Value, "`\"")
			if len([]rune(value)) >= minLen {
				lits[value] = true
			}
			return true
		})
	}
	return lits
}
