// Package pgstore implements the datalifecycle's PostgreSQL store: the
// lifecyclemodel.Store contract over the shared persistence pool, with
// every statement in a named constant, every operation under the
// row-level security stamp, and every error funnelled through the shared
// fault model once. It implements the time plane of the Stage 08
// substrate: the versioned policies, the append-only transition history,
// the per-object-ordered event log, the lineage edges and the recovery
// records.
//
// It does not own: the byte plane and the metadata plane
// (internal/objectstore), the policy math and the sweep orchestration (the
// parent package's service batches), or other owners' migrations. The
// store is an enforcement point at the data boundary: every operation
// requires a security context on the context.Context and refuses without
// one before any SQL runs, every record write proves the model's Validate
// shape first — the emit guard above, identical in both stores — and the
// database's CHECK constraints enforce the same rules again underneath,
// two walls, one answer. The tenant predicates ride with the statements on
// the three student tables; the two global system tables carry the
// actor-kind wall and no tenant predicate at all.
//
// Transactions belong to the business operation, not to the store: every
// write receives the caller's persistence.Runner and runs only its own
// statements through it, so a transition that spans the history row, the
// objectstore's state projection, the event and the invalidation fan-out
// is one transaction the engine owns. The sweeper's claim locks its
// candidates inside the caller's transaction with FOR UPDATE SKIP LOCKED —
// the jobs engine's proven claim shape — so two sweeps never process the
// same candidates, and the claim writes nothing: applying the policy math
// and appending the events is the engine's half of the same transaction.
package pgstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle/internal/lifecyclemodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// Store fault codes, fixed technical identifiers.
const (
	codeNilPool     = "LIFECYCLE-NIL-POOL"
	codeNoContext   = "LIFECYCLE-NO-CONTEXT"
	codeNilRunner   = "LIFECYCLE-NIL-RUNNER"
	codeWrongTenant = "LIFECYCLE-WRONG-TENANT"
	codeDenied      = "LIFECYCLE-DENIED"
	codeRecordShape = "LIFECYCLE-RECORD-SHAPE"
	codeStoreFault  = "LIFECYCLE-STORE-FAULT"
)

// Fault details, fixed technical strings.
const (
	detailNilPool     = "a persistence pool is required; the lifecycle store runs through the shared Runner"
	detailNoContext   = "the request carries no security context; unauthenticated is denied, never defaulted"
	detailNilRunner   = "a transaction Runner is required; the lifecycle store writes inside the caller's transaction"
	detailWrongTenant = "the request's tenant does not match the record's tenant; the tenant is resolved by the system, never claimed by the caller"
	detailDenied      = "the write surface is granted to service principals only"
	detailRecordShape = "the record does not carry the shape the model declares"
	detailStoreFault  = "the lifecycle store operation failed"
)

// codePGUniqueViolation is PostgreSQL's unique-constraint SQLSTATE.
const codePGUniqueViolation = "23505"

// The pinned constraint names, so the exists and conflict sentinels map
// exactly the constraint they mean and no other unique violation can
// masquerade as one.
const (
	// constraintPolicyKey is the policy registry's (id, version) primary
	// key.
	constraintPolicyKey = "lifecycle_policies_pkey"
	// constraintEventSeq is the event log's (object, sequence) unique pair.
	constraintEventSeq = "lifecycle_events_object_id_seq_key"
)

// The store's statements, one named constant each. The tenant predicates
// ride with the statements on the student tables; the row-level security
// policies underneath ride with the stamp. A read in the wrong tenant is
// indistinguishable from a read of a record that never existed.
const (
	sqlInsertPolicy = `
INSERT INTO lifecycle_policies (
    id, version, applies_shape, applies_tenant, applies_value, document,
    effective_from, effective_to, state, created_by, created_at)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
`
	sqlSelectPolicy = `
SELECT id, version, applies_shape, applies_tenant, applies_value, document,
       effective_from, effective_to, state, created_by, created_at
    FROM lifecycle_policies WHERE id = $1 AND version = $2
`
	// sqlActivePolicies resolves the versions in force at one time: state
	// active, window containing the time. The resolution ladder is the
	// engine's judgment over the rows; the store returns them in a
	// deterministic order.
	sqlActivePolicies = `
SELECT id, version, applies_shape, applies_tenant, applies_value, document,
       effective_from, effective_to, state, created_by, created_at
    FROM lifecycle_policies
    WHERE state = 'active' AND effective_from <= $1
      AND (effective_to IS NULL OR effective_to > $1)
    ORDER BY id, version
`
	// sqlClosePolicyWindow closes the superseded version's effective
	// window — the versioning mechanism itself. The open-window fence in
	// the WHERE clause is the activation fence: a version whose window is
	// already closed has moved first, and the caller's activation is stale.
	sqlClosePolicyWindow = `
UPDATE lifecycle_policies
    SET effective_to = $3
    WHERE id = $1 AND version = $2 AND effective_to IS NULL
`
	sqlInsertLifecycleRecord = `
INSERT INTO lifecycle_records (
    id, tenant_id, object_id, state, entered_at, trigger_kind, trigger_ref,
    trigger_rule, policy_id, policy_version)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
`
	// sqlSelectRecordsByObject lists one object's transition history, the
	// newest state entry first: the newest row is the object's current
	// state. The identifier is the deterministic tiebreak for entries that
	// share a timestamp.
	sqlSelectRecordsByObject = `
SELECT id, tenant_id, object_id, state, entered_at, trigger_kind, trigger_ref,
       trigger_rule, policy_id, policy_version
    FROM lifecycle_records
    WHERE tenant_id = $1 AND object_id = $2
    ORDER BY entered_at DESC, id
`
	// sqlClaimDueTransitions is the sweeper's claim: the tenant's
	// candidates in the active or dormant states, oldest entry first,
	// locked FOR UPDATE SKIP LOCKED so a concurrent sweep's claim skips
	// whatever this transaction holds — the jobs engine's proven claim
	// shape, served by the due partial index. The claim writes nothing:
	// the floor arithmetic is policy data, and the engine applies it to
	// the candidates this statement locks.
	sqlClaimDueTransitions = `
SELECT id, tenant_id, object_id, state, entered_at, trigger_kind, trigger_ref,
       trigger_rule, policy_id, policy_version
    FROM lifecycle_records
    WHERE tenant_id = $1 AND state IN ('active','dormant')
    ORDER BY entered_at ASC
    LIMIT $2
    FOR UPDATE SKIP LOCKED
`
	sqlInsertEvent = `
INSERT INTO lifecycle_events (
    event_id, tenant_id, object_id, seq, type, payload_version, payload,
    occurred_at, recorded_at, correlation)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
`
	// sqlLatestSeq resolves one object's last appended sequence number
	// inside the caller's transaction: the sequence fence's ground truth.
	// An object the log never recorded answers zero.
	sqlLatestSeq = `
SELECT COALESCE(max(seq), 0) FROM lifecycle_events
    WHERE tenant_id = $1 AND object_id = $2
`
	// sqlEventsByObject is the replay read: one object's history in
	// sequence order after the exclusive cursor.
	sqlEventsByObject = `
SELECT event_id, tenant_id, object_id, seq, type, payload_version, payload,
       occurred_at, recorded_at, correlation
    FROM lifecycle_events
    WHERE tenant_id = $1 AND object_id = $2 AND seq > $3
    ORDER BY seq ASC
    LIMIT $4
`
	// sqlEventsByType is the consumption poll: the tenant's events of one
	// type in identifier order — the time-ordered identifiers are the time
	// order — after the exclusive cursor.
	sqlEventsByType = `
SELECT event_id, tenant_id, object_id, seq, type, payload_version, payload,
       occurred_at, recorded_at, correlation
    FROM lifecycle_events
    WHERE tenant_id = $1 AND type = $2 AND event_id > $3
    ORDER BY event_id ASC
    LIMIT $4
`
	sqlCountEvents = `
SELECT count(*) FROM lifecycle_events WHERE tenant_id = $1
`
	sqlCountStaleDerivations = `
SELECT count(DISTINCT e.object_id)
    FROM lifecycle_events e
    JOIN lineage_edges le ON le.tenant_id = e.tenant_id
        AND le.derived_object_id = e.object_id
        AND le.valid_to IS NULL
    WHERE e.tenant_id = $1 AND e.type = 'derivation.invalidated'
`
	sqlInsertLineage = `
INSERT INTO lineage_edges (
    id, tenant_id, derived_object_id, derived_version, input_object_id,
    input_version, binding_mode, transform_kind, transform_run, valid_from, valid_to)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
`
	// sqlLiveEdgesByInput is the invalidation walk: the live edges whose
	// input is the given object, the partial index's own query.
	sqlLiveEdgesByInput = `
SELECT id, tenant_id, derived_object_id, derived_version, input_object_id,
       input_version, binding_mode, transform_kind, transform_run, valid_from, valid_to
    FROM lineage_edges
    WHERE tenant_id = $1 AND input_object_id = $2 AND valid_to IS NULL
    ORDER BY valid_from, id
`
	// sqlEdgesByDerived lists one derived object's edges, live and closed:
	// the recorded parentage with its history.
	sqlEdgesByDerived = `
SELECT id, tenant_id, derived_object_id, derived_version, input_object_id,
       input_version, binding_mode, transform_kind, transform_run, valid_from, valid_to
    FROM lineage_edges
    WHERE tenant_id = $1 AND derived_object_id = $2
    ORDER BY valid_from, id
`
	// sqlCloseEdge closes one live edge; the open-edge fence in the WHERE
	// clause makes an absent and an already-closed edge the same
	// not-found answer, and the history stays.
	sqlCloseEdge = `
UPDATE lineage_edges
    SET valid_to = $3
    WHERE id = $1 AND tenant_id = $2 AND valid_to IS NULL
`
	sqlInsertRecovery = `
INSERT INTO recovery_records (
    id, manifest_kind, manifest, started_at, finished_at, outcome, evidence_ref)
    VALUES ($1, $2, $3, $4, $5, $6, $7)
`
	sqlSelectRecovery = `
SELECT id, manifest_kind, manifest, started_at, finished_at, outcome, evidence_ref
    FROM recovery_records WHERE id = $1
`
	// sqlFinishRecovery finishes one running record; the running fence in
	// the WHERE clause makes an unknown and an already-finished record the
	// same not-found answer. The outcome coupling CHECK evaluates the new
	// row, so a terminal update without its finish and evidence is refused
	// by the database here.
	sqlFinishRecovery = `
UPDATE recovery_records
    SET outcome = $2, finished_at = $3, evidence_ref = $4
    WHERE id = $1 AND outcome = 'running'
`
)

// Store is the datalifecycle's PostgreSQL store over the shared pool. The
// zero value is not usable; New constructs it.
type Store struct {
	pool *persistence.Pool
}

// New constructs the lifecycle store. A nil pool is a construction fault.
func New(pool *persistence.Pool) (*Store, error) {
	if pool == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilPool, detailNilPool)
	}
	return &Store{pool: pool}, nil
}

// secured requires the security context, stamps the context for the
// transaction it is about to open, and returns both. A request without a
// security context is unauthenticated, and unauthenticated is denied before
// any SQL runs — the isolation probe contract.
func secured(ctx context.Context) (context.Context, identity.SecurityContext, error) {
	sec, ok := identity.FromContext(ctx)
	if !ok {
		return ctx, identity.SecurityContext{}, faults.New(faults.CategoryValidation, codeNoContext, detailNoContext)
	}
	return persistence.WithStamp(ctx, identity.StampOf(sec)), sec, nil
}

// securedService is secured plus the write-surface guard: the row-level
// security policies grant the write surfaces to service actors only, and
// the store refuses a non-service context with the clean authorization
// fault before any SQL runs — the database's denial underneath stays the
// second wall, not the caller's only answer.
func securedService(ctx context.Context) (context.Context, identity.SecurityContext, error) {
	ctx, sec, err := secured(ctx)
	if err != nil {
		return ctx, sec, err
	}
	if sec.Kind() != identity.KindService {
		return ctx, sec, faults.New(faults.CategoryAuthorization, codeDenied, detailDenied)
	}
	return ctx, sec, nil
}

// notFound maps the driver's no-row answer to the operation's own
// not-found sentinel; every other scan failure passes through untouched.
func notFound(err error, sentinel error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return sentinel
	}
	return err
}

// InsertPolicy inserts one policy version row. The model's scope coupling
// is proved above the database, and the (id, version) pair already
// existing is ErrPolicyExists.
func (s *Store) InsertPolicy(ctx context.Context, r persistence.Runner, rec lifecyclemodel.PolicyRecord) (lifecyclemodel.PolicyRecord, error) {
	if err := ctx.Err(); err != nil {
		return lifecyclemodel.PolicyRecord{}, err
	}
	ctx, _, err := securedService(ctx)
	if err != nil {
		return lifecyclemodel.PolicyRecord{}, err
	}
	if r == nil {
		return lifecyclemodel.PolicyRecord{}, nilRunner()
	}
	if err := rec.Validate(); err != nil {
		return lifecyclemodel.PolicyRecord{}, refusesShape(err)
	}
	if _, err := r.Exec(ctx, sqlInsertPolicy,
		uuidArg(rec.PolicyID), rec.Version, string(rec.AppliesShape),
		nullableTenant(rec.AppliesTenant), rec.AppliesValue, rec.Document,
		rec.EffectiveFrom, nullableTime(rec.EffectiveTo), string(rec.State),
		uuidArg(rec.CreatedBy), rec.CreatedAt); err != nil {
		if isUniqueOn(err, constraintPolicyKey) {
			return lifecyclemodel.PolicyRecord{}, lifecyclemodel.ErrPolicyExists
		}
		return lifecyclemodel.PolicyRecord{}, wrapStore(err)
	}
	return rec, nil
}

// Policy loads one policy version; an unknown pair is ErrPolicyNotFound.
// The registry is global system data behind the actor-kind wall: a
// non-service context sees no rows, and no rows is not-found.
func (s *Store) Policy(ctx context.Context, id lifecyclemodel.PolicyID, version int) (lifecyclemodel.PolicyRecord, error) {
	if err := ctx.Err(); err != nil {
		return lifecyclemodel.PolicyRecord{}, err
	}
	ctx, _, err := secured(ctx)
	if err != nil {
		return lifecyclemodel.PolicyRecord{}, err
	}
	var out lifecyclemodel.PolicyRecord
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		scanned, scanErr := scanPolicy(r.QueryRow(ctx, sqlSelectPolicy, uuidArg(id), version))
		if scanErr != nil {
			return notFound(scanErr, lifecyclemodel.ErrPolicyNotFound)
		}
		out = scanned
		return nil
	})
	if err != nil {
		return lifecyclemodel.PolicyRecord{}, wrapStore(err)
	}
	return out, nil
}

// ActivePolicies returns every policy version in force at the given time.
// The registry is global for service actors of every tenant; a non-service
// context sees no rows, and no rows is the empty list.
func (s *Store) ActivePolicies(ctx context.Context, at time.Time) ([]lifecyclemodel.PolicyRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, _, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	var out []lifecyclemodel.PolicyRecord
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlActivePolicies, at)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			scanned, scanErr := scanPolicy(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, scanned)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// ActivatePolicy appends the policy's next version with the new document
// and closes the predecessor's effective window, inside the caller's
// transaction. The fromVersion fence proves the caller saw the version it
// supersedes: a predecessor whose window already closed, or a next version
// that already exists, is ErrPolicyStale; an unknown policy is
// ErrPolicyNotFound. The new version inherits the policy's scope — the
// scope is the policy's identity; the document is what versions.
func (s *Store) ActivatePolicy(ctx context.Context, r persistence.Runner, id lifecyclemodel.PolicyID, fromVersion int, document []byte, by identity.PrincipalID, at time.Time) (lifecyclemodel.PolicyRecord, error) {
	if err := ctx.Err(); err != nil {
		return lifecyclemodel.PolicyRecord{}, err
	}
	ctx, _, err := securedService(ctx)
	if err != nil {
		return lifecyclemodel.PolicyRecord{}, err
	}
	if r == nil {
		return lifecyclemodel.PolicyRecord{}, nilRunner()
	}
	predecessor, err := scanPolicy(r.QueryRow(ctx, sqlSelectPolicy, uuidArg(id), fromVersion))
	if err != nil {
		return lifecyclemodel.PolicyRecord{}, notFound(err, lifecyclemodel.ErrPolicyNotFound)
	}
	affected, err := r.Exec(ctx, sqlClosePolicyWindow, uuidArg(id), fromVersion, at)
	if err != nil {
		return lifecyclemodel.PolicyRecord{}, wrapStore(err)
	}
	if affected == 0 {
		return lifecyclemodel.PolicyRecord{}, lifecyclemodel.ErrPolicyStale
	}
	next := lifecyclemodel.PolicyRecord{
		PolicyID:      id,
		Version:       fromVersion + 1,
		AppliesShape:  predecessor.AppliesShape,
		AppliesTenant: predecessor.AppliesTenant,
		AppliesValue:  predecessor.AppliesValue,
		Document:      document,
		EffectiveFrom: at,
		State:         lifecyclemodel.PolicyActive,
		CreatedBy:     by,
		CreatedAt:     at,
	}
	if err := next.Validate(); err != nil {
		return lifecyclemodel.PolicyRecord{}, refusesShape(err)
	}
	if _, err := r.Exec(ctx, sqlInsertPolicy,
		uuidArg(next.PolicyID), next.Version, string(next.AppliesShape),
		nullableTenant(next.AppliesTenant), next.AppliesValue, next.Document,
		next.EffectiveFrom, nullableTime(next.EffectiveTo), string(next.State),
		uuidArg(next.CreatedBy), next.CreatedAt); err != nil {
		if isUniqueOn(err, constraintPolicyKey) {
			return lifecyclemodel.PolicyRecord{}, lifecyclemodel.ErrPolicyStale
		}
		return lifecyclemodel.PolicyRecord{}, wrapStore(err)
	}
	return next, nil
}

// InsertLifecycleRecord appends one transition history row — one row per
// state entry; a new state is a new row, and history is never edited. The
// trigger coupling is proved above the database.
func (s *Store) InsertLifecycleRecord(ctx context.Context, r persistence.Runner, rec lifecyclemodel.LifecycleRecord) (lifecyclemodel.LifecycleRecord, error) {
	if err := ctx.Err(); err != nil {
		return lifecyclemodel.LifecycleRecord{}, err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return lifecyclemodel.LifecycleRecord{}, err
	}
	if r == nil {
		return lifecyclemodel.LifecycleRecord{}, nilRunner()
	}
	if rec.Tenant != sec.Tenant() {
		return lifecyclemodel.LifecycleRecord{}, wrongTenant()
	}
	if err := rec.Validate(); err != nil {
		return lifecyclemodel.LifecycleRecord{}, refusesShape(err)
	}
	if _, err := r.Exec(ctx, sqlInsertLifecycleRecord,
		uuidArg(rec.ID), uuidArg(rec.Tenant), uuidArg(rec.Object),
		string(rec.State), rec.EnteredAt, string(rec.TriggerKind),
		rec.TriggerRef, rec.TriggerRule, nullablePolicy(rec.PolicyRef),
		rec.PolicyVersion); err != nil {
		return lifecyclemodel.LifecycleRecord{}, wrapStore(err)
	}
	return rec, nil
}

// RecordsByObject returns one object's transition history, newest state
// entry first. A foreign tenant's question answers the empty list.
func (s *Store) RecordsByObject(ctx context.Context, tenant identity.TenantID, object objectRef) ([]lifecyclemodel.LifecycleRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if tenant != sec.Tenant() {
		return nil, wrongTenant()
	}
	var out []lifecyclemodel.LifecycleRecord
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlSelectRecordsByObject, uuidArg(tenant), uuidArg(object))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			scanned, scanErr := scanLifecycleRecord(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, scanned)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// ClaimDueTransitions locks and returns the tenant's sweeper candidates
// inside the caller's transaction: rows in the active or dormant states,
// oldest entry first, bounded by the limit, locked FOR UPDATE SKIP LOCKED
// so a concurrent sweep skips whatever this transaction holds. A
// non-positive limit is the empty claim. The claim writes nothing — the
// engine applies the policy math to the candidates and appends the events
// in the same transaction the lock lives in.
func (s *Store) ClaimDueTransitions(ctx context.Context, r persistence.Runner, tenant identity.TenantID, limit int) ([]lifecyclemodel.LifecycleRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, nilRunner()
	}
	if tenant != sec.Tenant() {
		return nil, wrongTenant()
	}
	if limit <= 0 {
		return nil, nil
	}
	var out []lifecyclemodel.LifecycleRecord
	rows, err := r.Query(ctx, sqlClaimDueTransitions, uuidArg(tenant), limit)
	if err != nil {
		return nil, wrapStore(err)
	}
	defer rows.Close()
	for rows.Next() {
		scanned, scanErr := scanLifecycleRecord(rows)
		if scanErr != nil {
			return nil, wrapStore(scanErr)
		}
		out = append(out, scanned)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// AppendEvent appends one event row, enforcing the per-object sequence
// inside the caller's transaction: the presented sequence must be the last
// plus one, and a collision — a stale presentation or a concurrent
// append's unique violation — is the retryable ErrSeqConflict. The emit
// guard runs above the insert: a reserved event type is refused by the
// model's validation before any SQL, and the database CHECK refuses the
// row again underneath.
func (s *Store) AppendEvent(ctx context.Context, r persistence.Runner, rec lifecyclemodel.EventRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return err
	}
	if r == nil {
		return nilRunner()
	}
	if rec.Tenant != sec.Tenant() {
		return wrongTenant()
	}
	if err := rec.Validate(); err != nil {
		return refusesShape(err)
	}
	var last int
	if err := r.QueryRow(ctx, sqlLatestSeq, uuidArg(rec.Tenant), nullableObject(rec.Object)).Scan(&last); err != nil {
		return wrapStore(err)
	}
	// The store assigns the sequence: a caller presenting the zero value
	// asks for the next number; a caller presenting a number (the replay
	// path) is checked against the log's own latest, and a collision is the
	// retryable sequence conflict.
	if rec.Seq == 0 {
		rec.Seq = last + 1
	}
	if rec.Seq != last+1 {
		return lifecyclemodel.ErrSeqConflict
	}
	if _, err := r.Exec(ctx, sqlInsertEvent,
		uuidArg(rec.ID), uuidArg(rec.Tenant), nullableObject(rec.Object),
		rec.Seq, string(rec.Type), rec.PayloadVersion, rec.Payload,
		rec.OccurredAt, rec.RecordedAt, rec.Correlation); err != nil {
		if isUniqueOn(err, constraintEventSeq) {
			return lifecyclemodel.ErrSeqConflict
		}
		return wrapStore(err)
	}
	return nil
}

// EventsByObject replays one object's history in sequence order after the
// exclusive cursor; a foreign tenant's question answers the empty list.
func (s *Store) EventsByObject(ctx context.Context, tenant identity.TenantID, object objectRef, after int, limit int) ([]lifecyclemodel.EventRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if tenant != sec.Tenant() {
		return nil, wrongTenant()
	}
	if limit <= 0 {
		return nil, nil
	}
	var out []lifecyclemodel.EventRecord
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlEventsByObject, uuidArg(tenant), uuidArg(object), after, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			scanned, scanErr := scanEvent(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, scanned)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// EventsByType returns the tenant's events of one type in identifier order
// after the exclusive cursor; a foreign tenant's question answers the
// empty list.
func (s *Store) EventsByType(ctx context.Context, tenant identity.TenantID, eventType lifecyclemodel.EventType, after lifecyclemodel.EventID, limit int) ([]lifecyclemodel.EventRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if tenant != sec.Tenant() {
		return nil, wrongTenant()
	}
	if limit <= 0 {
		return nil, nil
	}
	var out []lifecyclemodel.EventRecord
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlEventsByType, uuidArg(tenant), string(eventType), uuidArg(after), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			scanned, scanErr := scanEvent(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, scanned)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// CountEvents counts one tenant's event rows — the log's depth. The log
// answers service actors only, and a foreign tenant's question sees the
// same nothing a missing row would show.
func (s *Store) CountEvents(ctx context.Context, tenant identity.TenantID) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return 0, err
	}
	if tenant != sec.Tenant() {
		return 0, wrongTenant()
	}
	var count int64
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return r.QueryRow(ctx, sqlCountEvents, uuidArg(tenant)).Scan(&count)
	})
	if err != nil {
		return 0, wrapStore(err)
	}
	return count, nil
}

// CountStaleDerivations counts the tenant's derived objects carrying an
// invalidation event whose lineage edge is still live — the staleness
// gauge's input, the Conformance metric.
func (s *Store) CountStaleDerivations(ctx context.Context, tenant identity.TenantID) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return 0, err
	}
	if tenant != sec.Tenant() {
		return 0, wrongTenant()
	}
	var count int64
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return r.QueryRow(ctx, sqlCountStaleDerivations, uuidArg(tenant)).Scan(&count)
	})
	if err != nil {
		return 0, wrapStore(err)
	}
	return count, nil
}

// LatestSeq returns the object's last appended sequence number; zero for an
// object the log has never recorded.
func (s *Store) LatestSeq(ctx context.Context, tenant identity.TenantID, object objectRef) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return 0, err
	}
	if tenant != sec.Tenant() {
		return 0, wrongTenant()
	}
	var last int
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return r.QueryRow(ctx, sqlLatestSeq, uuidArg(tenant), uuidArg(object)).Scan(&last)
	})
	if err != nil {
		return 0, wrapStore(err)
	}
	return last, nil
}

// InsertLineage records one declared derivation edge at write time. The
// binding coupling is proved above the database.
func (s *Store) InsertLineage(ctx context.Context, r persistence.Runner, rec lifecyclemodel.LineageRecord) (lifecyclemodel.LineageRecord, error) {
	if err := ctx.Err(); err != nil {
		return lifecyclemodel.LineageRecord{}, err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return lifecyclemodel.LineageRecord{}, err
	}
	if r == nil {
		return lifecyclemodel.LineageRecord{}, nilRunner()
	}
	if rec.Tenant != sec.Tenant() {
		return lifecyclemodel.LineageRecord{}, wrongTenant()
	}
	if err := rec.Validate(); err != nil {
		return lifecyclemodel.LineageRecord{}, refusesShape(err)
	}
	if _, err := r.Exec(ctx, sqlInsertLineage,
		uuidArg(rec.ID), uuidArg(rec.Tenant), uuidArg(rec.DerivedObject),
		rec.DerivedVersion, uuidArg(rec.InputObject), rec.InputVersion,
		string(rec.BindingMode), rec.TransformKind, rec.TransformRun,
		rec.ValidFrom, nullableTime(rec.ValidTo)); err != nil {
		return lifecyclemodel.LineageRecord{}, wrapStore(err)
	}
	return rec, nil
}

// LiveEdgesByInput returns the live edges whose input is the given object:
// the invalidation fan-out's walk. A foreign tenant's question answers the
// empty list.
func (s *Store) LiveEdgesByInput(ctx context.Context, tenant identity.TenantID, input objectRef) ([]lifecyclemodel.LineageRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if tenant != sec.Tenant() {
		return nil, wrongTenant()
	}
	var out []lifecyclemodel.LineageRecord
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlLiveEdgesByInput, uuidArg(tenant), uuidArg(input))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			scanned, scanErr := scanLineage(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, scanned)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// EdgesByDerived returns one derived object's edges, live and closed. A
// foreign tenant's question answers the empty list.
func (s *Store) EdgesByDerived(ctx context.Context, tenant identity.TenantID, derived objectRef) ([]lifecyclemodel.LineageRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if tenant != sec.Tenant() {
		return nil, wrongTenant()
	}
	var out []lifecyclemodel.LineageRecord
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlEdgesByDerived, uuidArg(tenant), uuidArg(derived))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			scanned, scanErr := scanLineage(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, scanned)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// CloseEdge closes one live edge with its supersession time; an absent or
// already-closed edge is ErrLineageNotFound, and the history stays.
func (s *Store) CloseEdge(ctx context.Context, r persistence.Runner, tenant identity.TenantID, id lifecyclemodel.LineageEdgeID, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, sec, err := securedService(ctx)
	if err != nil {
		return err
	}
	if r == nil {
		return nilRunner()
	}
	if tenant != sec.Tenant() {
		return wrongTenant()
	}
	affected, err := r.Exec(ctx, sqlCloseEdge, uuidArg(id), uuidArg(tenant), at)
	if err != nil {
		return wrapStore(err)
	}
	if affected == 0 {
		return lifecyclemodel.ErrLineageNotFound
	}
	return nil
}

// InsertRecoveryRecord records one recovery run. The outcome coupling is
// proved above the database.
func (s *Store) InsertRecoveryRecord(ctx context.Context, r persistence.Runner, rec lifecyclemodel.RecoveryRecord) (lifecyclemodel.RecoveryRecord, error) {
	if err := ctx.Err(); err != nil {
		return lifecyclemodel.RecoveryRecord{}, err
	}
	ctx, _, err := securedService(ctx)
	if err != nil {
		return lifecyclemodel.RecoveryRecord{}, err
	}
	if r == nil {
		return lifecyclemodel.RecoveryRecord{}, nilRunner()
	}
	if err := rec.Validate(); err != nil {
		return lifecyclemodel.RecoveryRecord{}, refusesShape(err)
	}
	if _, err := r.Exec(ctx, sqlInsertRecovery,
		uuidArg(rec.ID), string(rec.ManifestKind), rec.Manifest,
		rec.StartedAt, nullableTime(rec.FinishedAt), string(rec.Outcome),
		rec.EvidenceRef); err != nil {
		return lifecyclemodel.RecoveryRecord{}, wrapStore(err)
	}
	return rec, nil
}

// RecoveryRecord loads one recovery run's record; an unknown one is
// ErrRecoveryNotFound. The registry is global system data behind the
// actor-kind wall: a non-service context sees no rows, and no rows is
// not-found.
func (s *Store) RecoveryRecord(ctx context.Context, id lifecyclemodel.RecoveryID) (lifecyclemodel.RecoveryRecord, error) {
	if err := ctx.Err(); err != nil {
		return lifecyclemodel.RecoveryRecord{}, err
	}
	ctx, _, err := secured(ctx)
	if err != nil {
		return lifecyclemodel.RecoveryRecord{}, err
	}
	var out lifecyclemodel.RecoveryRecord
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		scanned, scanErr := scanRecovery(r.QueryRow(ctx, sqlSelectRecovery, uuidArg(id)))
		if scanErr != nil {
			return notFound(scanErr, lifecyclemodel.ErrRecoveryNotFound)
		}
		out = scanned
		return nil
	})
	if err != nil {
		return lifecyclemodel.RecoveryRecord{}, wrapStore(err)
	}
	return out, nil
}

// FinishRecoveryRecord finishes one running record with a terminal
// outcome, its finish time and its evidence reference; an unknown or
// already-finished record is ErrRecoveryNotFound. The database's outcome
// coupling CHECK evaluates the finished row, so a terminal update without
// its facts is refused underneath as the second wall.
func (s *Store) FinishRecoveryRecord(ctx context.Context, r persistence.Runner, id lifecyclemodel.RecoveryID, outcome lifecyclemodel.RecoveryOutcome, finishedAt time.Time, evidence string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, _, err := securedService(ctx)
	if err != nil {
		return err
	}
	if r == nil {
		return nilRunner()
	}
	if !outcome.Terminal() {
		return refusesShape(errShapeRecoveryOutcome)
	}
	if finishedAt.IsZero() || evidence == "" {
		return refusesShape(errShapeRecoveryFinish)
	}
	affected, err := r.Exec(ctx, sqlFinishRecovery, uuidArg(id), string(outcome), finishedAt, evidence)
	if err != nil {
		return wrapStore(err)
	}
	if affected == 0 {
		return lifecyclemodel.ErrRecoveryNotFound
	}
	return nil
}

// The store's own integrity couplings, refused with the record-shape fault
// and phrased as fixed technical sentences, never content: each names the
// rule the database's constraints enforce for the same row.
var (
	errShapeRecoveryOutcome = errors.New("lifecycle pgstore: only a terminal outcome finishes a recovery record")
	errShapeRecoveryFinish  = errors.New("lifecycle pgstore: a finished recovery record carries its finish time and its evidence")
)

// objectRef names an object by the objectstore's identifier: the shared
// subject of both planes. It is an alias, so the contract reads in the
// owner's own words while the type stays the objectstore's.
type objectRef = objectstore.ObjectID

// objectstoreObject renders a scanned object identifier in the objectstore's
// own type. An absent identifier scans as the zero object — the tenant-level
// audit fact's shape.
func objectstoreObject(id pgtype.UUID) objectstore.ObjectID {
	return objectstore.ObjectID(id.Bytes)
}

// objectstoreState renders a scanned lifecycle state in the objectstore's
// own vocabulary: the shared word set both packages — and the database
// CHECK — agree on.
func objectstoreState(state string) objectstore.ObjectState {
	return objectstore.ObjectState(state)
}

// scanPolicy scans one policy version row.
func scanPolicy(row pgx.Row) (lifecyclemodel.PolicyRecord, error) {
	var (
		id            pgtype.UUID
		version       int
		shape         string
		tenant        pgtype.UUID
		value         string
		document      []byte
		effectiveFrom time.Time
		effectiveTo   *time.Time
		state         string
		createdBy     pgtype.UUID
		createdAt     time.Time
	)
	if err := row.Scan(&id, &version, &shape, &tenant, &value, &document,
		&effectiveFrom, &effectiveTo, &state, &createdBy, &createdAt); err != nil {
		return lifecyclemodel.PolicyRecord{}, err
	}
	out := lifecyclemodel.PolicyRecord{
		PolicyID:      lifecyclemodel.PolicyID(id.Bytes),
		Version:       version,
		AppliesShape:  lifecyclemodel.PolicyAppliesShape(shape),
		AppliesValue:  value,
		Document:      document,
		EffectiveFrom: effectiveFrom,
		State:         lifecyclemodel.PolicyState(state),
		CreatedBy:     identity.PrincipalID(createdBy.Bytes),
		CreatedAt:     createdAt,
	}
	if tenant.Valid {
		out.AppliesTenant = identity.TenantID(tenant.Bytes)
	}
	if effectiveTo != nil {
		out.EffectiveTo = *effectiveTo
	}
	return out, nil
}

// scanLifecycleRecord scans one transition history row.
func scanLifecycleRecord(row pgx.Row) (lifecyclemodel.LifecycleRecord, error) {
	var (
		id            pgtype.UUID
		tenant        pgtype.UUID
		object        pgtype.UUID
		state         string
		enteredAt     time.Time
		triggerKind   string
		triggerRef    string
		triggerRule   string
		policyID      pgtype.UUID
		policyVersion int
	)
	if err := row.Scan(&id, &tenant, &object, &state, &enteredAt,
		&triggerKind, &triggerRef, &triggerRule, &policyID, &policyVersion); err != nil {
		return lifecyclemodel.LifecycleRecord{}, err
	}
	out := lifecyclemodel.LifecycleRecord{
		ID:            lifecyclemodel.LifecycleRecordID(id.Bytes),
		Tenant:        identity.TenantID(tenant.Bytes),
		Object:        objectstoreObject(object),
		State:         objectstoreState(state),
		EnteredAt:     enteredAt,
		TriggerKind:   lifecyclemodel.TriggerKind(triggerKind),
		TriggerRef:    triggerRef,
		TriggerRule:   triggerRule,
		PolicyVersion: policyVersion,
	}
	if policyID.Valid {
		out.PolicyRef = lifecyclemodel.PolicyID(policyID.Bytes)
	}
	return out, nil
}

// scanEvent scans one event row. A NULL object scans as the zero object —
// the tenant-level audit fact's shape.
func scanEvent(row pgx.Row) (lifecyclemodel.EventRecord, error) {
	var (
		eventID        pgtype.UUID
		tenant         pgtype.UUID
		object         pgtype.UUID
		seq            int
		eventType      string
		payloadVersion int
		payload        []byte
		occurredAt     time.Time
		recordedAt     time.Time
		correlation    string
	)
	if err := row.Scan(&eventID, &tenant, &object, &seq, &eventType,
		&payloadVersion, &payload, &occurredAt, &recordedAt, &correlation); err != nil {
		return lifecyclemodel.EventRecord{}, err
	}
	return lifecyclemodel.EventRecord{
		ID:             lifecyclemodel.EventID(eventID.Bytes),
		Tenant:         identity.TenantID(tenant.Bytes),
		Object:         objectstoreObject(object),
		Seq:            seq,
		Type:           lifecyclemodel.EventType(eventType),
		PayloadVersion: payloadVersion,
		Payload:        payload,
		OccurredAt:     occurredAt,
		RecordedAt:     recordedAt,
		Correlation:    correlation,
	}, nil
}

// scanLineage scans one lineage edge row. A NULL valid_to scans as the
// zero time — the live edge's shape.
func scanLineage(row pgx.Row) (lifecyclemodel.LineageRecord, error) {
	var (
		id             pgtype.UUID
		tenant         pgtype.UUID
		derivedObject  pgtype.UUID
		derivedVersion int
		inputObject    pgtype.UUID
		inputVersion   int
		bindingMode    string
		transformKind  string
		transformRun   string
		validFrom      time.Time
		validTo        *time.Time
	)
	if err := row.Scan(&id, &tenant, &derivedObject, &derivedVersion,
		&inputObject, &inputVersion, &bindingMode, &transformKind,
		&transformRun, &validFrom, &validTo); err != nil {
		return lifecyclemodel.LineageRecord{}, err
	}
	out := lifecyclemodel.LineageRecord{
		ID:             lifecyclemodel.LineageEdgeID(id.Bytes),
		Tenant:         identity.TenantID(tenant.Bytes),
		DerivedObject:  objectstoreObject(derivedObject),
		DerivedVersion: derivedVersion,
		InputObject:    objectstoreObject(inputObject),
		InputVersion:   inputVersion,
		BindingMode:    lifecyclemodel.BindingMode(bindingMode),
		TransformKind:  transformKind,
		TransformRun:   transformRun,
		ValidFrom:      validFrom,
	}
	if validTo != nil {
		out.ValidTo = *validTo
	}
	return out, nil
}

// scanRecovery scans one recovery record row. A NULL finish scans as the
// zero time — the running record's shape.
func scanRecovery(row pgx.Row) (lifecyclemodel.RecoveryRecord, error) {
	var (
		id           pgtype.UUID
		manifestKind string
		manifest     []byte
		startedAt    time.Time
		finishedAt   *time.Time
		outcome      string
		evidenceRef  string
	)
	if err := row.Scan(&id, &manifestKind, &manifest, &startedAt,
		&finishedAt, &outcome, &evidenceRef); err != nil {
		return lifecyclemodel.RecoveryRecord{}, err
	}
	out := lifecyclemodel.RecoveryRecord{
		ID:           lifecyclemodel.RecoveryID(id.Bytes),
		ManifestKind: lifecyclemodel.ManifestKind(manifestKind),
		Manifest:     manifest,
		StartedAt:    startedAt,
		Outcome:      lifecyclemodel.RecoveryOutcome(outcome),
		EvidenceRef:  evidenceRef,
	}
	if finishedAt != nil {
		out.FinishedAt = *finishedAt
	}
	return out, nil
}

// uuidArg converts a record identifier into the driver's uuid value.
func uuidArg(id [16]byte) pgtype.UUID {
	return pgtype.UUID{Bytes: id, Valid: true}
}

// nullableObject converts an object identifier into the driver's nullable
// uuid value: the zero object is the tenant-level audit fact's NULL.
func nullableObject(id objectRef) any {
	if id.IsZero() {
		return nil
	}
	return uuidArg(id)
}

// nullableTenant converts a tenant identifier into the driver's nullable
// uuid value: the scope coupling leaves the column NULL for every shape
// but the tenant shape.
func nullableTenant(id identity.TenantID) any {
	if id.IsZero() {
		return nil
	}
	return uuidArg(id)
}

// nullablePolicy converts a policy reference into the driver's nullable
// uuid value: only a policy trigger carries one.
func nullablePolicy(id lifecyclemodel.PolicyID) any {
	if id.IsZero() {
		return nil
	}
	return uuidArg(id)
}

// nullableTime converts a window bound into the driver's nullable
// timestamptz value: the zero time is the open bound.
func nullableTime(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at
}

// nilRunner builds the nil-Runner fault with its fixed detail: a write
// without the caller's transaction is a programming defect, never a nil
// interface panic.
func nilRunner() error {
	return faults.New(faults.CategoryValidation, codeNilRunner, detailNilRunner)
}

// wrongTenant builds the wrong-tenant fault with its fixed detail.
func wrongTenant() error {
	return faults.New(faults.CategoryAuthorization, codeWrongTenant, detailWrongTenant)
}

// refusesShape classifies one record-shape refusal: the model's Validate
// proof or one of the store's own integrity couplings failed, and the same
// row would be refused by the database's constraints.
func refusesShape(err error) error {
	return faults.Wrap(err, faults.CategoryValidation, codeRecordShape, detailRecordShape)
}

// isUniqueOn reports whether the error is PostgreSQL's unique-constraint
// violation for the named constraint anywhere in its chain, so the exists
// and conflict sentinels map exactly the constraint they mean.
func isUniqueOn(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == codePGUniqueViolation && pgErr.ConstraintName == constraint
}

// wrapStore passes the lifecyclemodel sentinels, the caller's context
// cancellation and every already-classified fault through verbatim,
// translates database-named failures through the persistence table (the one
// place SQLSTATEs become the shared fault model), and wraps every other
// failure as a dependency fault with a fixed technical detail; the
// underlying error stays reachable through Unwrap only, never through the
// rendered text.
func wrapStore(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, lifecyclemodel.ErrPolicyNotFound) ||
		errors.Is(err, lifecyclemodel.ErrPolicyExists) ||
		errors.Is(err, lifecyclemodel.ErrPolicyStale) ||
		errors.Is(err, lifecyclemodel.ErrSeqConflict) ||
		errors.Is(err, lifecyclemodel.ErrLineageNotFound) ||
		errors.Is(err, lifecyclemodel.ErrRecoveryNotFound) {
		return err
	}
	var fault *faults.Fault
	if errors.As(err, &fault) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if translated := persistence.Translate(err); translated != err {
		return translated
	}
	return faults.Wrap(err, faults.CategoryDependency, codeStoreFault, detailStoreFault)
}
