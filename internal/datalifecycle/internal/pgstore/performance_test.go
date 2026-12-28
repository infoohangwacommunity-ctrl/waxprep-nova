// The Stage 08 lifecycle performance proofs: the sweeper's frequent
// statements — the due-transition claim, the event log's latest-sequence
// read, the consumption poll and the lineage fan-out's live-edge walk —
// are exercised at one hundred thousand rows and their query plans are
// asserted against the indexes the schema declares, under a stamped
// transaction exactly the shape the engine's own statements run in, so an
// index regression fails the build instead of quietly degrading into
// sequential scans. The rows are seeded with the driver's bulk copy path
// through a stamped seeding session — the same service-actor stamp the
// persistence runner writes — because every one of these tables carries
// ENABLE and FORCE row-level security and an unstamped seed would prove
// nothing about the walls the real statements run behind.

package pgstore

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle/internal/lifecyclemodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// performanceRecordCount is the at-scale row count the proof seeds: one
// hundred thousand rows, not ten, because index regressions and plan
// collapses only show at the size the design set.
const performanceRecordCount = 100_000

// performanceEventObjects is the number of objects the seeded event log
// covers, ten sequenced events each.
const performanceEventObjects = 10_000

// performanceLiveEdges is the number of live lineage edges the fan-out
// walk's shared input object carries.
const performanceLiveEdges = 1_000

// seedStamp stamps one seeding connection as the platform tenant's service
// actor: the same three session variables the persistence runner writes,
// because the bulk copy must pass the same row-level security walls the
// engine's own inserts pass.
func seedStamp(ctx context.Context, t *testing.T, conn *pgx.Conn) {
	t.Helper()
	principal := identity.NewPrincipalID()
	if _, err := conn.Exec(ctx,
		`SELECT set_config('wax.tenant_id', $1, false),
		        set_config('wax.principal_id', $2, false),
		        set_config('wax.actor_kind', 'service', false)`,
		identity.PlatformTenantID.String(), principal.String()); err != nil {
		t.Fatalf("stamp seeder: %v", err)
	}
}

// uuidBytes renders one fresh identifier as the driver's copy shape.
func uuidBytes() []byte {
	id := uuid.New()
	return append([]byte(nil), id[:]...)
}

// tenantBytes renders the platform tenant's identifier as the driver's
// argument shape.
func tenantBytes() []byte {
	tenant := identity.PlatformTenantID
	return append([]byte(nil), tenant[:]...)
}

// seedLifecycleScale writes the at-scale rows through chunked multi-row
// INSERTs on the stamped seeding connection — the row-level security walls
// refuse COPY FROM outright, so the seed takes the same shape production
// seeding would, plain INSERTs under the service stamp, batched so one
// hundred thousand rows still seed in seconds: one hundred thousand
// lifecycle records — ninety thousand active and nine thousand nine
// hundred ninety-nine dormant, the states the claim walks, plus one
// archived row the claim must never see — entered over a hundred days,
// operator-triggered so the trigger coupling's CHECK holds without a
// policy reference; ten sequenced events for each of ten thousand of the
// seeded objects, one hundred thousand events in total; and two thousand
// lineage edges off one shared input object, half live and half closed, so
// the live-edge walk's partial index is the only thing that can answer it cheaply.
func seedLifecycleScale(ctx context.Context, t *testing.T, conn *pgx.Conn) (firstObject, sharedInput objectstore.ObjectID) {
	t.Helper()
	seedStamp(ctx, t, conn)
	base := time.Now().UTC().Add(-100 * 24 * time.Hour)

	recordRows := make([][]any, performanceRecordCount)
	for i := 0; i < performanceRecordCount; i++ {
		state := "active"
		switch {
		case i < 90_000:
			state = "active"
		case i < 99_999:
			state = "dormant"
		default:
			state = "archived"
		}
		recordRows[i] = []any{
			uuidBytes(), tenantBytes(), uuidBytes(), state,
			base.Add(time.Duration(i) * time.Minute), "operator", "scale-seed", "",
		}
	}
	insertChunked(ctx, t, conn, "lifecycle_records",
		[]string{"id", "tenant_id", "object_id", "state", "entered_at", "trigger_kind", "trigger_ref", "trigger_rule"},
		recordRows)
	copy(firstObject[:], recordRows[0][2].([]byte))

	eventCount := performanceEventObjects * 10
	// A type poll only exercises its (tenant, type, event_id) index when
	// the selected type is a minority of the log. If every seeded event has
	// the polled type, PostgreSQL is free to walk the primary key and filter
	// instead, making the plan assertion a flake rather than an index proof.
	eventTypes := [...]string{
		"object.state.changed", "object.version.added",
		"lineage.recorded", "integrity.verified",
	}
	eventRows := make([][]any, eventCount)
	for i := 0; i < eventCount; i++ {
		eventRows[i] = []any{
			uuidBytes(), tenantBytes(), recordRows[i%performanceEventObjects][2],
			i/performanceEventObjects + 1, eventTypes[i%len(eventTypes)], 1,
			[]byte(`{"v":1}`), base.Add(time.Duration(i) * time.Second), base.Add(time.Duration(i) * time.Second), "",
		}
	}
	insertChunked(ctx, t, conn, "lifecycle_events",
		[]string{"event_id", "tenant_id", "object_id", "seq", "type", "payload_version", "payload", "occurred_at", "recorded_at", "correlation"},
		eventRows)

	copy(sharedInput[:], uuidBytes())
	edgeCount := performanceLiveEdges * 2
	edgeRows := make([][]any, edgeCount)
	for i := 0; i < edgeCount; i++ {
		edge := []any{
			uuidBytes(), tenantBytes(), uuidBytes(), 1,
			append([]byte(nil), sharedInput[:]...), 1, "pinned",
			"scale.transform", "scale-run", base, nil,
		}
		if i >= performanceLiveEdges {
			closed := base.Add(time.Duration(i) * time.Second)
			edge[10] = closed
		}
		edgeRows[i] = edge
	}
	insertChunked(ctx, t, conn, "lineage_edges",
		[]string{"id", "tenant_id", "derived_object_id", "derived_version", "input_object_id", "input_version", "binding_mode", "transform_kind", "transform_run", "valid_from", "valid_to"},
		edgeRows)
	return firstObject, sharedInput
}

// insertChunked writes row values into one table through chunked
// multi-row INSERTs on the stamped seeding connection: the row-level
// security walls refuse COPY FROM outright, so the at-scale seed takes the
// same shape production seeding would — plain INSERTs under the service
// stamp.
func insertChunked(ctx context.Context, t *testing.T, conn *pgx.Conn, table string, columns []string, rows [][]any) {
	t.Helper()
	const chunk = 250
	for start := 0; start < len(rows); start += chunk {
		end := start + chunk
		if end > len(rows) {
			end = len(rows)
		}
		sql := "INSERT INTO " + table + " ("
		for i, column := range columns {
			if i > 0 {
				sql += ", "
			}
			sql += column
		}
		sql += ") VALUES "
		args := make([]any, 0, chunk*len(columns))
		param := 1
		for r := start; r < end; r++ {
			if r > start {
				sql += ", "
			}
			sql += "("
			for c := range columns {
				if c > 0 {
					sql += ", "
				}
				sql += "$" + strconv.Itoa(param)
				param++
				args = append(args, rows[r][c])
			}
			sql += ")"
		}
		if _, err := conn.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed %s rows %d-%d: %v", table, start, end, err)
		}
	}
}

// explainStamped returns one statement's query plan as text, captured
// under the stamped transaction the engine's own statements run in.
func explainStamped(t *testing.T, pool *persistence.Pool, sec identity.SecurityContext, sql string, args ...any) string {
	t.Helper()
	ctx := identity.WithContext(context.Background(), sec)
	var plan []string
	err := pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, "EXPLAIN (COSTS OFF) "+sql, args...)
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
		t.Fatalf("explain: %v", err)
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

// planUses proves the plan block names the declared index.
func planUses(t *testing.T, name, plan, index string) {
	t.Helper()
	if !contains(plan, index) {
		t.Fatalf("the %s statement's plan must use the %s index, got:\n%s", name, index, plan)
	}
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

// TestFrequentStatementsUseTheirIndexesAtScale proves the sweeper's
// frequent statements answer at one hundred thousand rows through the
// indexes the schema declares: the due-transition claim through the
// order-first partial index the migration-5 lesson demanded, the event
// log's latest-sequence read through the per-object sequence index, the
// consumption poll through the per-type time index, and the lineage
// fan-out's live-edge walk through the partial live-input index — with
// the functional proofs alongside: the claim answers distinct oldest-first
// batches at scale, the replay pages, and the fan-out walk finds exactly
// its live edges.
func TestFrequentStatementsUseTheirIndexesAtScale(t *testing.T) {
	dsn := createTestDatabase(t)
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
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	seeder, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect seeder: %v", err)
	}
	defer seeder.Close(context.Background())
	firstObject, sharedInput := seedLifecycleScale(ctx, t, seeder)
	// ANALYZE the seeded tables before any plan assertion: the planner's
	// row estimates decide the plans, and autovacuum's own analyze timing
	// is a race the suite must not depend on — the statistics are made
	// deterministic here so the plan pins are evidence, never flakes.
	for _, table := range []string{"lifecycle_records", "lifecycle_events", "lineage_edges"} {
		if _, err := seeder.Exec(ctx, "ANALYZE "+table); err != nil {
			t.Fatalf("analyze %s: %v", table, err)
		}
	}

	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	sec := serviceContext(t)

	// The claim statement, the exact shape of sqlClaimDueTransitions,
	// through the order-first partial index: the state set is the partial
	// index's own predicate and the entry time is the index's order.
	claimPlan := explainStamped(t, pool, sec, `SELECT id, tenant_id, object_id, state, entered_at, trigger_kind, trigger_ref,
       trigger_rule, policy_id, policy_version
    FROM lifecycle_records
    WHERE tenant_id = $1 AND state IN ('active','dormant')
    ORDER BY entered_at ASC
    LIMIT $2
    FOR UPDATE SKIP LOCKED`, uuidArg(identity.PlatformTenantID), 8)
	planUses(t, "claim", claimPlan, "lifecycle_records_due")

	// The event log's latest-sequence read, the exact shape of
	// sqlLatestSeq, through the per-object sequence index.
	seqPlan := explainStamped(t, pool, sec,
		`SELECT COALESCE(max(seq), 0) FROM lifecycle_events
    WHERE tenant_id = $1 AND object_id = $2`, uuidArg(identity.PlatformTenantID), uuidArg(firstObject))
	planUses(t, "latest-sequence", seqPlan, "lifecycle_events_object")

	// The consumption poll through the per-type index.
	pollPlan := explainStamped(t, pool, sec,
		`SELECT event_id, tenant_id, object_id, seq, type, payload_version, payload,
       occurred_at, recorded_at, correlation
    FROM lifecycle_events
    WHERE tenant_id = $1 AND type = $2 AND event_id > $3
    ORDER BY event_id ASC
    LIMIT $4`, uuidArg(identity.PlatformTenantID), "object.state.changed", uuidArg(lifecyclemodel.EventID{}), 16)
	planUses(t, "consumption poll", pollPlan, "lifecycle_events_type_time")

	// The lineage fan-out's live-edge walk through the partial live-input
	// index: the valid_to predicate is the partial index's own.
	edgePlan := explainStamped(t, pool, sec,
		`SELECT id, tenant_id, derived_object_id, derived_version, input_object_id,
       input_version, binding_mode, transform_kind, transform_run, valid_from, valid_to
    FROM lineage_edges
    WHERE tenant_id = $1 AND input_object_id = $2 AND valid_to IS NULL
    ORDER BY valid_from, id`, uuidArg(identity.PlatformTenantID), uuidArg(sharedInput))
	planUses(t, "live-edge walk", edgePlan, "lineage_edges_live_input")

	// The sweep gauges' counts (sqlCountEvents, sqlCountStaleDerivations)
	// are deliberately NOT plan-pinned: a count over a whole tenant's
	// predicate legitimately answers as a sequential scan or an index-only
	// scan by the planner's own row-estimate choice, so pinning one shape
	// would make the suite flake, not prove an index. The statements'
	// filters are sargeable by inspection — the event side's (tenant, type)
	// prefix and the join's derived-edge index — and both run once per
	// sweep period on the platform tenant, a cadence-bounded cost.

	// The functional proof: the claim at scale answers distinct
	// oldest-first batches of the due states, never the archived row.
	serviceCtx := identity.WithContext(ctx, sec)
	seen := make(map[lifecyclemodel.LifecycleRecordID]bool, 8)
	oldest := time.Time{}
	err = pool.WithRunnerTx(serviceCtx, func(ctx context.Context, r persistence.Runner) error {
		due, err := store.ClaimDueTransitions(ctx, r, identity.PlatformTenantID, 8)
		if err != nil {
			return err
		}
		if len(due) != 8 {
			t.Fatalf("the claim at scale must fill its batch, got %d", len(due))
		}
		for _, record := range due {
			if seen[record.ID] {
				t.Fatalf("the claim returned one record twice: %s", record.ID)
			}
			seen[record.ID] = true
			if record.State != "active" && record.State != "dormant" {
				t.Fatalf("the claim must never answer the archived row, got %s", record.State)
			}
			if !oldest.IsZero() && record.EnteredAt.Before(oldest) {
				t.Fatalf("the claim must answer oldest-first, got %s before %s", record.EnteredAt, oldest)
			}
			oldest = record.EnteredAt
		}
		return nil
	})
	if err != nil {
		t.Fatalf("claim at scale: %v", err)
	}

	// The replay pages by sequence at scale.
	page, err := store.EventsByObject(serviceCtx, identity.PlatformTenantID, firstObject, 0, 4)
	if err != nil || len(page) != 4 {
		t.Fatalf("the replay at scale must page, got %d err=%v", len(page), err)
	}
	rest, err := store.EventsByObject(serviceCtx, identity.PlatformTenantID, firstObject, 4, 100)
	if err != nil || len(rest) != 6 {
		t.Fatalf("the replay's remainder must complete the object, got %d err=%v", len(rest), err)
	}

	// The live-edge walk finds exactly its live edges at scale: the
	// thousand live ones, never the thousand closed ones.
	edges, err := store.LiveEdgesByInput(serviceCtx, identity.PlatformTenantID, sharedInput)
	if err != nil || len(edges) != performanceLiveEdges {
		t.Fatalf("the live-edge walk at scale must find exactly the live edges, got %d err=%v", len(edges), err)
	}
}
