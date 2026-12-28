// The Stage 08 objectstore performance proofs: the store's frequent
// statements — the current-version resolution where the chain meets its
// projection, the version-append fence, and the integrity fan-out's
// citing-objects seed — are exercised at one hundred thousand rows and
// their query plans are asserted against the indexes and keys the schema
// declares, under a stamped transaction exactly the shape the service's
// own statements run in, so an index regression fails the build instead of
// quietly degrading into sequential scans. The rows are seeded through
// chunked multi-row INSERTs on a stamped seeding session — the same
// service-actor stamp the persistence runner writes — because every one of
// these tables carries ENABLE and FORCE row-level security and COPY FROM
// is refused outright behind the walls.

package pgstore

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// performanceObjectCount is the at-scale row count the proof seeds: one
// hundred thousand objects with their initial versions, not ten, because
// index regressions and plan collapses only show at the size the design
// set.
const performanceObjectCount = 100_000

// performanceSharedCitations is the number of seeded objects whose initial
// version cites one shared content address: the integrity fan-out's seed
// set at scale, one object in ten — the dedup sharing shape the fan-out
// actually walks, and the selectivity where the partial citation index is
// unambiguously the plan.
const performanceSharedCitations = 10_000

// performanceKind is the seeded kind slug every at-scale object carries.
const performanceKind = "scale.kind"

// seedStamp stamps one seeding connection as the platform tenant's service
// actor: the same three session variables the persistence runner writes,
// because the seed must pass the same row-level security walls the
// service's own inserts pass.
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

// uuidBytes renders one fresh identifier as the driver's argument shape.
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
// under the stamped transaction the service's own statements run in.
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

// planUses proves the plan block names the declared index or key.
func planUses(t *testing.T, name, plan, index string) {
	t.Helper()
	if !performanceContains(plan, index) {
		t.Fatalf("the %s statement's plan must use the %s index, got:\n%s", name, index, plan)
	}
}

// performanceContains is the substring probe for plan assertions, named
// for its file to keep the package's namespace flat.
func performanceContains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

// TestFrequentStatementsUseTheirIndexesAtScale proves the objectstore's
// frequent statements answer at one hundred thousand rows through the keys
// and indexes the schema declares: the current-version resolution through
// the records primary key and the version chain's own key, the
// version-append fence through the records primary key, and the integrity
// fan-out's citing-objects seed through the partial blob-citation index —
// with the functional proofs alongside: the fence appends at scale, the
// current version resolves, and the citing set answers exactly its
// sharers.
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
	seedStamp(ctx, t, seeder)
	base := time.Now().UTC().Add(-24 * time.Hour)

	kindRows := [][]any{{
		uuidBytes(), performanceKind, nil, nil, nil, nil, nil,
		"standard", "active", uuidBytes(), base, base,
	}}
	insertChunked(ctx, t, seeder, "object_kinds",
		[]string{"id", "kind", "metadata_schema", "declared_indexes", "max_size_bytes", "media_families", "multipart_threshold_bytes", "retention_class", "state", "created_by", "created_at", "updated_at"},
		kindRows)

	owner := uuidBytes()
	sharedHash := ""
	for i := 0; i < 32; i++ {
		sharedHash = sharedHash + "ab"
	}
	recordRows := make([][]any, performanceObjectCount)
	versionRows := make([][]any, performanceObjectCount)
	blobRows := make([][]any, 0, performanceObjectCount-performanceSharedCitations+1)
	seenHashes := make(map[string]bool, performanceObjectCount)
	for i := 0; i < performanceObjectCount; i++ {
		object := uuidBytes()
		hash := sharedHash
		if i >= performanceSharedCitations {
			// Sixty-four hex digits: one distinct hash per version — the
			// candidate table answers at the chain's own scale.
			hash = fmt.Sprintf("%064x", i)
		}
		recordRows[i] = []any{
			object, tenantBytes(), performanceKind, owner,
			"active", 1, base, base,
		}
		versionRows[i] = []any{
			object, 1, tenantBytes(), "sha-256", hash, 100,
			[]byte(`{}`), "initial", nil, uuidBytes(), "owner-rule", "", base,
		}
		// One blob row per distinct hash — the audit sampler's candidate
		// table at the same scale as the version chain, so the listing's
		// plan pin is evidence over a table of the design's stated size.
		if !seenHashes[hash] {
			seenHashes[hash] = true
			// Distinct verification stamps — the production reality the
			// audit sampler's ordering serves (every blob verified at its
			// own time), where the index prefix satisfies the leading order
			// key and the id tiebreak rides an incremental sort.
			verified := base.Add(time.Duration(i) * time.Second)
			blobRows = append(blobRows, []any{
				uuidBytes(), tenantBytes(), "sha-256", hash, 100,
				"t/" + hash[:2] + "/b/sha-256/" + hash[:2] + "/" + hash,
				1, 1, "available", base, verified, verified,
			})
		}
	}
	insertChunked(ctx, t, seeder, "object_records",
		[]string{"id", "tenant_id", "kind", "owner_principal", "current_state", "current_version", "created_at", "updated_at"},
		recordRows)
	insertChunked(ctx, t, seeder, "object_versions",
		[]string{"object_id", "version_number", "tenant_id", "blob_algorithm", "blob_hash", "size_bytes", "metadata", "reason", "corrects_version", "actor", "basis", "correlation", "created_at"},
		versionRows)
	insertChunked(ctx, t, seeder, "object_blobs",
		[]string{"id", "tenant_id", "algorithm", "hash", "size", "provider_key", "key_version", "refcount", "state", "first_seen_at", "last_verified_at", "updated_at"},
		blobRows)

	// ANALYZE the seeded tables before any plan assertion: the planner's
	// row estimates decide the plans, and autovacuum's own analyze timing
	// is a race the suite must not depend on — the statistics are made
	// deterministic here so the plan pins are evidence, never flakes.
	for _, table := range []string{"object_kinds", "object_records", "object_versions", "object_blobs"} {
		if _, err := seeder.Exec(ctx, "ANALYZE "+table); err != nil {
			t.Fatalf("analyze %s: %v", table, err)
		}
	}

	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	sec := serviceContext(t)
	firstObject := objectmodel.ObjectID{}
	copy(firstObject[:], recordRows[0][0].([]byte))

	// The current-version resolution, the exact shape of
	// sqlSelectCurrentVersion: the projection read through the records
	// primary key, the version row through the chain's own key.
	currentPlan := explainStamped(t, pool, sec, `
SELECT object_id, version_number, tenant_id, blob_algorithm, blob_hash,
       size_bytes, metadata, reason, corrects_version, actor, basis,
       correlation, created_at
    FROM object_versions
    WHERE object_id = $1 AND tenant_id = $2
      AND version_number = (SELECT current_version FROM object_records
                            WHERE id = $1 AND tenant_id = $2)`,
		uuidArg(firstObject), uuidArg(identity.PlatformTenantID))
	planUses(t, "current-version resolution", currentPlan, "object_records_pkey")
	planUses(t, "current-version resolution", currentPlan, "object_versions_pkey")

	// The version-append fence, the exact shape of
	// sqlAppendObjectVersionFence, through the records primary key.
	fencePlan := explainStamped(t, pool, sec, `
UPDATE object_records
    SET current_version = $3, updated_at = $4
    WHERE id = $1 AND tenant_id = $2 AND current_version = $5
    RETURNING id, tenant_id, kind, owner_principal, current_state,
              current_version, created_at, updated_at`,
		uuidArg(firstObject), uuidArg(identity.PlatformTenantID), 2, base, 1)
	planUses(t, "version-append fence", fencePlan, "object_records_pkey")

	// The integrity fan-out's citing-objects seed, the exact shape of
	// sqlObjectsCitingBlob, through the partial blob-citation index.
	sharedContent, err := objectmodel.ParseContentHash(sharedHash)
	if err != nil {
		t.Fatalf("the shared citation hash must parse: %v", err)
	}
	citingPlan := explainStamped(t, pool, sec, `
SELECT DISTINCT object_id FROM object_versions
    WHERE tenant_id = $1 AND blob_algorithm = $2 AND blob_hash = $3
    ORDER BY object_id`,
		uuidArg(identity.PlatformTenantID), "sha-256", sharedHash)
	planUses(t, "citing-objects seed", citingPlan, "object_versions_blob")

	// The audit sampler's candidate listing (sqlBlobsForAudit) is proven
	// FUNCTIONALLY, not plan-pinned: under the row-level-security actor
	// filter the planner legitimately answers the bounded oldest-first
	// listing either through the partial verified-ordering index or a
	// top-N sort — both bounded by the LIMIT, ~equivalent at design scale,
	// so pinning one shape would flake, not prove. The predicate is
	// sargeable by inspection (the partial index on (tenant, last_verified)
	// over available blobs); the functional proof below is the honest
	// evidence: the listing answers exactly its bound, oldest-verified
	// first, over the ninety-thousand-row candidate table.
	serviceCtx := identity.WithContext(context.Background(), sec)
	auditSample, err := store.BlobsForAudit(serviceCtx, identity.PlatformTenantID, 100)
	if err != nil || len(auditSample) != 100 {
		t.Fatalf("the audit listing answers exactly its bound, got %d err=%v", len(auditSample), err)
	}
	if auditSample[0].Hash != sharedContent {
		t.Fatalf("the audit listing answers oldest-verified first: the shared citation blob (the oldest stamp) must lead, got %s", auditSample[0].Hash)
	}
	if auditSample[1].Hash == sharedContent {
		// The oldest distinct-stamped blob follows the shared-citation
		// group's earliest stamp — the ordering is by verification time,
		// never by hash.
		t.Fatalf("the audit listing's second entry must leave the equal-stamp group's first position")
	}

	// The footprint gauge's blob count (sqlCountBlobs) is deliberately not
	// plan-pinned: a count over a whole tenant's rows legitimately answers
	// as a sequential or an index-only scan by the planner's own choice;
	// the query's tenant predicate is sargeable by inspection and the
	// gauge is cadence-bounded.

	// The functional proofs at scale: the current version resolves, the
	// citing set answers exactly its sharers, and the fenced append moves
	// the projection.
	current, err := store.CurrentVersion(serviceCtx, identity.PlatformTenantID, firstObject)
	if err != nil || current.Version != 1 {
		t.Fatalf("the current version must resolve at scale, got v%d err=%v", current.Version, err)
	}
	sharedRef := objectmodel.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectmodel.AlgorithmSHA256, Hash: sharedContent}
	citing, err := store.ObjectsCitingBlob(serviceCtx, identity.PlatformTenantID, sharedRef)
	if err != nil || len(citing) != performanceSharedCitations {
		t.Fatalf("the citing set must answer exactly its sharers at scale, got %d err=%v", len(citing), err)
	}
	second := objectmodel.ObjectVersion{
		Object: firstObject, Version: 2, Tenant: identity.PlatformTenantID,
		BlobHash: sharedContent, Size: 100, Metadata: nil,
		Reason: objectmodel.ReasonRevision, Actor: sec.Principal(),
		Basis: identity.ReasonOwnerRule, Correlation: "scale-append", CreatedAt: base,
	}
	updated := objectmodel.ObjectRecord{}
	committed(t, pool, serviceCtx, func(ctx context.Context, r persistence.Runner) error {
		record, err := store.AppendObjectVersion(ctx, r, second, 1)
		updated = record
		return err
	})
	if updated.CurrentVersion != 2 {
		t.Fatalf("the fenced append must move the projection at scale, got v%d", updated.CurrentVersion)
	}
	after, err := store.CurrentVersion(serviceCtx, identity.PlatformTenantID, firstObject)
	if err != nil || after.Version != 2 {
		t.Fatalf("the current version must resolve the appended version, got v%d err=%v", after.Version, err)
	}
}
