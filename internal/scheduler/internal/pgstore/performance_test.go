// The Stage 06 scheduler performance proofs: the frequent statements — the
// due-schedule lookup, the recorded-occurrence recovery and the
// finished-occurrence cleanup — are exercised at one hundred thousand rows
// and their query plans are asserted against the indexes the schema
// declares, so an index regression fails the build instead of quietly
// degrading into sequential scans. Together with the jobs store's proof,
// every frequent statement the Stage 06 design named has its plan asserted.
// The rows are seeded with the driver's bulk copy path, the same shape
// production seeding would take.

package pgstore

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/schedmodel"
)

// performanceRowCount is the at-scale row count the proof seeds: one
// hundred thousand rows, not ten, because index regressions and plan
// collapses only show at the size the design set.
const performanceRowCount = 100_000

// performanceOwner is the owner the seeded rows belong to.
const performanceOwner = schedmodel.OwnerID("scale-owner")

// performanceFinishedRows is how many dispatched and skipped occurrences
// the prune proof seeds: the finished states, old enough to prune, while
// ten thousand recorded occurrences of the same age must survive.
const performanceFinishedRows = 50

// scaleScheduleColumns is the schedule table's column list in copy order.
var scaleScheduleColumns = []string{"id", "owner", "state", "revision_number",
	"next_due", "fired_count", "skipped_count", "created_at", "updated_at"}

// scaleRevisionColumns is the revision table's column list in copy order.
var scaleRevisionColumns = []string{"schedule_id", "number", "zone_name", "rules_json",
	"instruction", "missed_policy", "overlap_policy", "usefulness_interval", "created_at"}

// scaleOccurrenceColumns is the occurrence table's column list in copy order.
var scaleOccurrenceColumns = []string{"id", "schedule_id", "revision_number", "due",
	"state", "skip_reason", "created_at", "dispatched_at"}

// scaleMint mints one time-ordered identifier as raw bytes.
func scaleMint(t *testing.T, i int) []byte {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("mint identifier %d: %v", i, err)
	}
	return id[:]
}

// scaleSeed seeds the at-scale tree: schedules (one tenth due now, the rest
// an hour away), one revision per schedule (the occurrence foreign key
// requires it), and occurrences (one tenth recorded two hours ago — old
// enough that the prune's cutoff covers them, proving recorded rows are
// never cleanup's to delete — plus a small finished set an hour old).
func scaleSeed(ctx context.Context, t *testing.T, conn *pgx.Conn, count int) {
	t.Helper()
	now := time.Now().UTC()

	ids := make([][]byte, count)
	owners := make([]string, count)
	states := make([]string, count)
	revisionNumbers := make([]int, count)
	nextDues := make([]time.Time, count)
	firedCounts := make([]int, count)
	skippedCounts := make([]int, count)
	createdAts := make([]time.Time, count)
	updatedAts := make([]time.Time, count)
	for i := 0; i < count; i++ {
		ids[i] = scaleMint(t, i)
		owners[i] = string(performanceOwner)
		states[i] = "active"
		revisionNumbers[i] = 1
		if i%10 == 0 {
			// Due now, varied so the index owns the order.
			nextDues[i] = now.Add(-time.Duration((i/10)%10000) * time.Second)
		} else {
			nextDues[i] = now.Add(time.Hour)
		}
		createdAts[i] = now
		updatedAts[i] = now
	}
	if _, err := conn.CopyFrom(ctx, pgx.Identifier{"schedule_records"}, scaleScheduleColumns, &sliceScheduleRows{
		ids: ids, owners: owners, states: states, revisionNumbers: revisionNumbers,
		nextDues: nextDues, firedCounts: firedCounts, skippedCounts: skippedCounts,
		createdAts: createdAts, updatedAts: updatedAts,
	}); err != nil {
		t.Fatalf("seed %d schedules: %v", count, err)
	}

	zoneNames := make([]string, count)
	rules := make([]string, count)
	instructions := make([]string, count)
	missedPolicies := make([]string, count)
	overlapPolicies := make([]string, count)
	usefulness := make([]int64, count)
	for i := 0; i < count; i++ {
		zoneNames[i] = "UTC"
		rules[i] = `{"kind":"scale"}`
		instructions[i] = "scale-probe"
		missedPolicies[i] = "skip"
		overlapPolicies[i] = "skip"
	}
	if _, err := conn.CopyFrom(ctx, pgx.Identifier{"schedule_revisions"}, scaleRevisionColumns, &sliceRevisionRows{
		scheduleIds: ids, numbers: revisionNumbers, zoneNames: zoneNames, rules: rules,
		instructions: instructions, missedPolicies: missedPolicies, overlapPolicies: overlapPolicies,
		usefulness: usefulness, createdAts: createdAts,
	}); err != nil {
		t.Fatalf("seed %d revisions: %v", count, err)
	}

	occurrenceIDs := make([][]byte, count+performanceFinishedRows)
	scheduleRefs := make([][]byte, count+performanceFinishedRows)
	occurrenceRevisions := make([]int, count+performanceFinishedRows)
	dues := make([]time.Time, count+performanceFinishedRows)
	occurrenceStates := make([]string, count+performanceFinishedRows)
	skipReasons := make([]string, count+performanceFinishedRows)
	occurrenceCreatedAts := make([]time.Time, count+performanceFinishedRows)
	dispatchedAts := make([]time.Time, count+performanceFinishedRows)
	for i := 0; i < count+performanceFinishedRows; i++ {
		occurrenceIDs[i] = scaleMint(t, count+i)
		ref := i % count
		scheduleRefs[i] = ids[ref]
		occurrenceRevisions[i] = 1
		if i < count {
			dues[i] = now.Add(-time.Minute)
			occurrenceStates[i] = "recorded"
			skipReasons[i] = ""
			dispatchedAts[i] = time.Unix(0, 0)
			if i%10 == 0 {
				// Old recorded work: older than the prune cutoff, so the
				// finished-only rule is proven at scale, and older than the
				// recovery grace, so recovery finds it.
				occurrenceCreatedAts[i] = now.Add(-2 * time.Hour)
			} else {
				occurrenceCreatedAts[i] = now
			}
			continue
		}
		// The finished set: an hour old, dispatched and skipped, prunable.
		// Their due differs from the recorded row on the same schedule, so
		// the (schedule_id, due) uniqueness holds.
		dues[i] = now.Add(-2 * time.Minute)
		occurrenceCreatedAts[i] = now.Add(-time.Hour)
		dispatchedAts[i] = now.Add(-time.Hour)
		if i%2 == 0 {
			occurrenceStates[i] = "dispatched"
			skipReasons[i] = ""
		} else {
			occurrenceStates[i] = "skipped"
			skipReasons[i] = "usefulness-window"
		}
	}
	if _, err := conn.CopyFrom(ctx, pgx.Identifier{"schedule_occurrences"}, scaleOccurrenceColumns, &sliceOccurrenceRows{
		ids: occurrenceIDs, scheduleIds: scheduleRefs, revisionNumbers: occurrenceRevisions,
		dues: dues, states: occurrenceStates, skipReasons: skipReasons,
		createdAts: occurrenceCreatedAts, dispatchedAts: dispatchedAts,
	}); err != nil {
		t.Fatalf("seed %d occurrences: %v", count+performanceFinishedRows, err)
	}
}

// sliceScheduleRows is the column-major copy source for schedule_records.
type sliceScheduleRows struct {
	ids             [][]byte
	owners          []string
	states          []string
	revisionNumbers []int
	nextDues        []time.Time
	firedCounts     []int
	skippedCounts   []int
	createdAts      []time.Time
	updatedAts      []time.Time
	next            int
}

// Next advances to the next row, reporting whether one exists.
func (r *sliceScheduleRows) Next() bool {
	r.next++
	return r.next <= len(r.ids)
}

// Err reports the source's own failure, which never happens in memory.
func (r *sliceScheduleRows) Err() error { return nil }

// Values renders the current row.
func (r *sliceScheduleRows) Values() ([]any, error) {
	i := r.next - 1
	return []any{r.ids[i], r.owners[i], r.states[i], r.revisionNumbers[i],
		r.nextDues[i], r.firedCounts[i], r.skippedCounts[i], r.createdAts[i], r.updatedAts[i]}, nil
}

// sliceRevisionRows is the column-major copy source for schedule_revisions.
type sliceRevisionRows struct {
	scheduleIds     [][]byte
	numbers         []int
	zoneNames       []string
	rules           []string
	instructions    []string
	missedPolicies  []string
	overlapPolicies []string
	usefulness      []int64
	createdAts      []time.Time
	next            int
}

// Next advances to the next row, reporting whether one exists.
func (r *sliceRevisionRows) Next() bool {
	r.next++
	return r.next <= len(r.scheduleIds)
}

// Err reports the source's own failure, which never happens in memory.
func (r *sliceRevisionRows) Err() error { return nil }

// Values renders the current row.
func (r *sliceRevisionRows) Values() ([]any, error) {
	i := r.next - 1
	return []any{r.scheduleIds[i], r.numbers[i], r.zoneNames[i], r.rules[i],
		r.instructions[i], r.missedPolicies[i], r.overlapPolicies[i], r.usefulness[i], r.createdAts[i]}, nil
}

// sliceOccurrenceRows is the column-major copy source for
// schedule_occurrences.
type sliceOccurrenceRows struct {
	ids             [][]byte
	scheduleIds     [][]byte
	revisionNumbers []int
	dues            []time.Time
	states          []string
	skipReasons     []string
	createdAts      []time.Time
	dispatchedAts   []time.Time
	next            int
}

// Next advances to the next row, reporting whether one exists.
func (r *sliceOccurrenceRows) Next() bool {
	r.next++
	return r.next <= len(r.ids)
}

// Err reports the source's own failure, which never happens in memory.
func (r *sliceOccurrenceRows) Err() error { return nil }

// Values renders the current row.
func (r *sliceOccurrenceRows) Values() ([]any, error) {
	i := r.next - 1
	return []any{r.ids[i], r.scheduleIds[i], r.revisionNumbers[i], r.dues[i],
		r.states[i], r.skipReasons[i], r.createdAts[i], r.dispatchedAts[i]}, nil
}

// TestSchedulerStatementsUseTheirIndexesAtScale proves the due lookup, the
// recovery scan and the finished-occurrence cleanup answer at one hundred
// thousand rows through the indexes the schema declares: due schedules
// through schedule_records_due, recoverable occurrences through
// schedule_occurrences_recoverable, and cleanup through
// schedule_occurrences_prune — with the functional proofs alongside: the
// due lookup returns distinct due schedules, recovery returns distinct
// recorded occurrences, and the cleanup deletes exactly the finished rows
// while ten thousand recorded occurrences of the same age survive.
func TestSchedulerStatementsUseTheirIndexesAtScale(t *testing.T) {
	dsn := createTestDatabase(t)
	pool := scaleSchedulerPool(t, dsn)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	seeder, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect seeder: %v", err)
	}
	defer seeder.Close(context.Background())
	scaleSeed(ctx, t, seeder, performanceRowCount)
	store, err := New(pool, nil, testStamp())
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	now := time.Now().UTC()

	// The due-schedule lookup, the exact WHERE and ORDER of sqlFindDue,
	// through the partial due index.
	duePlan := scaleExplain(t, pool, `SELECT id FROM schedule_records
WHERE state = 'active' AND next_due <= $1
ORDER BY next_due, id
LIMIT 8`, now)
	assertScalePlanIndexed(t, "due lookup", duePlan, "schedule_records_due")

	// The recovery scan, the exact WHERE and ORDER of sqlFindRecoverable,
	// through the partial recoverable index.
	recoverablePlan := scaleExplain(t, pool, `SELECT id FROM schedule_occurrences
WHERE state = 'recorded' AND created_at <= $1
ORDER BY created_at, id
LIMIT 8`, now.Add(-time.Minute))
	assertScalePlanIndexed(t, "recovery", recoverablePlan, "schedule_occurrences_recoverable")

	// The finished-occurrence cleanup, the exact shape of
	// sqlPruneOccurrences, through the prune index.
	prunePlan := scaleExplain(t, pool, `DELETE FROM schedule_occurrences
WHERE id IN (SELECT id FROM schedule_occurrences
    WHERE created_at < $1 AND state IN ('dispatched','skipped') LIMIT $2)`,
		now.Add(-30*time.Minute), 100)
	assertScalePlanIndexed(t, "occurrence cleanup", prunePlan, "schedule_occurrences_prune")

	// The functional proofs: the due lookup answers with distinct due
	// schedules at this size.
	due, err := store.FindDue(ctx, now, 8)
	if err != nil {
		t.Fatalf("find due at scale: %v", err)
	}
	if len(due) != 8 {
		t.Fatalf("find due must return the full batch, got %d", len(due))
	}
	seenDue := make(map[schedmodel.ScheduleID]bool, 8)
	for _, schedule := range due {
		if seenDue[schedule.ID] {
			t.Fatalf("find due returned a schedule twice")
		}
		seenDue[schedule.ID] = true
		if schedule.NextDue.After(now) {
			t.Fatalf("find due returned a schedule that is not due: %s", schedule.NextDue.UTC())
		}
	}

	// Recovery answers with distinct recorded occurrences.
	recoverable, err := store.FindRecoverable(ctx, schedmodel.RecoveryQuery{
		Now:         now,
		GraceBefore: time.Minute,
		Limit:       8,
	})
	if err != nil {
		t.Fatalf("find recoverable at scale: %v", err)
	}
	if len(recoverable) != 8 {
		t.Fatalf("find recoverable must return the full batch, got %d", len(recoverable))
	}
	seenRecovery := make(map[schedmodel.OccurrenceID]bool, 8)
	for _, occurrence := range recoverable {
		if seenRecovery[occurrence.ID] {
			t.Fatalf("find recoverable returned an occurrence twice")
		}
		seenRecovery[occurrence.ID] = true
	}

	// The cleanup deletes exactly the finished rows: the fifty dispatched
	// and skipped occurrences go, and the ten thousand recorded occurrences
	// of the same age stay — recovery's to handle, never cleanup's.
	removed, err := store.PruneOccurrences(ctx, now.Add(-30*time.Minute), 100)
	if err != nil {
		t.Fatalf("prune occurrences at scale: %v", err)
	}
	if removed != performanceFinishedRows {
		t.Fatalf("the cleanup must delete exactly the %d finished rows, got %d",
			performanceFinishedRows, removed)
	}
}

// scaleSchedulerPool builds the pool over the seeder's database so both
// talk to one schema. The version-1 placeholder the pool's history rules
// require is the shared test migrations helper's, exactly like every other
// pool in this package's tests.
func scaleSchedulerPool(t *testing.T, dsn string) *persistence.Pool {
	t.Helper()
	pool, err := persistence.New(testSettings(), testScope(t, dsn), testLogger(t), testMigrations())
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

// scaleExplain returns one statement's query plan as text.
func scaleExplain(t *testing.T, pool scaleQueryExecutor, sql string, args ...any) string {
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
	joined := ""
	for i, line := range plan {
		if i > 0 {
			joined += "\n"
		}
		joined += line
	}
	return joined
}

// scaleQueryExecutor is the read surface the plan probes need.
type scaleQueryExecutor interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// assertScalePlanIndexed proves one plan block is an index scan through one
// of the named indexes: the regression this guards against is the
// sequential scan and sort at scale.
func assertScalePlanIndexed(t *testing.T, name, plan string, indexes ...string) {
	t.Helper()
	indexed := false
	for _, marker := range []string{"Index Scan", "Index Only Scan"} {
		if scaleContains(plan, marker) {
			indexed = true
		}
	}
	if !indexed {
		t.Fatalf("the %s statement's plan must be an index scan, got:\n%s", name, plan)
	}
	for _, index := range indexes {
		if scaleContains(plan, index) {
			return
		}
	}
	t.Fatalf("the %s statement's plan must use one of %v, got:\n%s", name, indexes, plan)
}

// scaleContains is the substring probe for plan assertions.
func scaleContains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
