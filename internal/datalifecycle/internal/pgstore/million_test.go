// The one-million-row sweep-claim measurement behind its own build tag:
// the research's at-scale evidence item, run locally and on the nightly
// host by name —
//
//\tgo test -tags scale1m ./internal/datalifecycle/internal/pgstore -run TestMillionRowSweepClaimMeasurement
//
// — because a one-million-row seed does not belong in the default suite's
// minute budget. The measurement proves the due-claim's partial,
// order-first index answers the claim at one million rows without the
// sequential scan and external-merge sort the Stage 06 one-million-row
// measurement caught before its order-first index existed, and records
// the timed claim for the evidence record.

//go:build scale1m

package pgstore

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// millionRowCount is the measurement's row count: one million lifecycle
// records, the size the research's evidence plan set.
const millionRowCount = 1_000_000

// TestMillionRowSweepClaimMeasurement seeds one million lifecycle records
// and measures the sweeper's claim: the query plan must answer through the
// order-first partial index — never a sequential scan with a sort — and
// the timed claim, both the raw statement and the store's own claim under
// a stamped transaction, is printed for the evidence record.
func TestMillionRowSweepClaimMeasurement(t *testing.T) {
	dsn := createTestDatabase(t)
	pool, err := persistence.New(testSettings(), testScope(t, dsn), testLogger(t), testMigrations())
	if err != nil {
		t.Fatalf("new pool: %v", err)
	}
	if err := pool.Start(context.Background()); err != nil {
		t.Fatalf("start pool: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := pool.Stop(ctx); err != nil {
			t.Errorf("stop pool: %v", err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	seeder, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect seeder: %v", err)
	}
	defer seeder.Close(context.Background())
	seedStamp(ctx, t, seeder)
	base := time.Now().UTC().Add(-10 * 365 * 24 * time.Hour)
	rows := make([][]any, millionRowCount)
	for i := 0; i < millionRowCount; i++ {
		state := "active"
		if i%4 == 3 {
			state = "dormant"
		}
		rows[i] = []any{
			uuidBytes(), tenantBytes(), uuidBytes(), state,
			base.Add(time.Duration(i) * time.Second), "operator", "scale-million", "",
		}
	}
	seedStart := time.Now()
	insertChunked(ctx, t, seeder, "lifecycle_records",
		[]string{"id", "tenant_id", "object_id", "state", "entered_at", "trigger_kind", "trigger_ref", "trigger_rule"},
		rows)
	t.Logf("seed: %d rows in %s", millionRowCount, time.Since(seedStart).Round(time.Millisecond))

	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	sec := serviceContext(t)

	// The plan at one million rows: the partial order-first index owns the
	// answer, and a sequential scan with an external-merge sort — the
	// collapse the Stage 06 measurement caught — fails the measurement.
	claimSQL := `SELECT id, tenant_id, object_id, state, entered_at, trigger_kind, trigger_ref,
       trigger_rule, policy_id, policy_version
    FROM lifecycle_records
    WHERE tenant_id = $1 AND state IN ('active','dormant')
    ORDER BY entered_at ASC
    LIMIT $2
    FOR UPDATE SKIP LOCKED`
	plan := explainStamped(t, pool, sec, claimSQL, uuidArg(identity.PlatformTenantID), 8)
	planUses(t, "million-row claim", plan, "lifecycle_records_due")
	if contains(plan, "Sort") || contains(plan, "Seq Scan") {
		t.Fatalf("the million-row claim must not sort or scan, got:\n%s", plan)
	}

	// The timed claim: five parameterised production-shaped statements via
	// EXPLAIN ANALYZE, then the store's own claim under a stamped
	// transaction.
	for run := 1; run <= 5; run++ {
		start := time.Now()
		timed := explainAnalyzeStamped(t, pool, sec, claimSQL, uuidArg(identity.PlatformTenantID), 8)
		t.Logf("claim run %d: %s (statement time %s)", run, timed, time.Since(start).Round(time.Millisecond))
	}
	serviceCtx := identity.WithContext(ctx, sec)
	err = pool.WithRunnerTx(serviceCtx, func(ctx context.Context, r persistence.Runner) error {
		start := time.Now()
		due, err := store.ClaimDueTransitions(ctx, r, identity.PlatformTenantID, 8)
		if err != nil {
			return err
		}
		t.Logf("store claim: %d records in %s", len(due), time.Since(start).Round(time.Millisecond))
		return nil
	})
	if err != nil {
		t.Fatalf("the store's claim at one million rows: %v", err)
	}
}

// explainAnalyzeStamped returns one statement's executed plan with its
// timing line, under the stamped transaction the engine's own statements
// run in.
func explainAnalyzeStamped(t *testing.T, pool *persistence.Pool, sec identity.SecurityContext, sql string, args ...any) string {
	t.Helper()
	ctx := identity.WithContext(context.Background(), sec)
	var plan []string
	err := pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, "EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF) "+sql, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				return err
			}
			plan = append(plan, line)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatalf("explain analyze: %v", err)
	}
	joined := ""
	for i, line := range plan {
		if i > 0 {
			joined += "\n"
		}
		joined += line
	}
	return joined
}
