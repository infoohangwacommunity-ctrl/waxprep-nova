// Package pgstore implements the job-model store contract over PostgreSQL
// through the shared persistence pool. It implements the storage part of the
// responsibility line "Background execution: owns the job engine —
// registration, queues, claiming, leases, retries and safe repeats of
// at-least-once background work" in docs/ARCHITECTURE.md, for the
// internal/jobs tree.
//
// It does not own: job policy (the engine owns it), connection and migration
// mechanics (internal/persistence owns the pool; this package only declares
// its own tables through one migration), or any student-derived content —
// the records it stores are technical identifiers, counts, timestamps and
// opaque payload bytes, never interpreted here.
//
// Concurrency guarantees: claiming runs in one short transaction with FOR
// UPDATE SKIP LOCKED, so two engines never claim the same job; a partial
// unique index enforces the concurrency-key hold across servers, and its
// unique violation during a claim is treated as "no job this tick" rather
// than an error; every state change matches the caller's fence; lease expiry
// is judged by the database clock. Lease recovery locks its candidates with
// FOR UPDATE SKIP LOCKED and re-checks state and lease expiry in the outer
// update, so a worker that completes or renews a lapsed job while the
// reaper runs is never reset: the reaper either skips the worker's locked
// row or re-reads the row's new version and leaves it alone. The jobmodel
// sentinels are returned verbatim; unexpected database failures are wrapped
// as JOBS-STORE-FAULT with the cause reachable only through Unwrap.
package pgstore

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// Fault codes and details for the store's own failures, fixed technical
// strings inside the jobs taxonomy.
const (
	codeNilPool      = "JOBS-NIL-POOL"
	codeStoreFault   = "JOBS-STORE-FAULT"
	detailNilPool    = "the job store requires the shared persistence pool; the pool owns connections and migrations"
	detailStoreFault = "the job store could not complete the operation"
)

// codePGUniqueViolation is PostgreSQL's unique-constraint violation; during
// a claim it is the partial concurrency index winning a race between two
// engines, which is "no job" for the loser, never a surfaced error.
const codePGUniqueViolation = "23505"

// migrationJobsV1 is the exact, only schema this store owns: one job table
// with the claim, reaper, prune, idempotency and concurrency indexes, one
// attempt table cascaded to it. It never changes in place; a later shape is
// a later migration version.
const migrationJobsV1 = `CREATE TABLE job_records (
    id uuid PRIMARY KEY,
    kind text NOT NULL,
    payload_version integer NOT NULL,
    payload bytea NOT NULL,
    queue text NOT NULL,
    priority integer NOT NULL,
    state text NOT NULL,
    run_at timestamptz NOT NULL,
    deadline timestamptz NOT NULL,
    max_attempts integer NOT NULL,
    attempts integer NOT NULL,
    snoozes integer NOT NULL,
    refunds integer NOT NULL,
    fence bigint NOT NULL,
    lease_owner text NOT NULL,
    lease_expires_at timestamptz NOT NULL,
    idempotency_key text NOT NULL,
    concurrency_key text NOT NULL,
    effect_safety text NOT NULL,
    effect_started boolean NOT NULL,
    cancel_requested boolean NOT NULL,
    fault_code text NOT NULL,
    trace_parent text NOT NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);
CREATE UNIQUE INDEX job_records_idempotency ON job_records (kind, idempotency_key);
CREATE UNIQUE INDEX job_records_concurrency_running ON job_records (concurrency_key)
    WHERE state = 'running' AND concurrency_key <> '';
CREATE INDEX job_records_claim ON job_records (queue, priority DESC, run_at)
    WHERE state = 'pending';
CREATE INDEX job_records_reaper ON job_records (lease_expires_at)
    WHERE state = 'running';
CREATE INDEX job_records_prune ON job_records (state, updated_at);
CREATE TABLE job_attempts (
    job_id uuid NOT NULL REFERENCES job_records (id) ON DELETE CASCADE,
    attempt integer NOT NULL,
    lease_owner text NOT NULL,
    started_at timestamptz NOT NULL,
    ended_at timestamptz NOT NULL,
    outcome text NOT NULL,
    fault_code text NOT NULL,
    PRIMARY KEY (job_id, attempt)
);`

// jobColumns is the fixed column list of job_records, in one place so every
// read returns the full record the same way.
const jobColumns = "id, kind, payload_version, payload, queue, priority, " +
	"state, run_at, deadline, max_attempts, attempts, snoozes, refunds, " +
	"fence, lease_owner, lease_expires_at, idempotency_key, concurrency_key, " +
	"effect_safety, effect_started, cancel_requested, fault_code, " +
	"trace_parent, created_at, updated_at"

// Statement names, all SQL as named constants.
const (
	sqlEnqueue = `INSERT INTO job_records (` + jobColumns + `)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15,
        $16, $17, $18, $19, $20, $21, $22, $23, $24, $25)
ON CONFLICT (kind, idempotency_key) DO NOTHING
RETURNING id`

	sqlEnqueueExistingPayload = `SELECT payload FROM job_records
WHERE kind = $1 AND idempotency_key = $2`

	sqlClaim = `UPDATE job_records
SET state = 'running', fence = fence + 1, attempts = attempts + 1,
    lease_owner = $1, lease_expires_at = now() + make_interval(secs => $2::float8),
    updated_at = now()
WHERE id = (
    SELECT id FROM job_records
    WHERE state = 'pending' AND run_at <= now()
      AND queue = ANY($3::text[])
      AND ($4::text[] = '{}' OR kind = ANY($4))
      AND (concurrency_key = '' OR concurrency_key NOT IN (
          SELECT concurrency_key FROM job_records
          WHERE state = 'running' AND concurrency_key <> ''))
    ORDER BY priority DESC, run_at ASC
    FOR UPDATE SKIP LOCKED
    LIMIT 1
)
RETURNING ` + jobColumns

	sqlCompleteSelect = `SELECT state, fence, attempts, snoozes, refunds, run_at
FROM job_records WHERE id = $1 FOR UPDATE`

	sqlCompleteUpdate = `UPDATE job_records
SET state = $3, run_at = $4, attempts = $5, snoozes = $6, refunds = $7,
    fault_code = $8, effect_started = effect_started OR $9, updated_at = now()
WHERE id = $1 AND fence = $2 AND state = 'running'`

	sqlAttemptInsert = `INSERT INTO job_attempts
(job_id, attempt, lease_owner, started_at, ended_at, outcome, fault_code)
VALUES ($1, $2, $3, $4, $5, $6, $7)`

	sqlRenew = `UPDATE job_records
SET lease_expires_at = now() + make_interval(secs => $3::float8), updated_at = now()
WHERE id = $1 AND fence = $2 AND state = 'running'`

	sqlEffectStart = `UPDATE job_records SET effect_started = true
WHERE id = $1 AND fence = $2`

	sqlGetJob = `SELECT ` + jobColumns + ` FROM job_records WHERE id = $1`

	sqlExists = `SELECT 1 FROM job_records WHERE id = $1`

	sqlRequestCancel = `UPDATE job_records SET cancel_requested = true, updated_at = now()
WHERE id = $1`

	sqlRequeue = `UPDATE job_records
SET state = 'pending', fence = fence + 1, fault_code = $2, lease_owner = '',
    lease_expires_at = 'epoch', updated_at = now()
WHERE id = $1 AND state IN ('failed', 'uncertain')`

	sqlJobState = `SELECT state FROM job_records WHERE id = $1`

	sqlRecoverUnsafe = `WITH lapsed AS (
    SELECT id FROM job_records
    WHERE state = 'running' AND lease_expires_at < now()
    ORDER BY lease_expires_at, id
    LIMIT $1::int
    FOR UPDATE SKIP LOCKED
)
UPDATE job_records
SET state = 'uncertain', fence = fence + 1, lease_owner = '',
    lease_expires_at = 'epoch', updated_at = now()
WHERE id IN (SELECT id FROM lapsed)
  AND state = 'running' AND lease_expires_at < now()
  AND effect_safety = 'once-only' AND effect_started = true`

	sqlRecoverSafe = `WITH lapsed AS (
    SELECT id FROM job_records
    WHERE state = 'running' AND lease_expires_at < now()
    ORDER BY lease_expires_at, id
    LIMIT $1::int
    FOR UPDATE SKIP LOCKED
)
UPDATE job_records
SET state = 'pending', fence = fence + 1, lease_owner = '',
    lease_expires_at = 'epoch', updated_at = now()
WHERE id IN (SELECT id FROM lapsed)
  AND state = 'running' AND lease_expires_at < now()
  AND (effect_safety IN ('repeatable', 'keyed') OR effect_started = false)`

	sqlDepth = `SELECT queue, count(*) FROM job_records
WHERE state = 'pending' AND ($1::text[] = '{}' OR queue = ANY($1))
GROUP BY queue`

	sqlOldestWait = `SELECT min(run_at) FROM job_records
WHERE state = 'pending' AND ($1::text[] = '{}' OR queue = ANY($1))`

	sqlCountByState = `SELECT state, count(*) FROM job_records GROUP BY state`

	sqlHasActiveConcurrency = `SELECT EXISTS (
    SELECT 1 FROM job_records
    WHERE concurrency_key = $1 AND state IN ('pending', 'running'))`

	// sqlPrune deletes finished records past the retention cutoff. The
	// candidates are locked with FOR UPDATE SKIP LOCKED and the outer
	// DELETE re-checks both the state and the cutoff on the row version
	// it actually deletes, so a record someone requeued (failed →
	// pending, updated_at = now) between the candidate read and the
	// delete's row-lock acquisition survives — the same discipline the
	// recovery statements carry, closing the last statement with an
	// unlocked snapshot-read-then-write shape.
	sqlPrune = `WITH doomed AS (
    SELECT id FROM job_records
    WHERE state IN ('succeeded', 'failed', 'cancelled', 'expired')
      AND updated_at < $1
    LIMIT $2::int
    FOR UPDATE SKIP LOCKED
)
DELETE FROM job_records
WHERE id IN (SELECT id FROM doomed)
  AND state IN ('succeeded', 'failed', 'cancelled', 'expired')
  AND updated_at < $1`

	sqlDeleteAll = `DELETE FROM job_records`

	sqlAttemptCount = `SELECT count(*) FROM job_attempts WHERE job_id = $1`

	sqlAttemptList = `SELECT attempt, lease_owner, started_at, ended_at, outcome, fault_code
FROM job_attempts WHERE job_id = $1 ORDER BY attempt`
)

// Store is the PostgreSQL jobmodel.Store over the shared pool. The zero
// value is not usable; New constructs it. All state changes run through the
// pool's transaction and statement surface, so the pool's lifecycle owns
// the connections and the migration history.
type Store struct {
	pool *persistence.Pool
}

// New constructs the store over a started pool. A nil pool is a construction
// fault: the store owns no connection logic of its own.
func New(pool *persistence.Pool) (*Store, error) {
	if pool == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilPool, detailNilPool)
	}
	return &Store{pool: pool}, nil
}

// Migrations returns this store's three schema steps — versions 1, 3 and 5 —
// applied by the pool's migration runner as part of the composition root's
// approved list. Each step is a named declaration of the distinct
// persistence.Migration type, the sanctioned shape for a technical table;
// this function only assembles them, so the steps stay individually named,
// reviewable constants.
func Migrations() []persistence.Migration {
	return []persistence.Migration{migrationJobsStepV1, migrationJobsStepV2, migrationJobsStepV3}
}

// The store's schema steps, one named declaration per step: version 1
// creates the tables, version 3 adds the integrity constraints and version 5
// adds the claim index. The owner is this stage's package tree and the
// compatibility is declared, so the history and the registry both carry them.
var (
	migrationJobsStepV1 = persistence.Migration{
		Version:       1,
		Name:          "jobs-v1",
		Owner:         ownerJobs,
		SQL:           migrationJobsV1,
		Compatibility: persistence.CompatibilityCompatible,
	}
	migrationJobsStepV2 = persistence.Migration{
		Version:       3,
		Name:          "jobs-v2-integrity",
		Owner:         ownerJobs,
		SQL:           migrationJobsV2,
		Compatibility: persistence.CompatibilityCompatible,
	}
	migrationJobsStepV3 = persistence.Migration{
		Version:       5,
		Name:          "jobs-v3-claim-index",
		Owner:         ownerJobs,
		SQL:           migrationJobsV3,
		Compatibility: persistence.CompatibilityCompatible,
		Concurrent:    true,
	}
)

// migrationJobsV3 is the Stage 06 performance step, measured at one million
// rows: the claim's queue-set condition defeats the (queue, priority,
// run_at) index's ordering, so the planner falls back to a sequential scan
// and a forty-seven-megabyte external-merge sort for LIMIT 1. The claim's
// own index leads with the claim's own order — priority descending, run_at
// ascending, pending only — and answers the queue set as a filter, taking
// the measured claim from 527ms to 0.079ms at one million rows. The index
// builds concurrently, outside any transaction, because the table it
// indexes is live; an interrupted build heals on the next run.
const migrationJobsV3 = `CREATE INDEX CONCURRENTLY IF NOT EXISTS job_records_claim_order
ON job_records (priority DESC, run_at)
WHERE state = 'pending';`

// migrationJobsV2 is the Stage 06 integrity step: the job tables' technical
// vocabularies and invariants become database rules, so a code mistake
// cannot store an impossible state, a negative count, a running job with
// no lease owner, or an attempt row outside the declared outcomes. The
// high-churn job table also gets evidence-based automatic-cleanup tuning:
// the default scale factors would let twenty percent dead tuples
// accumulate on a queue-shaped table before vacuum runs. Compatible: the
// columns and statements older code uses are unchanged.
const migrationJobsV2 = `ALTER TABLE job_records ADD CONSTRAINT job_records_state CHECK (state IN ('pending','running','succeeded','failed','cancelled','expired','uncertain'));
ALTER TABLE job_records ADD CONSTRAINT job_records_effect_safety CHECK (effect_safety IN ('repeatable','keyed','once-only'));
ALTER TABLE job_records ADD CONSTRAINT job_records_counts CHECK (attempts >= 0 AND snoozes >= 0 AND refunds >= 0 AND fence >= 0 AND max_attempts >= 1 AND payload_version >= 1);
ALTER TABLE job_records ADD CONSTRAINT job_records_running_leased CHECK (state <> 'running' OR lease_owner <> '');
ALTER TABLE job_attempts ADD CONSTRAINT job_attempts_attempt CHECK (attempt >= 1);
ALTER TABLE job_attempts ADD CONSTRAINT job_attempts_outcome CHECK (outcome IN ('succeeded','retried','failed','snoozed','cancelled','timed-out'));
ALTER TABLE job_records SET (autovacuum_vacuum_scale_factor = 0.05, autovacuum_analyze_scale_factor = 0.02);`

// ownerJobs is the migration owner identity of the background-execution
// tree, the package path its tables belong to.
const ownerJobs = "internal/jobs"

// Enqueue stores a pending job. A record with the same (kind, idempotency
// key) and an identical payload is absorbed as a no-op; the same key with a
// different payload is ErrIdempotencyConflict. The insert and the conflict
// check read one unique index, so two engines cannot create two records
// under one key.
func (s *Store) Enqueue(ctx context.Context, job jobmodel.Job) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var inserted pgtype.UUID
	err := s.pool.QueryRow(ctx, sqlEnqueue, jobArgs(job)...).Scan(&inserted)
	if err == nil {
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return wrapStore(err)
	}
	var payload []byte
	err = s.pool.QueryRow(ctx, sqlEnqueueExistingPayload, string(job.Kind), job.IdempotencyKey).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return jobmodel.ErrNotFound
	}
	if err != nil {
		return wrapStore(err)
	}
	if !bytes.Equal(payload, job.Payload) {
		return jobmodel.ErrIdempotencyConflict
	}
	return nil
}

// Claim atomically transitions one due pending job to running with a raised
// fence, counted attempt and set lease, in one short transaction with FOR
// UPDATE SKIP LOCKED. A concurrency key held by a running job is skipped
// both inside the statement and beyond it by the partial unique index; when
// that index reports a unique violation instead, the losing claimer treats
// it as no job this tick, never an error surfaced to the worker. The
// database clock decides due time and lease expiry.
func (s *Store) Claim(ctx context.Context, req jobmodel.ClaimRequest) (jobmodel.Job, bool, error) {
	if err := ctx.Err(); err != nil {
		return jobmodel.Job{}, false, err
	}
	queues := make([]string, 0, len(req.Queues))
	for _, queue := range req.Queues {
		queues = append(queues, string(queue))
	}
	kinds := make([]string, 0, len(req.Kinds))
	for _, kind := range req.Kinds {
		kinds = append(kinds, string(kind))
	}
	var claimed jobmodel.Job
	err := s.pool.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row := tx.QueryRow(ctx, sqlClaim,
			string(req.Worker),
			leaseSeconds(req.LeaseDuration),
			queues,
			kinds,
		)
		var scanErr error
		claimed, scanErr = scanJob(row)
		return scanErr
	})
	if err == nil {
		return claimed, true, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return jobmodel.Job{}, false, nil
	}
	if isUniqueViolation(err) {
		return jobmodel.Job{}, false, nil
	}
	return jobmodel.Job{}, false, wrapStore(err)
}

// Renew extends the lease of the running job matching the id and fence. A
// stale fence is a conflict; an absent job is not found.
func (s *Store) Renew(ctx context.Context, id jobmodel.JobID, fence uint64, leaseDuration time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	changed, err := s.pool.Exec(ctx, sqlRenew, uuidArg(id), int64(fence), leaseSeconds(leaseDuration))
	if err != nil {
		return wrapStore(err)
	}
	if changed > 0 {
		return nil
	}
	return s.absentOrConflict(ctx, id, jobmodel.ErrFenceConflict)
}

// MarkEffectStarted records that an irreversible effect began for the job
// matching the id and fence, before any handler acts; it is idempotent and a
// stale fence is a conflict.
func (s *Store) MarkEffectStarted(ctx context.Context, id jobmodel.JobID, fence uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	changed, err := s.pool.Exec(ctx, sqlEffectStart, uuidArg(id), int64(fence))
	if err != nil {
		return wrapStore(err)
	}
	if changed > 0 {
		return nil
	}
	return s.absentOrConflict(ctx, id, jobmodel.ErrFenceConflict)
}

// Complete writes the engine's verdict and exactly one attempt record in
// one transaction: the record is locked, the fence and running state are
// re-checked, the job row is updated, and only then is the attempt row
// inserted, so a half-written completion never exists. A stale fence or a
// job in another state is a conflict; an absent job is not found.
func (s *Store) Complete(ctx context.Context, completion jobmodel.Completion) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := s.pool.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var (
			state             string
			fence             int64
			attempts, snoozes int
			refunds           int
			runAt             time.Time
		)
		err := tx.QueryRow(ctx, sqlCompleteSelect, uuidArg(completion.JobID)).
			Scan(&state, &fence, &attempts, &snoozes, &refunds, &runAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return jobmodel.ErrNotFound
		}
		if err != nil {
			return err
		}
		if jobmodel.State(state) != jobmodel.StateRunning || uint64(fence) != completion.Fence {
			return jobmodel.ErrFenceConflict
		}
		nextRunAt := runAt
		if completion.Outcome == jobmodel.StatePending {
			nextRunAt = completion.NextRunAt
		}
		nextAttempts, nextRefunds := attempts, refunds
		if completion.RefundAttempt {
			nextAttempts--
			nextRefunds++
		}
		nextSnoozes := snoozes
		switch {
		case completion.AttemptOutcome == jobmodel.AttemptSnoozed:
			nextSnoozes++
		case completion.ResetSnoozes:
			nextSnoozes = 0
		}
		changed, err := tx.Exec(ctx, sqlCompleteUpdate,
			uuidArg(completion.JobID),
			int64(completion.Fence),
			string(completion.Outcome),
			nextRunAt,
			nextAttempts,
			nextSnoozes,
			nextRefunds,
			completion.FaultCode,
			completion.EffectStarted,
		)
		if err != nil {
			return err
		}
		if changed.RowsAffected() == 0 {
			return jobmodel.ErrFenceConflict
		}
		_, err = tx.Exec(ctx, sqlAttemptInsert,
			uuidArg(completion.JobID),
			completion.Attempt,
			string(completion.AttemptWorker),
			completion.AttemptStartedAt,
			completion.AttemptEndedAt,
			string(completion.AttemptOutcome),
			completion.FaultCode,
		)
		return err
	})
	return wrapStore(err)
}

// Get returns the current record; an absent job is ErrNotFound.
func (s *Store) Get(ctx context.Context, id jobmodel.JobID) (jobmodel.Job, error) {
	if err := ctx.Err(); err != nil {
		return jobmodel.Job{}, err
	}
	job, err := scanJob(s.pool.QueryRow(ctx, sqlGetJob, uuidArg(id)))
	if errors.Is(err, pgx.ErrNoRows) {
		return jobmodel.Job{}, jobmodel.ErrNotFound
	}
	if err != nil {
		return jobmodel.Job{}, wrapStore(err)
	}
	return job, nil
}

// RequestCancel sets the cooperative stop flag on any state, idempotently;
// an absent job is ErrNotFound.
func (s *Store) RequestCancel(ctx context.Context, id jobmodel.JobID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	changed, err := s.pool.Exec(ctx, sqlRequestCancel, uuidArg(id))
	if err != nil {
		return wrapStore(err)
	}
	if changed > 0 {
		return nil
	}
	return jobmodel.ErrNotFound
}

// Requeue deliberately moves a failed or uncertain job back to pending with
// a raised fence and a cleared lease, without spending an attempt. Any
// other state is ErrAlreadyFinal, an absent job is ErrNotFound.
func (s *Store) Requeue(ctx context.Context, id jobmodel.JobID, faultCode string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	changed, err := s.pool.Exec(ctx, sqlRequeue, uuidArg(id), faultCode)
	if err != nil {
		return wrapStore(err)
	}
	if changed > 0 {
		return nil
	}
	var state string
	err = s.pool.QueryRow(ctx, sqlJobState, uuidArg(id)).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return jobmodel.ErrNotFound
	}
	if err != nil {
		return wrapStore(err)
	}
	return jobmodel.ErrAlreadyFinal
}

// RecoverLapsed returns running jobs whose leases lapsed to pending when
// their effect safety allows a repeat and to uncertain when it does not,
// raising the fence and clearing the lease either way, judged by the
// database clock. Both classes are decided in one transaction: the unsafe
// pass runs first, so the safe pass never sees the rows it already moved.
// Each pass locks its candidates with FOR UPDATE SKIP LOCKED inside its
// candidate list and re-checks state and lease expiry in the outer update,
// so a worker holding or having just committed a completion or renewal for
// the same row can never have its write undone by the reaper.
func (s *Store) RecoverLapsed(ctx context.Context, req jobmodel.RecoverRequest) (int, int, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	// A non-positive limit means unbounded, the same contract the memory
	// store implements; a bare LIMIT 0 would silently recover nothing.
	var repeated, uncertain int64
	err := s.pool.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		var tag pgconn.CommandTag
		tag, err = tx.Exec(ctx, sqlRecoverUnsafe, limitArg(req.Limit))
		if err != nil {
			return err
		}
		uncertain = tag.RowsAffected()
		tag, err = tx.Exec(ctx, sqlRecoverSafe, limitArg(req.Limit))
		if err != nil {
			return err
		}
		repeated = tag.RowsAffected()
		return nil
	})
	if err != nil {
		return 0, 0, wrapStore(err)
	}
	return int(repeated), int(uncertain), nil
}

// Depth returns the number of pending jobs per requested queue; an empty
// request measures every queue.
func (s *Store) Depth(ctx context.Context, req jobmodel.DepthRequest) (map[jobmodel.Queue]int, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, sqlDepth, queueList(req.Queues))
	if err != nil {
		return nil, wrapStore(err)
	}
	defer rows.Close()
	depth := make(map[jobmodel.Queue]int)
	for rows.Next() {
		var queue string
		var count int
		if err := rows.Scan(&queue, &count); err != nil {
			return nil, wrapStore(err)
		}
		depth[jobmodel.Queue(queue)] = count
	}
	if err := rows.Err(); err != nil {
		return nil, wrapStore(err)
	}
	return depth, nil
}

// HasActiveConcurrency reports whether any pending or running job carries
// the concurrency key. The scheduler's overlap policy consults it through
// the dispatcher adapter before queueing a new turn behind an active one.
func (s *Store) HasActiveConcurrency(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var active bool
	err := s.pool.QueryRow(ctx, sqlHasActiveConcurrency, key).Scan(&active)
	if err != nil {
		return false, wrapStore(err)
	}
	return active, nil
}

// OldestWait returns the earliest run time among pending jobs of the
// requested queues and whether any exists; an empty request measures every
// queue.
func (s *Store) OldestWait(ctx context.Context, req jobmodel.DepthRequest) (time.Time, bool, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, false, err
	}
	var oldest pgtype.Timestamptz
	err := s.pool.QueryRow(ctx, sqlOldestWait, queueList(req.Queues)).Scan(&oldest)
	if err != nil {
		return time.Time{}, false, wrapStore(err)
	}
	return oldest.Time, oldest.Valid, nil
}

// CountByState returns the number of records per state, only the states
// with at least one record, like a GROUP BY.
func (s *Store) CountByState(ctx context.Context) (map[jobmodel.State]int, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, sqlCountByState)
	if err != nil {
		return nil, wrapStore(err)
	}
	defer rows.Close()
	counts := make(map[jobmodel.State]int)
	for rows.Next() {
		var state string
		var count int
		if err := rows.Scan(&state, &count); err != nil {
			return nil, wrapStore(err)
		}
		counts[jobmodel.State(state)] = count
	}
	if err := rows.Err(); err != nil {
		return nil, wrapStore(err)
	}
	return counts, nil
}

// Prune deletes finished records (succeeded, failed, cancelled, expired)
// last updated before the cutoff, with their attempts through the cascade,
// and returns how many jobs were deleted. Pending, running, uncertain and
// newer records stay.
func (s *Store) Prune(ctx context.Context, req jobmodel.PruneRequest) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	removed, err := s.pool.Exec(ctx, sqlPrune, req.FinishedBefore, limitArg(req.Limit))
	if err != nil {
		return 0, wrapStore(err)
	}
	return removed, nil
}

// DeleteAll removes every job and attempt record and returns how many jobs
// were deleted; the Stage 08 data lifecycle calls it through the owner's
// operations.
func (s *Store) DeleteAll(ctx context.Context) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	removed, err := s.pool.Exec(ctx, sqlDeleteAll)
	if err != nil {
		return 0, wrapStore(err)
	}
	return removed, nil
}

// AttemptCount returns how many attempt rows exist for a job; it exists for
// the store's own white-box tests and diagnosis, proving the attempt table
// is written without exposing rows through the public contract.
func (s *Store) AttemptCount(ctx context.Context, id jobmodel.JobID) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var count int
	err := s.pool.QueryRow(ctx, sqlAttemptCount, uuidArg(id)).Scan(&count)
	if err != nil {
		return 0, wrapStore(err)
	}
	return count, nil
}

// Attempts returns the job's attempt history, oldest first; an absent job
// is ErrNotFound. It serves the shared contract suite through the
// storetest.AttemptReader interface, exactly the way the memory store
// does.
func (s *Store) Attempts(ctx context.Context, id jobmodel.JobID) ([]jobmodel.Attempt, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var probe int
	if err := s.pool.QueryRow(ctx, sqlExists, uuidArg(id)).Scan(&probe); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, jobmodel.ErrNotFound
		}
		return nil, wrapStore(err)
	}
	rows, err := s.pool.Query(ctx, sqlAttemptList, uuidArg(id))
	if err != nil {
		return nil, wrapStore(err)
	}
	defer rows.Close()
	var attempts []jobmodel.Attempt
	for rows.Next() {
		var attempt jobmodel.Attempt
		var (
			outcome string
			owner   string
		)
		if err := rows.Scan(&attempt.Attempt, &owner, &attempt.StartedAt, &attempt.EndedAt, &outcome, &attempt.FaultCode); err != nil {
			return nil, wrapStore(err)
		}
		attempt.JobID = id
		attempt.LeaseOwner = jobmodel.WorkerID(owner)
		attempt.Outcome = jobmodel.AttemptOutcome(outcome)
		attempts = append(attempts, attempt)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapStore(err)
	}
	return attempts, nil
}

// absentOrConflict distinguishes a guard that matched nothing because the
// job is absent from one that matched nothing because the caller is stale:
// ErrNotFound for the former, the supplied conflict sentinel for the
// latter.
func (s *Store) absentOrConflict(ctx context.Context, id jobmodel.JobID, conflict error) error {
	var probe int
	err := s.pool.QueryRow(ctx, sqlExists, uuidArg(id)).Scan(&probe)
	if errors.Is(err, pgx.ErrNoRows) {
		return jobmodel.ErrNotFound
	}
	if err != nil {
		return wrapStore(err)
	}
	return conflict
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

// queueList converts the typed queue filter into the text-array argument
// the statements take; an empty list is the SQL empty array, which the
// statements treat as "no filter".
func queueList(queues []jobmodel.Queue) []string {
	out := make([]string, 0, len(queues))
	for _, queue := range queues {
		out = append(out, string(queue))
	}
	return out
}

// jobArgs builds the enqueue argument list in the jobColumns order.
func jobArgs(job jobmodel.Job) []any {
	return []any{
		uuidArg(job.ID),
		string(job.Kind),
		job.PayloadVersion,
		job.Payload,
		string(job.Queue),
		int(job.Priority),
		string(job.State),
		job.RunAt,
		job.Deadline,
		job.MaxAttempts,
		job.Attempts,
		job.Snoozes,
		job.Refunds,
		int64(job.Fence),
		string(job.LeaseOwner),
		job.LeaseExpiresAt,
		job.IdempotencyKey,
		job.ConcurrencyKey,
		string(job.EffectSafety),
		job.EffectStarted,
		job.CancelRequested,
		job.FaultCode,
		job.TraceParent,
		job.CreatedAt,
		job.UpdatedAt,
	}
}

// scanJob reads one full row into a record. Text columns scan into plain
// strings and are converted to their declared technical types afterwards:
// the typed constants stay the engine's vocabulary and the store never
// compares the wire text inline.
func scanJob(row pgx.Row) (jobmodel.Job, error) {
	var (
		job    jobmodel.Job
		id     pgtype.UUID
		kind   string
		queue  string
		state  string
		owner  string
		safety string
		fence  int64
	)
	err := row.Scan(
		&id,
		&kind,
		&job.PayloadVersion,
		&job.Payload,
		&queue,
		&job.Priority,
		&state,
		&job.RunAt,
		&job.Deadline,
		&job.MaxAttempts,
		&job.Attempts,
		&job.Snoozes,
		&job.Refunds,
		&fence,
		&owner,
		&job.LeaseExpiresAt,
		&job.IdempotencyKey,
		&job.ConcurrencyKey,
		&safety,
		&job.EffectStarted,
		&job.CancelRequested,
		&job.FaultCode,
		&job.TraceParent,
		&job.CreatedAt,
		&job.UpdatedAt,
	)
	if err != nil {
		return jobmodel.Job{}, err
	}
	job.ID = jobmodel.JobID(id.Bytes)
	job.Kind = jobmodel.Kind(kind)
	job.Queue = jobmodel.Queue(queue)
	job.State = jobmodel.State(state)
	job.Fence = uint64(fence)
	job.LeaseOwner = jobmodel.WorkerID(owner)
	job.EffectSafety = jobmodel.EffectSafety(safety)
	return job, nil
}

// uuidArg converts a record identifier into the driver's uuid value.
func uuidArg(id jobmodel.JobID) pgtype.UUID {
	return pgtype.UUID{Bytes: id, Valid: true}
}

// leaseSeconds converts a lease duration into the interval-seconds argument
// the statements take; negative values make the claim already lapsed, which
// the contract suite relies on and the engine never sends.
func leaseSeconds(lease time.Duration) float64 {
	return lease.Seconds()
}

// isUniqueViolation reports whether the error is PostgreSQL's
// unique-constraint violation anywhere in its chain.
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == codePGUniqueViolation
}

// wrapStore passes the jobmodel sentinels, the caller's context
// cancellation and every already-classified fault through verbatim,
// translates database-named failures through the persistence table (the
// one place SQLSTATEs become the shared fault model), and wraps every other
// failure as a dependency fault with a fixed technical detail; the
// underlying error stays reachable through Unwrap only, never through the
// rendered text.
func wrapStore(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, jobmodel.ErrNotFound) ||
		errors.Is(err, jobmodel.ErrIdempotencyConflict) ||
		errors.Is(err, jobmodel.ErrFenceConflict) ||
		errors.Is(err, jobmodel.ErrAlreadyFinal) {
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
