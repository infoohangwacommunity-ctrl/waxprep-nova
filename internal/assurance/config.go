// Package assurance coordinates the Stage 02 engineering-assurance system:
// one contract, one set of independent checks, one fail-closed aggregate
// decision. It implements the universal engineering assurance responsibility
// from docs/ROADMAP.md Stage 02. It is engineering infrastructure, not a
// product component: it does not teach students, store data or own transport,
// and it never inspects student content.
//
// The checks are: format, hygiene, architecture, hardcoding, test-evidence,
// coverage, mutation, assets, workflow and the aggregate gate. Every check
// produces gate.CheckResult values; the gate package owns the decision.
package assurance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

// SchemaVersion is the assurance configuration schema this package reads.
// Schema 4 (Stage 04) added the required internalDependencies policy map;
// schema 6 (Stage 07) added the required studentTables contract: tables the
// contract marks student-related must be born with a tenant column, an
// owner column where one exists, and row-level security, so the migration
// gate — not a reviewer's memory — proves it. schema 5 (Stage 06) added the
// required tableOwnership contract: a
// required field added to a live contract is an incompatible change, so the
// version bumps and the ratchet's typed base-branch tolerance covers
// exactly one case — a base branch still carrying the previous schema.
const SchemaVersion = 6

// profileRegistry is a distinct named type: the declared technical
// vocabulary of package classifications.
type profileRegistry map[string]bool

// Known package classifications. Every production package must carry one;
// unknown packages fail the architecture check closed.
var knownProfiles = profileRegistry{
	"command":     true, // cmd/ entry points
	"tooling":     true, // assurance and build tooling
	"contracts":   true, // shared content contracts
	"application": true, // product components from later stages
}

// Exception is one governed, expiring, owner-approved exception to a rule.
type Exception struct {
	Rule     string `json:"rule"`
	Path     string `json:"path"`
	Reason   string `json:"reason"`
	Owner    string `json:"owner"`
	Approved string `json:"approved"`
	Expires  string `json:"expires"`
}

// Config is the machine-readable assurance contract stored at
// .wax/assurance.json. It embeds the gate contract (required checks,
// protected paths, failure severity) and adds the assurance configuration:
// package classification, coverage and mutation floors, embed registration,
// the provenance access file and the exception ledger. Decoding is strict:
// unknown fields, trailing data and invalid values are errors, never silent
// defaults.
type Config struct {
	gate.Contract
	// Packages maps every production package directory to its profile.
	Packages map[string]string `json:"packages"`
	// Coverage sets per-package statement-coverage floors. Every internal/
	// package must have one; a configured package missing from the profile
	// fails the coverage check closed.
	Coverage map[string]float64 `json:"coverage"`
	// Mutation sets per-package mutation-score floors for the nightly
	// mutation run. Packages without an entry are not mutated.
	Mutation map[string]float64 `json:"mutation"`
	// Embeds registers every go:embed target with its governed purpose.
	Embeds map[string]string `json:"embeds"`
	// ProvenanceAccessFile names the governed reveal allow list.
	ProvenanceAccessFile string `json:"provenanceAccessFile"`
	// TransportPackages are packages allowed to reference the opaque
	// ProviderRequest transport edge (the model gateway, Stage 09).
	TransportPackages []string `json:"transportPackages"`
	// TableOwnership maps every database table to the package tree that
	// owns it — the ownership contract the Stage 06 migration gate enforces:
	// SQL naming another owner's table fails the build. The keys are table
	// names, the values are module-relative package paths.
	TableOwnership map[string]string `json:"tableOwnership"`
	// StudentTables maps every student-related table to the column that
	// carries its principal ownership — the Stage 07 sibling of the
	// ownership rule: every student-related row is born with a tenant, an
	// owner where one exists, and a row-level security policy keyed on both,
	// and the migration gate refuses the alternative. The keys are table
	// names, the values are the owner column's name (empty when the table
	// genuinely carries none).
	StudentTables map[string]string `json:"studentTables"`
	// InternalDependencies is the explicit internal dependency policy: it
	// maps every classified package directory to exactly the classified
	// packages its production code is permitted to import directly. An
	// empty list means no internal dependency is permitted, and a package
	// missing from the map is a configuration fault — the declaration is
	// the reviewed decision, never a guess. Validation rejects entries
	// naming unclassified packages, cmd executables, self-references and
	// duplicates; the architecture check enforces the policy against the
	// actual production imports of the repository's source, so the
	// permitted graph and the real graph cannot drift apart silently.
	InternalDependencies map[string][]string `json:"internalDependencies"`
	// Suites names the check suites the repository's workflows aggregate.
	// The "ci" suite must match requiredChecks exactly, so the default
	// aggregate and the suite can never drift apart; the "nightly" suite is
	// what the nightly workflow's gate requires. An aggregate gate selects a
	// suite by name; a suite that is absent, empty or misspelled fails closed.
	Suites map[string][]string `json:"suites"`
	// Dependencies maps every third-party module required by go.mod to its
	// SPDX licence identifier. The SBOM check verifies the map against go.mod
	// exactly: a require without a governed approval, or an approval whose
	// licence is not on the allow list, fails closed.
	Dependencies map[string]string `json:"dependencies"`
	// Exceptions is the governed exception ledger.
	Exceptions []Exception `json:"exceptions"`
	// MaxExceptions caps the ledger size so exceptions stay reviewable.
	MaxExceptions int `json:"maxExceptions"`
}

// SchemaVersionMismatch is the explicit error for an assurance contract whose
// schema version this package cannot read. It is a distinct type so callers
// that compare a PR against its base branch can recognise the one tolerated
// case — a base branch predating a schema bump — and skip the ratchet with a
// notice instead of guessing from error text.
type SchemaVersionMismatch struct {
	Have int
	Want int
}

// Error keeps the historical wording so logs remain greppable across stages.
func (e *SchemaVersionMismatch) Error() string {
	return fmt.Sprintf("schemaVersion %d is not supported (want %d)", e.Have, e.Want)
}

// LoadConfigFile reads, strictly decodes and validates the assurance
// configuration from disk.
func LoadConfigFile(ctx context.Context, path string) (*Config, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("assurance: load config: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("assurance: read config: %w", err)
	}
	cfg, err := DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("assurance: config %s: %w", path, err)
	}
	return cfg, nil
}

// DecodeConfig strictly decodes and validates one configuration document.
func DecodeConfig(r io.Reader) (*Config, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	if err := dec.Decode(new(struct{})); !errors.Is(err, io.EOF) {
		return nil, errors.New("decode: trailing data after config")
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Validate checks the whole configuration.
func (c *Config) Validate() error {
	if c == nil {
		return errors.New("config is nil")
	}
	if c.SchemaVersion != SchemaVersion {
		return &SchemaVersionMismatch{Have: c.SchemaVersion, Want: SchemaVersion}
	}
	// Reuse the gate contract rules for the embedded half.
	embedded := c.Contract
	embedded.SchemaVersion = gate.SchemaVersion
	if err := embedded.Validate(); err != nil {
		return fmt.Errorf("gate contract: %w", err)
	}
	if len(c.Packages) == 0 {
		return errors.New("packages must not be empty")
	}
	for dir, profile := range c.Packages {
		if !strings.HasPrefix(dir, "cmd/") && !strings.HasPrefix(dir, "internal/") {
			return fmt.Errorf("packages[%q]: directory must live under cmd/ or internal/", dir)
		}
		if !knownProfiles[profile] {
			return fmt.Errorf("packages[%q]: unknown profile %q", dir, profile)
		}
	}
	for dir := range c.Coverage {
		if _, ok := c.Packages[dir]; !ok {
			return fmt.Errorf("coverage[%q]: package is not classified", dir)
		}
	}
	for dir := range c.Mutation {
		if _, ok := c.Packages[dir]; !ok {
			return fmt.Errorf("mutation[%q]: package is not classified", dir)
		}
	}
	for dir := range c.Embeds {
		if _, ok := c.Packages[dir]; !ok {
			return fmt.Errorf("embeds[%q]: package is not classified", dir)
		}
	}
	if err := c.validateStudentTables(); err != nil {
		return err
	}
	if err := c.validateTableOwnership(); err != nil {
		return err
	}
	if err := c.validateInternalDependencies(); err != nil {
		return err
	}
	for module, licence := range c.Dependencies {
		if !approvedLicences[licence] {
			return fmt.Errorf("dependencies[%q]: licence %q is not on the approved licence list", module, licence)
		}
	}
	if err := c.validateSuites(); err != nil {
		return err
	}
	if c.MaxExceptions < 0 {
		return errors.New("maxExceptions must not be negative")
	}
	if len(c.Exceptions) > c.MaxExceptions {
		return fmt.Errorf("exception ledger has %d entries but maxExceptions is %d",
			len(c.Exceptions), c.MaxExceptions)
	}
	now := time.Now().UTC()
	seen := make(map[string]bool, len(c.Exceptions))
	for i, e := range c.Exceptions {
		if e.Rule == "" || e.Path == "" {
			return fmt.Errorf("exceptions[%d]: rule and path are required", i)
		}
		if strings.TrimSpace(e.Reason) == "" || strings.TrimSpace(e.Owner) == "" {
			return fmt.Errorf("exceptions[%d] (%s %s): reason and owner are required", i, e.Rule, e.Path)
		}
		key := e.Rule + "|" + e.Path
		if seen[key] {
			return fmt.Errorf("exceptions[%d]: duplicate entry %s", i, key)
		}
		seen[key] = true
		if _, err := time.Parse("2006-01-02", e.Approved); err != nil {
			return fmt.Errorf("exceptions[%d]: approved must be YYYY-MM-DD", i)
		}
		expiry, err := time.Parse("2006-01-02", e.Expires)
		if err != nil {
			return fmt.Errorf("exceptions[%d]: expires must be YYYY-MM-DD", i)
		}
		if !expiry.After(now) {
			return fmt.Errorf("exceptions[%d] (%s %s): expired on %s; renew or remove it",
				i, e.Rule, e.Path, e.Expires)
		}
	}
	return nil
}

// suiteCI is the suite name whose membership must mirror requiredChecks, so
// the ordinary pull-request aggregate and the named suite cannot disagree.
const suiteCI = "ci"

// validateTableOwnership enforces the ownership contract's own shape:
// every table names a classified owning package tree, and no entry is
// blank. The migration gate enforces the policy against the repository's
// SQL; this validates the declaration itself.
func (c *Config) validateTableOwnership() error {
	if c.TableOwnership == nil {
		return errors.New("tableOwnership must not be empty: declare every table's owning package tree")
	}
	for table, owner := range c.TableOwnership {
		if table == "" || owner == "" {
			return errors.New("tableOwnership carries an entry with an empty table or owner")
		}
		if _, classified := c.Packages[owner]; !classified {
			return fmt.Errorf("tableOwnership[%q]: owner %q is not a classified package", table, owner)
		}
	}
	return nil
}

// TableOwnershipMap returns the table-to-owner contract for the migration
// gate.
func (c *Config) TableOwnershipMap() map[string]string {
	return c.TableOwnership
}

// validateStudentTables enforces the student-table contract's own shape:
// every student-related table is a registered, owned table, so the rule and
// the ownership contract cannot disagree about what exists. The value —
// the owner column's name — may be empty for tables that genuinely carry
// no principal ownership column.
func (c *Config) validateStudentTables() error {
	if c.StudentTables == nil {
		return errors.New("studentTables must not be empty: declare every student-related table with its owner column, an empty value for none")
	}
	for table, column := range c.StudentTables {
		owner, owned := c.TableOwnership[table]
		if !owned {
			return fmt.Errorf("studentTables[%q]: the table is not in the tableOwnership contract; a student-related table is a registered, owned table", table)
		}
		if column == "" {
			continue
		}
		if owner == "" {
			return fmt.Errorf("studentTables[%q]: the entry's owner resolved empty", table)
		}
	}
	return nil
}

// StudentTablesMap returns the student-related table contract for the
// migration gate.
func (c *Config) StudentTablesMap() map[string]string {
	return c.StudentTables
}

// validateInternalDependencies enforces the internal dependency policy's
// structural rules: every classified package carries one explicit
// declaration (an empty list for none), every declared target is itself a
// classified non-executable package, and no self-reference or duplicate
// exists. The rule set is deliberately fail-closed: an undeclared package
// or an unclassified target is an error at load time, never a silent
// default the architecture check would have to guess.
func (c *Config) validateInternalDependencies() error {
	if c.InternalDependencies == nil {
		return errors.New("internalDependencies must not be empty: declare every classified package's permitted internal imports, an empty list for none")
	}
	for dir, profile := range c.Packages {
		if _, ok := c.InternalDependencies[dir]; !ok {
			return fmt.Errorf("internalDependencies[%q]: the classified %q package has no dependency declaration; declare its permitted internal imports, an empty list for none", dir, profile)
		}
	}
	for dir, permitted := range c.InternalDependencies {
		if _, ok := c.Packages[dir]; !ok {
			return fmt.Errorf("internalDependencies[%q]: package is not classified", dir)
		}
		seen := make(map[string]bool, len(permitted))
		for _, target := range permitted {
			if target == dir {
				return fmt.Errorf("internalDependencies[%q]: a package never depends on itself", dir)
			}
			if strings.HasPrefix(target, "cmd/") {
				return fmt.Errorf("internalDependencies[%q]: %q is an executable; nothing may depend on a cmd package", dir, target)
			}
			if _, ok := c.Packages[target]; !ok {
				return fmt.Errorf("internalDependencies[%q]: %q is not a classified package", dir, target)
			}
			if seen[target] {
				return fmt.Errorf("internalDependencies[%q]: %q is declared twice", dir, target)
			}
			seen[target] = true
		}
	}
	return nil
}

// PermittedInternalDeps returns the dependency policy's permit set for one
// package directory: the classified packages its production code may import
// directly. A package without a declaration gets an empty set — never nil
// leniency — so the architecture check can deny everything undeclared.
func (c *Config) PermittedInternalDeps(dir string) map[string]bool {
	permitted := make(map[string]bool, len(c.InternalDependencies[dir]))
	for _, target := range c.InternalDependencies[dir] {
		permitted[target] = true
	}
	return permitted
}

// validateSuites enforces the suite rules: names use the closed check-name
// vocabulary, no suite is empty, no check appears twice in one suite, and the
// ci suite is exactly the requiredChecks set.
func (c *Config) validateSuites() error {
	if len(c.Suites) == 0 {
		return errors.New("suites must not be empty: name every aggregate the repository actually runs")
	}
	for suite, checks := range c.Suites {
		if !gate.ValidCheckName(suite) {
			return fmt.Errorf("suites[%q]: suite name is not a lowercase kebab-case name", suite)
		}
		if len(checks) == 0 {
			return fmt.Errorf("suites[%q]: suite must not be empty", suite)
		}
		seen := make(map[string]bool, len(checks))
		for _, check := range checks {
			if !gate.ValidCheckName(check) {
				return fmt.Errorf("suites[%q]: check %q is not a lowercase kebab-case name", suite, check)
			}
			if seen[check] {
				return fmt.Errorf("suites[%q]: check %q is listed twice", suite, check)
			}
			seen[check] = true
		}
	}
	ci, ok := c.Suites[suiteCI]
	if !ok {
		return fmt.Errorf("suites must define the %q suite; it must match requiredChecks exactly", suiteCI)
	}
	if !sameStringSet(ci, c.RequiredChecks) {
		return fmt.Errorf("suites[%q] must match requiredChecks exactly; the named suite and the default aggregate cannot drift apart", suiteCI)
	}
	return nil
}

// sameStringSet reports whether two lists hold the same members regardless of
// order.
func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	count := make(map[string]int, len(a))
	for _, s := range a {
		count[s]++
	}
	for _, s := range b {
		count[s]--
		if count[s] < 0 {
			return false
		}
	}
	return true
}

// Suite returns the named suite from the contract. The boolean reports
// whether the suite exists; an aggregate gate must fail closed on a missing
// suite rather than guessing one.
func (c *Config) Suite(name string) ([]string, bool) {
	checks, ok := c.Suites[name]
	if !ok || len(checks) == 0 {
		return nil, false
	}
	return checks, true
}

// approvesImport reports whether an import path belongs to a governed,
// licensed third-party module: an exact module match or a subpackage of one
// (module/... prefix). The dependencies map is the import boundary, so an
// import without an approval entry is a finding rather than a puzzle for the
// exception ledger.
func (c *Config) approvesImport(importPath string) bool {
	for module := range c.Dependencies {
		if importPath == module || strings.HasPrefix(importPath, module+"/") {
			return true
		}
	}
	return false
}

// licenceAllowlist is a distinct named type: the declared technical
// registry of permissive licences a dependency may carry. Copyleft and
// proprietary licences need an explicit owner decision beyond this list.
type licenceAllowlist map[string]bool

var approvedLicences = licenceAllowlist{
	"MIT":          true,
	"BSD-2-Clause": true,
	"BSD-3-Clause": true,
	"Apache-2.0":   true,
	"ISC":          true,
}

// Classified returns the profile of a package directory.
func (c *Config) Classified(dir string) (string, bool) {
	profile, ok := c.Packages[dir]
	return profile, ok
}

// ExceptionFor returns the active exception for a rule and path prefix.
func (c *Config) ExceptionFor(rule, path string) *Exception {
	for i, e := range c.Exceptions {
		if e.Rule != rule {
			continue
		}
		if path == e.Path || strings.HasPrefix(path, e.Path+"/") {
			return &c.Exceptions[i]
		}
	}
	return nil
}

// GateContract returns the embedded gate contract for evaluation.
func (c *Config) GateContract() *gate.Contract {
	embedded := c.Contract
	embedded.SchemaVersion = gate.SchemaVersion
	return &embedded
}

// SortedPackageDirs returns the classified package directories in order.
func (c *Config) SortedPackageDirs() []string {
	dirs := make([]string, 0, len(c.Packages))
	for dir := range c.Packages {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	return dirs
}
