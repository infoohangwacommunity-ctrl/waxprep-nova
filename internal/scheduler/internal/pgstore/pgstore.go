// Package pgstore implements the schedule-model store contract over
// PostgreSQL through the shared persistence pool. It implements the storage
// part of the responsibility line "Scheduling: owns schedules, the
// composable time grammar, occurrence records and recovery of missed runs"
// from docs/ARCHITECTURE.md, for the internal/scheduler tree.
//
// It does not own: schedule policy (internal/scheduler owns validation,
// firing and recovery), connection and migration mechanics
// (internal/persistence owns the pool; this package declares only its own
// tables through one migration), or any interpretation of a revision's
// instruction — the opaque model-derived content is stored and loaded
// exactly as the governed reveal returned it, and never branched on.
//
// Concurrency guarantees: the firing transaction locks the schedule row and
// matches the caller's expected next due, so two servers can never fire one
// due time twice; schedule plus due time is unique; state transitions carry
// the owner and refuse a wrong one; a wrong owner is indistinguishable from
// a missing record. The schedmodel sentinels are returned verbatim;
// unexpected database failures are wrapped as SCHED-STORE-FAULT with the
// cause reachable only through Unwrap.
//
// The grammar package is not a declared dependency of this store: rule sets
// cross the persistence boundary through the record contract's own typed
// values, encoded with the versioned representation the grammar defines,
// and the stored version is proven against the version every fresh encoding
// carries — the same check the grammar's decoder applies, reached without
// importing the grammar.
package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/schedmodel"
)

// Fault codes and details for the store's own failures, fixed technical
// strings inside the scheduler taxonomy.
const (
	codeNilPool          = "SCHED-NIL-POOL"
	codeStoreFault       = "SCHED-STORE-FAULT"
	codeRevealDenied     = "SCHED-REVEAL-DENIED"
	codeStateConflict    = "SCHED-STATE-CONFLICT"
	codeOccurrenceStale  = "SCHED-OCCURRENCE-STALE"
	codeRevisionMismatch = "SCHED-REVISION-MISMATCH"
	codeDuplicateRecord  = "SCHED-DUPLICATE-RECORD"
	codeRulesDecode      = "SCHED-RULES-DECODE"
	codeRulesVersion     = "SCHED-RULES-VERSION"

	detailNilPool          = "the schedule store requires the shared persistence pool; the pool owns connections and migrations"
	detailStoreFault       = "the schedule store could not complete the operation"
	detailRevealDenied     = "the governed reveal denied the instruction; the store persists only what the reveal returned"
	detailStateConflict    = "the schedule's state does not allow the requested transition"
	detailOccurrenceStale  = "the occurrence already moved past the requested transition"
	detailRevisionMismatch = "the revision does not belong to the schedule it was offered with"
	detailRulesDecode      = "the stored rule set could not be decoded"
	detailRulesVersion     = "the stored rule-set version is unknown to this build"
	detailDuplicateRecord  = "a record with the same identifier already exists in the store"
)

// PostgreSQL's unique-constraint violation, and the two constraint names this
// store maps to its sentinels: the occurrence due-time uniqueness and the
// revision number uniqueness.
const (
	codePGUniqueViolation = "23505"
	constraintDueUnique   = "schedule_occurrences_schedule_id_due_key"
	constraintRevisionPK  = "schedule_revisions_pkey"
	constraintSchedulePK  = "schedule_records_pkey"
)

// migrationSchedulerV1 is the exact, only schema this store owns: schedule
// records with their owner and due indexes, append-only revisions cascaded
// to them, and occurrences unique per schedule and due time with the
// recovery and prune indexes. It never changes in place; a later shape is a
// later migration version.
const migrationSchedulerV1 = `CREATE TABLE schedule_records (
    id uuid PRIMARY KEY,
    owner text NOT NULL,
    state text NOT NULL,
    revision_number integer NOT NULL,
    next_due timestamptz NOT NULL,
    fired_count integer NOT NULL,
    skipped_count integer NOT NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);
CREATE INDEX schedule_records_owner ON schedule_records (owner);
CREATE INDEX schedule_records_due ON schedule_records (next_due) WHERE state = 'active';
CREATE TABLE schedule_revisions (
    schedule_id uuid NOT NULL REFERENCES schedule_records (id) ON DELETE CASCADE,
    number integer NOT NULL,
    zone_name text NOT NULL,
    rules_json jsonb NOT NULL,
    instruction text NOT NULL,
    missed_policy text NOT NULL,
    overlap_policy text NOT NULL,
    usefulness_interval bigint NOT NULL,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (schedule_id, number)
);
CREATE TABLE schedule_occurrences (
    id uuid PRIMARY KEY,
    schedule_id uuid NOT NULL REFERENCES schedule_records (id) ON DELETE CASCADE,
    revision_number integer NOT NULL,
    due timestamptz NOT NULL,
    state text NOT NULL,
    skip_reason text NOT NULL,
    created_at timestamptz NOT NULL,
    dispatched_at timestamptz NOT NULL,
    UNIQUE (schedule_id, due)
);
CREATE INDEX schedule_occurrences_recoverable ON schedule_occurrences (created_at)
    WHERE state = 'recorded';
CREATE INDEX schedule_occurrences_prune ON schedule_occurrences (created_at);`

// scheduleColumns is the fixed column list of schedule_records, in one place
// so every read returns the full record the same way.
const scheduleColumns = "id, owner, state, revision_number, next_due, " +
	"fired_count, skipped_count, created_at, updated_at"

// occurrenceColumns is the fixed column list of schedule_occurrences.
const occurrenceColumns = "id, schedule_id, revision_number, due, state, " +
	"skip_reason, created_at, dispatched_at"

// Statement names, all SQL as named constants.
const (
	sqlInsertSchedule = `INSERT INTO schedule_records (` + scheduleColumns + `)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`

	sqlInsertRevision = `INSERT INTO schedule_revisions
(schedule_id, number, zone_name, rules_json, instruction, missed_policy,
 overlap_policy, usefulness_interval, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())`

	sqlGetSchedule = `SELECT ` + scheduleColumns + ` FROM schedule_records WHERE id = $1`

	sqlGetOwnedSchedule = `SELECT ` + scheduleColumns + ` FROM schedule_records
WHERE id = $1 AND owner = $2`

	sqlListByOwner = `SELECT ` + scheduleColumns + ` FROM schedule_records
WHERE owner = $1 ORDER BY created_at DESC, id ASC LIMIT $2`

	sqlCountActiveByOwner = `SELECT count(*) FROM schedule_records
WHERE owner = $1 AND state = 'active'`

	sqlCountRevisionsSince = `SELECT count(*)
FROM schedule_revisions r JOIN schedule_records s ON s.id = r.schedule_id
WHERE s.owner = $1 AND r.created_at > $2`

	sqlAppendLock = `SELECT state FROM schedule_records WHERE id = $1 FOR UPDATE`

	sqlAppendRevisionUpdate = `UPDATE schedule_records
SET revision_number = $2, next_due = $3, updated_at = now()
WHERE id = $1`

	sqlPause = `UPDATE schedule_records
SET state = 'paused', updated_at = now()
WHERE id = $1 AND owner = $2 AND state = 'active'`

	sqlResume = `UPDATE schedule_records
SET state = 'active', next_due = $3, updated_at = now()
WHERE id = $1 AND owner = $2 AND state = 'paused'`

	sqlCancel = `UPDATE schedule_records
SET state = 'cancelled', updated_at = now()
WHERE id = $1 AND owner = $2 AND state IN ('active', 'paused')`

	sqlComplete = `UPDATE schedule_records
SET state = 'completed', updated_at = now()
WHERE id = $1 AND state = 'active'`

	sqlSkipRecordedOccurrences = `UPDATE schedule_occurrences
SET state = 'skipped', skip_reason = 'schedule-ended'
WHERE schedule_id = $1 AND state = 'recorded'`

	sqlBumpSkippedCount = `UPDATE schedule_records
SET skipped_count = skipped_count + $2, updated_at = now()
WHERE id = $1`

	sqlScheduleStateOwned = `SELECT 1 FROM schedule_records WHERE id = $1 AND owner = $2`

	sqlScheduleExists = `SELECT 1 FROM schedule_records WHERE id = $1`

	sqlFireLock = `SELECT state, next_due FROM schedule_records WHERE id = $1 FOR UPDATE`

	sqlInsertOccurrence = `INSERT INTO schedule_occurrences (` + occurrenceColumns + `)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`

	sqlFireUpdateSchedule = `UPDATE schedule_records
SET next_due = $2, updated_at = now()
WHERE id = $1`

	sqlMarkDispatchedTransition = `UPDATE schedule_occurrences
SET state = 'dispatched', dispatched_at = $2
WHERE id = $1 AND state = 'recorded'
RETURNING schedule_id`

	sqlMarkDispatchedRefresh = `UPDATE schedule_occurrences
SET dispatched_at = $2 WHERE id = $1 AND state = 'dispatched'`

	sqlBumpFiredCount = `UPDATE schedule_records
SET fired_count = fired_count + 1, updated_at = now()
WHERE id = $1`

	sqlOccurrenceState = `SELECT state FROM schedule_occurrences WHERE id = $1`

	sqlMarkSkippedTransition = `UPDATE schedule_occurrences
SET state = 'skipped', skip_reason = $2
WHERE id = $1 AND state = 'recorded'
RETURNING schedule_id`

	sqlOccurrenceDetail = `SELECT state, skip_reason FROM schedule_occurrences WHERE id = $1`

	sqlFindDue = `SELECT ` + scheduleColumns + ` FROM schedule_records
WHERE state = 'active' AND next_due <= $1
ORDER BY next_due, id LIMIT $2`

	sqlFindRecoverable = `SELECT ` + occurrenceColumns + ` FROM schedule_occurrences
WHERE state = 'recorded' AND created_at <= $1
ORDER BY created_at, id LIMIT $2`

	sqlOccurrenceStates = `SELECT state, count(*) FROM schedule_occurrences
WHERE schedule_id = $1 GROUP BY state`

	sqlRecalculateDue = `UPDATE schedule_records
SET next_due = $2, updated_at = now()
WHERE id = $1 AND state = 'active' AND next_due <> $2`

	sqlPruneOccurrences = `DELETE FROM schedule_occurrences
WHERE id IN (SELECT id FROM schedule_occurrences WHERE created_at < $1 AND state IN ('dispatched','skipped') LIMIT $2)`

	sqlPruneEnded = `DELETE FROM schedule_records
WHERE id IN (SELECT id FROM schedule_records
    WHERE state IN ('completed', 'cancelled') AND updated_at < $1 LIMIT $2)`

	sqlDeleteAllByOwner = `DELETE FROM schedule_records WHERE owner = $1`

	sqlGetRevision = `SELECT schedule_id, number, zone_name, rules_json, instruction,
missed_policy, overlap_policy, usefulness_interval, created_at
FROM schedule_revisions WHERE schedule_id = $1 AND number = $2`
)

// Store is the PostgreSQL schedmodel.Store over the shared pool. The zero
// value is not usable; New constructs it. The governed reveal access is held
// for the lifetime of the store and consulted exactly when a revision's
// instruction must be persisted.
//
// The store carries the scheduler service principal's security stamp — the
// Stage 07 row-level security discipline. Every statement it runs executes
// inside a stamped transaction: the stamp is transaction-local, so it dies
// with every transaction and no later borrower of a pooled connection can
// inherit another principal's identity. A context that already carries its
// own stamp (a rehydrated subject context) keeps it: the subject's scoping
// overrides the maintenance identity, never the other way around.
type Store struct {
	pool   *persistence.Pool
	access *provenance.Access
	stamp  persistence.Stamp
}

// New constructs the store over a started pool with the scheduler service
// principal's security stamp. A nil pool or an incomplete stamp is a
// construction fault: the store owns no connection logic of its own, and a
// store that cannot say who is asking cannot run row-level-security
// statements at all. The access may be nil in deployments that never persist
// instructions through this store, but a reveal without it fails closed.
func New(pool *persistence.Pool, access *provenance.Access, stamp persistence.Stamp) (*Store, error) {
	if pool == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilPool, detailNilPool)
	}
	if err := stamp.Validate(); err != nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilStamp, detailNilStamp)
	}
	return &Store{pool: pool, access: access, stamp: stamp}, nil
}

// codeNilStamp is the incomplete-stamp construction fault.
const codeNilStamp = "SCHED-NIL-STAMP"

// detailNilStamp is its fixed technical detail.
const detailNilStamp = "the schedule store requires the scheduler service principal's security stamp; row-level-security statements cannot run without one"

// stampCtx returns the context with the store's service stamp attached. The
// store stamps as its own service principal, always: a stamp the caller
// carried is overwritten, never trusted, because stamps are transport the
// caller cannot be allowed to choose — the rehydrated subject path Stage 14
// will wire arrives through the identity package's constructors, which will
// extend this method deliberately, not through a caller's arbitrary ctx.
func (s *Store) stampCtx(ctx context.Context) context.Context {
	return persistence.WithStamp(ctx, s.stamp)
}

// stampTx runs fn inside one transaction whose context carries the security
// stamp: the row-level security policies read the transaction-local session
// variables the stamp writes, so every schedule statement runs inside its
// tenant and principal walls. Single-statement operations run through this
// helper as one-statement transactions; the multi-statement operations call
// WithTx on the stamped context directly.
func (s *Store) stampTx(ctx context.Context, fn func(ctx context.Context, r persistence.Runner) error) error {
	return s.pool.WithRunnerTx(s.stampCtx(ctx), fn)
}

// Migrations returns this store's three schema steps — versions 2, 4 and
// 12 — applied by the pool's migration runner as part of the composition
// root's approved list. Version 2 creates the tables and their indexes;
// version 4 adds the integrity constraints; version 12 is the Stage 07
// tenant step: the tenant dimension, the row-level security policies and
// their enforcement. The owner is this stage's package tree and the
// compatibility is declared, so the history and the registry both carry
// them.
func Migrations() []persistence.Migration {
	return []persistence.Migration{
		migrationSchedulerStepV1,
		migrationSchedulerStepV2,
		migrationSchedulerStepV3,
	}
}

// The schema steps as named declarations, one per step, exactly the jobs
// store's pattern: the migration list is assembled from named values, never
// from inline literals.
var (
	migrationSchedulerStepV1 = persistence.Migration{
		Version:       2,
		Name:          migrationNameV1,
		Owner:         ownerScheduler,
		SQL:           migrationSchedulerV1,
		Compatibility: persistence.CompatibilityCompatible,
	}
	migrationSchedulerStepV2 = persistence.Migration{
		Version:       4,
		Name:          migrationNameV2,
		Owner:         ownerScheduler,
		SQL:           migrationSchedulerV2,
		Compatibility: persistence.CompatibilityCompatible,
	}
	migrationSchedulerStepV3 = persistence.Migration{
		Version:       12,
		Name:          migrationNameV3,
		Owner:         ownerScheduler,
		SQL:           migrationSchedulerV3,
		Compatibility: persistence.CompatibilityCompatible,
	}
)

// The steps' names, named constants so the declarations carry no inline
// vocabulary.
const (
	migrationNameV1 = "scheduler-v1"
	migrationNameV2 = "scheduler-v2-integrity"
	migrationNameV3 = "scheduler-v3-tenant-isolation"
)

// migrationSchedulerV3 is the Stage 07 tenant step: every schedule row gains
// the tenant dimension — backfilled to the platform tenant, whose fixed
// identifier the identity migrations seed — and the row-level security
// policies that make the tenant and owner walls the database's own law. The
// service policy grants the scheduler's service principal full access inside
// its tenant, which is how the existing engine keeps working under the new
// law; the owner policy grants a principal access to the schedules it owns,
// which is the Stage 10/14 guarantee installed before those stages build on
// it. Policies are in the InitPlan form — the setting sits inside a
// sub-select — and a missing setting denies the row: a clean deny, never an
// error. FORCE applies because the migration role owns these tables and the
// owner must not bypass. Compatible: no statement changes shape; the tenant
// column arrives with its default.
const migrationSchedulerV3 = `ALTER TABLE schedule_records ADD COLUMN tenant_id uuid NOT NULL DEFAULT '0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c';
ALTER TABLE schedule_revisions ADD COLUMN tenant_id uuid NOT NULL DEFAULT '0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c';
ALTER TABLE schedule_occurrences ADD COLUMN tenant_id uuid NOT NULL DEFAULT '0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c';
CREATE INDEX schedule_records_tenant ON schedule_records (tenant_id);
CREATE INDEX schedule_revisions_tenant ON schedule_revisions (tenant_id);
CREATE INDEX schedule_occurrences_tenant ON schedule_occurrences (tenant_id);
CREATE POLICY schedule_records_service ON schedule_records FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
CREATE POLICY schedule_records_owner ON schedule_records FOR SELECT TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND owner = (select NULLIF(current_setting('wax.principal_id', true), ''))
);
CREATE POLICY schedule_revisions_service ON schedule_revisions FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
CREATE POLICY schedule_occurrences_service ON schedule_occurrences FOR ALL TO PUBLIC USING (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
) WITH CHECK (
    tenant_id = (select NULLIF(current_setting('wax.tenant_id', true), '')::uuid)
    AND (select current_setting('wax.actor_kind', true)) = 'service'
);
ALTER TABLE schedule_records ENABLE ROW LEVEL SECURITY;
ALTER TABLE schedule_records FORCE ROW LEVEL SECURITY;
ALTER TABLE schedule_revisions ENABLE ROW LEVEL SECURITY;
ALTER TABLE schedule_revisions FORCE ROW LEVEL SECURITY;
ALTER TABLE schedule_occurrences ENABLE ROW LEVEL SECURITY;
ALTER TABLE schedule_occurrences FORCE ROW LEVEL SECURITY;`

// migrationSchedulerV2 is the Stage 06 integrity step: the schedule
// tables' technical vocabularies and invariants become database rules —
// states, policies, non-negative counts, a skipped occurrence's declared
// reason — and every occurrence must point at a revision that exists.
// Cleanup becomes finished-only: the prune index is replaced by a partial
// index over the states cleanup may remove, matching the store's own
// prune statement, so a long-stuck recorded occurrence can never be
// silently deleted while it still waits for its handoff or recovery.
// Compatible: the columns and statements older code uses are unchanged.
const migrationSchedulerV2 = `ALTER TABLE schedule_records ADD CONSTRAINT schedule_records_state CHECK (state IN ('active','paused','completed','cancelled'));
ALTER TABLE schedule_records ADD CONSTRAINT schedule_records_revision CHECK (revision_number >= 1);
ALTER TABLE schedule_records ADD CONSTRAINT schedule_records_counts CHECK (fired_count >= 0 AND skipped_count >= 0);
ALTER TABLE schedule_revisions ADD CONSTRAINT schedule_revisions_number CHECK (number >= 1);
ALTER TABLE schedule_revisions ADD CONSTRAINT schedule_revisions_missed_policy CHECK (missed_policy IN ('run-once-late','skip','run-all'));
ALTER TABLE schedule_revisions ADD CONSTRAINT schedule_revisions_overlap_policy CHECK (overlap_policy IN ('skip','queue-one','allow'));
ALTER TABLE schedule_revisions ADD CONSTRAINT schedule_revisions_usefulness CHECK (usefulness_interval >= 0);
ALTER TABLE schedule_occurrences ADD CONSTRAINT schedule_occurrences_state CHECK (state IN ('recorded','dispatched','skipped'));
ALTER TABLE schedule_occurrences ADD CONSTRAINT schedule_occurrences_skip_reason CHECK ((state = 'skipped' AND skip_reason IN ('usefulness-window','downtime-policy','overlap-policy','schedule-ended')) OR (state <> 'skipped' AND skip_reason = ''));
ALTER TABLE schedule_occurrences ADD CONSTRAINT schedule_occurrences_revision FOREIGN KEY (schedule_id, revision_number) REFERENCES schedule_revisions (schedule_id, number);
DROP INDEX schedule_occurrences_prune;
CREATE INDEX schedule_occurrences_prune ON schedule_occurrences (created_at) WHERE state IN ('dispatched','skipped');`

// ownerScheduler is the migration owner identity of the scheduling tree,
// the package path its tables belong to.
const ownerScheduler = "internal/scheduler"

// Create stores a new schedule and its first revision in one transaction:
// the pair is visible completely or not at all. The revision's instruction is
// revealed through the governed access and stored exactly as revealed; a nil
// access or a refusal fails the whole transaction, so a redaction marker can
// never reach the table.
func (s *Store) Create(ctx context.Context, schedule schedmodel.Schedule, revision schedmodel.Revision) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if revision.ScheduleID != schedule.ID {
		return faults.New(faults.CategoryValidation, codeRevisionMismatch, detailRevisionMismatch)
	}
	rulesJSON, err := encodeRules(revision)
	if err != nil {
		return err
	}
	instruct := s.revealInstruction(revision)
	if instruct.err != nil {
		return faults.Wrap(instruct.err, faults.CategoryInternal, codeRevealDenied, detailRevealDenied)
	}
	err = s.pool.WithTx(s.stampCtx(ctx), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, sqlInsertSchedule, scheduleArgs(schedule)...); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, sqlInsertRevision,
			uuidArg(revision.ScheduleID),
			revision.Number,
			revision.Rules.Zone,
			rulesJSON,
			instruct.instruction,
			string(revision.MissedPolicy),
			string(revision.OverlapPolicy),
			revision.UsefulnessWindow.Nanoseconds(),
		)
		return err
	})
	if err != nil && isUniqueOn(err, constraintSchedulePK) {
		return faults.New(faults.CategoryInternal, codeDuplicateRecord, detailDuplicateRecord)
	}
	return wrapStore(err)
}

// Get returns the current schedule record; an absent schedule is ErrNotFound.
func (s *Store) Get(ctx context.Context, id schedmodel.ScheduleID) (schedmodel.Schedule, error) {
	if err := ctx.Err(); err != nil {
		return schedmodel.Schedule{}, err
	}
	var schedule schedmodel.Schedule
	err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		scanned, err := scanSchedule(r.QueryRow(ctx, sqlGetSchedule, uuidArg(id)))
		schedule = scanned
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return schedmodel.Schedule{}, schedmodel.ErrNotFound
	}
	if err != nil {
		return schedmodel.Schedule{}, wrapStore(err)
	}
	return schedule, nil
}

// GetOwned returns the schedule only when it belongs to the owner. A wrong
// owner and a missing schedule answer identically, so ownership probes learn
// nothing about other owners' schedules.
func (s *Store) GetOwned(ctx context.Context, id schedmodel.ScheduleID, owner schedmodel.OwnerID) (schedmodel.Schedule, error) {
	if err := ctx.Err(); err != nil {
		return schedmodel.Schedule{}, err
	}
	var schedule schedmodel.Schedule
	err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		scanned, err := scanSchedule(r.QueryRow(ctx, sqlGetOwnedSchedule, uuidArg(id), string(owner)))
		schedule = scanned
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return schedmodel.Schedule{}, schedmodel.ErrNotFound
	}
	if err != nil {
		return schedmodel.Schedule{}, wrapStore(err)
	}
	return schedule, nil
}

// GetRevision returns one revision by number, decoded back into the record
// contract's typed values: the rules through their versioned stored
// representation, the instruction rewrapped as the opaque value it is. A
// stored version this build cannot read is a validation fault, never a
// guess.
func (s *Store) GetRevision(ctx context.Context, id schedmodel.ScheduleID, number int) (schedmodel.Revision, error) {
	if err := ctx.Err(); err != nil {
		return schedmodel.Revision{}, err
	}
	var (
		revision    schedmodel.Revision
		identifier  pgtype.UUID
		zone        string
		rulesJSON   []byte
		instruction string
		missed      string
		overlap     string
		usefulness  int64
		stamp       time.Time
	)
	err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return r.QueryRow(ctx, sqlGetRevision, uuidArg(id), number).Scan(
			&identifier, &revision.Number, &zone, &rulesJSON, &instruction,
			&missed, &overlap, &usefulness, &stamp,
		)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return schedmodel.Revision{}, schedmodel.ErrNotFound
	}
	if err != nil {
		return schedmodel.Revision{}, wrapStore(err)
	}
	revision.ScheduleID = schedmodel.ScheduleID(identifier.Bytes)
	if revision.ScheduleID != id {
		// Impossible unless the primary key betrayed itself; still checked,
		// because a wrong identity here would silently mix schedules.
		return schedmodel.Revision{}, faults.New(faults.CategoryInternal, codeRevisionMismatch, detailRevisionMismatch)
	}
	if err := decodeRulesInto(rulesJSON, &revision); err != nil {
		return schedmodel.Revision{}, err
	}
	revision.Instruction = provenance.NewModelInterpretation(instruction)
	revision.MissedPolicy = schedmodel.MissedPolicy(missed)
	revision.OverlapPolicy = schedmodel.OverlapPolicy(overlap)
	revision.UsefulnessWindow = time.Duration(usefulness)
	return revision, nil
}

// ListByOwner returns the owner's schedules, newest first. A non-positive
// limit returns every schedule the owner holds.
func (s *Store) ListByOwner(ctx context.Context, query schedmodel.OwnerQuery) ([]schedmodel.Schedule, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []schedmodel.Schedule
	err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlListByOwner, string(query.Owner), limitArg(query.Limit))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			schedule, scanErr := scanSchedule(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, schedule)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// CountActiveByOwner returns how many active schedules the owner holds.
func (s *Store) CountActiveByOwner(ctx context.Context, owner schedmodel.OwnerID) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var count int
	err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return r.QueryRow(ctx, sqlCountActiveByOwner, string(owner)).Scan(&count)
	})
	if err != nil {
		return 0, wrapStore(err)
	}
	return count, nil
}

// CountRevisionsSince counts the owner's revisions recorded after the
// instant, for the self-service change cap.
func (s *Store) CountRevisionsSince(ctx context.Context, owner schedmodel.OwnerID, since time.Time) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var count int
	err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return r.QueryRow(ctx, sqlCountRevisionsSince, string(owner), since).Scan(&count)
	})
	if err != nil {
		return 0, wrapStore(err)
	}
	return count, nil
}

// AppendRevision stores a new immutable revision and updates the schedule's
// current number, next due and updated timestamp in one transaction. Only an
// active or paused schedule may change; a duplicate number is
// ErrDuplicateRevision.
func (s *Store) AppendRevision(ctx context.Context, id schedmodel.ScheduleID, revision schedmodel.Revision, newNextDue time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if revision.ScheduleID != id {
		return faults.New(faults.CategoryValidation, codeRevisionMismatch, detailRevisionMismatch)
	}
	rulesJSON, err := encodeRules(revision)
	if err != nil {
		return err
	}
	instruct := s.revealInstruction(revision)
	if instruct.err != nil {
		return faults.Wrap(instruct.err, faults.CategoryInternal, codeRevealDenied, detailRevealDenied)
	}
	err = s.pool.WithTx(s.stampCtx(ctx), func(ctx context.Context, tx pgx.Tx) error {
		var state string
		if err := tx.QueryRow(ctx, sqlAppendLock, uuidArg(id)).Scan(&state); err != nil {
			return err
		}
		if schedmodel.ScheduleState(state) != schedmodel.ScheduleActive &&
			schedmodel.ScheduleState(state) != schedmodel.SchedulePaused {
			return faults.New(faults.CategoryValidation, codeStateConflict, detailStateConflict)
		}
		if _, err := tx.Exec(ctx, sqlInsertRevision,
			uuidArg(revision.ScheduleID),
			revision.Number,
			revision.Rules.Zone,
			rulesJSON,
			instruct.instruction,
			string(revision.MissedPolicy),
			string(revision.OverlapPolicy),
			revision.UsefulnessWindow.Nanoseconds(),
		); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, sqlAppendRevisionUpdate, uuidArg(id), revision.Number, newNextDue)
		return err
	})
	if err != nil && isUniqueOn(err, constraintRevisionPK) {
		return schedmodel.ErrDuplicateRevision
	}
	return wrapStore(err)
}

// Pause moves an active schedule to paused, carrying the owner. A wrong owner
// and a missing schedule answer identically; every other state is a state
// conflict.
func (s *Store) Pause(ctx context.Context, id schedmodel.ScheduleID, owner schedmodel.OwnerID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var changed int64
	err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		affected, err := r.Exec(ctx, sqlPause, uuidArg(id), string(owner))
		changed = affected
		return err
	})
	if err != nil {
		return wrapStore(err)
	}
	if changed > 0 {
		return nil
	}
	return s.absentOrConflict(ctx, sqlScheduleStateOwned, uuidArg(id), string(owner))
}

// Resume returns a paused schedule to active with the recalculated next due
// the service supplies; the store itself never derives instants from rules.
func (s *Store) Resume(ctx context.Context, id schedmodel.ScheduleID, owner schedmodel.OwnerID, newNextDue time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var changed int64
	err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		affected, err := r.Exec(ctx, sqlResume, uuidArg(id), string(owner), newNextDue)
		changed = affected
		return err
	})
	if err != nil {
		return wrapStore(err)
	}
	if changed > 0 {
		return nil
	}
	return s.absentOrConflict(ctx, sqlScheduleStateOwned, uuidArg(id), string(owner))
}

// Cancel ends an active or paused schedule and skips its still-recorded
// occurrences with the schedule-ended reason in the same transaction: a
// cancelled schedule's turns must not run later.
func (s *Store) Cancel(ctx context.Context, id schedmodel.ScheduleID, owner schedmodel.OwnerID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := s.pool.WithTx(s.stampCtx(ctx), func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, sqlCancel, uuidArg(id), string(owner))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errAbsentOrConflict(ctx, tx, sqlScheduleStateOwned, uuidArg(id), string(owner))
		}
		return skipRecordedInTx(ctx, tx, id)
	})
	return wrapStore(err)
}

// Complete marks an active schedule completed — its rules ran out of future
// occurrences — and skips its still-recorded occurrences with the
// schedule-ended reason in the same transaction.
func (s *Store) Complete(ctx context.Context, id schedmodel.ScheduleID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := s.pool.WithTx(s.stampCtx(ctx), func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, sqlComplete, uuidArg(id))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errAbsentOrConflict(ctx, tx, sqlScheduleExists, uuidArg(id))
		}
		return skipRecordedInTx(ctx, tx, id)
	})
	return wrapStore(err)
}

// Fire performs the atomic firing transaction: the schedule row is locked,
// the expected next due is re-checked, the occurrence is inserted and the
// schedule's next due advances — all together or not at all. A stale
// expectation returns false without writing; a duplicate (schedule, due)
// is ErrDuplicateDue; a missing schedule is ErrNotFound.
func (s *Store) Fire(ctx context.Context, req schedmodel.FireRequest) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if req.Occurrence.ScheduleID != req.ScheduleID {
		return false, faults.New(faults.CategoryValidation, codeRevisionMismatch, detailRevisionMismatch)
	}
	err := s.pool.WithTx(s.stampCtx(ctx), func(ctx context.Context, tx pgx.Tx) error {
		var state string
		var nextDue time.Time
		if err := tx.QueryRow(ctx, sqlFireLock, uuidArg(req.ScheduleID)).Scan(&state, &nextDue); err != nil {
			return err
		}
		if schedmodel.ScheduleState(state) != schedmodel.ScheduleActive || !nextDue.Equal(req.ExpectedNextDue) {
			return errFireMovedOn
		}
		if _, err := tx.Exec(ctx, sqlInsertOccurrence,
			uuidArg(schedmodel.ScheduleID(req.Occurrence.ID)),
			uuidArg(req.Occurrence.ScheduleID),
			req.Occurrence.RevisionNumber,
			req.Occurrence.Due,
			string(req.Occurrence.State),
			string(req.Occurrence.SkipReason),
			req.Occurrence.CreatedAt,
			req.Occurrence.DispatchedAt,
		); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, sqlFireUpdateSchedule, uuidArg(req.ScheduleID), req.NewNextDue)
		return err
	})
	if err == nil {
		return true, nil
	}
	if errors.Is(err, errFireMovedOn) {
		return false, nil
	}
	if isUniqueOn(err, constraintDueUnique) {
		return false, schedmodel.ErrDuplicateDue
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false, schedmodel.ErrNotFound
	}
	return false, wrapStore(err)
}

// FindDue returns active schedules with next-due instants at or before the
// given instant, oldest first. A non-positive limit returns every due
// schedule.
func (s *Store) FindDue(ctx context.Context, dueBy time.Time, limit int) ([]schedmodel.Schedule, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []schedmodel.Schedule
	err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlFindDue, dueBy, limitArg(limit))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			schedule, scanErr := scanSchedule(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, schedule)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// MarkDispatched confirms the handoff for one occurrence, bumping the
// schedule's fired count on the recorded-to-dispatched transition. Repeating
// the confirmation is a no-op; an occurrence that already skipped is stale;
// an absent one is not found.
func (s *Store) MarkDispatched(ctx context.Context, occurrenceID schedmodel.ScheduleID, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := s.pool.WithTx(s.stampCtx(ctx), func(ctx context.Context, tx pgx.Tx) error {
		var schedule pgtype.UUID
		if err := tx.QueryRow(ctx, sqlMarkDispatchedTransition, uuidArg(occurrenceID), at).Scan(&schedule); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, sqlBumpFiredCount, schedule)
		return err
	})
	if err == nil {
		return nil
	}
	return s.markFollowUp(ctx, err, occurrenceID, at, nil)
}

// MarkSkipped skips one occurrence with a technical reason, bumping the
// schedule's skipped count on the transition. Repeating the same skip is a
// no-op; a different reason or an already-dispatched occurrence is stale.
func (s *Store) MarkSkipped(ctx context.Context, occurrenceID schedmodel.ScheduleID, reason schedmodel.SkipReason, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := s.pool.WithTx(s.stampCtx(ctx), func(ctx context.Context, tx pgx.Tx) error {
		var schedule pgtype.UUID
		if err := tx.QueryRow(ctx, sqlMarkSkippedTransition, uuidArg(occurrenceID), string(reason)).Scan(&schedule); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, sqlBumpSkippedCount, schedule, 1)
		return err
	})
	if err == nil {
		return nil
	}
	return s.markFollowUp(ctx, err, occurrenceID, at, &reason)
}

// markFollowUp distinguishes the outcomes of a mark that matched nothing on
// the transition: an absent occurrence is ErrNotFound, an idempotent repeat
// is nil, and everything else is stale. The skipped variant also checks the
// recorded reason before accepting a repeat.
func (s *Store) markFollowUp(ctx context.Context, transitionErr error, occurrenceID schedmodel.ScheduleID, at time.Time, reason *schedmodel.SkipReason) error {
	if !errors.Is(transitionErr, pgx.ErrNoRows) {
		return wrapStore(transitionErr)
	}
	if reason != nil {
		var state string
		var storedReason string
		err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
			return r.QueryRow(ctx, sqlOccurrenceDetail, uuidArg(occurrenceID)).Scan(&state, &storedReason)
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return schedmodel.ErrNotFound
		}
		if err != nil {
			return wrapStore(err)
		}
		if schedmodel.OccurrenceState(state) == schedmodel.OccurrenceSkipped &&
			schedmodel.SkipReason(storedReason) == *reason {
			return nil
		}
		return faults.New(faults.CategoryInternal, codeOccurrenceStale, detailOccurrenceStale)
	}
	var state string
	err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return r.QueryRow(ctx, sqlOccurrenceState, uuidArg(occurrenceID)).Scan(&state)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return schedmodel.ErrNotFound
	}
	if err != nil {
		return wrapStore(err)
	}
	if schedmodel.OccurrenceState(state) == schedmodel.OccurrenceDispatched {
		err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
			_, err := r.Exec(ctx, sqlMarkDispatchedRefresh, uuidArg(occurrenceID), at)
			return err
		})
		if err != nil {
			return wrapStore(err)
		}
		return nil
	}
	return faults.New(faults.CategoryInternal, codeOccurrenceStale, detailOccurrenceStale)
}

// FindRecoverable returns recorded occurrences at least as old as the
// query's grace, oldest first, so a recovery pass re-dispatches exactly the
// handoffs that never completed while never racing an in-flight one.
func (s *Store) FindRecoverable(ctx context.Context, query schedmodel.RecoveryQuery) ([]schedmodel.Occurrence, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []schedmodel.Occurrence
	err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		rows, err := r.Query(ctx, sqlFindRecoverable,
			query.Now.Add(-query.GraceBefore), limitArg(query.Limit))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			occurrence, scanErr := scanOccurrence(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, occurrence)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return out, nil
}

// OccurrenceStates counts one schedule's occurrences by state.
func (s *Store) OccurrenceStates(ctx context.Context, id schedmodel.ScheduleID) (map[schedmodel.OccurrenceState]int, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// An absent schedule has no occurrence ledger: the caller sees the
	// missing schedule, never an empty history that would read as "all
	// caught up".
	counts := make(map[schedmodel.OccurrenceState]int)
	err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		var present int
		if err := r.QueryRow(ctx, sqlScheduleExists, uuidArg(id)).Scan(&present); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return schedmodel.ErrNotFound
			}
			return err
		}
		rows, err := r.Query(ctx, sqlOccurrenceStates, uuidArg(id))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var state string
			var count int
			if err := rows.Scan(&state, &count); err != nil {
				return err
			}
			counts[schedmodel.OccurrenceState(state)] = count
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrapStore(err)
	}
	return counts, nil
}

// RecalculateDue replaces the stored next-due of active schedules from the
// supplied derived instants, counting only the values that actually moved,
// in one transaction. This is the timezone-data-change recovery: local
// intent is authoritative, derived instants are not.
func (s *Store) RecalculateDue(ctx context.Context, nextDue map[schedmodel.ScheduleID]time.Time) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	moved := 0
	err := s.pool.WithTx(s.stampCtx(ctx), func(ctx context.Context, tx pgx.Tx) error {
		for id, derived := range nextDue {
			tag, err := tx.Exec(ctx, sqlRecalculateDue, uuidArg(id), derived)
			if err != nil {
				return err
			}
			moved += int(tag.RowsAffected())
		}
		return nil
	})
	if err != nil {
		return 0, wrapStore(err)
	}
	return moved, nil
}

// PruneOccurrences deletes occurrence records older than the cutoff and
// returns how many were removed. A non-positive limit removes everything
// older at once.
func (s *Store) PruneOccurrences(ctx context.Context, before time.Time, limit int) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var removed int64
	err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		affected, err := r.Exec(ctx, sqlPruneOccurrences, before, limitArg(limit))
		removed = affected
		return err
	})
	if err != nil {
		return 0, wrapStore(err)
	}
	return removed, nil
}

// PruneEnded deletes schedules that ended before the cutoff, with their
// revisions and occurrences through the cascade, and returns how many
// schedules were removed.
func (s *Store) PruneEnded(ctx context.Context, before time.Time, limit int) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var removed int64
	err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		affected, err := r.Exec(ctx, sqlPruneEnded, before, limitArg(limit))
		removed = affected
		return err
	})
	if err != nil {
		return 0, wrapStore(err)
	}
	return removed, nil
}

// DeleteAllByOwner removes every schedule, revision and occurrence of the
// owner and returns how many schedules were removed; the Stage 08 data
// lifecycle calls it through the owner's operations.
func (s *Store) DeleteAllByOwner(ctx context.Context, owner schedmodel.OwnerID) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var removed int64
	err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		affected, err := r.Exec(ctx, sqlDeleteAllByOwner, string(owner))
		removed = affected
		return err
	})
	if err != nil {
		return 0, wrapStore(err)
	}
	return removed, nil
}

// revealedInstruction is the governed reveal outcome. The raw text rides
// only in the instruction field and the failure only in the err field: the
// taint boundary classifies error-typed fields as metadata, so deciding on
// the failure at the call site never touches content, while no plain error
// return can leak the revealed text into a comparison either. The store
// persists only the exact text the reveal returned, never a redaction
// marker and never a guess.
type revealedInstruction struct {
	instruction string
	err         error
}

// revealInstruction returns the revision's instruction text through the
// governed access. The store is on the reveal allow list; a nil access or a
// refusal surfaces in the err field and the caller fails construction
// closed before any write.
func (s *Store) revealInstruction(revision schedmodel.Revision) revealedInstruction {
	revealed, err := revision.Instruction.Reveal(s.access)
	return revealedInstruction{instruction: revealed, err: err}
}

// absentOrConflict distinguishes a transition that matched nothing because
// the schedule is absent or owned by someone else — ErrNotFound — from one
// that matched nothing because the state is wrong: the state-conflict fault.
func (s *Store) absentOrConflict(ctx context.Context, probeSQL string, args ...any) error {
	var probe int
	err := s.stampTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return r.QueryRow(ctx, probeSQL, args...).Scan(&probe)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return schedmodel.ErrNotFound
	}
	if err != nil {
		return wrapStore(err)
	}
	return faults.New(faults.CategoryValidation, codeStateConflict, detailStateConflict)
}

// errAbsentOrConflict is the transactional form of the probe: a probe that
// finds nothing means the schedule is absent or owned by someone else
// (ErrNotFound); a probe that finds the row means the state refused the
// transition (the state-conflict fault).
func errAbsentOrConflict(ctx context.Context, tx pgx.Tx, probeSQL string, args ...any) error {
	var probe int
	err := tx.QueryRow(ctx, probeSQL, args...).Scan(&probe)
	if errors.Is(err, pgx.ErrNoRows) {
		return schedmodel.ErrNotFound
	}
	if err != nil {
		return err
	}
	return faults.New(faults.CategoryValidation, codeStateConflict, detailStateConflict)
}

// skipRecordedInTx skips every still-recorded occurrence of the schedule with
// the schedule-ended reason and counts the skips on the schedule, inside the
// caller's transaction.
func skipRecordedInTx(ctx context.Context, tx pgx.Tx, id schedmodel.ScheduleID) error {
	tag, err := tx.Exec(ctx, sqlSkipRecordedOccurrences, uuidArg(id))
	if err != nil {
		return err
	}
	skipped := tag.RowsAffected()
	if skipped == 0 {
		return nil
	}
	_, err = tx.Exec(ctx, sqlBumpSkippedCount, uuidArg(id), skipped)
	return err
}

// errFireMovedOn is the transaction-internal marker for a fire whose expected
// next due no longer matched; the caller translates it to the contract's
// false without writing.
var errFireMovedOn = errors.New("pgstore: schedule moved on before the fire")

// encodeRules renders one revision's rules through the grammar's own
// versioned stored representation, reached through the revision value: the
// store holds no dependency on the grammar package.
func encodeRules(revision schedmodel.Revision) ([]byte, error) {
	stored, err := revision.Rules.Encode()
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeRulesDecode, detailRulesDecode)
	}
	data, err := json.Marshal(stored)
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeRulesDecode, detailRulesDecode)
	}
	return data, nil
}

// decodeRulesInto decodes the stored rule-set JSON into the revision's rules
// value. The strict stored shapes are enforced by the local types' own
// unmarshalling, and the stored version is proven against the version every
// fresh encoding carries — the same check the grammar's decoder applies,
// reached through the record contract's typed value because the grammar
// package is not a declared dependency of this store.
func decodeRulesInto(data []byte, revision *schedmodel.Revision) error {
	probe, err := revision.Rules.Encode()
	if err != nil {
		return faults.Wrap(err, faults.CategoryInternal, codeRulesDecode, detailRulesDecode)
	}
	stored := probe
	if err := json.Unmarshal(data, &stored); err != nil {
		return faults.Wrap(err, faults.CategoryValidation, codeRulesDecode, detailRulesDecode)
	}
	if stored.Version != probe.Version {
		return faults.New(faults.CategoryValidation, codeRulesVersion, detailRulesVersion)
	}
	revision.Rules.Zone = stored.Zone
	revision.Rules.Rules = stored.Rules
	revision.Rules.Exclusions = stored.Exclusions
	revision.Rules.Extras = stored.Extras
	return nil
}

// scheduleArgs builds the schedule insert argument list in the
// scheduleColumns order.
func scheduleArgs(schedule schedmodel.Schedule) []any {
	return []any{
		uuidArg(schedule.ID),
		string(schedule.Owner),
		string(schedule.State),
		schedule.RevisionNumber,
		schedule.NextDue,
		schedule.FiredCount,
		schedule.SkippedCount,
		schedule.CreatedAt,
		schedule.UpdatedAt,
	}
}

// scanSchedule reads one schedule row into the record. Text columns scan
// into plain strings and are converted to their declared technical types
// afterwards: the typed constants stay the service's vocabulary and the
// store never compares the wire text inline.
func scanSchedule(row pgx.Row) (schedmodel.Schedule, error) {
	var (
		schedule schedmodel.Schedule
		id       pgtype.UUID
		owner    string
		state    string
	)
	err := row.Scan(
		&id,
		&owner,
		&state,
		&schedule.RevisionNumber,
		&schedule.NextDue,
		&schedule.FiredCount,
		&schedule.SkippedCount,
		&schedule.CreatedAt,
		&schedule.UpdatedAt,
	)
	if err != nil {
		return schedmodel.Schedule{}, err
	}
	schedule.ID = schedmodel.ScheduleID(id.Bytes)
	schedule.Owner = schedmodel.OwnerID(owner)
	schedule.State = schedmodel.ScheduleState(state)
	return schedule, nil
}

// scanOccurrence reads one occurrence row into the record.
func scanOccurrence(row pgx.Row) (schedmodel.Occurrence, error) {
	var (
		occurrence schedmodel.Occurrence
		id         pgtype.UUID
		scheduleID pgtype.UUID
		state      string
		reason     string
	)
	err := row.Scan(
		&id,
		&scheduleID,
		&occurrence.RevisionNumber,
		&occurrence.Due,
		&state,
		&reason,
		&occurrence.CreatedAt,
		&occurrence.DispatchedAt,
	)
	if err != nil {
		return schedmodel.Occurrence{}, err
	}
	occurrence.ID = schedmodel.OccurrenceID(id.Bytes)
	occurrence.ScheduleID = schedmodel.ScheduleID(scheduleID.Bytes)
	occurrence.State = schedmodel.OccurrenceState(state)
	occurrence.SkipReason = schedmodel.SkipReason(reason)
	return occurrence, nil
}

// uuidArg converts a record identifier into the driver's uuid value. The
// contract declares occurrence marks with the schedule identifier kind; both
// identifier kinds are the same sixteen-byte shape by declaration.
func uuidArg(id schedmodel.ScheduleID) pgtype.UUID {
	return pgtype.UUID{Bytes: id, Valid: true}
}

// limitArg maps a request limit to the SQL LIMIT argument: a non-positive
// limit means unbounded, expressed as SQL NULL (LIMIT NULL is LIMIT ALL), the
// same contract the memory store implements.
func limitArg(limit int) any {
	if limit <= 0 {
		return nil
	}
	return limit
}

// isUniqueOn reports whether the error is PostgreSQL's unique-constraint
// violation on the named constraint anywhere in its chain.
func isUniqueOn(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == codePGUniqueViolation &&
		pgErr.ConstraintName == constraint
}

// wrapStore passes the schedmodel sentinels, the caller's cancellation and
// every already-classified fault through verbatim, translates
// database-named failures through the persistence table (the one place
// SQLSTATEs become the shared fault model), and wraps every other failure
// as a dependency fault with a fixed technical detail; the underlying error
// stays reachable through Unwrap only, never through the rendered text.
func wrapStore(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, schedmodel.ErrNotFound) ||
		errors.Is(err, schedmodel.ErrFenceConflict) ||
		errors.Is(err, schedmodel.ErrDuplicateDue) ||
		errors.Is(err, schedmodel.ErrDuplicateRevision) {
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
