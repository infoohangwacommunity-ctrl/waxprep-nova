// Package memstore implements the job-model store contract entirely in
// memory, with the same semantics as the PostgreSQL store, so the engine,
// the shared contract suite and engine tests can run without a database. It
// implements the store part of the responsibility line "Background
// execution: owns the job engine — registration, queues, claiming, leases,
// retries and safe repeats of at-least-once background work" in
// docs/ARCHITECTURE.md, for the internal/jobs tree.
//
// It does not own: job policy (the engine owns it), durability (records live
// only as long as the process, so it is a test and development store, never
// a production one), or any student-derived content — every record it holds
// is technical, exactly like the records the PostgreSQL store persists.
//
// The store judges lease expiry by its own injected clock, mirrors the
// PostgreSQL unique idempotency index by deduplicating on (kind, idempotency
// key) with a byte-compare, and returns the jobmodel sentinels verbatim.
package memstore

import (
	"bytes"
	"context"
	"sort"
	"sync"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
)

// Fault codes for the store's own construction and integrity failures,
// fixed technical identifiers inside the jobs fault taxonomy.
const (
	codeNilClock       = "JOBS-NIL-CLOCK"
	codeDuplicateRow   = "JOBS-DUPLICATE-ATTEMPT"
	detailNilClock     = "the in-memory store requires an injected clock; lease expiry is judged by the store's clock"
	detailDuplicateRow = "the attempt record collides with an existing attempt of the same job"
)

// epoch is the cleared-lease expiry, the same value the PostgreSQL store
// writes into lease_expires_at when a lease ends: the Unix epoch. It is a
// read-only sentinel.
var epoch = time.Unix(0, 0).UTC()

// idemKey is the composite under which one job's idempotency is decided:
// the same kind and idempotency key may name exactly one payload.
type idemKey struct {
	kind jobmodel.Kind
	key  string
}

// record is one stored job plus its attempt history. The record is private
// to the store; callers only ever see copies.
type record struct {
	job      jobmodel.Job
	attempts []jobmodel.Attempt
}

// Store is the in-memory jobmodel.Store. The zero value is not usable; New
// constructs it. It is safe for concurrent use. Because it is a single
// process, its claim atomicity is the mutex: two claimers can never see the
// same job, and the concurrency-key hold is enforced by scanning running
// records, which is what the PostgreSQL partial unique index enforces across
// servers.
type Store struct {
	mu      sync.Mutex
	now     func() time.Time
	records map[jobmodel.JobID]*record
	byIdem  map[idemKey]jobmodel.JobID
}

// New constructs the store around an injected clock. A nil clock is a
// construction fault: lease expiry and claim eligibility depend on it, so a
// missing clock cannot be guessed.
func New(now func() time.Time) (*Store, error) {
	if now == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilClock, detailNilClock)
	}
	return &Store{
		now:     now,
		records: make(map[jobmodel.JobID]*record),
		byIdem:  make(map[idemKey]jobmodel.JobID),
	}, nil
}

// Enqueue stores a pending job. A record with the same (kind, idempotency
// key) and an identical payload is absorbed as a no-op; the same key with a
// different payload is ErrIdempotencyConflict. The payload bytes are copied,
// so the caller may reuse its buffer.
func (s *Store) Enqueue(ctx context.Context, job jobmodel.Job) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key := idemKey{kind: job.Kind, key: job.IdempotencyKey}
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.byIdem[key]; ok {
		existing := s.records[id]
		if existing == nil {
			return faults.New(faults.CategoryInternal, codeDuplicateRow, detailDuplicateRow)
		}
		if !bytes.Equal(existing.job.Payload, job.Payload) {
			return jobmodel.ErrIdempotencyConflict
		}
		return nil
	}
	stored := job
	stored.Payload = append([]byte(nil), job.Payload...)
	s.records[job.ID] = &record{job: stored}
	s.byIdem[key] = job.ID
	return nil
}

// Claim atomically transitions one due pending job to running with a raised
// fence, counted attempt and set lease. Eligible jobs are due pending jobs of
// the requested queues and kinds whose concurrency key is not held by a
// running job; the winner is the highest priority, then the earliest run
// time. An empty queue list serves no queue, mirroring the SQL store's array
// membership test; an empty kinds list claims any kind.
func (s *Store) Claim(ctx context.Context, req jobmodel.ClaimRequest) (jobmodel.Job, bool, error) {
	if err := ctx.Err(); err != nil {
		return jobmodel.Job{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	served := make(map[jobmodel.Queue]bool, len(req.Queues))
	for _, queue := range req.Queues {
		served[queue] = true
	}
	known := make(map[jobmodel.Kind]bool, len(req.Kinds))
	for _, kind := range req.Kinds {
		known[kind] = true
	}
	held := make(map[string]bool)
	for _, rec := range s.records {
		if rec.job.State == jobmodel.StateRunning && rec.job.ConcurrencyKey != "" {
			held[rec.job.ConcurrencyKey] = true
		}
	}
	var best *record
	for _, rec := range s.records {
		job := rec.job
		if job.State != jobmodel.StatePending || job.RunAt.After(now) {
			continue
		}
		if !served[job.Queue] {
			continue
		}
		if len(req.Kinds) > 0 && !known[job.Kind] {
			continue
		}
		if job.ConcurrencyKey != "" && held[job.ConcurrencyKey] {
			continue
		}
		if best == nil || betterClaim(job, best.job) {
			best = rec
		}
	}
	if best == nil {
		return jobmodel.Job{}, false, nil
	}
	best.job.State = jobmodel.StateRunning
	best.job.Fence++
	best.job.Attempts++
	best.job.LeaseOwner = req.Worker
	best.job.LeaseExpiresAt = now.Add(req.LeaseDuration)
	best.job.UpdatedAt = now
	return copyOf(best.job), true, nil
}

// betterClaim reports whether candidate a is claimed before b: higher
// priority first, then earlier run time, then the lower identifier for a
// deterministic order among exact ties.
func betterClaim(a, b jobmodel.Job) bool {
	if a.Priority != b.Priority {
		return a.Priority > b.Priority
	}
	if !a.RunAt.Equal(b.RunAt) {
		return a.RunAt.Before(b.RunAt)
	}
	return bytes.Compare(a.ID[:], b.ID[:]) < 0
}

// Renew extends the lease of the running job matching the id and fence. A
// stale fence, a job in another state or an absent job is the matching
// sentinel, verbatim.
func (s *Store) Renew(ctx context.Context, id jobmodel.JobID, fence uint64, leaseDuration time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.guardOwned(id, fence)
	if err != nil {
		return err
	}
	rec.job.LeaseExpiresAt = s.now().Add(leaseDuration)
	rec.job.UpdatedAt = s.now()
	return nil
}

// MarkEffectStarted records that an irreversible effect began for the job
// matching the id and fence, before any handler acts. It is idempotent; a
// stale fence is a conflict, an absent job is not found.
func (s *Store) MarkEffectStarted(ctx context.Context, id jobmodel.JobID, fence uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.guardFence(id, fence)
	if err != nil {
		return err
	}
	rec.job.EffectStarted = true
	return nil
}

// Complete writes the engine's verdict and appends exactly one attempt
// record. A stale fence, a job in another state or an absent job is the
// matching sentinel; an attempt number that already exists for the job is an
// integrity fault, mirroring the attempt table's primary key.
func (s *Store) Complete(ctx context.Context, completion jobmodel.Completion) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.guardOwned(completion.JobID, completion.Fence)
	if err != nil {
		return err
	}
	for _, attempt := range rec.attempts {
		if attempt.Attempt == completion.Attempt {
			return faults.New(faults.CategoryInternal, codeDuplicateRow, detailDuplicateRow)
		}
	}
	if completion.Outcome == jobmodel.StatePending {
		rec.job.RunAt = completion.NextRunAt
	}
	if completion.RefundAttempt {
		rec.job.Refunds++
		rec.job.Attempts--
	}
	switch {
	case completion.AttemptOutcome == jobmodel.AttemptSnoozed:
		rec.job.Snoozes++
	case completion.ResetSnoozes:
		rec.job.Snoozes = 0
	}
	if completion.EffectStarted {
		rec.job.EffectStarted = true
	}
	rec.job.State = completion.Outcome
	rec.job.FaultCode = completion.FaultCode
	rec.job.UpdatedAt = s.now()
	rec.attempts = append(rec.attempts, jobmodel.Attempt{
		JobID:      completion.JobID,
		Attempt:    completion.Attempt,
		LeaseOwner: completion.AttemptWorker,
		StartedAt:  completion.AttemptStartedAt,
		EndedAt:    completion.AttemptEndedAt,
		Outcome:    completion.AttemptOutcome,
		FaultCode:  completion.FaultCode,
	})
	return nil
}

// Get returns a copy of the current record; an absent job is ErrNotFound.
func (s *Store) Get(ctx context.Context, id jobmodel.JobID) (jobmodel.Job, error) {
	if err := ctx.Err(); err != nil {
		return jobmodel.Job{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[id]
	if !ok {
		return jobmodel.Job{}, jobmodel.ErrNotFound
	}
	return copyOf(rec.job), nil
}

// RequestCancel sets the cooperative stop flag on any state, idempotently; an
// absent job is ErrNotFound.
func (s *Store) RequestCancel(ctx context.Context, id jobmodel.JobID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[id]
	if !ok {
		return jobmodel.ErrNotFound
	}
	rec.job.CancelRequested = true
	rec.job.UpdatedAt = s.now()
	return nil
}

// Requeue deliberately moves a failed or uncertain job back to pending with a
// raised fence and a cleared lease, without spending an attempt. Any other
// state is ErrAlreadyFinal, an absent job is ErrNotFound.
func (s *Store) Requeue(ctx context.Context, id jobmodel.JobID, faultCode string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[id]
	if !ok {
		return jobmodel.ErrNotFound
	}
	if rec.job.State != jobmodel.StateFailed && rec.job.State != jobmodel.StateUncertain {
		return jobmodel.ErrAlreadyFinal
	}
	rec.job.State = jobmodel.StatePending
	rec.job.Fence++
	rec.job.FaultCode = faultCode
	rec.job.LeaseOwner = ""
	rec.job.LeaseExpiresAt = epoch
	rec.job.UpdatedAt = s.now()
	return nil
}

// RecoverLapsed returns running jobs whose leases lapsed to pending when
// their effect safety allows a repeat and to uncertain when it does not,
// raising the fence and clearing the lease either way. Expiry is judged by
// the store's own clock; the recovery request's instant is carried for
// diagnosis. One pass recovers at most req.Limit jobs.
func (s *Store) RecoverLapsed(ctx context.Context, req jobmodel.RecoverRequest) (int, int, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var lapsed []*record
	for _, rec := range s.records {
		if rec.job.State == jobmodel.StateRunning && rec.job.LeaseExpiresAt.Before(now) {
			lapsed = append(lapsed, rec)
		}
	}
	sort.Slice(lapsed, func(i, j int) bool {
		if !lapsed[i].job.LeaseExpiresAt.Equal(lapsed[j].job.LeaseExpiresAt) {
			return lapsed[i].job.LeaseExpiresAt.Before(lapsed[j].job.LeaseExpiresAt)
		}
		return bytes.Compare(lapsed[i].job.ID[:], lapsed[j].job.ID[:]) < 0
	})
	if req.Limit > 0 && len(lapsed) > req.Limit {
		lapsed = lapsed[:req.Limit]
	}
	repeated, uncertain := 0, 0
	for _, rec := range lapsed {
		rec.job.Fence++
		rec.job.LeaseOwner = ""
		rec.job.LeaseExpiresAt = epoch
		rec.job.UpdatedAt = now
		if rec.job.EffectSafety == jobmodel.EffectOnceOnly && rec.job.EffectStarted {
			rec.job.State = jobmodel.StateUncertain
			uncertain++
			continue
		}
		rec.job.State = jobmodel.StatePending
		repeated++
	}
	return repeated, uncertain, nil
}

// Depth returns the number of pending jobs per requested queue; an empty
// request measures every queue.
func (s *Store) Depth(ctx context.Context, req jobmodel.DepthRequest) (map[jobmodel.Queue]int, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.depthLocked(req), nil
}

// depthLocked computes the pending-depth map; the caller holds the lock.
func (s *Store) depthLocked(req jobmodel.DepthRequest) map[jobmodel.Queue]int {
	wanted := make(map[jobmodel.Queue]bool, len(req.Queues))
	for _, queue := range req.Queues {
		wanted[queue] = true
	}
	depth := make(map[jobmodel.Queue]int)
	for _, rec := range s.records {
		if rec.job.State != jobmodel.StatePending {
			continue
		}
		if len(req.Queues) > 0 && !wanted[rec.job.Queue] {
			continue
		}
		depth[rec.job.Queue]++
	}
	return depth
}

// HasActiveConcurrency reports whether any pending or running job carries
// the concurrency key. The scheduler's overlap policy consults it through
// the dispatcher adapter before queueing a new turn behind an active one.
func (s *Store) HasActiveConcurrency(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rec := range s.records {
		if rec.job.ConcurrencyKey != key {
			continue
		}
		if rec.job.State == jobmodel.StatePending || rec.job.State == jobmodel.StateRunning {
			return true, nil
		}
	}
	return false, nil
}

// OldestWait returns the earliest run time among pending jobs of the
// requested queues and whether any exists; an empty request measures every
// queue.
func (s *Store) OldestWait(ctx context.Context, req jobmodel.DepthRequest) (time.Time, bool, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	wanted := make(map[jobmodel.Queue]bool, len(req.Queues))
	for _, queue := range req.Queues {
		wanted[queue] = true
	}
	var oldest time.Time
	found := false
	for _, rec := range s.records {
		if rec.job.State != jobmodel.StatePending {
			continue
		}
		if len(req.Queues) > 0 && !wanted[rec.job.Queue] {
			continue
		}
		if !found || rec.job.RunAt.Before(oldest) {
			oldest = rec.job.RunAt
			found = true
		}
	}
	return oldest, found, nil
}

// CountByState returns the number of records per state; only states with at
// least one record appear, mirroring a GROUP BY.
func (s *Store) CountByState(ctx context.Context) (map[jobmodel.State]int, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	counts := make(map[jobmodel.State]int)
	for _, rec := range s.records {
		counts[rec.job.State]++
	}
	return counts, nil
}

// finishSet is the distinct named type for the fixed set of finished
// states pruning removes, so the declared technical vocabulary is a named
// declaration with its own type rather than an anonymous word collection.
type finishSet map[jobmodel.State]bool

// prunableStates is the fixed vocabulary of finished states housekeeping may
// delete: succeeded, failed, cancelled and expired. Pending, running and
// uncertain records are never finished, so they always survive pruning. It
// is initialised once and only ever read.
var prunableStates = finishSet{
	jobmodel.StateSucceeded: true,
	jobmodel.StateFailed:    true,
	jobmodel.StateCancelled: true,
	jobmodel.StateExpired:   true,
}

// prunable reports whether a state is a finished state housekeeping may
// delete. A typed lookup inside the named vocabulary type is the same
// declaration the PostgreSQL store carries in its SQL, so both stores prune
// exactly the same states.
func prunable(state jobmodel.State) bool {
	return prunableStates[state]
}

// Prune deletes finished records (succeeded, failed, cancelled, expired)
// last updated before the cutoff, with their attempts, and returns how many
// jobs were deleted. Pending, running, uncertain and newer records stay.
func (s *Store) Prune(ctx context.Context, req jobmodel.PruneRequest) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	doomed := make([]*record, 0, len(s.records))
	for _, rec := range s.records {
		if prunable(rec.job.State) && rec.job.UpdatedAt.Before(req.FinishedBefore) {
			doomed = append(doomed, rec)
		}
	}
	if req.Limit > 0 && len(doomed) > req.Limit {
		doomed = doomed[:req.Limit]
	}
	for _, rec := range doomed {
		delete(s.records, rec.job.ID)
		delete(s.byIdem, idemKey{kind: rec.job.Kind, key: rec.job.IdempotencyKey})
	}
	return int64(len(doomed)), nil
}

// DeleteAll removes every job and attempt record and returns how many jobs
// were deleted; the Stage 08 data lifecycle calls it through the owner's
// operations.
func (s *Store) DeleteAll(ctx context.Context) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := int64(len(s.records))
	s.records = make(map[jobmodel.JobID]*record)
	s.byIdem = make(map[idemKey]jobmodel.JobID)
	return removed, nil
}

// Attempts returns a copy of the job's attempt history, oldest first; an
// absent job is ErrNotFound. It exists so the shared contract suite can
// verify the attempt rows a completion writes; the PostgreSQL store's rows
// are verified the same way by its own tests against the table.
func (s *Store) Attempts(ctx context.Context, id jobmodel.JobID) ([]jobmodel.Attempt, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[id]
	if !ok {
		return nil, jobmodel.ErrNotFound
	}
	return append([]jobmodel.Attempt(nil), rec.attempts...), nil
}

// guardOwned returns the record for the id in the running state with a
// matching fence, or the matching sentinel. Ownership means: the caller
// still holds the lease it was granted.
func (s *Store) guardOwned(id jobmodel.JobID, fence uint64) (*record, error) {
	rec, ok := s.records[id]
	if !ok {
		return nil, jobmodel.ErrNotFound
	}
	if rec.job.Fence != fence || rec.job.State != jobmodel.StateRunning {
		return nil, jobmodel.ErrFenceConflict
	}
	return rec, nil
}

// guardFence returns the record for the id with a matching fence, or the
// matching sentinel, without a state requirement.
func (s *Store) guardFence(id jobmodel.JobID, fence uint64) (*record, error) {
	rec, ok := s.records[id]
	if !ok {
		return nil, jobmodel.ErrNotFound
	}
	if rec.job.Fence != fence {
		return nil, jobmodel.ErrFenceConflict
	}
	return rec, nil
}

// copyOf returns an independent copy of the job so callers can never alias
// the store's internal record or its payload.
func copyOf(job jobmodel.Job) jobmodel.Job {
	job.Payload = append([]byte(nil), job.Payload...)
	return job
}
