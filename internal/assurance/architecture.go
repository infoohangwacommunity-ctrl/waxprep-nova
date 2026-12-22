package assurance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/hardcoding"
)

// Architecture rule identifiers.
const (
	RuleArchUnclassified  = "ARCH-UNCLASSIFIED"
	RuleArchNoComment     = "ARCH-NOCOMMENT"
	RuleArchExternalDep   = "ARCH-EXTERNALDEP"
	RuleArchCgo           = "ARCH-CGO"
	RuleArchRevealCall    = "ARCH-REVEAL"
	RuleArchProviderReq   = "ARCH-PROVIDERREQUEST"
	RuleArchAccessCtor    = "ARCH-ACCESSCTOR"
	RuleArchUnregEmbed    = "ARCH-UNREGISTEREDEMBED"
	RuleArchPlainContent  = "ARCH-PLAINCONTENT"
	RuleArchDepUndeclared = "ARCH-DEP-UNDECLARED"
	RuleArchDepDenied     = "ARCH-DEP-DENIED"
)

// Profiles whose packages carry student-originated content, declared as
// named constants: the plain-content rule below applies exactly to these.
const (
	profileApplication = "application"
	profileContracts   = "contracts"
)

// contentShapeRegistry is a distinct named type: the declared technical
// registry of parameter and field names that mark content. When a package
// that carries student content declares one of these names as a plain
// string, the content bypasses the provenance boundary and every guarantee
// built on it, so the architecture check requires a declared type instead.
type contentShapeRegistry map[string]bool

var contentShapedNames = contentShapeRegistry{
	"msg": true, "message": true, "text": true, "content": true, "body": true,
	"prompt": true, "reply": true, "utterance": true, "question": true,
	"answer": true, "studentmessage": true, "studenttext": true,
	"studentcontent": true,
}

// provenancePkgDir is the module-relative directory of the provenance
// package: the only place that may define and govern content access.
const provenancePkgDir = "internal/assurance/provenance"

// compositionPkgDir is the module-relative directory of the composition
// root: the one package whose job is turning validated configuration into
// the application graph, and therefore the one package besides provenance
// itself that may load the reveal access instance. The governed loader
// reads the owner-governed file the configuration names — it is the
// deployment hand-off of an already governed list, not a construction
// primitive — while the raw constructors stay provenance-only so no
// component can build its own allow list from values.
const compositionPkgDir = "internal/composition"

// provenanceImportPath is the import path of the provenance package.
const provenanceImportPath = hardcoding.ProvenanceImportPath

// Symbol names referenced by the access-boundary checks, declared as named
// constants: a technical symbol vocabulary.
const (
	symReveal          = "Reveal"
	symProviderRequest = "ProviderRequest"
	symNewAccess       = "NewAccess"
	symLoadAccessFile  = "LoadAccessFile"
	symGovernedAccess  = "GovernedAccess"
	pkgCgoImport       = "C"
)

// CheckArchitecture enforces package classification (fail-closed for new
// packages), package comments, the no-third-party-import rule, the cgo ban,
// the Layer 1 access boundary on Reveal, ProviderRequest and Access
// construction, go:embed registration, and the explicit internal dependency
// policy: every classified package must carry an internalDependencies
// declaration, and every direct production import of another package of
// this module must be inside that declaration. It uses type information
// from the hardcoding loader so import aliases and indirection cannot hide
// a reference.
func CheckArchitecture(ctx context.Context, root, modulePath string, cfg *Config) gate.CheckResult {
	res := gate.CheckResult{Name: "architecture", Status: gate.StatusPass}
	if cfg == nil {
		return errorResult("architecture", fmt.Errorf("configuration is required"))
	}
	dirs, err := hardcoding.DiscoverPackages(root)
	if err != nil {
		return errorResult("architecture", err)
	}
	// Fail-closed classification: every discovered package must be
	// registered before anything else is said about it.
	for _, dir := range dirs {
		if _, ok := cfg.Classified(dir); !ok {
			if cfg.ExceptionFor(RuleArchUnclassified, dir) == nil {
				res.Status = gate.StatusFail
				res.Findings = append(res.Findings, gate.Finding{
					Rule:     RuleArchUnclassified,
					Severity: gate.SeverityHigh,
					Package:  dir,
					Message:  "new package is not classified in .wax/assurance.json; classify it consciously or remove it",
				})
			}
		}
	}
	// Fail-closed dependency policy: a classified package without an
	// internalDependencies declaration has no permits, and every
	// internal import it takes is denied until the policy says otherwise.
	for _, dir := range dirs {
		if _, ok := cfg.Classified(dir); !ok {
			continue
		}
		if _, declared := cfg.InternalDependencies[dir]; !declared && cfg.ExceptionFor(RuleArchDepUndeclared, dir) == nil {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleArchDepUndeclared,
				Severity: gate.SeverityHigh,
				Package:  dir,
				Message:  "classified package has no internalDependencies declaration in .wax/assurance.json; declare its permitted internal imports, an empty list for none",
			})
		}
	}
	// Type-aware load of every discovered package.
	loaded, err := hardcoding.LoadPackages(hardcoding.LoadRequest{
		ModulePath: modulePath,
		Root:       root,
		Dirs:       dirs,
	})
	if err != nil {
		return errorResult("architecture", err)
	}
	// The governed reveal allow list, converted to module-relative dirs.
	allowedReveal := map[string]bool{provenancePkgDir: true}
	for _, importPath := range loadAccessPaths(ctx, root, cfg.ProvenanceAccessFile) {
		allowedReveal[toModuleDir(modulePath, importPath)] = true
	}
	transportAllowed := map[string]bool{provenancePkgDir: true}
	for _, p := range cfg.TransportPackages {
		transportAllowed[toModuleDir(modulePath, p)] = true
	}
	checked := 0
	for _, unit := range loaded.Units {
		checked++
		dir := unit.Dir
		hasDoc := false
		permits := cfg.PermittedInternalDeps(dir)
		for _, file := range unit.Files {
			if hasPackageComment(file) {
				hasDoc = true
			}
			checkImports(dir, file, cfg, &res)
			checkInternalDeps(dir, file, modulePath, permits, cfg, &res)
			checkEmbeds(dir, file, cfg, &res)
			checkAccessRefs(dir, file, unit, allowedReveal, transportAllowed, cfg, &res)
			checkPlainContent(dir, file, unit, cfg, &res)
		}
		if !hasDoc && cfg.ExceptionFor(RuleArchNoComment, dir) == nil {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleArchNoComment,
				Severity: gate.SeverityMedium,
				Package:  dir,
				Message:  "package has no package comment stating its responsibility",
			})
		}
	}
	res.Detail = fmt.Sprintf("checked %d packages", checked)
	return res
}

// toModuleDir converts a full import path of this module into its
// module-relative directory form.
func toModuleDir(modulePath, importPath string) string {
	return strings.TrimPrefix(strings.TrimPrefix(importPath, modulePath), "/")
}

// hasPackageComment reports whether the file starts with a doc comment on
// the package clause.
func hasPackageComment(file *ast.File) bool {
	return file.Doc != nil && len(file.Doc.List) > 0
}

func checkImports(dir string, file *ast.File, cfg *Config, res *gate.CheckResult) {
	for _, imp := range file.Imports {
		path := strings.Trim(imp.Path.Value, `"`)
		if path == pkgCgoImport {
			if cfg.ExceptionFor(RuleArchCgo, dir) == nil {
				res.Status = gate.StatusFail
				res.Findings = append(res.Findings, gate.Finding{
					Rule:     RuleArchCgo,
					Severity: gate.SeverityHigh,
					Package:  dir,
					Message:  "cgo import found; cgo is off for production builds without owner approval",
				})
			}
			continue
		}
		if strings.HasPrefix(path, "github.com/infoohangwacommunity-ctrl/waxprep-nova") || isStdlibPath(path) {
			continue
		}
		if cfg.approvesImport(path) {
			// The governed, licensed dependency map is the import boundary:
			// an approved module and its subpackages may be imported without a
			// per-package exception, and nothing else may.
			continue
		}
		if cfg.ExceptionFor(RuleArchExternalDep, dir) == nil {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleArchExternalDep,
				Severity: gate.SeverityHigh,
				Package:  dir,
				Message:  fmt.Sprintf("third-party import %q without an approved dependency entry in docs/ENGINEERING.md", path),
			})
		}
	}
}

// isStdlibPath reports whether an import path belongs to the standard
// library: no dot in the first segment.
func isStdlibPath(path string) bool {
	first := path
	if i := strings.Index(path, "/"); i >= 0 {
		first = path[:i]
	}
	return !strings.Contains(first, ".")
}

// checkInternalDeps enforces the explicit internal dependency policy against
// the actual production imports: an import of another package of this
// module must be inside the importing package's internalDependencies
// declaration, and an import of a cmd executable is denied outright because
// nothing may depend on an executable. The enforcement is derived from the
// parsed source of the repository, not from documentation, so a dependency
// cannot enter the graph without a reviewed declaration.
func checkInternalDeps(dir string, file *ast.File, modulePath string, permits map[string]bool, cfg *Config, res *gate.CheckResult) {
	for _, imp := range file.Imports {
		path := strings.Trim(imp.Path.Value, `"`)
		if !strings.HasPrefix(path, modulePath+"/") {
			continue
		}
		target := toModuleDir(modulePath, path)
		if permits[target] {
			continue
		}
		if cfg.ExceptionFor(RuleArchDepDenied, dir) != nil {
			continue
		}
		message := fmt.Sprintf(
			"production code imports internal package %q which the dependency policy in .wax/assurance.json does not permit; add a reviewed internalDependencies declaration or remove the import",
			target)
		if strings.HasPrefix(target, "cmd/") {
			message = fmt.Sprintf(
				"production code imports executable package %q; nothing may depend on a cmd package",
				target)
		}
		res.Status = gate.StatusFail
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     RuleArchDepDenied,
			Severity: gate.SeverityHigh,
			Package:  dir,
			Message:  message,
		})
	}
}

func checkEmbeds(dir string, file *ast.File, cfg *Config, res *gate.CheckResult) {
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, comment := range append(docLines(gd.Doc), docLines(vs.Doc)...) {
				target := embedTarget(comment)
				if target == "" {
					continue
				}
				if _, registered := cfg.Embeds[dir+"/"+target]; !registered {
					res.Status = gate.StatusFail
					res.Findings = append(res.Findings, gate.Finding{
						Rule:     RuleArchUnregEmbed,
						Severity: gate.SeverityMedium,
						Package:  dir,
						Message:  fmt.Sprintf("go:embed of %q is not registered in .wax/assurance.json embeds", target),
					})
				}
			}
		}
	}
}

func docLines(g *ast.CommentGroup) []string {
	if g == nil {
		return nil
	}
	lines := make([]string, 0, len(g.List))
	for _, c := range g.List {
		lines = append(lines, c.Text)
	}
	return lines
}

func embedTarget(comment string) string {
	if !strings.HasPrefix(comment, "//go:embed ") {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(comment, "//go:embed "))
}

// checkAccessRefs enforces the Layer 1 boundary with type information: only
// allow-listed packages may reference Reveal on opaque values, only
// transport packages may reference the ProviderRequest type, and only the
// provenance package may construct an Access allow list.
func checkAccessRefs(dir string, file *ast.File, unit *hardcoding.PackageUnit, allowedReveal, transportAllowed map[string]bool, cfg *Config, res *gate.CheckResult) {
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if x.Sel.Name != symReveal {
				return true
			}
			selection, ok := unit.Types.Selections[x]
			if !ok {
				return true
			}
			if hardcoding.IsOpaqueType(derefType(selection.Recv())) {
				if !allowedReveal[dir] && cfg.ExceptionFor(RuleArchRevealCall, dir) == nil {
					res.Status = gate.StatusFail
					res.Findings = append(res.Findings, gate.Finding{
						Rule:     RuleArchRevealCall,
						Severity: gate.SeverityHigh,
						Package:  dir,
						Message:  "package references Reveal on student content but is not on the governed access list (.wax/provenance-access.json)",
					})
				}
			}
		case *ast.Ident:
			if x.Name == symProviderRequest {
				if obj, ok := unit.Types.Uses[x].(*types.TypeName); ok &&
					obj.Pkg() != nil && obj.Pkg().Path() == provenanceImportPath {
					if !transportAllowed[dir] && cfg.ExceptionFor(RuleArchProviderReq, dir) == nil {
						res.Status = gate.StatusFail
						res.Findings = append(res.Findings, gate.Finding{
							Rule:     RuleArchProviderReq,
							Severity: gate.SeverityHigh,
							Package:  dir,
							Message:  "package references the provider transport type; only the model gateway (Stage 09) may hold it",
						})
					}
				}
			}
			// The raw constructors build an access list from values; the
			// governed loader hands the configuration's owner-governed list to
			// the composition root. Both stay closed to every other package.
			accessGated := x.Name == symNewAccess || x.Name == symLoadAccessFile ||
				(x.Name == symGovernedAccess && dir != compositionPkgDir)
			if accessGated {
				if fn, ok := unit.Types.Uses[x].(*types.Func); ok &&
					fn.Pkg() != nil && fn.Pkg().Path() == provenanceImportPath &&
					dir != provenancePkgDir &&
					cfg.ExceptionFor(RuleArchAccessCtor, dir) == nil {
					res.Status = gate.StatusFail
					res.Findings = append(res.Findings, gate.Finding{
						Rule:     RuleArchAccessCtor,
						Severity: gate.SeverityHigh,
						Package:  dir,
						Message:  "package builds a provenance access list; access lists are governed in .wax/ and owned by provenance",
					})
				}
			}
		}
		return true
	})
}

// checkPlainContent enforces the provenance boundary at the type level: in
// packages whose profile carries student-originated content (application
// and contracts), a parameter or struct field with a content-shaped name
// must not be a plain string. Plain strings let student content enter a
// component outside the opaque types, which silently drops the strongest
// taint guarantees; declared distinct types and the provenance types are the
// sanctioned representations.
func checkPlainContent(dir string, file *ast.File, unit *hardcoding.PackageUnit, cfg *Config, res *gate.CheckResult) {
	profile, classified := cfg.Classified(dir)
	if !classified || (profile != profileApplication && profile != profileContracts) {
		return
	}
	if cfg.ExceptionFor(RuleArchPlainContent, dir) != nil {
		return
	}
	report := func(name string, pos token.Pos, kind string) {
		p := unit.Fset.Position(pos)
		res.Status = gate.StatusFail
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     RuleArchPlainContent,
			Severity: gate.SeverityHigh,
			Package:  dir,
			File:     dir + "/" + filepath.Base(p.Filename),
			Line:     p.Line,
			Message: fmt.Sprintf(
				"%s %q has a content-shaped name but is a plain string; student-originated content must enter components as opaque provenance types or declared distinct types, not as plain strings",
				kind, name),
		})
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Type == nil || d.Type.Params == nil {
				continue
			}
			for _, field := range d.Type.Params.List {
				if field.Type == nil || !hardcoding.IsPlainStringType(unit.Types.TypeOf(field.Type)) {
					continue
				}
				for _, name := range field.Names {
					if contentShapedNames[strings.ToLower(name.Name)] {
						report(name.Name, name.Pos(), "parameter")
					}
				}
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok || st.Fields == nil {
					continue
				}
				for _, field := range st.Fields.List {
					if field.Type == nil || !hardcoding.IsPlainStringType(unit.Types.TypeOf(field.Type)) {
						continue
					}
					for _, name := range field.Names {
						if contentShapedNames[strings.ToLower(name.Name)] {
							report(name.Name, name.Pos(), "struct field")
						}
					}
				}
			}
		}
	}
}

// derefType removes one pointer level.
func derefType(t types.Type) types.Type {
	if ptr, ok := t.(*types.Pointer); ok {
		return ptr.Elem()
	}
	return t
}

// loadAccessPaths reads the governed allow list file and returns the import
// paths it permits. An unreadable or malformed file yields an empty list:
// access is denied, never granted by accident.
func loadAccessPaths(ctx context.Context, root, relFile string) []string {
	if relFile == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(relFile)))
	if err != nil {
		return nil
	}
	var doc struct {
		Allow []string `json:"allow"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil
	}
	if err := dec.Decode(new(struct{})); !errors.Is(err, io.EOF) {
		return nil
	}
	return doc.Allow
}
