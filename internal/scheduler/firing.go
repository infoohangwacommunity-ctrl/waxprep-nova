package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// loop is the service's single background goroutine: it owns both the firing
// passes and the recovery passes. Firing runs on the poll interval; recovery
// runs on its own interval — the recovery grace — because an occurrence
// becomes eligible for recovery exactly that long after it was recorded, so a
// pass per grace retries each failed handoff within about two graces without
// hammering the recorded-occurrence index at the firing loop's pace. One
// goroutine for both cadences keeps the stop path a single join. The startup
// recovery pass runs before the first tick: occurrences a previous process
// left recorded are already grace-old, and re-dispatching them is the first
// thing a restarted scheduler owes its schedules.
func (s *Service) loop(root context.Context) {
	defer close(s.loopDone)
	fireTicker := time.NewTicker(s.settings.Poll)
	defer fireTicker.Stop()
	recoveryTicker := time.NewTicker(s.settings.RecoveryGrace)
	defer recoveryTicker.Stop()
	s.recoveryPass(root)
	for {
		select {
		case <-root.Done():
			return
		case <-fireTicker.C:
			s.fireTick(root)
		case <-recoveryTicker.C:
			s.recoveryPass(root)
		}
	}
}

// fireTick runs one firing pass: it collects the due schedules bounded by the
// recovery batch and applies the firing policy to each. A failed collection
// withdraws readiness and ends the pass; per-schedule failures end that
// schedule's series alone, so one bad record never starves the rest of the
// batch.
func (s *Service) fireTick(ctx context.Context) {
	now := s.now()
	due, err := s.store.FindDue(ctx, now, s.settings.RecoveryBatch)
	if err != nil {
		s.storeFailed(ctx, eventFireFailed, err)
		return
	}
	s.storeRecovered()
	for i := range due {
		if ctx.Err() != nil {
			// Stop stops firing at once: an interrupted batch is picked up by
			// the next pass, and the recorded occurrences are the only
			// contract the recovery needs.
			return
		}
		s.fireSchedule(ctx, due[i], now)
	}
}

// fireSchedule applies the firing policy to one due schedule: it reads the
// current revision fresh — a cached revision could go stale across a change —
// classifies the stored due as on time or missed, and hands the chosen
// occurrence series to the firing chain.
func (s *Service) fireSchedule(ctx context.Context, schedule Schedule, now time.Time) {
	if schedule.NextDue.IsZero() {
		// A zero next due on an active schedule means the rules ran out but
		// the completing write never landed; completing here is the honest
		// repair instead of firing an occurrence with no due instant.
		s.completeSchedule(ctx, schedule)
		return
	}
	revision, err := s.store.GetRevision(ctx, schedule.ID, schedule.RevisionNumber)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			// The owner deleted the schedule between the collection and the
			// read; the cascade removed its occurrences, so nothing is due.
			s.logger.Debug(ctx, eventRevisionFetchFailed, slog.Any(attrFault, err))
			return
		}
		s.storeFailed(ctx, eventRevisionFetchFailed, err)
		return
	}
	window := effectiveWindow(revision.UsefulnessWindow, s.settings.UsefulnessWindowDefault)
	overdue := now.Sub(schedule.NextDue) > window
	missed := revision.MissedPolicy
	if missed == "" {
		missed = MissedRunOnceLate
	}
	if !overdue {
		s.fireSeries(ctx, schedule, revision, []time.Time{schedule.NextDue}, false)
		return
	}
	dues, err := s.missedDues(revision, schedule.NextDue, now)
	if err != nil {
		s.rulesFailed(ctx, err)
		return
	}
	switch missed {
	case MissedSkip:
		s.fireSeries(ctx, schedule, revision, dues, true)
	case MissedRunAll:
		s.fireSeries(ctx, schedule, revision, dues, false)
	default:
		// run-once-late — and any unknown policy value, which falls back to
		// the documented default — fires one occurrence for the latest missed
		// due the bounded walk found and advances past it.
		s.fireSeries(ctx, schedule, revision, dues[len(dues)-1:], false)
	}
}

// effectiveWindow resolves the usefulness window a revision fires under: the
// revision's own window when it carries one, otherwise the settings' default.
// The service always stores the resolved value, so the default here only
// covers revisions a foreign writer left at zero.
func effectiveWindow(revisionWindow, defaultWindow time.Duration) time.Duration {
	if revisionWindow <= 0 {
		return defaultWindow
	}
	return revisionWindow
}

// missedDues recomputes the occurrences that fell due between the schedule's
// stored due instant and now, oldest first, bounded by the recovery batch:
// the walk advances one candidate per step and never exceeds the batch, so a
// long outage catches up over consecutive passes instead of one unbounded
// walk. The stored due leads the list: it is the one occurrence the schedule
// already promised.
func (s *Service) missedDues(revision Revision, stored time.Time, now time.Time) ([]time.Time, error) {
	missed := []time.Time{stored}
	cursor := stored
	limits := s.grammarLimits()
	for len(missed) < s.settings.RecoveryBatch {
		next, ok, err := revision.Rules.NextAfter(cursor, limits)
		if err != nil {
			return nil, err
		}
		if !ok || next.After(now) {
			break
		}
		missed = append(missed, next)
		cursor = next
	}
	return missed, nil
}

// fireSeries walks one schedule's due instants in order. Each instant is
// claimed by one atomic firing transaction whose expected next due is the
// previous fire's advance, so the chain moves one occurrence at a time and a
// second server can never double-fire it. Every claimed occurrence then
// reaches its outcome: the downtime policy's skip, or the normal path of
// usefulness window, overlap policy and dispatch. When the advance runs out
// the rules ended, and the completing write ends the schedule.
func (s *Service) fireSeries(ctx context.Context, schedule Schedule, revision Revision,
	dues []time.Time, downtimeSkip bool) {
	limits := s.grammarLimits()
	window := effectiveWindow(revision.UsefulnessWindow, s.settings.UsefulnessWindowDefault)
	expected := schedule.NextDue
	for _, due := range dues {
		if ctx.Err() != nil {
			return
		}
		advance, ok, err := revision.Rules.NextAfter(due, limits)
		if err != nil {
			s.rulesFailed(ctx, err)
			return
		}
		// A due with no next occurrence is the rule set's last firing: the
		// zero advance completes the schedule once the occurrence is settled.
		var next time.Time
		if ok {
			next = advance
		}
		occurrence, err := newOccurrence(schedule, revision, due, s.now())
		if err != nil {
			s.logger.Warn(ctx, eventFireTransactionFailed, slog.Any(attrFault, err))
			return
		}
		fired, err := s.store.Fire(ctx, FireRequest{
			ScheduleID:      schedule.ID,
			ExpectedNextDue: expected,
			Occurrence:      occurrence,
			NewNextDue:      next,
		})
		if err != nil {
			// A duplicate due means another server recorded this
			// instant first — the same answer a false return gives,
			// arrived through the uniqueness guard — and a missing
			// schedule means the owner deleted it mid-series. Neither
			// is a store failure: the next pass re-reads the record
			// and re-derives the chain instead of guessing.
			if errors.Is(err, ErrDuplicateDue) || errors.Is(err, ErrNotFound) {
				s.logger.Debug(ctx, eventFireTransactionFailed, slog.Any(attrFault, err))
				return
			}
			s.storeFailed(ctx, eventFireTransactionFailed, err)
			return
		}
		if !fired {
			// Another server fired this schedule first; its chain owns the
			// schedule from here.
			return
		}
		if downtimeSkip {
			s.skipOccurrence(ctx, occurrence.ID, SkipDowntime)
		} else {
			s.dispatchOccurrence(ctx, schedule, revision, occurrence, window)
		}
		if next.IsZero() {
			s.completeSchedule(ctx, schedule)
			return
		}
		expected = next
	}
}

// newOccurrence builds the occurrence record one firing transaction writes:
// a fresh time-ordered identifier, the revision whose instruction the turn
// carries, the claimed due instant, and the recorded state whose age the
// recovery pass judges.
func newOccurrence(schedule Schedule, revision Revision, due time.Time, now time.Time) (Occurrence, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return Occurrence{}, faults.Wrap(err, faults.CategoryInternal, codeIdentifier, detailIdentifier)
	}
	return Occurrence{
		ID:             OccurrenceID(id),
		ScheduleID:     schedule.ID,
		RevisionNumber: revision.Number,
		Due:            due,
		State:          OccurrenceRecorded,
		CreatedAt:      now,
	}, nil
}

// dispatchOccurrence decides one claimed occurrence's outcome. The usefulness
// window comes first: an occurrence too old to be useful is skipped without
// consulting the dispatcher. The overlap policy follows: allow dispatches
// alongside with no concurrency key; every other policy probes the owner's
// active turn and dispatches under the owner's key, skipping when the policy
// says skip and a turn is active. A dispatcher that fails leaves the
// occurrence recorded for the recovery pass.
func (s *Service) dispatchOccurrence(ctx context.Context, schedule Schedule, revision Revision,
	occurrence Occurrence, window time.Duration) {
	now := s.now()
	if now.Sub(occurrence.Due) > window {
		s.skipOccurrence(ctx, occurrence.ID, SkipUsefulness)
		return
	}
	overlap := revision.OverlapPolicy
	if overlap == "" {
		overlap = OverlapSkip
	}
	if overlap == OverlapAllow {
		s.dispatchTurn(ctx, schedule, revision, occurrence, now, ConcurrencyKey(""))
		return
	}
	key := OwnerConcurrencyKey(schedule.Owner)
	active, err := s.dispatcher.ActiveTurn(ctx, key)
	if err != nil {
		// An unavailable answer is never a silent no: the occurrence stays
		// recorded and the recovery pass finishes the handoff.
		s.logger.Warn(ctx, eventActiveTurnFailed, slog.Any(attrFault, err))
		return
	}
	if active && overlap != OverlapQueueOne {
		// The skip policy — and any unknown value, which falls back to the
		// conservative default — refuses to overlap the owner's active turn.
		s.skipOccurrence(ctx, occurrence.ID, SkipOverlap)
		return
	}
	// queue-one queues behind the active turn through the key; skip with
	// nothing active dispatches under the same key so the owner's turns
	// still cannot run simultaneously.
	s.dispatchTurn(ctx, schedule, revision, occurrence, now, key)
}

// dispatchTurn hands one occurrence to background execution and confirms the
// handoff. The turn carries exactly the identifiers the payload contract
// holds, and the concurrency key is the overlap policy's decision. A dispatch
// that fails is logged once and the occurrence stays recorded: the dispatch
// is idempotent on the occurrence, so the recovery pass may repeat it safely.
func (s *Service) dispatchTurn(ctx context.Context, schedule Schedule, revision Revision,
	occurrence Occurrence, now time.Time, key ConcurrencyKey) {
	turn := Turn{
		ScheduleID:     schedule.ID,
		RevisionNumber: revision.Number,
		OccurrenceID:   occurrence.ID,
		Owner:          schedule.Owner,
		Due:            occurrence.Due,
		ConcurrencyKey: key,
	}
	if err := s.dispatcher.DispatchTurn(ctx, turn); err != nil {
		s.logger.Warn(ctx, eventDispatchFailed, slog.Any(attrFault, err))
		return
	}
	if err := s.store.MarkDispatched(ctx, ScheduleID(occurrence.ID), now); err != nil {
		// The store contract declares the occurrence marks with the schedule
		// identifier kind; both identifier kinds are the same sixteen-byte
		// shape, so the conversion widens the contract's own naming. A
		// missing occurrence means the owner deleted the schedule between the
		// fire and the confirmation; the handoff stands and there is nothing
		// left to confirm.
		if errors.Is(err, ErrNotFound) {
			s.logger.Debug(ctx, eventOccurrenceMarkFailed, slog.Any(attrFault, err))
			return
		}
		s.storeFailed(ctx, eventOccurrenceMarkFailed, err)
		return
	}
	s.telemetry.recordLag(context.WithoutCancel(ctx), int64(now.Sub(occurrence.Due).Seconds()))
	s.telemetry.recordOutcome(context.WithoutCancel(ctx), outcomeDispatched)
}

// skipOccurrence marks one claimed occurrence skipped with a technical reason
// and counts it. A vanished occurrence — its schedule deleted between the
// fire and the mark — is a legitimate answer, logged quietly with the
// handoff nothing left to remember. Any other failed mark leaves the
// occurrence recorded — the recovery pass owns it — and withdraws readiness
// like every failed store interaction.
func (s *Service) skipOccurrence(ctx context.Context, id OccurrenceID, reason SkipReason) {
	if err := s.store.MarkSkipped(ctx, ScheduleID(id), reason, s.now()); err != nil {
		if errors.Is(err, ErrNotFound) {
			s.logger.Debug(ctx, eventOccurrenceMarkFailed, slog.Any(attrFault, err))
			return
		}
		s.storeFailed(ctx, eventOccurrenceMarkFailed, err)
		return
	}
	s.telemetry.recordSkipped(context.WithoutCancel(ctx), reason)
}

// completeSchedule marks a schedule whose rules ran out completed. The
// store's completing sweep skips its still-recorded occurrences with the
// schedule-ended reason: a completed schedule's turns must not run later.
func (s *Service) completeSchedule(ctx context.Context, schedule Schedule) {
	if err := s.store.Complete(ctx, schedule.ID); err != nil {
		if errors.Is(err, ErrNotFound) {
			s.logger.Debug(ctx, eventOccurrenceMarkFailed, slog.Any(attrFault, err))
			return
		}
		s.storeFailed(ctx, eventOccurrenceMarkFailed, err)
	}
}

// recoveryPass re-dispatches the handoffs that never completed: occurrences
// still recorded at least one grace after their firing transaction, oldest
// first, in batches separated by the injected spread so recovering servers do
// not stampede. The dispatch is idempotent on the occurrence, so the pass may
// run on every server and repeat safely. A pass ends when a batch comes back
// short, when a full batch recovered nothing — a dispatcher refusing every
// handoff would otherwise repeat the same failures forever, and the next
// interval owns the retry — or when its context ends. A completed pass bumps
// the recovery counter, the service's steady heartbeat that the recovery loop
// is alive.
func (s *Service) recoveryPass(ctx context.Context) {
	now := s.now()
	for {
		if ctx.Err() != nil {
			return
		}
		batch, err := s.store.FindRecoverable(ctx, RecoveryQuery{
			Now:         now,
			GraceBefore: s.settings.RecoveryGrace,
			Limit:       s.settings.RecoveryBatch,
		})
		if err != nil {
			s.storeFailed(ctx, eventRecoveryFailed, err)
			return
		}
		s.storeRecovered()
		if len(batch) == 0 {
			break
		}
		recovered := 0
		for i := range batch {
			if ctx.Err() != nil {
				return
			}
			if s.recoverOccurrence(ctx, batch[i], now) {
				recovered++
			}
		}
		if len(batch) < s.settings.RecoveryBatch {
			// A short batch drained the backlog; the next pass covers new
			// failures.
			break
		}
		if recovered == 0 {
			// A full batch with nothing recovered means every handoff was
			// refused again; another round would repeat it one-to-one.
			break
		}
		if !s.sleepSpread(ctx) {
			return
		}
	}
	s.telemetry.recordRecoveryPass(context.WithoutCancel(ctx))
}

// sleepSpread waits the injected spread between recovery batches, stopping
// early once the loop's context ends. It reports whether the wait completed.
func (s *Service) sleepSpread(ctx context.Context) bool {
	delay := s.spread(s.settings.RecoverySpread)
	if delay <= 0 {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// recoverOccurrence finishes one interrupted handoff. The occurrence record
// carries no concurrency decision, so the turn is rebuilt from the
// occurrence's schedule and revision: allow dispatches with no key, every
// other policy under the owner's key. The key is the whole guarantee the
// recovery needs — background execution holds one running job per key, so a
// recovered turn can never run alongside the owner's active one whatever the
// fire-time probe answered. No active-turn probe runs here: finishing an
// admitted handoff late once is the at-least-once contract. The usefulness
// window does apply, because a recorded occurrence is not proof of admission
// — the fire path records before it decides, so a pass that reaches an
// occurrence the fire path has not settled yet must not dispatch a due the
// window has already expired. It reports whether the occurrence reached
// dispatched, the progress signal that bounds the pass's rounds.
func (s *Service) recoverOccurrence(ctx context.Context, occurrence Occurrence, now time.Time) bool {
	schedule, err := s.store.Get(ctx, occurrence.ScheduleID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			// The owner deleted the schedule between the batch and the
			// handoff; the cascade removed the occurrence, so there is
			// nothing left to recover.
			s.logger.Debug(ctx, eventRecoveryMissing, slog.Any(attrFault, err))
			return false
		}
		s.storeFailed(ctx, eventRecoveryFailed, err)
		return false
	}
	revision, err := s.store.GetRevision(ctx, occurrence.ScheduleID, occurrence.RevisionNumber)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			s.logger.Debug(ctx, eventRecoveryMissing, slog.Any(attrFault, err))
			return false
		}
		s.storeFailed(ctx, eventRecoveryFailed, err)
		return false
	}
	// The window the fire path would have applied, on the pass's own instant.
	// Settling the occurrence here keeps the two paths' verdicts identical
	// whichever of them reached the occurrence first.
	window := effectiveWindow(revision.UsefulnessWindow, s.settings.UsefulnessWindowDefault)
	if now.Sub(occurrence.Due) > window {
		s.skipOccurrence(ctx, occurrence.ID, SkipUsefulness)
		return false
	}
	key := OwnerConcurrencyKey(schedule.Owner)
	if revision.OverlapPolicy == OverlapAllow {
		key = ConcurrencyKey("")
	}
	turn := Turn{
		ScheduleID:     occurrence.ScheduleID,
		RevisionNumber: occurrence.RevisionNumber,
		OccurrenceID:   occurrence.ID,
		Owner:          schedule.Owner,
		Due:            occurrence.Due,
		ConcurrencyKey: key,
	}
	if err := s.dispatcher.DispatchTurn(ctx, turn); err != nil {
		s.logger.Warn(ctx, eventDispatchFailed, slog.Any(attrFault, err))
		return false
	}
	if err := s.store.MarkDispatched(ctx, ScheduleID(occurrence.ID), now); err != nil {
		if errors.Is(err, ErrNotFound) {
			s.logger.Debug(ctx, eventOccurrenceMarkFailed, slog.Any(attrFault, err))
			return false
		}
		s.storeFailed(ctx, eventOccurrenceMarkFailed, err)
		return false
	}
	s.telemetry.recordLag(context.WithoutCancel(ctx), int64(now.Sub(occurrence.Due).Seconds()))
	s.telemetry.recordOutcome(context.WithoutCancel(ctx), outcomeRecovered)
	return true
}

// storeFailed records a failed store interaction: readiness is withdrawn —
// never liveness — and the failure is logged once with its safe fault
// rendering. The runtime's next Report re-evaluates the verdict.
func (s *Service) storeFailed(ctx context.Context, event string, err error) {
	s.storeHealthy.Store(false)
	s.logger.Warn(ctx, event, slog.Any(attrFault, err))
}

// storeRecovered records a successful store interaction: the firing or
// recovery pass that reached the store restores readiness until a later
// interaction fails again.
func (s *Service) storeRecovered() {
	s.storeHealthy.Store(true)
}

// rulesFailed records a rule calculation failure. A validated revision cannot
// produce it, so it names stored state this build cannot interpret; it is
// logged once, the schedule is left due and the next pass retries — a rules
// failure is not a store failure, so it does not withdraw readiness.
func (s *Service) rulesFailed(ctx context.Context, err error) {
	s.logger.Warn(ctx, eventRulesFailed, slog.Any(attrFault, err))
}
