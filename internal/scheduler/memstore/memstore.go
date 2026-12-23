// Package memstore implements the schedule-model store contract entirely in
// memory, with the same semantics as the PostgreSQL store, so the scheduler
// service, the shared contract suite and the service tests can run without a
// database. It implements the store part of the responsibility line
// "Scheduling: owns schedules, the composable time grammar, occurrence
// records and recovery of missed runs" from docs/ARCHITECTURE.md, for the
// internal/scheduler tree.
//
// It does not own: schedule policy (the service owns validation, firing and
// recovery), durability (records live only as long as the process, so this is
// a test and development store, never a production one), or any
// interpretation of the instruction a revision carries — the opaque value is
// held exactly as the caller supplied it and never revealed, formatted or
// branched on; the in-memory store needs no governed access because nothing
// ever leaves the process.
//
// The store judges timestamps by its own injected clock and returns the
// schedmodel sentinels verbatim, so the shared contract suite proves the same
// behaviour the PostgreSQL store implements.
package memstore

import (
	"bytes"
	"context"
	"sort"
	"sync"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/internal/schedmodel"
)

// Fault codes and details for the store's own construction and integrity
// failures, fixed technical identifiers inside the scheduler taxonomy.
const (
	codeNilClock         = "SCHED-NIL-CLOCK"
	codeDuplicateRecord  = "SCHED-DUPLICATE-RECORD"
	codeRevisionMismatch = "SCHED-REVISION-MISMATCH"
	codeStateConflict    = "SCHED-STATE-CONFLICT"
	codeOccurrenceStale  = "SCHED-OCCURRENCE-STALE"

	detailNilClock         = "the in-memory schedule store requires an injected clock; record timestamps and change windows are judged by it"
	detailDuplicateRecord  = "a record with the same identifier already exists in the store"
	detailRevisionMismatch = "the revision does not belong to the schedule it was offered with"
	detailStateConflict    = "the schedule's state does not allow the requested transition"
	detailOccurrenceStale  = "the occurrence already moved past the requested transition"
)

// dueKey is the composite under which one occurrence per schedule and due
// time exists, mirroring the PostgreSQL unique constraint.
type dueKey struct {
	schedule schedmodel.ScheduleID
	due      time.Time
}

// scheduleEntry is one schedule with its append-only revisions, its
// occurrences, and the internal revision-creation stamps the change-cap
// window needs (the model's revision value carries no timestamp by design;
// the stores keep the bookkeeping).
type scheduleEntry struct {
	schedule       schedmodel.Schedule
	revisions      map[int]schedmodel.Revision
	revisionStamps map[int]time.Time
	occurrences    map[schedmodel.OccurrenceID]*schedmodel.Occurrence
	dueIndex       map[dueKey]schedmodel.OccurrenceID
}

// Store is the in-memory schedmodel.Store. The zero value is not usable; New
// constructs it. It is safe for concurrent use: every operation runs under
// one mutex, which is this store's version of the PostgreSQL row locks.
type Store struct {
	mu        sync.Mutex
	now       func() time.Time
	schedules map[schedmodel.ScheduleID]*scheduleEntry
}

// New constructs the store around an injected clock. A nil clock is a
// construction fault: record timestamps and the revision change window depend
// on it, so a missing clock cannot be guessed.
func New(now func() time.Time) (*Store, error) {
	if now == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilClock, detailNilClock)
	}
	return &Store{now: now, schedules: make(map[schedmodel.ScheduleID]*scheduleEntry)}, nil
}

// Create stores a new schedule and its first revision together: the pair is
// visible completely or not at all, the same transaction the PostgreSQL
// store applies. A duplicate schedule identifier and a revision naming a
// different schedule are integrity faults.
func (s *Store) Create(ctx context.Context, schedule schedmodel.Schedule, revision schedmodel.Revision) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if revision.ScheduleID != schedule.ID {
		return faults.New(faults.CategoryValidation, codeRevisionMismatch, detailRevisionMismatch)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.schedules[schedule.ID]; exists {
		return faults.New(faults.CategoryInternal, codeDuplicateRecord, detailDuplicateRecord)
	}
	now := s.now()
	entry := &scheduleEntry{
		schedule:       copySchedule(schedule),
		revisions:      make(map[int]schedmodel.Revision),
		revisionStamps: make(map[int]time.Time),
		occurrences:    make(map[schedmodel.OccurrenceID]*schedmodel.Occurrence),
		dueIndex:       make(map[dueKey]schedmodel.OccurrenceID),
	}
	entry.revisions[revision.Number] = revision
	entry.revisionStamps[revision.Number] = now
	s.schedules[schedule.ID] = entry
	return nil
}

// Get returns a copy of the current schedule record; an absent schedule is
// ErrNotFound.
func (s *Store) Get(ctx context.Context, id schedmodel.ScheduleID) (schedmodel.Schedule, error) {
	if err := ctx.Err(); err != nil {
		return schedmodel.Schedule{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.schedules[id]
	if !ok {
		return schedmodel.Schedule{}, schedmodel.ErrNotFound
	}
	return copySchedule(entry.schedule), nil
}

// GetOwned returns the schedule only when it belongs to the owner. A wrong
// owner and a missing schedule answer identically, so ownership probes learn
// nothing about other owners' schedules.
func (s *Store) GetOwned(ctx context.Context, id schedmodel.ScheduleID, owner schedmodel.OwnerID) (schedmodel.Schedule, error) {
	if err := ctx.Err(); err != nil {
		return schedmodel.Schedule{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.schedules[id]
	if !ok || entry.schedule.Owner != owner {
		return schedmodel.Schedule{}, schedmodel.ErrNotFound
	}
	return copySchedule(entry.schedule), nil
}

// GetRevision returns a copy of one revision by number, exactly as it was
// stored: revisions are immutable, so the value can only be absent, never
// changed.
func (s *Store) GetRevision(ctx context.Context, id schedmodel.ScheduleID, number int) (schedmodel.Revision, error) {
	if err := ctx.Err(); err != nil {
		return schedmodel.Revision{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.schedules[id]
	if !ok {
		return schedmodel.Revision{}, schedmodel.ErrNotFound
	}
	revision, ok := entry.revisions[number]
	if !ok {
		return schedmodel.Revision{}, schedmodel.ErrNotFound
	}
	return revision, nil
}

// ListByOwner returns the owner's schedules, newest first. A non-positive
// limit returns every schedule the owner holds.
func (s *Store) ListByOwner(ctx context.Context, query schedmodel.OwnerQuery) ([]schedmodel.Schedule, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var owned []*scheduleEntry
	for _, entry := range s.schedules {
		if entry.schedule.Owner == query.Owner {
			owned = append(owned, entry)
		}
	}
	sort.Slice(owned, func(i, j int) bool {
		if !owned[i].schedule.CreatedAt.Equal(owned[j].schedule.CreatedAt) {
			return owned[i].schedule.CreatedAt.After(owned[j].schedule.CreatedAt)
		}
		return bytes.Compare(owned[i].schedule.ID[:], owned[j].schedule.ID[:]) < 0
	})
	if query.Limit > 0 && len(owned) > query.Limit {
		owned = owned[:query.Limit]
	}
	out := make([]schedmodel.Schedule, 0, len(owned))
	for _, entry := range owned {
		out = append(out, copySchedule(entry.schedule))
	}
	return out, nil
}

// CountActiveByOwner returns how many active schedules the owner holds.
func (s *Store) CountActiveByOwner(ctx context.Context, owner schedmodel.OwnerID) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, entry := range s.schedules {
		if entry.schedule.Owner == owner && entry.schedule.State == schedmodel.ScheduleActive {
			count++
		}
	}
	return count, nil
}

// CountRevisionsSince counts the owner's revisions recorded after the
// instant, from the store's own revision stamps: the model's revision value
// deliberately carries no timestamp, so the store keeps the bookkeeping the
// self-service change cap reads.
func (s *Store) CountRevisionsSince(ctx context.Context, owner schedmodel.OwnerID, since time.Time) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, entry := range s.schedules {
		if entry.schedule.Owner != owner {
			continue
		}
		for _, stamp := range entry.revisionStamps {
			if stamp.After(since) {
				count++
			}
		}
	}
	return count, nil
}

// AppendRevision stores a new immutable revision and updates the schedule's
// current number, next due and updated timestamp together. Only an active or
// paused schedule may change; a duplicate number is ErrDuplicateRevision, and
// a revision naming another schedule is a validation fault.
func (s *Store) AppendRevision(ctx context.Context, id schedmodel.ScheduleID, revision schedmodel.Revision, newNextDue time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if revision.ScheduleID != id {
		return faults.New(faults.CategoryValidation, codeRevisionMismatch, detailRevisionMismatch)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.schedules[id]
	if !ok {
		return schedmodel.ErrNotFound
	}
	if entry.schedule.State != schedmodel.ScheduleActive && entry.schedule.State != schedmodel.SchedulePaused {
		return faults.New(faults.CategoryValidation, codeStateConflict, detailStateConflict)
	}
	if _, exists := entry.revisions[revision.Number]; exists {
		return schedmodel.ErrDuplicateRevision
	}
	now := s.now()
	entry.revisions[revision.Number] = revision
	entry.revisionStamps[revision.Number] = now
	entry.schedule.RevisionNumber = revision.Number
	entry.schedule.NextDue = newNextDue
	entry.schedule.UpdatedAt = now
	return nil
}

// Pause moves an active schedule to paused. Every other state, a wrong owner
// and a missing schedule are refused; the wrong owner answers exactly like a
// missing schedule.
func (s *Store) Pause(ctx context.Context, id schedmodel.ScheduleID, owner schedmodel.OwnerID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.transitionOwned(id, owner, schedmodel.ScheduleActive, schedmodel.SchedulePaused)
}

// Resume returns a paused schedule to active with the recalculated next due
// the service supplies; the store itself never derives instants from rules.
func (s *Store) Resume(ctx context.Context, id schedmodel.ScheduleID, owner schedmodel.OwnerID, newNextDue time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.schedules[id]
	if !ok || entry.schedule.Owner != owner {
		return schedmodel.ErrNotFound
	}
	if entry.schedule.State != schedmodel.SchedulePaused {
		return faults.New(faults.CategoryValidation, codeStateConflict, detailStateConflict)
	}
	entry.schedule.State = schedmodel.ScheduleActive
	entry.schedule.NextDue = newNextDue
	entry.schedule.UpdatedAt = s.now()
	return nil
}

// Cancel ends an active or paused schedule and skips its still-recorded
// occurrences with the schedule-ended reason: a cancelled schedule's turns
// must not run later.
func (s *Store) Cancel(ctx context.Context, id schedmodel.ScheduleID, owner schedmodel.OwnerID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.schedules[id]
	if !ok || entry.schedule.Owner != owner {
		return schedmodel.ErrNotFound
	}
	if entry.schedule.State != schedmodel.ScheduleActive && entry.schedule.State != schedmodel.SchedulePaused {
		return faults.New(faults.CategoryValidation, codeStateConflict, detailStateConflict)
	}
	entry.schedule.State = schedmodel.ScheduleCancelled
	entry.schedule.UpdatedAt = s.now()
	s.skipRecordedLocked(entry, schedmodel.SkipCompleted)
	return nil
}

// Complete marks an active schedule completed — its rules ran out of future
// occurrences — and skips its still-recorded occurrences with the
// schedule-ended reason.
func (s *Store) Complete(ctx context.Context, id schedmodel.ScheduleID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.schedules[id]
	if !ok {
		return schedmodel.ErrNotFound
	}
	if entry.schedule.State != schedmodel.ScheduleActive {
		return faults.New(faults.CategoryValidation, codeStateConflict, detailStateConflict)
	}
	entry.schedule.State = schedmodel.ScheduleCompleted
	entry.schedule.UpdatedAt = s.now()
	s.skipRecordedLocked(entry, schedmodel.SkipCompleted)
	return nil
}

// Fire performs the atomic firing transaction: the occurrence is inserted
// and the schedule's next due advances only when the expected next due still
// matches. A mismatch returns false without writing — another server fired
// the schedule first. A duplicate (schedule, due) is ErrDuplicateDue.
func (s *Store) Fire(ctx context.Context, req schedmodel.FireRequest) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if req.Occurrence.ScheduleID != req.ScheduleID {
		return false, faults.New(faults.CategoryValidation, codeRevisionMismatch, detailRevisionMismatch)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.schedules[req.ScheduleID]
	if !ok {
		return false, schedmodel.ErrNotFound
	}
	if entry.schedule.State != schedmodel.ScheduleActive || !entry.schedule.NextDue.Equal(req.ExpectedNextDue) {
		return false, nil
	}
	key := dueKey{schedule: req.ScheduleID, due: req.Occurrence.Due}
	if _, clash := entry.dueIndex[key]; clash {
		return false, schedmodel.ErrDuplicateDue
	}
	occurrence := req.Occurrence
	entry.occurrences[occurrence.ID] = &occurrence
	entry.dueIndex[key] = occurrence.ID
	entry.schedule.NextDue = req.NewNextDue
	entry.schedule.UpdatedAt = s.now()
	return true, nil
}

// FindDue returns active schedules with next-due instants at or before the
// given instant, oldest first. A non-positive limit returns every due
// schedule.
func (s *Store) FindDue(ctx context.Context, dueBy time.Time, limit int) ([]schedmodel.Schedule, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var due []*scheduleEntry
	for _, entry := range s.schedules {
		if entry.schedule.State == schedmodel.ScheduleActive && !entry.schedule.NextDue.After(dueBy) {
			due = append(due, entry)
		}
	}
	sort.Slice(due, func(i, j int) bool {
		if !due[i].schedule.NextDue.Equal(due[j].schedule.NextDue) {
			return due[i].schedule.NextDue.Before(due[j].schedule.NextDue)
		}
		return bytes.Compare(due[i].schedule.ID[:], due[j].schedule.ID[:]) < 0
	})
	if limit > 0 && len(due) > limit {
		due = due[:limit]
	}
	out := make([]schedmodel.Schedule, 0, len(due))
	for _, entry := range due {
		out = append(out, copySchedule(entry.schedule))
	}
	return out, nil
}

// MarkDispatched confirms the handoff for one occurrence, bumping the
// schedule's fired count on the recorded-to-dispatched transition. Repeating
// the confirmation is a no-op; an occurrence that already skipped or ended
// is stale, and an absent one is not found.
func (s *Store) MarkDispatched(ctx context.Context, occurrenceID schedmodel.ScheduleID, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	occurrence, entry, ok := s.locate(occurrenceID)
	if !ok {
		return schedmodel.ErrNotFound
	}
	switch occurrence.State {
	case schedmodel.OccurrenceRecorded:
		occurrence.State = schedmodel.OccurrenceDispatched
		occurrence.DispatchedAt = at
		entry.schedule.FiredCount++
		entry.schedule.UpdatedAt = s.now()
		return nil
	case schedmodel.OccurrenceDispatched:
		occurrence.DispatchedAt = at
		return nil
	default:
		return faults.New(faults.CategoryInternal, codeOccurrenceStale, detailOccurrenceStale)
	}
}

// MarkSkipped skips one occurrence with a technical reason, bumping the
// schedule's skipped count on the transition. Repeating the same skip is a
// no-op; a different reason or an already-dispatched occurrence is stale.
func (s *Store) MarkSkipped(ctx context.Context, occurrenceID schedmodel.ScheduleID, reason schedmodel.SkipReason, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	occurrence, entry, ok := s.locate(occurrenceID)
	if !ok {
		return schedmodel.ErrNotFound
	}
	switch {
	case occurrence.State == schedmodel.OccurrenceRecorded:
		occurrence.State = schedmodel.OccurrenceSkipped
		occurrence.SkipReason = reason
		entry.schedule.SkippedCount++
		entry.schedule.UpdatedAt = s.now()
		return nil
	case occurrence.State == schedmodel.OccurrenceSkipped && occurrence.SkipReason == reason:
		return nil
	default:
		return faults.New(faults.CategoryInternal, codeOccurrenceStale, detailOccurrenceStale)
	}
}

// FindRecoverable returns recorded occurrences at least as old as the query's
// grace, oldest first, so a recovery pass re-dispatches exactly the handoffs
// that never completed while never racing an in-flight one.
func (s *Store) FindRecoverable(ctx context.Context, query schedmodel.RecoveryQuery) ([]schedmodel.Occurrence, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := query.Now.Add(-query.GraceBefore)
	var due []*schedmodel.Occurrence
	for _, entry := range s.schedules {
		for _, occurrence := range entry.occurrences {
			if occurrence.State == schedmodel.OccurrenceRecorded && !occurrence.CreatedAt.After(cutoff) {
				due = append(due, occurrence)
			}
		}
	}
	sort.Slice(due, func(i, j int) bool {
		if !due[i].CreatedAt.Equal(due[j].CreatedAt) {
			return due[i].CreatedAt.Before(due[j].CreatedAt)
		}
		return bytes.Compare(due[i].ID[:], due[j].ID[:]) < 0
	})
	if query.Limit > 0 && len(due) > query.Limit {
		due = due[:query.Limit]
	}
	out := make([]schedmodel.Occurrence, 0, len(due))
	for _, occurrence := range due {
		out = append(out, *occurrence)
	}
	return out, nil
}

// OccurrenceStates counts one schedule's occurrences by state.
func (s *Store) OccurrenceStates(ctx context.Context, id schedmodel.ScheduleID) (map[schedmodel.OccurrenceState]int, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.schedules[id]
	if !ok {
		return nil, schedmodel.ErrNotFound
	}
	counts := make(map[schedmodel.OccurrenceState]int)
	for _, occurrence := range entry.occurrences {
		counts[occurrence.State]++
	}
	return counts, nil
}

// RecalculateDue replaces the stored next-due of active schedules from the
// supplied derived instants and returns how many values actually moved. This
// is the timezone-data-change recovery: the caller re-derives instants from
// the stored local intent, and only a changed derivation is a move.
func (s *Store) RecalculateDue(ctx context.Context, nextDue map[schedmodel.ScheduleID]time.Time) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	moved := 0
	for id, derived := range nextDue {
		entry, ok := s.schedules[id]
		if !ok || entry.schedule.State != schedmodel.ScheduleActive {
			continue
		}
		if entry.schedule.NextDue.Equal(derived) {
			continue
		}
		entry.schedule.NextDue = derived
		entry.schedule.UpdatedAt = s.now()
		moved++
	}
	return moved, nil
}

// PruneOccurrences deletes finished occurrence records — dispatched or
// skipped, the states whose handoff already happened or was deliberately
// declined — older than the cutoff, and returns how many were removed. A
// recorded occurrence is never cleanup's to remove, however old: it is
// either waiting for its dispatch or waiting for recovery, and deleting it
// would make stuck work disappear silently. A non-positive limit removes
// everything older at once.
func (s *Store) PruneOccurrences(ctx context.Context, before time.Time, limit int) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := int64(0)
	for _, entry := range s.schedules {
		for id, occurrence := range entry.occurrences {
			finished := occurrence.State == schedmodel.OccurrenceDispatched ||
				occurrence.State == schedmodel.OccurrenceSkipped
			if finished && occurrence.CreatedAt.Before(before) {
				delete(entry.occurrences, id)
				delete(entry.dueIndex, dueKey{schedule: entry.schedule.ID, due: occurrence.Due})
				removed++
				if limit > 0 && removed >= int64(limit) {
					return removed, nil
				}
			}
		}
	}
	return removed, nil
}

// PruneEnded deletes schedules that ended before the cutoff, with their
// revisions and occurrences, and returns how many schedules were removed.
func (s *Store) PruneEnded(ctx context.Context, before time.Time, limit int) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := int64(0)
	for id, entry := range s.schedules {
		ended := entry.schedule.State == schedmodel.ScheduleCompleted ||
			entry.schedule.State == schedmodel.ScheduleCancelled
		if ended && entry.schedule.UpdatedAt.Before(before) {
			delete(s.schedules, id)
			removed++
			if limit > 0 && removed >= int64(limit) {
				return removed, nil
			}
		}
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
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := int64(0)
	for id, entry := range s.schedules {
		if entry.schedule.Owner == owner {
			delete(s.schedules, id)
			removed++
		}
	}
	return removed, nil
}

// transitionOwned applies one owned state transition: the schedule must exist
// and belong to the owner, and its state must be the expected one. The wrong
// owner and a missing schedule answer identically.
func (s *Store) transitionOwned(id schedmodel.ScheduleID, owner schedmodel.OwnerID, from, to schedmodel.ScheduleState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.schedules[id]
	if !ok || entry.schedule.Owner != owner {
		return schedmodel.ErrNotFound
	}
	if entry.schedule.State != from {
		return faults.New(faults.CategoryValidation, codeStateConflict, detailStateConflict)
	}
	entry.schedule.State = to
	entry.schedule.UpdatedAt = s.now()
	return nil
}

// skipRecordedLocked skips every still-recorded occurrence of the entry with
// the given reason and counts them on the schedule. The caller holds the
// lock.
func (s *Store) skipRecordedLocked(entry *scheduleEntry, reason schedmodel.SkipReason) {
	for _, occurrence := range entry.occurrences {
		if occurrence.State != schedmodel.OccurrenceRecorded {
			continue
		}
		occurrence.State = schedmodel.OccurrenceSkipped
		occurrence.SkipReason = reason
		entry.schedule.SkippedCount++
	}
}

// locate finds an occurrence by identifier and the schedule entry that owns
// it. The parameter's type is the store contract's own declaration; occurrence
// identifiers and schedule identifiers share the same sixteen-byte shape, so
// the conversion is a widening of the contract's naming, not a reinterpretation.
func (s *Store) locate(id schedmodel.ScheduleID) (*schedmodel.Occurrence, *scheduleEntry, bool) {
	key := schedmodel.OccurrenceID(id)
	for _, entry := range s.schedules {
		if occurrence, ok := entry.occurrences[key]; ok {
			return occurrence, entry, true
		}
	}
	return nil, nil, false
}

// copySchedule returns an independent copy of the schedule record so callers
// can never alias the store's internal value.
func copySchedule(schedule schedmodel.Schedule) schedmodel.Schedule {
	return schedule
}
