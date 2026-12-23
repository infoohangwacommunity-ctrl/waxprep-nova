package persistence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Migration fault codes, fixed technical identifiers.
const (
	codeMigrationFailed      = "PERSIST-MIGRATION-FAILED"
	codeMigrationConflict    = "PERSIST-MIGRATION-CONFLICT"
	codeMigrationApply       = "PERSIST-MIGRATION-APPLY-FAILED"
	codeMigrationSql         = "PERSIST-MIGRATION-INVALID"
	codeMigrationEdited      = "PERSIST-MIGRATION-EDITED"
	codeMigrationTooNew      = "PERSIST-MIGRATION-TOO-NEW"
	codeMigrationBehind      = "PERSIST-MIGRATION-BEHIND"
	codeMigrationUninitial   = "PERSIST-MIGRATION-UNINITIALISED"
	codeMigrationInvalidMode = "PERSIST-MIGRATION-MODE-INVALID"
)

// Fault details for the migration runner, fixed technical strings that never
// carry values, statement text or database messages.
const (
	detailMigrationOrder   = "migration versions must ascend strictly from 1 with no duplicates; gaps between owners' steps are expected, repeats and reorderings are not"
	detailMigrationSql     = "a migration must carry a positive version, a name, an owner, a declared compatibility and at least one statement"
	detailMigrationApplied = "the applied history disagrees with the supplied list; renumbering applied history is never allowed"
	detailMigrationApply   = "a migration statement failed; its transaction was rolled back"
	detailMigrationEdited  = "an applied migration's fingerprint no longer matches the supplied statement; an applied migration is never edited, a new migration corrects it"
	detailMigrationTooNew  = "the database carries a breaking migration newer than this application knows; the application refuses to start against it"
	detailMigrationBehind  = "the database has not applied migrations this application requires; the migration release step must run before the application starts"
	detailMigrationUninit  = "the migration bookkeeping table does not exist; the migration release step has never run against this database"
	detailMigrationMode    = "the migration mode must be one of the declared tokens"
)

// Compatibility declares whether one migration's changes are visible to an
// application version that does not know the migration: a compatible step
// leaves older code running correctly (an added column it ignores), a
// breaking step does not (a renamed or removed column it uses). The
// compatibility rule closes the rollback gap: an older application may
// start against a newer database only while everything it does not know
// about is compatible.
type Compatibility string

// The declared compatibility vocabulary.
const (
	// CompatibilityCompatible is the zero-risk declaration: older
	// applications run correctly without knowing this step happened.
	CompatibilityCompatible Compatibility = "compatible"
	// CompatibilityBreaking declares the step changes what older
	// applications rely on: they must refuse to start against it.
	CompatibilityBreaking Compatibility = "breaking"
)

// Valid reports whether c is one of the declared compatibilities.
func (c Compatibility) Valid() bool {
	return c == CompatibilityCompatible || c == CompatibilityBreaking
}

// MigrationMode selects what the pool does with the migration list at
// start: apply pending steps, or verify the database is already compatible.
// Production applications verify — the migration release step (the migrate
// command, run with the migrator credential) is the only thing that applies
// — while development pools may still apply automatically, which is the
// Stage 05 behaviour the stage keeps for local runs.
type MigrationMode string

// The declared migration modes.
const (
	// MigrationModeAuto applies pending migrations at start.
	MigrationModeAuto MigrationMode = "auto"
	// MigrationModeVerify checks the applied history and compatibility,
	// changing nothing.
	MigrationModeVerify MigrationMode = "verify"
)

// Valid reports whether m is one of the declared modes. The empty mode is
// auto: the pool's zero value keeps the historical apply-at-start
// behaviour, and the composition root always sets the mode explicitly from
// the validated configuration.
func (m MigrationMode) Valid() bool {
	switch m {
	case "", MigrationModeAuto, MigrationModeVerify:
		return true
	default:
		return false
	}
}

// Migration is one numbered DDL step owned by the stage that declared its
// tables. Versions are global across the application and strictly ascending
// from 1, so history never renames or reorders. An applied migration is
// never edited: its fingerprint is recorded when it is applied and checked
// on every later run, and a correction is always a new migration going
// forward.
type Migration struct {
	// Version is the global step number, unique across all stages.
	Version int
	// Name is the fixed technical identifier of the step.
	Name string
	// Owner is the stage's package tree that owns this step's tables, a
	// module-relative path such as internal/jobs: the registry and the
	// ownership gate read it, and two owners can never quietly pick the
	// same version because both are checked against the registry.
	Owner string
	// SQL is the step's DDL, applied as one transaction by default.
	SQL string
	// Compatibility declares what an application that does not know this
	// step may do against a database that has applied it.
	Compatibility Compatibility
	// Concurrent marks a step whose statements must run outside any
	// transaction, the CREATE INDEX CONCURRENTLY shape: the table stays
	// usable while the index builds, and the runner cleans up a half-built
	// index from an interrupted run before rebuilding it. Concurrent steps
	// carry idempotent statements (CREATE INDEX CONCURRENTLY IF NOT
	// EXISTS): the bookkeeping row is written after the statements succeed,
	// and an interrupted run heals on the next pass.
	Concurrent bool
	// Timeout optionally overrides the runner's statement budget for this
	// one step — a large index build that deserves its own limit. Zero
	// keeps the runner's configured budget.
	Timeout time.Duration
}

// fingerprintPrefix names the fingerprint scheme, so a deliberate change to
// the composition is itself a visible migration-tooling decision rather
// than a silent change of every recorded fingerprint.
const fingerprintPrefix = "waxprep-migration-v1"

// Fingerprint renders one migration's stable content digest: the same
// version, name, owner, compatibility and SQL always produce the same
// value, on every machine and every build, because it is a plain SHA-256
// over the migration's own declared fields. The migration registry and the
// runtime history check share this one definition.
func Fingerprint(m Migration) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		fingerprintPrefix,
		fmt.Sprintf("%d", m.Version),
		m.Name,
		m.Owner,
		string(m.Compatibility),
		m.SQL,
	}, "\n")))
	return hex.EncodeToString(sum[:])
}

// validateMigrationList proves the list is a well-formed history: versions
// start at 1 and ascend strictly with no duplicates — gaps between
// different owners' steps are expected, because version numbers are global
// across the application while each owner declares only its own steps —
// and every step carries its name, owner, declared compatibility and SQL.
// The applied history is still required to be an exact prefix of the list,
// so a gap inside what the database applied is a conflict even though a
// gap inside what the code declares is not.
func validateMigrationList(list []Migration) error {
	if len(list) == 0 {
		return nil
	}
	if list[0].Version != 1 {
		return faults.New(faults.CategoryConfiguration, codeMigrationConflict, detailMigrationOrder)
	}
	for i, m := range list {
		if i > 0 && m.Version <= list[i-1].Version {
			return faults.New(faults.CategoryConfiguration, codeMigrationConflict, detailMigrationOrder)
		}
		if m.Name == "" || m.Owner == "" || m.SQL == "" || !m.Compatibility.Valid() {
			return faults.New(faults.CategoryConfiguration, codeMigrationSql, detailMigrationSql)
		}
	}
	return nil
}

// The runner's bookkeeping statements, named constants so the repository's
// SQL stays checkable: the ownership gate reads every named SQL constant,
// including the runner's own, whose table is the one below.
const (
	sqlCreateMigrationsTable  = `CREATE TABLE IF NOT EXISTS ` + migrationsTable + ` (version integer PRIMARY KEY, name text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())`
	sqlAddOwnerColumn         = `ALTER TABLE ` + migrationsTable + ` ADD COLUMN IF NOT EXISTS owner text NOT NULL DEFAULT ''`
	sqlAddFingerprintColumn   = `ALTER TABLE ` + migrationsTable + ` ADD COLUMN IF NOT EXISTS fingerprint text NOT NULL DEFAULT ''`
	sqlAddCompatibilityColumn = `ALTER TABLE ` + migrationsTable + ` ADD COLUMN IF NOT EXISTS compatibility text NOT NULL DEFAULT 'compatible'`
	sqlSelectAppliedHistory   = `SELECT version, name, owner, fingerprint, compatibility FROM ` + migrationsTable + ` ORDER BY version`
	sqlUpdateLegacyRow        = `UPDATE ` + migrationsTable + ` SET owner = $1, fingerprint = $2, compatibility = $3 WHERE version = $4`
	sqlInsertAppliedStep      = `INSERT INTO ` + migrationsTable + ` (version, name, owner, fingerprint, compatibility) VALUES ($1, $2, $3, $4, $5)`
	sqlSelectInvalidIndexes   = `SELECT indexrelid::regclass::text FROM pg_index WHERE NOT indisvalid`
	sqlDropInvalidIndex       = `DROP INDEX CONCURRENTLY IF EXISTS `
)

// migrationsTable is the fixed bookkeeping table the runner owns. It lives
// in the same schema as the stages' tables and records exactly which
// versions have been applied, by which name, owner, fingerprint and
// compatibility. Its own shape is the runner's to grow: the columns the
// Stage 06 history needs are added idempotently, which is bookkeeping, not
// an edited stage migration.
const migrationsTable = "waxprep_migrations"

// advisoryLockKey is the fixed key that serialises migration runs across any
// number of application servers, so two pools starting at once cannot interleave
// their DDL.
const advisoryLockKey = 8030521451759021

// appliedStep is one row of the bookkeeping table.
type appliedStep struct {
	version       int
	name          string
	owner         string
	fingerprint   string
	compatibility string
}

// runMigrations dispatches on the pool's migration mode: verify reads the
// history and proves compatibility without changing anything; auto applies
// pending steps under the advisory lock. Both run under the runner's own
// budgets.
func runMigrations(ctx context.Context, pool *pgxpool.Pool, list []Migration, limits statementLimits, mode MigrationMode) error {
	if !mode.Valid() {
		return faults.New(faults.CategoryConfiguration, codeMigrationInvalidMode, detailMigrationMode)
	}
	if err := validateMigrationList(list); err != nil {
		return err
	}
	if mode == MigrationModeVerify {
		return verifyHistory(ctx, pool, list)
	}
	return applyHistory(ctx, pool, list, limits)
}

// applyHistory applies the pending migrations under the advisory lock. The
// applied history must be exactly a prefix of the supplied list, by
// version, name, owner and fingerprint: a database that disagrees with the
// code is a conflict, never a silent divergence, and an edited applied
// migration is caught by its fingerprint. Legacy rows that predate
// fingerprints are filled in on the first run that recognises them. Each
// pending step is applied in its own transaction and recorded atomically
// with it, except concurrent steps, which run outside transactions by
// necessity and record after their statements succeed.
func applyHistory(ctx context.Context, pool *pgxpool.Pool, list []Migration, limits statementLimits) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeMigrationFailed, detailMigrationApply)
	}
	defer conn.Release()

	if err := configureMigrationBudgets(ctx, conn.Conn(), limits); err != nil {
		return err
	}
	defer restorePoolBudgets(ctx, conn.Conn(), limits.pool)

	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", advisoryLockKey); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeMigrationFailed, detailMigrationApply)
	}
	defer func() {
		_, _ = conn.Exec(ctx, "SELECT pg_advisory_unlock($1)", advisoryLockKey)
	}()

	if err := ensureBookkeeping(ctx, conn.Conn()); err != nil {
		return err
	}

	applied, err := loadApplied(ctx, conn.Conn())
	if err != nil {
		return err
	}
	changed, err := backfillLegacyRows(ctx, conn.Conn(), applied, list)
	if err != nil {
		return err
	}
	if changed {
		applied, err = loadApplied(ctx, conn.Conn())
		if err != nil {
			return err
		}
	}
	if err := checkAppliedPrefix(applied, list); err != nil {
		return err
	}

	for _, m := range list[len(applied):] {
		if m.Concurrent {
			if err := applyOneConcurrent(ctx, conn.Conn(), m, limits.statement); err != nil {
				return err
			}
			continue
		}
		if err := applyOne(ctx, conn.Conn(), m); err != nil {
			return err
		}
	}
	return nil
}

// verifyHistory proves the database is compatible with this application
// without changing anything: every applied step this application knows must
// match its recorded fingerprint exactly (an edited migration is caught
// here too), every applied step it does not know must declare itself
// compatible, and nothing this application requires may be unapplied. It
// takes no lock and creates nothing: an application credential that cannot
// change table design can still run it, which is the production rule.
func verifyHistory(ctx context.Context, pool *pgxpool.Pool, list []Migration) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeMigrationFailed, detailMigrationApply)
	}
	defer conn.Release()

	applied, err := loadApplied(ctx, conn.Conn())
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42P01" {
			return faults.New(faults.CategoryConfiguration, codeMigrationUninitial, detailMigrationUninit)
		}
		return err
	}

	// Every applied step the application knows must match by version,
	// name, owner and fingerprint.
	for i, step := range applied {
		if i >= len(list) {
			break
		}
		m := list[i]
		if step.version != m.Version || step.name != m.Name || step.owner != m.Owner {
			return faults.New(faults.CategoryConfiguration, codeMigrationConflict, detailMigrationApplied)
		}
		if step.fingerprint == "" || step.fingerprint != Fingerprint(m) {
			return faults.New(faults.CategoryConfiguration, codeMigrationEdited, detailMigrationEdited)
		}
	}

	// Steps the application does not know: every one must declare itself
	// compatible, or the application refuses to start. Only a database
	// ahead of the application carries them.
	if len(applied) > len(list) {
		for _, step := range applied[len(list):] {
			if Compatibility(step.compatibility) != CompatibilityCompatible {
				return faults.New(faults.CategoryConfiguration, codeMigrationTooNew, detailMigrationTooNew)
			}
		}
	}

	// Nothing required may be missing: a database behind the application
	// needs the migration release step, not a silent start.
	if len(applied) < len(list) {
		return faults.New(faults.CategoryConfiguration, codeMigrationBehind, detailMigrationBehind)
	}
	return nil
}

// ensureBookkeeping creates the bookkeeping table when it does not exist
// and adds the Stage 06 history columns when they do not exist, both
// idempotently.
func ensureBookkeeping(ctx context.Context, conn *pgx.Conn) error {
	statements := []string{
		sqlCreateMigrationsTable,
		sqlAddOwnerColumn,
		sqlAddFingerprintColumn,
		sqlAddCompatibilityColumn,
	}
	for _, statement := range statements {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return faults.Wrap(err, faults.CategoryDependency, codeMigrationFailed, detailMigrationApply)
		}
	}
	return nil
}

// loadApplied reads the applied history ordered by version.
func loadApplied(ctx context.Context, conn *pgx.Conn) ([]appliedStep, error) {
	rows, err := conn.Query(ctx, sqlSelectAppliedHistory)
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryDependency, codeMigrationFailed, detailMigrationApply)
	}
	defer rows.Close()
	var applied []appliedStep
	for rows.Next() {
		var step appliedStep
		if err := rows.Scan(&step.version, &step.name, &step.owner, &step.fingerprint, &step.compatibility); err != nil {
			return nil, faults.Wrap(err, faults.CategoryDependency, codeMigrationFailed, detailMigrationApply)
		}
		applied = append(applied, step)
	}
	if err := rows.Err(); err != nil {
		return nil, faults.Wrap(err, faults.CategoryDependency, codeMigrationFailed, detailMigrationApply)
	}
	return applied, nil
}

// backfillLegacyRows fills the Stage 06 history columns for rows applied by
// the Stage 05 runner, which recorded only version and name: the first run
// that recognises a legacy row records its owner, fingerprint and
// compatibility from the supplied list. A legacy row the list cannot
// recognise is a conflict, the same as any other disagreement.
func backfillLegacyRows(ctx context.Context, conn *pgx.Conn, applied []appliedStep, list []Migration) (bool, error) {
	legacy := false
	for _, step := range applied {
		if step.fingerprint == "" {
			legacy = true
			break
		}
	}
	if !legacy {
		return false, nil
	}
	for i, step := range applied {
		if step.fingerprint != "" {
			continue
		}
		if i >= len(list) {
			return true, faults.New(faults.CategoryConfiguration, codeMigrationConflict, detailMigrationApplied)
		}
		m := list[i]
		if step.version != m.Version || step.name != m.Name {
			return true, faults.New(faults.CategoryConfiguration, codeMigrationConflict, detailMigrationApplied)
		}
		if _, err := conn.Exec(ctx, sqlUpdateLegacyRow,
			m.Owner, Fingerprint(m), string(m.Compatibility), m.Version); err != nil {
			return true, faults.Wrap(err, faults.CategoryDependency, codeMigrationFailed, detailMigrationApply)
		}
	}
	return true, nil
}

// checkAppliedPrefix proves the applied steps are exactly a prefix of the
// supplied list, by version, name, owner and fingerprint. An applied
// version missing from the list, a renamed step, a renumbered history, an
// edited statement or a database ahead of the code are all conflicts.
func checkAppliedPrefix(applied []appliedStep, list []Migration) error {
	if len(applied) > len(list) {
		return faults.New(faults.CategoryConfiguration, codeMigrationConflict, detailMigrationApplied)
	}
	for i, step := range applied {
		m := list[i]
		if step.version != m.Version || step.name != m.Name || step.owner != m.Owner {
			return faults.New(faults.CategoryConfiguration, codeMigrationConflict, detailMigrationApplied)
		}
		if step.fingerprint == "" || step.fingerprint != Fingerprint(m) {
			return faults.New(faults.CategoryConfiguration, codeMigrationEdited, detailMigrationEdited)
		}
	}
	return nil
}

// applyOne runs one migration and records it in the same transaction, so a
// half-applied step never enters the history. A migration that declares its
// own timeout carries it for this transaction alone.
func applyOne(ctx context.Context, conn *pgx.Conn, m Migration) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeMigrationApply, detailMigrationApply)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()
	if m.Timeout > 0 {
		if _, err := tx.Exec(ctx, "SELECT set_config('statement_timeout', $1, true)", statementMillis(m.Timeout)); err != nil {
			return faults.Wrap(err, faults.CategoryDependency, codeMigrationApply, detailMigrationApply)
		}
	}
	if _, err := tx.Exec(ctx, m.SQL); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeMigrationApply, detailMigrationApply)
	}
	if _, err := tx.Exec(ctx, sqlInsertAppliedStep,
		m.Version, m.Name, m.Owner, Fingerprint(m), string(m.Compatibility)); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeMigrationApply, detailMigrationApply)
	}
	if err := tx.Commit(ctx); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeMigrationApply, detailMigrationApply)
	}
	committed = true
	return nil
}

// applyOneConcurrent runs one migration's statements outside any
// transaction — the only way CREATE INDEX CONCURRENTLY can run — and
// records the step after its statements succeed. Before the statements
// run, indexes left invalid by an interrupted concurrent build are dropped
// when this migration names them, so the rebuild this migration carries is
// what heals them; that is the half-built-index detection the concurrent
// mode exists for.
func applyOneConcurrent(ctx context.Context, conn *pgx.Conn, m Migration, runnerBudget time.Duration) error {
	if err := dropInvalidIndexes(ctx, conn, m); err != nil {
		return err
	}
	if m.Timeout > 0 {
		if _, err := conn.Exec(ctx, "SELECT set_config('statement_timeout', $1, false)", statementMillis(m.Timeout)); err != nil {
			return faults.Wrap(err, faults.CategoryDependency, codeMigrationApply, detailMigrationApply)
		}
		defer func() {
			_, _ = conn.Exec(ctx, "SELECT set_config('statement_timeout', $1, false)", statementMillis(runnerBudget))
		}()
	}
	for _, statement := range splitStatements(m.SQL) {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return faults.Wrap(err, faults.CategoryDependency, codeMigrationApply, detailMigrationApply)
		}
	}
	if _, err := conn.Exec(ctx, sqlInsertAppliedStep,
		m.Version, m.Name, m.Owner, Fingerprint(m), string(m.Compatibility)); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeMigrationApply, detailMigrationApply)
	}
	return nil
}

// dropInvalidIndexes finds indexes the database reports as invalid — the
// signature of an interrupted CREATE INDEX CONCURRENTLY — and drops the
// ones this migration itself names, so the migration's own statements
// rebuild them. Invalid indexes the migration does not name are left
// alone: they are not this step's debris.
func dropInvalidIndexes(ctx context.Context, conn *pgx.Conn, m Migration) error {
	rows, err := conn.Query(ctx, sqlSelectInvalidIndexes)
	if err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeMigrationApply, detailMigrationApply)
	}
	defer rows.Close()
	var invalid []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return faults.Wrap(err, faults.CategoryDependency, codeMigrationApply, detailMigrationApply)
		}
		invalid = append(invalid, name)
	}
	if err := rows.Err(); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeMigrationApply, detailMigrationApply)
	}
	for _, name := range invalid {
		if !strings.Contains(m.SQL, identifierOf(name)) {
			continue
		}
		if _, err := conn.Exec(ctx, sqlDropInvalidIndex+name); err != nil {
			return faults.Wrap(err, faults.CategoryDependency, codeMigrationApply, detailMigrationApply)
		}
	}
	return nil
}

// identifierOf strips the schema qualification a regclass rendering adds,
// so the containment check against the migration's SQL compares the name
// the SQL actually spells.
func identifierOf(qualified string) string {
	if at := strings.LastIndex(qualified, "."); at >= 0 {
		return qualified[at+1:]
	}
	return qualified
}

// splitStatements divides one migration's SQL into individual statements on
// semicolons that sit outside string literals and comments, because a
// concurrent step's statements must run one Exec at a time: a
// multi-statement message would wrap them in one implicit transaction,
// which is exactly what CREATE INDEX CONCURRENTLY cannot run inside.
func splitStatements(sql string) []string {
	var statements []string
	var current strings.Builder
	inSingle := false
	inLineComment := false
	inBlockComment := false
	for i := 0; i < len(sql); i++ {
		c := sql[i]
		switch {
		case inLineComment:
			current.WriteByte(c)
			if c == '\n' {
				inLineComment = false
			}
		case inBlockComment:
			current.WriteByte(c)
			if c == '*' && i+1 < len(sql) && sql[i+1] == '/' {
				current.WriteByte('/')
				i++
				inBlockComment = false
			}
		case inSingle:
			current.WriteByte(c)
			if c == '\'' {
				if i+1 < len(sql) && sql[i+1] == '\'' {
					current.WriteByte('\'')
					i++
					continue
				}
				inSingle = false
			}
		default:
			if c == '\'' {
				current.WriteByte(c)
				inSingle = true
				continue
			}
			if c == '-' && i+1 < len(sql) && sql[i+1] == '-' {
				current.WriteByte('-')
				current.WriteByte('-')
				i++
				inLineComment = true
				continue
			}
			if c == '/' && i+1 < len(sql) && sql[i+1] == '*' {
				current.WriteByte('/')
				current.WriteByte('*')
				i++
				inBlockComment = true
				continue
			}
			if c == ';' {
				if trimmed := strings.TrimSpace(current.String()); trimmed != "" {
					statements = append(statements, trimmed)
				}
				current.Reset()
				continue
			}
			current.WriteByte(c)
		}
	}
	if trimmed := strings.TrimSpace(current.String()); trimmed != "" {
		statements = append(statements, trimmed)
	}
	return statements
}

// configureMigrationBudgets installs the runner's own statement and lock
// budgets on its connection for the duration of the run.
func configureMigrationBudgets(ctx context.Context, conn *pgx.Conn, limits statementLimits) error {
	_, err := conn.Exec(ctx,
		"SELECT set_config('statement_timeout', $1, false), set_config('lock_timeout', $2, false)",
		statementMillis(limits.statement), statementMillis(limits.lock))
	if err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeMigrationFailed, detailMigrationApply)
	}
	return nil
}

// restorePoolBudgets puts the pool's own budgets back on the migration
// connection before it returns to the pool, so no later query inherits the
// DDL budgets.
func restorePoolBudgets(ctx context.Context, conn *pgx.Conn, restore migrationRestore) {
	_, _ = conn.Exec(ctx,
		"SELECT set_config('statement_timeout', $1, false), set_config('lock_timeout', $2, false), set_config('idle_in_transaction_session_timeout', $3, false)",
		statementMillis(restore.statement), statementMillis(restore.lock), statementMillis(restore.idleTx))
}
