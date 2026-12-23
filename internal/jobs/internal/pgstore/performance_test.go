// The Stage 06 jobs performance proofs: this store's frequent statements —
// job claiming, lapsed-lease recovery, finished-record cleanup and queue
// depth — are exercised at one hundred thousand rows and their query plans
// are asserted against the indexes the schema declares, so an index
// regression fails the build instead of quietly degrading into sequential
// scans. The scheduler store's own proof covers the due-schedule lookup,
// recorded-occurrence recovery and finished-occurrence cleanup, so every
// frequent statement the design named has its plan asserted. The rows are
// seeded with the driver's bulk copy path, the same shape production
// seeding would take.

package pgstore

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// performanceRowCount is the at-scale row count the proof seeds: one
// hundred thousand rows, not ten, because index regressions and plan
// collapses only show at the size the design set.
const performanceRowCount = 100_000

// performanceQueue is the queue the seeded hundred thousand rows land in.
const performanceQueue = jobmodel.Queue("scale")

// seedScaleRows bulk-copies the at-scale pending rows into the job table:
// due immediately, spread across priorities, with sequence-unique
// idempotency keys.
func seedScaleRows(ctx context.Context, t *testing.T, conn *pgx.Conn, count int) {
	t.Helper()
	ids := make([][]byte, count)
	kinds := make([]string, count)
	payloadVersions := make([]int, count)
	payloads := make([][]byte, count)
	queues := make([]string, count)
	priorities := make([]int, count)
	states := make([]string, count)
	runAts := make([]time.Time, count)
	deadlines := make([]time.Time, count)
	maxAttempts := make([]int, count)
	attempts := make([]int, count)
	snoozes := make([]int, count)
	refunds := make([]int, count)
	fences := make([]int64, count)
	leaseOwners := make([]string, count)
	leaseExpiries := make([]time.Time, count)
	idempotencyKeys := make([]string, count)
	concurrencyKeys := make([]string, count)
	effectSafety := make([]string, count)
	effectStarted := make([]bool, count)
	cancelRequested := make([]bool, count)
	faultCodes := make([]string, count)
	traceParents := make([]string, count)
	createdAts := make([]time.Time, count)
	updatedAts := make([]time.Time, count)
	nowTime := time.Now()
	for i := 0; i < count; i++ {
		id, err := newV7()
		if err != nil {
			t.Fatalf("mint identifier %d: %v", i, err)
		}
		ids[i] = id
		kinds[i] = "scale-probe"
		payloadVersions[i] = 1
		payloads[i] = []byte{byte(i % 251)}
		queues[i] = string(performanceQueue)
		priorities[i] = i % 5
		states[i] = string(jobmodel.StatePending)
		runAts[i] = nowTime.Add(-time.Minute)
		deadlines[i] = nowTime.Add(time.Hour)
		maxAttempts[i] = 3
		fences[i] = 0
		leaseOwners[i] = ""
		leaseExpiries[i] = time.Unix(0, 0)
		idempotencyKeys[i] = "scale-" + idString(id)
		concurrencyKeys[i] = ""
		effectSafety[i] = string(jobmodel.EffectRepeatable)
		createdAts[i] = nowTime
		updatedAts[i] = nowTime
	}
	_, err := conn.CopyFrom(ctx, pgx.Identifier{"job_records"}, copyColumns, &sliceRows{
		ids: ids, kinds: kinds, payloadVersions: payloadVersions, payloads: payloads,
		queues: queues, priorities: priorities, states: states, runAts: runAts,
		deadlines: deadlines, maxAttempts: maxAttempts, attempts: attempts, snoozes: snoozes,
		refunds: refunds, fences: fences, leaseOwners: leaseOwners, leaseExpiries: leaseExpiries,
		idempotencyKeys: idempotencyKeys, concurrencyKeys: concurrencyKeys,
		effectSafety: effectSafety, effectStarted: effectStarted,
		cancelRequested: cancelRequested, faultCodes: faultCodes, traceParents: traceParents,
		createdAts: createdAts, updatedAts: updatedAts,
	})
	if err != nil {
		t.Fatalf("seed %d rows: %v", count, err)
	}
}

// copyColumns is the job table's column list in copy order.
var copyColumns = []string{"id", "kind", "payload_version", "payload", "queue", "priority",
	"state", "run_at", "deadline", "max_attempts", "attempts", "snoozes",
	"refunds", "fence", "lease_owner", "lease_expires_at", "idempotency_key",
	"concurrency_key", "effect_safety", "effect_started", "cancel_requested",
	"fault_code", "trace_parent", "created_at", "updated_at"}

// sliceRows is the column-major copy source the seeder builds: Next walks
// the row index and renders each row from the columns.
type sliceRows struct {
	ids             [][]byte
	kinds           []string
	payloadVersions []int
	payloads        [][]byte
	queues          []string
	priorities      []int
	states          []string
	runAts          []time.Time
	deadlines       []time.Time
	maxAttempts     []int
	attempts        []int
	snoozes         []int
	refunds         []int
	fences          []int64
	leaseOwners     []string
	leaseExpiries   []time.Time
	idempotencyKeys []string
	concurrencyKeys []string
	effectSafety    []string
	effectStarted   []bool
	cancelRequested []bool
	faultCodes      []string
	traceParents    []string
	createdAts      []time.Time
	updatedAts      []time.Time
	next            int
}

// Next advances to the next row, reporting whether one exists.
func (r *sliceRows) Next() bool {
	r.next++
	return r.next <= len(r.ids)
}

// Err reports the source's own failure, which never happens for in-memory
// columns.
func (r *sliceRows) Err() error { return nil }

// Values renders the current row.
func (r *sliceRows) Values() ([]any, error) {
	i := r.next - 1
	return []any{
		r.ids[i], r.kinds[i], r.payloadVersions[i], r.payloads[i], r.queues[i],
		r.priorities[i], r.states[i], r.runAts[i], r.deadlines[i], r.maxAttempts[i],
		r.attempts[i], r.snoozes[i], r.refunds[i], r.fences[i], r.leaseOwners[i],
		r.leaseExpiries[i], r.idempotencyKeys[i], r.concurrencyKeys[i], r.effectSafety[i],
		r.effectStarted[i], r.cancelRequested[i], r.faultCodes[i], r.traceParents[i],
		r.createdAts[i], r.updatedAts[i],
	}, nil
}

// toAnySlice widens one typed slice into the driver's any slice.
func toAnySlice[T any](values []T) []any {
	widened := make([]any, len(values))
	for i, value := range values {
		widened[i] = value
	}
	return widened
}

// explain returns one statement's query plan as text.
func explain(t *testing.T, pool queryExecutor, sql string, args ...any) string {
	t.Helper()
	rows, err := pool.Query(context.Background(), "EXPLAIN (COSTS OFF) "+sql, args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("scan plan line: %v", err)
		}
		plan = append(plan, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("plan rows: %v", err)
	}
	return joinLines(plan)
}

// queryExecutor is the read surface the plan probes need.
type queryExecutor interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// joinLines renders the plan lines as one block.
func joinLines(lines []string) string {
	joined := ""
	for i, line := range lines {
		if i > 0 {
			joined += "\n"
		}
		joined += line
	}
	return joined
}

// TestFrequentStatementsUseTheirIndexesAtScale proves the claim, reaper,
// prune and depth statements answer at one hundred thousand rows through
// the indexes the schema declares: the claim's inner select through
// job_records_claim, the lapsed-lease candidates through
// job_records_reaper, finished-record cleanup through job_records_prune,
// and queue depth through the claim index's prefix.
func TestFrequentStatementsUseTheirIndexesAtScale(t *testing.T) {
	dsn := poolDSN(t)
	pool := scalePool(t, dsn)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	seeder, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect seeder: %v", err)
	}
	defer seeder.Close(context.Background())
	seedScaleRows(ctx, t, seeder, performanceRowCount)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	// The claim statement's candidate select, the exact WHERE of sqlClaim's
	// inner query, through the order-first claim index the Stage 06
	// performance step added: the queue set is a filter, the index owns the
	// order.
	claimPlan := explain(t, pool, `SELECT id FROM job_records
WHERE state = 'pending' AND run_at <= now()
  AND queue = ANY($1::text[])
ORDER BY priority DESC, run_at ASC
FOR UPDATE SKIP LOCKED
LIMIT 1`, []string{string(performanceQueue)})
	// Either claim index is an indexed plan at this scale — the planner
	// picks the queue-prefix index while the table is small and the
	// order-first index as it grows; the regression this guards against is
	// the sequential scan and external-merge sort the one-million-row
	// measurement found before the order-first index existed.
	assertPlanIndexed(t, "claim", claimPlan, "job_records_claim_order", "job_records_claim")

	// The reaper's candidate select, the exact WHERE of both recovery
	// statements' CTE.
	reaperPlan := explain(t, pool, `SELECT id FROM job_records
WHERE state = 'running' AND lease_expires_at < now()
ORDER BY lease_expires_at, id
LIMIT 10`)
	assertPlanUses(t, "reaper", reaperPlan, "job_records_reaper")

	// Finished-record cleanup through the prune index.
	prunePlan := explain(t, pool, `SELECT id FROM job_records
WHERE state IN ('succeeded', 'failed', 'cancelled', 'expired')
  AND updated_at < now() - interval '1 hour'
LIMIT 100`)
	assertPlanUses(t, "prune", prunePlan, "job_records_prune")

	// Queue depth over the claim index's queue prefix.
	depthPlan := explain(t, pool, `SELECT queue, count(*) FROM job_records
WHERE state = 'pending' AND queue = ANY($1::text[])
GROUP BY queue`, []string{string(performanceQueue)})
	assertPlanUses(t, "depth", depthPlan, "job_records_claim")

	// The functional proof: claims at scale answer and return distinct due
	// jobs, and the engine-visible operations stay correct at this size.
	claimedIDs := make(map[jobmodel.JobID]bool, 8)
	for i := 0; i < 8; i++ {
		claimed, ok, err := store.Claim(ctx, jobmodel.ClaimRequest{
			Worker:        jobmodel.WorkerID("scale-worker"),
			Queues:        []jobmodel.Queue{performanceQueue},
			LeaseDuration: time.Minute,
		})
		if err != nil || !ok {
			t.Fatalf("claim %d at scale: ok=%v err=%v", i, ok, err)
		}
		if claimedIDs[claimed.ID] {
			t.Fatalf("claim %d returned an already-claimed job", i)
		}
		claimedIDs[claimed.ID] = true
	}

	// Recovery at scale: the reaper's statements run over the seeded table
	// and report nothing to recover, because no lease has lapsed.
	repeated, uncertain, err := store.RecoverLapsed(ctx, jobmodel.RecoverRequest{Now: time.Now(), Limit: 100})
	if err != nil {
		t.Fatalf("recover at scale: %v", err)
	}
	if repeated != 0 || uncertain != 0 {
		t.Fatalf("recovery at scale must find nothing lapsed, got repeated=%d uncertain=%d", repeated, uncertain)
	}
}

// poolDSN provisions the seeder's own direct connection to the same
// database the pool owns.
func poolDSN(t *testing.T) string {
	t.Helper()
	return createTestDatabase(t)
}

// scalePool builds the pool over the seeder's database so both talk to one
// schema.
func scalePool(t *testing.T, dsn string) *persistence.Pool {
	t.Helper()
	pool, err := persistence.New(testSettings(), testScope(t, dsn), testLogger(t), Migrations())
	if err != nil {
		t.Fatalf("new pool: %v", err)
	}
	if err := pool.Start(context.Background()); err != nil {
		t.Fatalf("start pool: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := pool.Stop(ctx); err != nil {
			t.Errorf("stop pool: %v", err)
		}
	})
	return pool
}

// assertPlanUses proves one plan block names the index the statement is
// supposed to use.
func assertPlanUses(t *testing.T, name, plan, index string) {
	t.Helper()
	if !contains(plan, index) {
		t.Fatalf("the %s statement's plan must use the %s index, got:\n%s", name, index, plan)
	}
}

// assertPlanIndexed proves one plan block is an index scan through one of
// the named indexes: the planner may choose between them by scale, but a
// sequential scan with a sort is the regression either way.
func assertPlanIndexed(t *testing.T, name, plan string, indexes ...string) {
	t.Helper()
	if !contains(plan, "Index Scan") && !contains(plan, "Index Only Scan") {
		t.Fatalf("the %s statement's plan must be an index scan, got:\n%s", name, plan)
	}
	for _, index := range indexes {
		if contains(plan, index) {
			return
		}
	}
	t.Fatalf("the %s statement's plan must use one of %v, got:\n%s", name, indexes, plan)
}

// contains is the substring probe for plan assertions.
func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

// newV7 mints one time-ordered identifier as raw bytes.
func newV7() ([]byte, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	return id[:], nil
}

// idString renders an identifier's canonical text form for key uniqueness.
func idString(id []byte) string {
	const hexDigits = "0123456789abcdef"
	out := make([]byte, 0, 32)
	for _, b := range id {
		out = append(out, hexDigits[b>>4], hexDigits[b&0x0f])
	}
	return string(out)
}
