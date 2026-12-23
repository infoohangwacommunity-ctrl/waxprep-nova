package persistence

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Migration fault codes, fixed technical identifiers.
const (
	codeMigrationFailed   = "PERSIST-MIGRATION-FAILED"
	codeMigrationConflict = "PERSIST-MIGRATION-CONFLICT"
	codeMigrationApply    = "PERSIST-MIGRATION-APPLY-FAILED"
	codeMigrationSql      = "PERSIST-MIGRATION-INVALID"
)

// Fault details for the migration runner, fixed technical strings that never
// carry values.
const (
	detailMigrationOrder   = "migration versions must ascend strictly from 1 with no duplicates"
	detailMigrationSql     = "a migration must carry a positive version, a name and at least one statement"
	detailMigrationApplied = "the applied history disagrees with the supplied list; renumbering applied history is never allowed"
	detailMigrationApply   = "a migration statement failed; its transaction was rolled back"
)

// migrationsTable is the fixed bookkeeping table the runner owns. It lives in
// the same schema as the stages' tables and records exactly which versions
// have been applied, by which name.
const migrationsTable = "waxprep_migrations"

// advisoryLockKey is the fixed key that serialises migration runs across any
// number of application servers, so two pools starting at once cannot interleave
// their DDL.
const advisoryLockKey = 8030521451759021

// Migration is one numbered DDL step owned by the stage that declared its
// tables. Versions are global across the application and strictly ascending
// from 1, so history never renames or reorders.
type Migration struct {
	// Version is the global step number, unique across all stages.
	Version int
	// Name is the fixed technical identifier of the step.
	Name string
	// SQL is the step's DDL, applied as one transaction.
	SQL string
}

// validateMigrationList proves the list is a well-formed history: strictly
// ascending from version 1, no duplicates, and every step carries SQL.
func validateMigrationList(list []Migration) error {
	if len(list) == 0 {
		return nil
	}
	if list[0].Version != 1 {
		return faults.New(faults.CategoryConfiguration, codeMigrationConflict, detailMigrationOrder)
	}
	for i, m := range list {
		if m.Version != i+1 {
			return faults.New(faults.CategoryConfiguration, codeMigrationConflict, detailMigrationOrder)
		}
		if m.Name == "" || m.SQL == "" {
			return faults.New(faults.CategoryConfiguration, codeMigrationSql, detailMigrationSql)
		}
	}
	return nil
}

// appliedStep is one row of the bookkeeping table.
type appliedStep struct {
	version int
	name    string
}

// runMigrations applies the pending migrations under the advisory lock. The
// applied history must be a prefix of the supplied list, by version and name:
// a database that disagrees with the code is a conflict, never a silent
// divergence. Each pending step is applied in its own transaction and
// recorded atomically with it.
//
// The runner carries its own budgets: schema work deserves a statement
// budget far above the pool's query default, so the acquired connection is
// re-configured for the migration limits before the lock is taken and
// restored to the pool's own limits when the run ends, whichever way it
// ends. A migration that outgrows its own budget fails the run honestly
// instead of hanging under an unbounded statement.
func runMigrations(ctx context.Context, pool *pgxpool.Pool, list []Migration, limits statementLimits) error {
	if err := validateMigrationList(list); err != nil {
		return err
	}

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

	if _, err := conn.Exec(ctx, fmt.Sprintf(
		"CREATE TABLE IF NOT EXISTS %s (version integer PRIMARY KEY, name text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())",
		migrationsTable,
	)); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeMigrationFailed, detailMigrationApply)
	}

	applied, err := loadApplied(ctx, conn.Conn())
	if err != nil {
		return err
	}
	if err := checkHistory(applied, list); err != nil {
		return err
	}

	for _, m := range list[len(applied):] {
		if err := applyOne(ctx, conn.Conn(), m); err != nil {
			return err
		}
	}
	return nil
}

// loadApplied reads the applied history ordered by version.
func loadApplied(ctx context.Context, conn *pgx.Conn) ([]appliedStep, error) {
	rows, err := conn.Query(ctx, "SELECT version, name FROM "+migrationsTable+" ORDER BY version")
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryDependency, codeMigrationFailed, detailMigrationApply)
	}
	defer rows.Close()
	var applied []appliedStep
	for rows.Next() {
		var step appliedStep
		if err := rows.Scan(&step.version, &step.name); err != nil {
			return nil, faults.Wrap(err, faults.CategoryDependency, codeMigrationFailed, detailMigrationApply)
		}
		applied = append(applied, step)
	}
	if err := rows.Err(); err != nil {
		return nil, faults.Wrap(err, faults.CategoryDependency, codeMigrationFailed, detailMigrationApply)
	}
	return applied, nil
}

// checkHistory proves the applied steps are exactly a prefix of the supplied
// list, by version and name. An applied version missing from the list, a
// renamed step or a gap in the applied history is a conflict.
func checkHistory(applied []appliedStep, list []Migration) error {
	if len(applied) > len(list) {
		return faults.New(faults.CategoryConfiguration, codeMigrationConflict, detailMigrationApplied)
	}
	for i, step := range applied {
		m := list[i]
		if step.version != m.Version || step.name != m.Name {
			return faults.New(faults.CategoryConfiguration, codeMigrationConflict, detailMigrationApplied)
		}
	}
	return nil
}

// applyOne runs one migration and records it in the same transaction, so a
// half-applied step never enters the history.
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
	if _, err := tx.Exec(ctx, m.SQL); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeMigrationApply, detailMigrationApply)
	}
	if _, err := tx.Exec(ctx,
		"INSERT INTO "+migrationsTable+" (version, name) VALUES ($1, $2)", m.Version, m.Name); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeMigrationApply, detailMigrationApply)
	}
	if err := tx.Commit(ctx); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeMigrationApply, detailMigrationApply)
	}
	committed = true
	return nil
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
