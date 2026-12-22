// The pool's public surface tests prove the paths the migration and
// transaction suites do not reach: the component name, the multi-row query
// path, the reachability probe, and the refuse-everything answers of a pool
// that stopped — a stopped pool never guesses, every entry point returns
// the stopped fault.

package persistence

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestPoolNameIsStable proves the component name the runtime tracks.
func TestPoolNameIsStable(t *testing.T) {
	if name := (&Pool{}).Name(); name != poolName {
		t.Fatalf("component name = %q, want %q", name, poolName)
	}
}

// TestPoolQueryIteratesRows proves the multi-row path: every inserted row
// comes back exactly once, in order, and the rows cursor closes cleanly.
func TestPoolQueryIteratesRows(t *testing.T) {
	pool := newTestPool(t, tinyMigrations())
	ctx := context.Background()
	for id := 1; id <= 2; id++ {
		if _, err := pool.Exec(ctx, "INSERT INTO alpha_step (id) VALUES ($1)", id); err != nil {
			t.Fatalf("insert %d: %v", id, err)
		}
	}
	rows, err := pool.Query(ctx, "SELECT id FROM alpha_step ORDER BY id")
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		seen++
		if id != seen {
			t.Fatalf("rows must ascend in insertion order: got %d at position %d", id, seen)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	if seen != 2 {
		t.Fatalf("both rows must be iterated, got %d", seen)
	}
}

// TestPoolPingProvesReachability proves the probe a health check can call
// on its own budget.
func TestPoolPingProvesReachability(t *testing.T) {
	pool := newTestPool(t, tinyMigrations())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
}

// TestPoolRefusesWorkAfterStop proves every entry point answers the stopped
// fault once the pool has stopped — the single-row path through its error
// row, the multi-row path, the probe and the transaction wrapper — so a
// late caller learns the pool is gone instead of panicking on nothing.
func TestPoolRefusesWorkAfterStop(t *testing.T) {
	pool := newTestPool(t, tinyMigrations())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := pool.Stop(ctx); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if err := pool.Ping(ctx); !hasCode(t, err, codeStopped) {
		t.Fatalf("ping after stop must carry %s, got %v", codeStopped, err)
	}
	if _, err := pool.Query(ctx, "SELECT 1"); !hasCode(t, err, codeStopped) {
		t.Fatalf("query after stop must carry %s, got %v", codeStopped, err)
	}
	var probe int
	if err := pool.QueryRow(ctx, "SELECT 1").Scan(&probe); !hasCode(t, err, codeStopped) {
		t.Fatalf("query row after stop must carry %s, got %v", codeStopped, err)
	}
	if err := pool.WithTx(ctx, func(context.Context, pgx.Tx) error {
		t.Fatal("a stopped pool must never begin a transaction")
		return nil
	}); !hasCode(t, err, codeStopped) {
		t.Fatalf("transaction after stop must carry %s, got %v", codeStopped, err)
	}
}
