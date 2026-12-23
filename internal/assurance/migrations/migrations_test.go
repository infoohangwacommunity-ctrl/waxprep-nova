// The migration and table-ownership gate's tests: the real repository is
// the standing clean proof, and adversarial fixtures prove every rule the
// gate exists to enforce — an edited migration, an unregistered step, a
// removed entry, a repeated version, foreign SQL, an unregistered table and
// an uncovered table — each fails with its own rule code.

package migrations

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/composition"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// fixtureMigration is the one-step history the fixture roots carry.
func fixtureMigration(mutate func(*persistence.Migration)) persistence.Migration {
	m := persistence.Migration{
		Version:       1,
		Name:          "probe-v1",
		Owner:         "internal/jobs",
		SQL:           "CREATE TABLE probe_records (id integer PRIMARY KEY)",
		Compatibility: persistence.CompatibilityCompatible,
	}
	if mutate != nil {
		mutate(&m)
	}
	return m
}

// fixtureOwnership is the ownership contract the fixtures run under.
func fixtureOwnership() map[string]string {
	return map[string]string{
		"probe_records":      "internal/jobs",
		"waxprep_migrations": "internal/persistence",
	}
}

// runCheck runs the gate over one synthetic root with one migration and a
// registry the test writes.
func runCheck(t *testing.T, root string, m persistence.Migration, registry string) gate.CheckResult {
	t.Helper()
	if registry != "" {
		if err := os.MkdirAll(filepath.Join(root, ".wax"), 0o755); err != nil {
			t.Fatalf("make .wax: %v", err)
		}
		if err := os.WriteFile(filepath.Join(root, ".wax", "migrations.json"), []byte(registry), 0o644); err != nil {
			t.Fatalf("write registry: %v", err)
		}
	}
	return Check(context.Background(), Options{
		Root:           root,
		List:           []persistence.Migration{m},
		TableOwnership: fixtureOwnership(),
	})
}

// cleanRoot copies the clean fixture into a per-test directory, so registry
// writes never leak between tests.
func cleanRoot(t *testing.T) string {
	t.Helper()
	src := filepath.Join("testdata", "clean")
	dst := filepath.Join(t.TempDir(), "clean")
	if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
		t.Fatalf("copy fixture: %v", err)
	}
	return dst
}

// cleanRegistry renders the registry matching the fixture migration.
func cleanRegistry(m persistence.Migration) string {
	return `{"schemaVersion": 1, "migrations": [
  {"version": ` + itoa(m.Version) + `, "name": "` + m.Name + `", "owner": "` + m.Owner + `",
   "compatibility": "` + string(m.Compatibility) + `", "fingerprint": "` + persistence.Fingerprint(m) + `"}
]}`
}

// itoa renders an integer without strconv's import footprint in the test's
// literal strings.
func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	negative := v < 0
	if negative {
		v = -v
	}
	digits := []byte{}
	for v > 0 {
		digits = append([]byte{byte('0' + v%10)}, digits...)
		v /= 10
	}
	if negative {
		return "-" + string(digits)
	}
	return string(digits)
}

// TestCheckPassesTheCleanFixture proves a matching registry, a
// same-ownership statement set and an uncovered-table-free contract pass.
func TestCheckPassesTheCleanFixture(t *testing.T) {
	root := cleanRoot(t)
	res := runCheck(t, root, fixtureMigration(nil), cleanRegistry(fixtureMigration(nil)))
	if res.Status != gate.StatusPass {
		t.Fatalf("the clean fixture must pass, got %s with %d findings: %v", res.Status, len(res.Findings), res.Findings)
	}
}

// TestCheckPassesTheRealRepository proves the standing fact: the
// repository's own approved list, registry and SQL satisfy every rule.
func TestCheckPassesTheRealRepository(t *testing.T) {
	// The real repository root is two directories above this package.
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	ownership := map[string]string{
		"job_records":          "internal/jobs",
		"job_attempts":         "internal/jobs",
		"schedule_records":     "internal/scheduler",
		"schedule_revisions":   "internal/scheduler",
		"schedule_occurrences": "internal/scheduler",
		"waxprep_migrations":   "internal/persistence",
	}
	res := Check(context.Background(), Options{
		Root:           root,
		List:           composition.Migrations(),
		TableOwnership: ownership,
	})
	if res.Status != gate.StatusPass {
		t.Fatalf("the real repository must pass the gate, got %s with %d findings: %v", res.Status, len(res.Findings), res.Findings)
	}
}

// TestCheckCatchesAnEditedMigration proves a registry fingerprint that no
// longer matches the migration fails with the edited rule.
func TestCheckCatchesAnEditedMigration(t *testing.T) {
	root := cleanRoot(t)
	edited := fixtureMigration(func(m *persistence.Migration) {
		m.SQL = "CREATE TABLE probe_records (id integer PRIMARY KEY, edited integer)"
	})
	res := runCheck(t, root, edited, cleanRegistry(fixtureMigration(nil)))
	if !assertRule(t, res, RuleRegistryEdited) {
		t.Fatalf("the registry-edited rule must fire, got status %s and findings %v", res.Status, res.Findings)
	}
}

// TestCheckCatchesAnUnregisteredMigration proves a new migration missing
// from the registry fails: every step ships with its entry, so a registry
// that records a different step than the tree's own leaves the tree's step
// unregistered.
func TestCheckCatchesAnUnregisteredMigration(t *testing.T) {
	root := cleanRoot(t)
	other := fixtureMigration(func(m *persistence.Migration) {
		m.Version = 2
		m.Name = "probe-v2"
	})
	res := runCheck(t, root, fixtureMigration(nil), cleanRegistry(other))
	if !assertRule(t, res, RuleRegistryUnregistered) {
		t.Fatalf("the registry-unregistered rule must fire, got status %s and findings %v", res.Status, res.Findings)
	}
}

// TestCheckCatchesARemovedMigration proves a registry entry with no
// migration in the tree fails: an applied migration is never removed.
func TestCheckCatchesARemovedMigration(t *testing.T) {
	root := cleanRoot(t)
	registry := `{"schemaVersion": 1, "migrations": [
  {"version": 1, "name": "probe-v1", "owner": "internal/jobs", "compatibility": "compatible", "fingerprint": "` + persistence.Fingerprint(fixtureMigration(nil)) + `"},
  {"version": 2, "name": "probe-v2", "owner": "internal/jobs", "compatibility": "compatible", "fingerprint": "deadbeef"}
]}`
	removed := fixtureMigration(func(m *persistence.Migration) {
		m.Version = 2
		m.Name = "probe-v2"
	})
	res := runCheck(t, root, removed, registry)
	if !assertRule(t, res, RuleRegistryRemoved) {
		t.Fatalf("the registry-removed rule must fire, got status %s and findings %v", res.Status, res.Findings)
	}
}

// TestCheckCatchesADuplicateVersion proves two migrations claiming one
// version number fail with the duplicate rule.
func TestCheckCatchesADuplicateVersion(t *testing.T) {
	root := cleanRoot(t)
	duplicate := fixtureMigration(func(m *persistence.Migration) {
		m.Name = "probe-other"
	})
	res := Check(context.Background(), Options{
		Root:           root,
		List:           []persistence.Migration{fixtureMigration(nil), duplicate},
		TableOwnership: fixtureOwnership(),
	})
	if !assertRule(t, res, RuleRegistryDuplicate) {
		t.Fatalf("the registry-duplicate rule must fire, got status %s and findings %v", res.Status, res.Findings)
	}
}

// TestCheckCatchesForeignSQL proves a package whose SQL names another
// owner's table fails with the foreign rule.
func TestCheckCatchesForeignSQL(t *testing.T) {
	// The foreign fixture's package sits in the scheduler tree while its
	// SQL names the jobs-owned table.
	res := Check(context.Background(), Options{
		Root:           filepath.Join("testdata", "foreign"),
		List:           []persistence.Migration{fixtureMigration(nil)},
		TableOwnership: fixtureOwnership(),
	})
	if !assertRule(t, res, RuleTableForeign) {
		t.Fatalf("the table-foreign rule must fire, got status %s and findings %v", res.Status, res.Findings)
	}
}

// TestCheckCatchesForeignALTERTable proves the clause that changes a
// table's shape is ownership-checked like the clauses that read it: the
// integrity migrations are ALTER TABLE statements, so a foreign ALTER must
// fail exactly as a foreign SELECT does — and TRUNCATE with it.
func TestCheckCatchesForeignALTERTable(t *testing.T) {
	// The foreign-alter fixture's package sits in the scheduler tree while
	// its ALTER TABLE and TRUNCATE name the jobs-owned table.
	res := Check(context.Background(), Options{
		Root:           filepath.Join("testdata", "foreignalter"),
		List:           []persistence.Migration{fixtureMigration(nil)},
		TableOwnership: fixtureOwnership(),
	})
	if !assertRule(t, res, RuleTableForeign) {
		t.Fatalf("the table-foreign rule must fire for ALTER TABLE and TRUNCATE, got status %s and findings %v", res.Status, res.Findings)
	}
}

// TestCheckCatchesAnUnregisteredTable proves SQL naming a table the
// contract does not list fails: every table is listed with its owner.
func TestCheckCatchesAnUnregisteredTable(t *testing.T) {
	root := cleanRoot(t)
	ownership := fixtureOwnership()
	delete(ownership, "probe_records")
	res := Check(context.Background(), Options{
		Root:           root,
		List:           []persistence.Migration{fixtureMigration(nil)},
		TableOwnership: ownership,
	})
	if !assertRule(t, res, RuleTableUnregistered) {
		t.Fatalf("the table-unregistered rule must fire, got status %s and findings %v", res.Status, res.Findings)
	}
}

// TestCheckCatchesAnUncoveredTable proves a contract table no migration
// creates fails: the contract and the history cannot drift apart.
func TestCheckCatchesAnUncoveredTable(t *testing.T) {
	root := cleanRoot(t)
	ownership := fixtureOwnership()
	ownership["probe_extra"] = "internal/jobs"
	res := Check(context.Background(), Options{
		Root:           root,
		List:           []persistence.Migration{fixtureMigration(nil)},
		TableOwnership: ownership,
	})
	if !assertRule(t, res, RuleTableUncovered) {
		t.Fatalf("the table-uncovered rule must fire, got status %s and findings %v", res.Status, res.Findings)
	}
}

// TestCheckRejectsBrokenRegistries proves the registry's own shape rules:
// unknown schema, unparseable JSON and repeated entries are registry
// failures, not silent passes.
func TestCheckRejectsBrokenRegistries(t *testing.T) {
	rows := []struct {
		name     string
		registry string
	}{
		{"unknown schema", `{"schemaVersion": 9, "migrations": [
  {"version": 1, "name": "probe-v1", "owner": "internal/jobs", "compatibility": "compatible", "fingerprint": "x"}]}`},
		{"unparseable", `{"schemaVersion": 1, "migrations": [`},
		{"repeated entry", `{"schemaVersion": 1, "migrations": [
  {"version": 1, "name": "probe-v1", "owner": "internal/jobs", "compatibility": "compatible", "fingerprint": "x"},
  {"version": 1, "name": "probe-v1", "owner": "internal/jobs", "compatibility": "compatible", "fingerprint": "x"}]}`},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			root := cleanRoot(t)
			res := runCheck(t, root, fixtureMigration(nil), row.registry)
			if !assertRule(t, res, RuleRegistryInvalid) {
				t.Fatalf("the registry-invalid rule must fire, got status %s and findings %v", res.Status, res.Findings)
			}
		})
	}
}

// TestTablesInSQLExtraction proves the extractor's edge handling directly:
// common table expression names and the row-locking clause are not tables,
// and real references across clauses are — including the ALTER TABLE and
// TRUNCATE clauses the integrity migrations use.
func TestTablesInSQLExtraction(t *testing.T) {
	sql := `WITH lapsed AS (
    SELECT id FROM job_records WHERE state = 'running' AND lease_expires_at < now()
    ORDER BY lease_expires_at, id LIMIT 1 FOR UPDATE SKIP LOCKED
)
UPDATE job_records
SET state = 'pending'
WHERE id IN (SELECT id FROM lapsed)
  AND state = 'running' AND effect_started = false`
	got := tablesInSQL(sql)
	if len(got) != 1 || got[0] != "job_records" {
		t.Fatalf("the extractor must report only job_records, got %v", got)
	}

	alter := `ALTER TABLE job_records ADD CONSTRAINT job_records_state CHECK (state IN ('pending', 'running'));
ALTER TABLE job_attempts ADD CONSTRAINT job_attempts_attempt CHECK (attempt >= 1);
TRUNCATE TABLE job_records`
	got = tablesInSQL(alter)
	if len(got) != 2 || !containsTable(got, "job_records") || !containsTable(got, "job_attempts") {
		t.Fatalf("the extractor must read ALTER TABLE and TRUNCATE targets, got %v", got)
	}
}

// containsTable reports whether the extracted set holds one name.
func containsTable(tables []string, name string) bool {
	for _, t := range tables {
		if t == name {
			return true
		}
	}
	return false
}

// TestCheckRequiresItsInputs proves missing inputs are errors, not guesses.
func TestCheckRequiresItsInputs(t *testing.T) {
	res := Check(context.Background(), Options{})
	if res.Status != gate.StatusError {
		t.Fatalf("missing inputs must error, got %s", res.Status)
	}
	res = Check(context.Background(), Options{Root: "testdata/clean"})
	if res.Status != gate.StatusError {
		t.Fatalf("a missing ownership contract must error, got %s", res.Status)
	}
}

// assertRule reports whether the result failed and carries the wanted
// rule; the caller asserts inline so the test's failure path is visible.
func assertRule(t *testing.T, res gate.CheckResult, rule string) bool {
	t.Helper()
	if res.Status == gate.StatusPass {
		return false
	}
	for _, finding := range res.Findings {
		if finding.Rule == rule {
			return true
		}
	}
	return false
}
