// Package migrations implements the Stage 06 migration and table-ownership
// gate: the checked-in migration registry is compared against the approved
// migration list the application itself will run, so an edited applied
// migration, a repeated version number, an unregistered new step or a
// removed one fails the build; and every named SQL constant in the
// repository is read for the tables it names, so SQL touching a table
// owned by another stage's package tree fails the build too.
//
// The approved list comes from the composition root's own merge, so the
// gate checks exactly what the application will apply — there is no second
// definition of the history to drift from. Fingerprints come from the
// persistence package's own function for the same reason: the registry and
// the recorded database history share one digest.
//
// It does not own: the migration runner (internal/persistence owns it), the
// decision of which tables exist (the owning stages' migrations declare
// them), or the assurance aggregate (the gate package owns that). The check
// is pure source analysis and needs no database.
package migrations

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// The check receives the approved migration list from its caller — the
// assurance root passes the composition root's own merge — so this package
// reads the history the application will actually run without importing
// the application graph itself.

// Rule identifiers, fixed technical codes the findings carry.
const (
	RuleRegistryInvalid      = "MIG-REGISTRY-INVALID"
	RuleRegistryUnregistered = "MIG-REGISTRY-UNREGISTERED"
	RuleRegistryRemoved      = "MIG-REGISTRY-REMOVED"
	RuleRegistryEdited       = "MIG-REGISTRY-EDITED"
	RuleRegistryDuplicate    = "MIG-REGISTRY-DUPLICATE"
	RuleStepInvalid          = "MIG-STEP-INVALID"
	RuleTableUnregistered    = "MIG-TABLE-UNREGISTERED"
	RuleTableForeign         = "MIG-TABLE-FOREIGN"
	RuleTableUncovered       = "MIG-TABLE-UNCOVERED"
	RuleTableStudent         = "MIG-TABLE-STUDENT"
)

// CheckName is the gate's name in the assurance contract.
const CheckName = "migrations"

// RegistryFileName is the checked-in registry's path below the repository
// root: the record of every applied migration's number, owner, name,
// compatibility and fingerprint.
const RegistryFileName = ".wax/migrations.json"

// RegistrySchemaVersion is the registry file's schema. Schema 1 is the
// Stage 06 shape.
const RegistrySchemaVersion = 1

// RegistryEntry is one recorded migration: the applied history as the
// repository declares it, not as any particular database happens to hold
// it.
type RegistryEntry struct {
	Version       int    `json:"version"`
	Name          string `json:"name"`
	Owner         string `json:"owner"`
	Compatibility string `json:"compatibility"`
	Fingerprint   string `json:"fingerprint"`
}

// registryFile is the registry's on-disk shape.
type registryFile struct {
	SchemaVersion int             `json:"schemaVersion"`
	Migrations    []RegistryEntry `json:"migrations"`
}

// sqlNamePattern is the naming contract for SQL-carrying constants: SQL
// lives in named constants starting with sql or migration, so the gate can
// find it. The pattern is the contract the Stage 06 design set — "SQL
// remains in named constants or registered migration files".
var sqlNamePattern = regexp.MustCompile(`^(sql|migrations?)[A-Z_]`)

// Directory names excluded from the SQL constant walk.
const dirTestdata = "testdata"

// systemCatalogs are the PostgreSQL system catalogs the runner's own
// statements read. They are infrastructure, owned by no stage, so they are
// not — and cannot be — entries in the table ownership contract.
var systemCatalogs = map[string]bool{
	"pg_index":    true,
	"pg_class":    true,
	"pg_settings": true,
}

// tableReferencePatterns extract the table names one SQL statement names,
// from the clauses that reference tables. The named-constant contract
// above keeps every match inside real SQL. ALTER TABLE and TRUNCATE are
// included — the Stage 06 integrity migrations are ALTER TABLE statements,
// so the clause that changes a table's shape must be ownership-checked like
// the clauses that read and write it.
var tableReferencePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bFROM\s+([a-z_][a-z0-9_]*)`),
	regexp.MustCompile(`(?i)\bINTO\s+([a-z_][a-z0-9_]*)`),
	regexp.MustCompile(`(?i)\bUPDATE\s+([a-z_][a-z0-9_]*)`),
	regexp.MustCompile(`(?i)\bJOIN\s+([a-z_][a-z0-9_]*)`),
	regexp.MustCompile(`(?i)\bREFERENCES\s+([a-z_][a-z0-9_]*)`),
	regexp.MustCompile(`(?i)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-z_][a-z0-9_]*)`),
	regexp.MustCompile(`(?i)\bCREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?[a-z_][a-z0-9_]*\s+ON\s+([a-z_][a-z0-9_]*)`),
	regexp.MustCompile(`(?i)\bDROP\s+TABLE\s+(?:IF\s+EXISTS\s+)?([a-z_][a-z0-9_]*)`),
	regexp.MustCompile(`(?i)\bALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?([a-z_][a-z0-9_]*)`),
	regexp.MustCompile(`(?i)\bTRUNCATE\s+(?:TABLE\s+)?(?:ONLY\s+)?([a-z_][a-z0-9_]*)`),
}

// Options configure one run of the check.
type Options struct {
	// Root is the module root directory.
	Root string
	// List is the approved migration list, in production the composition
	// root's own merge.
	List []persistence.Migration
	// TableOwnership maps every table to its owning package tree.
	TableOwnership map[string]string
	// StudentTables maps every student-related table to the column that
	// carries its principal ownership (empty for none): the Stage 07 rule
	// that every student-related table is born with a tenant, an owner
	// where one exists, and row-level security, enforced against the
	// approved migrations' SQL rather than remembered by a reviewer.
	StudentTables map[string]string
}

// Check runs the migration and table-ownership gate over one repository
// and returns the check result.
func Check(ctx context.Context, opts Options) gate.CheckResult {
	res := gate.CheckResult{Name: CheckName, Status: gate.StatusPass}
	if opts.Root == "" {
		return errorResult(fmt.Errorf("a repository root is required"))
	}
	if opts.TableOwnership == nil {
		return errorResult(fmt.Errorf("the table ownership contract is required"))
	}
	if err := ctx.Err(); err != nil {
		return errorResult(err)
	}

	byVersion, order := checkSteps(&res, opts.List)
	registry, err := loadRegistry(opts.Root)
	if err != nil {
		res.Status = gate.StatusFail
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     RuleRegistryInvalid,
			Severity: gate.SeverityHigh,
			Message:  err.Error(),
		})
	} else {
		compareRegistry(&res, registry, byVersion, order)
	}
	checkTableOwnership(&res, opts.Root, opts.List, opts.TableOwnership)
	checkStudentTables(&res, opts.List, opts.StudentTables)

	sort.Slice(res.Findings, func(i, j int) bool {
		a, b := res.Findings[i], res.Findings[j]
		if a.Rule != b.Rule {
			return a.Rule < b.Rule
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Message < b.Message
	})
	res.Detail = fmt.Sprintf("%d migrations in the approved list, %d tables in the ownership contract, %d findings",
		len(opts.List), len(opts.TableOwnership), len(res.Findings))
	if len(res.Findings) > 0 {
		res.Status = gate.StatusFail
	}
	return res
}

// checkSteps validates the approved list's own shape: every step carries
// its name, owner, declared compatibility and SQL, and no version repeats.
// It returns the steps indexed by version and their order.
func checkSteps(res *gate.CheckResult, list []persistence.Migration) (map[int]persistence.Migration, []int) {
	byVersion := make(map[int]persistence.Migration, len(list))
	order := make([]int, 0, len(list))
	for _, m := range list {
		if m.Name == "" || m.Owner == "" || m.SQL == "" || !m.Compatibility.Valid() {
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleStepInvalid,
				Severity: gate.SeverityHigh,
				Message:  fmt.Sprintf("migration %d must carry its name, owner, declared compatibility and SQL", m.Version),
			})
			continue
		}
		if _, duplicate := byVersion[m.Version]; duplicate {
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleRegistryDuplicate,
				Severity: gate.SeverityHigh,
				Message:  fmt.Sprintf("version %d is declared by more than one migration; version numbers are global and never repeat", m.Version),
			})
			continue
		}
		byVersion[m.Version] = m
		order = append(order, m.Version)
	}
	sort.Ints(order)
	return byVersion, order
}

// loadRegistry reads and validates the checked-in registry file.
func loadRegistry(root string) (*registryFile, error) {
	data, err := os.ReadFile(filepath.Join(root, RegistryFileName))
	if err != nil {
		return nil, fmt.Errorf("the migration registry %s could not be read: %v", RegistryFileName, err)
	}
	var file registryFile
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		return nil, fmt.Errorf("the migration registry %s is not valid strict JSON: %v", RegistryFileName, err)
	}
	if file.SchemaVersion != RegistrySchemaVersion {
		return nil, fmt.Errorf("the migration registry carries schema %d, want %d", file.SchemaVersion, RegistrySchemaVersion)
	}
	if len(file.Migrations) == 0 {
		return nil, fmt.Errorf("the migration registry records no migrations")
	}
	seen := make(map[int]bool, len(file.Migrations))
	for _, entry := range file.Migrations {
		if entry.Version < 1 || entry.Name == "" || entry.Owner == "" || entry.Fingerprint == "" {
			return nil, fmt.Errorf("registry entry for version %d is incomplete: version, name, owner and fingerprint are all required", entry.Version)
		}
		if !persistence.Compatibility(entry.Compatibility).Valid() {
			return nil, fmt.Errorf("registry entry for version %d carries an undeclared compatibility", entry.Version)
		}
		if seen[entry.Version] {
			return nil, fmt.Errorf("registry entry for version %d repeats", entry.Version)
		}
		seen[entry.Version] = true
	}
	if !registryAscending(file.Migrations) {
		return nil, fmt.Errorf("the registry must list migrations in ascending version order")
	}
	return &file, nil
}

// registryAscending reports whether the entries are already sorted.
func registryAscending(entries []RegistryEntry) bool {
	previous := 0
	for _, entry := range entries {
		if entry.Version <= previous {
			return false
		}
		previous = entry.Version
	}
	return true
}

// compareRegistry proves the registry and the approved list describe the
// same history: every entry matches its migration's identity and
// fingerprint exactly, nothing is missing on either side.
func compareRegistry(res *gate.CheckResult, registry *registryFile, byVersion map[int]persistence.Migration, order []int) {
	registered := make(map[int]RegistryEntry, len(registry.Migrations))
	for _, entry := range registry.Migrations {
		registered[entry.Version] = entry
	}
	for _, version := range order {
		m := byVersion[version]
		entry, ok := registered[version]
		if !ok {
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleRegistryUnregistered,
				Severity: gate.SeverityHigh,
				Message:  fmt.Sprintf("migration %d (%s) is not recorded in the registry; every step ships with its registry entry", version, m.Name),
			})
			continue
		}
		if entry.Name != m.Name || entry.Owner != m.Owner || entry.Compatibility != string(m.Compatibility) {
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleRegistryEdited,
				Severity: gate.SeverityHigh,
				Message:  fmt.Sprintf("registry entry for version %d disagrees with the migration's declared identity", version),
			})
			continue
		}
		if entry.Fingerprint != persistence.Fingerprint(m) {
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleRegistryEdited,
				Severity: gate.SeverityHigh,
				Message:  fmt.Sprintf("migration %d (%s) was edited after it was registered; an applied migration is never edited, a new migration corrects it", version, m.Name),
			})
		}
	}
	for _, entry := range registry.Migrations {
		if _, ok := byVersion[entry.Version]; !ok {
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleRegistryRemoved,
				Severity: gate.SeverityHigh,
				Message:  fmt.Sprintf("registry entry for version %d (%s) has no migration in the tree; an applied migration is never removed", entry.Version, entry.Name),
			})
		}
	}
}

// checkTableOwnership walks the repository's production Go files, reads the
// SQL in every named constant, and proves each referenced table belongs to
// the declaring package's owning tree; then proves every table in the
// ownership contract is created by some migration in the approved list (or
// is the runner's own bookkeeping table).
func checkTableOwnership(res *gate.CheckResult, root string, list []persistence.Migration, ownership map[string]string) {
	constants, err := collectSQLConstants(root)
	if err != nil {
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     RuleRegistryInvalid,
			Severity: gate.SeverityHigh,
			Message:  err.Error(),
		})
		return
	}
	for _, constant := range constants {
		for _, table := range tablesInSQL(constant.sql) {
			if systemCatalogs[table] {
				continue
			}
			owner, known := ownership[table]
			if !known {
				res.Findings = append(res.Findings, gate.Finding{
					Rule:     RuleTableUnregistered,
					Severity: gate.SeverityHigh,
					File:     constant.file,
					Line:     constant.line,
					Message:  fmt.Sprintf("SQL constant %s references table %s, which the ownership contract does not list; every table is listed with its owner", constant.name, table),
				})
				continue
			}
			if !packageWithin(constant.pkg, owner) {
				res.Findings = append(res.Findings, gate.Finding{
					Rule:     RuleTableForeign,
					Severity: gate.SeverityHigh,
					File:     constant.file,
					Line:     constant.line,
					Message:  fmt.Sprintf("SQL constant %s in %s references table %s, owned by %s; SQL names only its own owner's tables", constant.name, constant.pkg, table, owner),
				})
			}
		}
	}

	created := make(map[string]bool, len(ownership))
	for _, m := range list {
		for _, table := range tablesInSQL(m.SQL) {
			created[table] = true
		}
	}
	for table, owner := range ownership {
		if created[table] {
			continue
		}
		if table == runnerBookkeepingTable && owner == persistenceOwner {
			// The runner's own bookkeeping table is created by the runner,
			// not by a stage migration.
			continue
		}
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     RuleTableUncovered,
			Severity: gate.SeverityMedium,
			Message:  fmt.Sprintf("table %s is listed with owner %s but no migration in the approved list creates it", table, owner),
		})
	}
}

// checkStudentTables enforces the Stage 07 sibling of the ownership rule:
// every table the contract marks student-related must be born with a tenant
// column, an owner column where the contract names one, and row-level
// security with a policy — across the whole of the approved migration list,
// because a table's walls may arrive in a later step than its columns (the
// scheduler's tables gained theirs in version 12 after being created in
// version 2). A table that misses any wall is a finding against the stage
// that should have built it, not a note for a reviewer to remember.
func checkStudentTables(res *gate.CheckResult, list []persistence.Migration, studentTables map[string]string) {
	if len(studentTables) == 0 {
		return
	}
	// Gather each student table's combined SQL across every step that
	// touches it, then prove the walls exist in the combination.
	touched := make(map[string]string, len(studentTables))
	for _, m := range list {
		for _, table := range tablesInSQL(m.SQL) {
			if _, student := studentTables[table]; student {
				touched[table] = touched[table] + "\n" + m.SQL
			}
		}
	}
	for table, ownerColumn := range studentTables {
		combined, ok := touched[table]
		if !ok {
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleTableStudent,
				Severity: gate.SeverityHigh,
				Message:  fmt.Sprintf("student-related table %s is not touched by any migration in the approved list", table),
			})
			continue
		}
		if missing := studentTableWalls(table, ownerColumn, combined); len(missing) > 0 {
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleTableStudent,
				Severity: gate.SeverityHigh,
				Message: fmt.Sprintf("student-related table %s is missing %s: every student-related table is born with a tenant, an owner where one exists, and row-level security",
					table, strings.Join(missing, ", ")),
			})
		}
	}
}

// studentTableWalls names the walls a student-related table's combined
// migration SQL must declare: the tenant column, the owner column when the
// contract names one, row-level security with its force, and a policy.
func studentTableWalls(table, ownerColumn, combined string) []string {
	var missing []string
	if !columnDeclared(combined, "tenant_id") {
		missing = append(missing, "its tenant_id column")
	}
	if ownerColumn != "" && !columnDeclared(combined, ownerColumn) {
		missing = append(missing, "its "+ownerColumn+" owner column")
	}
	if !strings.Contains(strings.ToUpper(combined), "ENABLE ROW LEVEL SECURITY") {
		missing = append(missing, "ENABLE ROW LEVEL SECURITY")
	}
	if !strings.Contains(strings.ToUpper(combined), "FORCE ROW LEVEL SECURITY") {
		missing = append(missing, "FORCE ROW LEVEL SECURITY")
	}
	if !policyOnTable(combined, table) {
		missing = append(missing, "a row-level security policy")
	}
	return missing
}

// columnDeclared reports whether the SQL declares the named column in a
// table definition or a column addition: a word-bounded column name
// followed by a type token, so an index or policy name that merely
// contains the word does not satisfy the wall.
func columnDeclared(sql, column string) bool {
	pattern := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(column) + `\s+(uuid|text|bytea|integer|bigint|timestamptz)\b`)
	return pattern.MatchString(sql)
}

// policyOnTable reports whether the SQL creates a policy on the table.
func policyOnTable(sql, table string) bool {
	pattern := regexp.MustCompile(`(?i)CREATE\s+POLICY\s+\w+\s+ON\s+` + regexp.QuoteMeta(table) + `\b`)
	return pattern.MatchString(sql)
}

// runnerBookkeepingTable is the migration runner's own table, created by
// the runner rather than by a stage migration.
const runnerBookkeepingTable = "waxprep_migrations"

// persistenceOwner is the migration owner identity of the persistence tree.
const persistenceOwner = "internal/persistence"

// sqlConstant is one named SQL-carrying string constant in the tree.
type sqlConstant struct {
	name string
	pkg  string
	file string
	line int
	sql  string
}

// collectSQLConstants walks the repository's production Go files and
// resolves every constant whose name follows the SQL naming contract to
// its full string value, following same-file constant concatenations.
func collectSQLConstants(root string) ([]sqlConstant, error) {
	var found []sqlConstant
	visit := func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == dirTestdata || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		constants, err := fileSQLConstants(root, path)
		if err != nil {
			return err
		}
		found = append(found, constants...)
		return nil
	}
	if err := filepath.WalkDir(root, visit); err != nil {
		return nil, fmt.Errorf("walking the repository for SQL constants failed: %v", err)
	}
	return found, nil
}

// fileSQLConstants reads one file's named SQL constants, resolving constant
// references within the same file so concatenated statements are read
// whole.
func fileSQLConstants(root, path string) ([]sqlConstant, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %v", path, err)
	}

	// Resolve every file-level string constant first, so references resolve
	// regardless of declaration order.
	resolved := make(map[string]string)
	ast.Inspect(file, func(n ast.Node) bool {
		decl, ok := n.(*ast.GenDecl)
		if !ok || decl.Tok != token.CONST {
			return true
		}
		for _, spec := range decl.Specs {
			valueSpec, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range valueSpec.Names {
				if i >= len(valueSpec.Values) {
					continue
				}
				if value, ok := stringValue(valueSpec.Values[i], resolved); ok {
					resolved[name.Name] = value
				}
			}
		}
		return true
	})

	pkg := packagePath(root, path)
	var found []sqlConstant
	ast.Inspect(file, func(n ast.Node) bool {
		decl, ok := n.(*ast.GenDecl)
		if !ok || decl.Tok != token.CONST {
			return true
		}
		for _, spec := range decl.Specs {
			valueSpec, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range valueSpec.Names {
				if !sqlNamePattern.MatchString(name.Name) || i >= len(valueSpec.Values) {
					continue
				}
				value, ok := stringValue(valueSpec.Values[i], resolved)
				if !ok {
					continue
				}
				found = append(found, sqlConstant{
					name: name.Name,
					pkg:  pkg,
					file: path,
					line: fset.Position(valueSpec.Pos()).Line,
					sql:  value,
				})
			}
		}
		return true
	})
	return found, nil
}

// stringValue evaluates one constant expression to its string value:
// literals, same-file constant references and concatenations of both.
// Anything else — function calls, conversions, non-strings — has no
// resolvable value here, and the constant is simply not read.
func stringValue(expr ast.Expr, resolved map[string]string) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			return unquote(e.Value), true
		}
		return "", false
	case *ast.Ident:
		value, ok := resolved[e.Name]
		return value, ok
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		left, ok := stringValue(e.X, resolved)
		if !ok {
			return "", false
		}
		right, ok := stringValue(e.Y, resolved)
		if !ok {
			return "", false
		}
		return left + right, true
	case *ast.ParenExpr:
		return stringValue(e.X, resolved)
	default:
		return "", false
	}
}

// unquote strips one Go string literal's quotes and interprets its escape
// sequences, exactly as the compiler would for the repository's SQL
// constants.
func unquote(literal string) string {
	value, err := strconv.Unquote(literal)
	if err != nil {
		return literal
	}
	return value
}

// packagePath derives a file's import path from its location below the
// module root, matching the repository's module path.
func packagePath(root, path string) string {
	rel := strings.TrimPrefix(strings.TrimPrefix(path, root), string(filepath.Separator))
	dir := filepath.Dir(rel)
	if dir == "." {
		return modulePath
	}
	return modulePath + "/" + filepath.ToSlash(dir)
}

// modulePath is the repository's module import path.
const modulePath = "github.com/infoohangwacommunity-ctrl/waxprep-nova"

// cteDeclarationPatterns find the names a statement's WITH clause
// declares: common table expressions are named results, not tables, so the
// extractor must not report them. The first pattern matches the opening
// name; the second matches each subsequent name in the same WITH list.
var cteDeclarationPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bWITH\s+([a-z_][a-z0-9_]*)\s+AS\s*\(`),
	regexp.MustCompile(`(?i),\s*([a-z_][a-z0-9_]*)\s+AS\s*\(`),
}

// rowLockingPattern matches the row-locking clause whose UPDATE keyword is
// not a table reference. It is neutralised before extraction.
var rowLockingPattern = regexp.MustCompile(`(?i)FOR\s+UPDATE(?:\s+SKIP\s+LOCKED|\s+NOWAIT)?`)

// tablesInSQL extracts the table names one SQL statement names. Common
// table expression names are declarations, not tables, and the row-locking
// clause's UPDATE is not a table reference, so both are kept out.
func tablesInSQL(sql string) []string {
	ctes := make(map[string]bool)
	for _, pattern := range cteDeclarationPatterns {
		for _, match := range pattern.FindAllStringSubmatch(sql, -1) {
			ctes[strings.ToLower(match[1])] = true
		}
	}
	neutralised := rowLockingPattern.ReplaceAllString(sql, "ROW-LOCK")
	var tables []string
	seen := make(map[string]bool)
	for _, pattern := range tableReferencePatterns {
		for _, match := range pattern.FindAllStringSubmatch(neutralised, -1) {
			table := strings.ToLower(match[1])
			if ctes[table] || seen[table] {
				continue
			}
			seen[table] = true
			tables = append(tables, table)
		}
	}
	return tables
}

// packageWithin reports whether one package sits inside an owning tree:
// the owner itself, or a package below it. The package path is a full
// import path and the owner is module-relative, so the module prefix is
// stripped before the comparison.
func packageWithin(pkg, owner string) bool {
	rel := strings.TrimPrefix(pkg, modulePath+"/")
	return rel == owner || strings.HasPrefix(rel, owner+"/")
}

// errorResult renders one construction failure of the check itself.
func errorResult(err error) gate.CheckResult {
	return gate.CheckResult{
		Name:   CheckName,
		Status: gate.StatusError,
		Findings: []gate.Finding{{
			Rule:     RuleRegistryInvalid,
			Severity: gate.SeverityHigh,
			Message:  err.Error(),
		}},
	}
}
