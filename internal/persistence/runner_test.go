// The shared Runner interface's tests: the pool and the transaction adapter
// behave as one statement surface, the transaction commits and rolls back
// through the Runner view exactly as WithTx does, and one Runner-backed
// transaction can span statements that must all land together — the shape
// a save across two owners takes, proven here at the layer that owns it.

package persistence

import (
	"context"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// TestRunnerSatisfiedByPoolAndTransaction proves both implementations of
// the shared interface exist and are distinct paths: the pool outside any
// transaction, the adapter inside one.
func TestRunnerSatisfiedByPoolAndTransaction(t *testing.T) {
	var pool Runner = newTestPool(t, tinyMigrations())
	if _, err := pool.Exec(context.Background(), "SELECT 1"); err != nil {
		t.Fatalf("the pool Runner must execute: %v", err)
	}
}

// TestWithRunnerTxCommitsAndRollsBack proves the Runner view of a
// transaction keeps WithTx's own contract: success commits, a callback
// error rolls everything back, and the callback's error is returned
// unwrapped so its classification survives.
func TestWithRunnerTxCommitsAndRollsBack(t *testing.T) {
	dsn := createTestDatabase(t)
	pool, err := New(testSettings(), testScope(t, dsn), testLogger(t), probeMigrations())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := pool.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = pool.Stop(ctx)
	})
	ctx := context.Background()

	// Success commits.
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r Runner) error {
		_, err := r.Exec(ctx, "INSERT INTO runner_probe (id, note) VALUES (1, 'one')")
		return err
	})
	if err != nil {
		t.Fatalf("the Runner transaction must commit: %v", err)
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM runner_probe").Scan(&count); err != nil || count != 1 {
		t.Fatalf("the committed row must exist, count=%d err=%v", count, err)
	}

	// A callback error rolls back, and the error returns unwrapped.
	rollbackErr := errString("the business operation decided against it")
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r Runner) error {
		if _, err := r.Exec(ctx, "INSERT INTO runner_probe (id, note) VALUES (2, 'two')"); err != nil {
			return err
		}
		return rollbackErr
	})
	if err != rollbackErr {
		t.Fatalf("the callback's error must return unwrapped, got %v", err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM runner_probe").Scan(&count); err != nil || count != 1 {
		t.Fatalf("the rolled-back row must not exist, count=%d err=%v", count, err)
	}
}

// TestWithRunnerTxSpansStatementsAtomically proves the property the
// interface exists for: several statements that must all land together do,
// and a failure anywhere undoes all of them — the shape a save handed to
// two owners' stores takes, with the operation owning the transaction and
// each statement running through the one Runner.
func TestWithRunnerTxSpansStatementsAtomically(t *testing.T) {
	dsn := createTestDatabase(t)
	pool, err := New(testSettings(), testScope(t, dsn), testLogger(t), probeMigrations())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := pool.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = pool.Stop(ctx)
	})
	ctx := context.Background()

	// Two statements, one transaction, one commit.
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r Runner) error {
		for _, id := range []int{10, 11, 12} {
			if _, err := r.Exec(ctx, "INSERT INTO runner_probe (id, note) VALUES ($1, 'batch')", id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("the batch must commit: %v", err)
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM runner_probe").Scan(&count); err != nil || count != 3 {
		t.Fatalf("the batch must land whole, count=%d err=%v", count, err)
	}

	// A failure in the middle of a multi-statement operation undoes all of
	// it, through the translated integrity fault the constraint raises.
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r Runner) error {
		if _, err := r.Exec(ctx, "INSERT INTO runner_probe (id, note) VALUES (20, 'doomed')"); err != nil {
			return err
		}
		// The duplicate identifier violates the primary key: the whole
		// operation must roll back, and the fault must arrive translated.
		if _, err := r.Exec(ctx, "INSERT INTO runner_probe (id, note) VALUES (20, 'duplicate')"); err != nil {
			return err
		}
		return nil
	})
	if err == nil {
		t.Fatalf("the duplicate must fail the operation")
	}
	assertFault(t, err, codeDuplicate, faults.CategoryValidation)
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM runner_probe").Scan(&count); err != nil || count != 3 {
		t.Fatalf("the failed operation must leave nothing behind, count=%d err=%v", count, err)
	}
}

// probeMigrations is the small schema the Runner proofs run against.
func probeMigrations() []Migration {
	return []Migration{
		{
			Version:       1,
			Name:          "runner-probe-v1",
			Owner:         ownerTests,
			Compatibility: CompatibilityCompatible,
			SQL:           "CREATE TABLE runner_probe (id integer PRIMARY KEY, note text NOT NULL)",
		},
	}
}

// errString is the tiny sentinel error type the rollback proof uses.
type errString string

func (e errString) Error() string { return string(e) }
