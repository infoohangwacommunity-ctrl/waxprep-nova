// The scheduler service tests assemble the service over the in-memory store
// with a frozen injectable clock, a recording store wrapper and a fake
// dispatcher, so firing, recovery and lifecycle behaviour is observed on
// deterministic instants while the loop's tickers run on real time. They are
// white-box on purpose: the loop's private pass functions, the fault-code
// constants and the readiness details are unexported contracts, and these
// tests are their proof.

package scheduler

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	metricnoop "go.opentelemetry.io/otel/metric/noop"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/memstore"
)

// Fixed technical vocabulary of the service tests: the owners, the zone, the
// meter name, the opaque instructions and the budgets every bounded wait and
// stop uses. They are test data, not service vocabulary.
const (
	testOwnerAna OwnerID = "owner-ana"
	testOwnerBen OwnerID = "owner-ben"

	testZoneUTC   = "UTC"
	testMeterName = "waxprep-scheduler-test"

	instructionSentinel = "SENTINEL-c31d9f62-model-interpretation"
	testInstructionBody = "TEST-a4b8c2d0-model-interpretation"

	// waitBudget bounds every poll loop that waits for the service's real-time
	// loop to settle; stopBudget bounds every Stop the cleanup issues.
	//
	// waitBudget is patience rather than an assertion: every wait still demands
	// an exact outcome, and the settle it waits for measures under ten
	// milliseconds even covered and under a saturated four-core load. Two
	// seconds was nevertheless not enough on a hosted runner, where twenty-eight
	// covered package binaries compete for four cores and one wait stalled past
	// the budget while the rest of the package ran normally. Ten seconds is a
	// margin the measured settle time cannot approach.
	//
	// stopBudget stays at two seconds: the stop tests assert on it as a latency
	// bound for the drain, so raising it would weaken that assertion rather than
	// merely add patience.
	waitBudget = 10 * time.Second
	stopBudget = 2 * time.Second
)

// Fault codes the tests assert on that belong to other packages'
// vocabularies: the grammar's own validation codes, which must propagate
// unchanged, and the memory store's state-conflict code.
const (
	grammarZoneFault   = "RECURRENCE-ZONE-UNKNOWN"
	grammarRuleFault   = "RECURRENCE-INVALID-RULE"
	storeStateConflict = "SCHED-STATE-CONFLICT"

	// Test fault codes, following the repository's code grammar.
	testDispatchRefused  = "TEST-DISPATCH-REFUSED"
	testProbeFailed      = "TEST-PROBE-UNAVAILABLE"
	testStoreUnavailable = "TEST-STORE-UNAVAILABLE"
)

// clockBase is the frozen instant every deterministic test seeds against.
var clockBase = time.Date(2025, time.March, 4, 15, 4, 5, 0, time.UTC)

// testInstruction is the fixed opaque instruction every seeded revision
// carries; the sentinel variant belongs to the privacy test alone.
var (
	testInstruction     = provenance.NewModelInterpretation(testInstructionBody)
	sentinelInstruction = provenance.NewModelInterpretation(instructionSentinel)
)

// pastAnchor is a fixed local moment far enough in the past that step rules
// anchored on it produce instants on clean boundaries: every hour at :00,
// every day at 09:00, every ten minutes at :x0.
var pastAnchor = LocalDateTime{
	Date:  LocalDate{Year: 2024, Month: time.January, Day: 2},
	Clock: LocalClock{Hour: 9},
}

// nearAnchor is a fixed local moment shortly after the frozen clock, for the
// bounded rules whose firings must still lie in the future.
var nearAnchor = LocalDateTime{
	Date:  LocalDate{Year: 2025, Month: time.March, Day: 4},
	Clock: LocalClock{Hour: 16},
}

// testSettings returns the standard test settings: a fast poll and grace on
// real time (they pace the loop's tickers only; the derived instants come
// from the injected clock), a batch of eight, three-per-owner caps, a
// forty-five-minute minimum gap and a ten-minute usefulness window.
func testSettings() Settings {
	return Settings{
		Poll:                    5 * time.Millisecond,
		RecoveryGrace:           50 * time.Millisecond,
		RecoverySpread:          0,
		RecoveryBatch:           8,
		MaxSchedulesPerOwner:    3,
		MaxRulesPerRevision:     4,
		MaxOwnerChangesPerDay:   3,
		MinGap:                  45 * time.Minute,
		Horizon:                 30 * 24 * time.Hour,
		UsefulnessWindowDefault: 10 * time.Minute,
		PreviewCount:            5,
	}
}

// testClock is the controllable clock the tests inject: it freezes at
// clockBase and moves only when a test advances it, so every derived instant
// stays deterministic while the loop's tickers run on real time.
type testClock struct {
	mu sync.Mutex
	at time.Time
}

// newTestClock freezes a clock at the base instant.
func newTestClock() *testClock {
	return &testClock{at: clockBase}
}

// Now returns the frozen instant.
func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

// Advance moves the frozen instant by d.
func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}

// syncBuffer is a mutex-guarded log destination, so tests can read the
// captured log while the loop goroutine still writes it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends under the lock.
func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String snapshots the captured log under the lock.
func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// skipMark records one skip the service wrote and the occurrence it belongs
// to.
type skipMark struct {
	id     OccurrenceID
	reason SkipReason
}

// recordingStore wraps the memory store with the observations the tests
// assert on — the occurrences the firing transactions claim, the skip and
// dispatch marks — and the failure injections the flaky paths need. The
// service consumes the wrapper, while the tests seed through the raw memory
// store, so the recordings see only the service's own writes.
type recordingStore struct {
	*memstore.Store

	mu     sync.Mutex
	fired  []Occurrence
	skips  []skipMark
	marked []OccurrenceID

	failDue         atomic.Bool
	failRecoverable atomic.Bool
	failFire        atomic.Bool
	failSkip        atomic.Bool
	failMark        atomic.Bool
	failComplete    atomic.Bool
	failRevision    atomic.Pointer[ScheduleID]
}

// storeUnavailable builds the injected store failure.
func (s *recordingStore) storeUnavailable() error {
	return faults.New(faults.CategoryDependency, testStoreUnavailable,
		"the test store refuses the interaction")
}

// Fire records the occurrences the service's firing transactions claim.
func (s *recordingStore) Fire(ctx context.Context, req FireRequest) (bool, error) {
	if s.failFire.Load() {
		return false, s.storeUnavailable()
	}
	fired, err := s.Store.Fire(ctx, req)
	if err == nil && fired {
		s.mu.Lock()
		s.fired = append(s.fired, req.Occurrence)
		s.mu.Unlock()
	}
	return fired, err
}

// MarkSkipped records the service's skip marks.
func (s *recordingStore) MarkSkipped(ctx context.Context, id ScheduleID, reason SkipReason, at time.Time) error {
	if s.failSkip.Load() {
		return s.storeUnavailable()
	}
	if err := s.Store.MarkSkipped(ctx, id, reason, at); err != nil {
		return err
	}
	s.mu.Lock()
	s.skips = append(s.skips, skipMark{id: OccurrenceID(id), reason: reason})
	s.mu.Unlock()
	return nil
}

// MarkDispatched records the service's dispatch confirmations.
func (s *recordingStore) MarkDispatched(ctx context.Context, id ScheduleID, at time.Time) error {
	if s.failMark.Load() {
		return s.storeUnavailable()
	}
	if err := s.Store.MarkDispatched(ctx, id, at); err != nil {
		return err
	}
	s.mu.Lock()
	s.marked = append(s.marked, OccurrenceID(id))
	s.mu.Unlock()
	return nil
}

// FindDue answers the injected failure while armed, and otherwise delegates.
func (s *recordingStore) FindDue(ctx context.Context, dueBy time.Time, limit int) ([]Schedule, error) {
	if s.failDue.Load() {
		return nil, s.storeUnavailable()
	}
	return s.Store.FindDue(ctx, dueBy, limit)
}

// FindRecoverable answers the injected failure while armed, and otherwise
// delegates.
func (s *recordingStore) FindRecoverable(ctx context.Context, query RecoveryQuery) ([]Occurrence, error) {
	if s.failRecoverable.Load() {
		return nil, s.storeUnavailable()
	}
	return s.Store.FindRecoverable(ctx, query)
}

// GetRevision answers the injected failure for the armed schedule, and
// otherwise delegates.
func (s *recordingStore) GetRevision(ctx context.Context, id ScheduleID, number int) (Revision, error) {
	if target := s.failRevision.Load(); target != nil && *target == id {
		return Revision{}, s.storeUnavailable()
	}
	return s.Store.GetRevision(ctx, id, number)
}

// Complete answers the injected failure while armed, and otherwise delegates.
func (s *recordingStore) Complete(ctx context.Context, id ScheduleID) error {
	if s.failComplete.Load() {
		return s.storeUnavailable()
	}
	return s.Store.Complete(ctx, id)
}

// firedOccurrences snapshots the occurrences the service claimed.
func (s *recordingStore) firedOccurrences() []Occurrence {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Occurrence(nil), s.fired...)
}

// skipMarks snapshots the skips the service wrote.
func (s *recordingStore) skipMarks() []skipMark {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]skipMark(nil), s.skips...)
}

// markedDispatches counts the dispatch confirmations that landed.
func (s *recordingStore) markedDispatches() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.marked)
}

// fakeDispatcher is the consumer-owned dispatch target under the test's
// control: it records every DispatchTurn call with its turn, answers
// configurable ActiveTurn probes, and can refuse dispatches, block inside a
// dispatch, or slow every dispatch down.
type fakeDispatcher struct {
	mu          sync.Mutex
	turns       []Turn
	probeFailed error
	probes      atomic.Int32
	active      atomic.Bool
	refuse      atomic.Bool

	// block, when non-nil, parks every dispatch until releaseDispatch closes
	// it; stubborn makes the park ignore its context, the shape of a
	// dispatcher that will not yield to a stop.
	block    chan struct{}
	stubborn bool
	release  sync.Once

	// sleep slows every dispatch, honouring its context, for the stop-budget
	// tests.
	sleep time.Duration
}

// DispatchTurn records the call, then applies the configured refusal, park
// and slowdown.
func (d *fakeDispatcher) DispatchTurn(ctx context.Context, turn Turn) error {
	d.mu.Lock()
	d.turns = append(d.turns, turn)
	d.mu.Unlock()
	if d.block != nil {
		if d.stubborn {
			<-d.block
		} else {
			select {
			case <-d.block:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	if d.sleep > 0 {
		timer := time.NewTimer(d.sleep)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if d.refuse.Load() {
		return faults.New(faults.CategoryDependency, testDispatchRefused,
			"the test dispatcher refuses the handoff")
	}
	return nil
}

// ActiveTurn counts the probe and answers the configured result.
func (d *fakeDispatcher) ActiveTurn(ctx context.Context, key ConcurrencyKey) (bool, error) {
	d.probes.Add(1)
	d.mu.Lock()
	err := d.probeFailed
	d.mu.Unlock()
	if err != nil {
		return false, err
	}
	return d.active.Load(), nil
}

// dispatchedTurns snapshots the dispatch calls the fake received.
func (d *fakeDispatcher) dispatchedTurns() []Turn {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]Turn(nil), d.turns...)
}

// probeCount reports how many active-turn probes ran.
func (d *fakeDispatcher) probeCount() int {
	return int(d.probes.Load())
}

// refuseDispatches arms the refusal; acceptDispatches disarms it.
func (d *fakeDispatcher) refuseDispatches() { d.refuse.Store(true) }
func (d *fakeDispatcher) acceptDispatches() { d.refuse.Store(false) }

// failProbes makes every probe answer the given failure; acceptProbes
// restores clean answers.
func (d *fakeDispatcher) failProbes(err error) {
	d.mu.Lock()
	d.probeFailed = err
	d.mu.Unlock()
}

func (d *fakeDispatcher) acceptProbes() {
	d.mu.Lock()
	d.probeFailed = nil
	d.mu.Unlock()
}

// releaseDispatch closes the park channel, releasing every blocked dispatch
// exactly once.
func (d *fakeDispatcher) releaseDispatch() {
	d.release.Do(func() {
		if d.block != nil {
			close(d.block)
		}
	})
}

// probeFailure builds the configured probe failure.
func probeFailure() error {
	return faults.New(faults.CategoryDependency, testProbeFailed,
		"the test dispatcher cannot answer the probe")
}

// harness collects one service with its collaborators: the raw memory store
// for seeding, the recording wrapper the service consumes, the fake
// dispatcher, the captured log and the frozen clock.
type harness struct {
	service *Service
	mem     *memstore.Store
	store   *recordingStore
	fake    *fakeDispatcher
	log     *syncBuffer
	clock   *testClock
}

// harnessParts names what a test varies when assembling a harness.
type harnessParts struct {
	// settings replaces the whole settings; the zero value means the
	// standard test settings.
	settings Settings
	// dispatcher substitutes the fake; nil builds a fresh accepting one.
	dispatcher *fakeDispatcher
	// spread substitutes the recovery spread injection; nil keeps the
	// service's default.
	spread func(cap time.Duration) time.Duration
	// clockless leaves the service on its default real clock, for the tests
	// that prove the default injections; the frozen clock is injected
	// otherwise.
	clockless bool
	// log substitutes the captured log buffer.
	log *syncBuffer
}

// buildService assembles one service over a fresh memory store and registers
// the cleanup that stops it within the stop budget, so no test leaks its
// loop goroutine.
func buildService(t *testing.T, parts harnessParts) *harness {
	t.Helper()
	settings := parts.settings
	if settings == (Settings{}) {
		settings = testSettings()
	}
	log := parts.log
	if log == nil {
		log = &syncBuffer{}
	}
	logger, err := logging.New(slog.LevelDebug, log)
	if err != nil {
		t.Fatalf("construct logger: %v", err)
	}
	fake := parts.dispatcher
	if fake == nil {
		fake = &fakeDispatcher{}
	}
	var clock *testClock
	var opts []Option
	memClock := func() time.Time { return time.Now() }
	if !parts.clockless {
		clock = newTestClock()
		memClock = clock.Now
		opts = append(opts, WithNow(clock.Now))
	}
	mem, err := memstore.New(memClock)
	if err != nil {
		t.Fatalf("construct memory store: %v", err)
	}
	store := &recordingStore{Store: mem}
	if parts.spread != nil {
		opts = append(opts, WithSpread(parts.spread))
	}
	meter := metricnoop.NewMeterProvider().Meter(testMeterName)
	service, err := NewService(settings, store, fake, logger, meter, opts...)
	if err != nil {
		t.Fatalf("construct service: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), stopBudget)
		defer cancel()
		_ = service.Stop(ctx)
	})
	return &harness{service: service, mem: mem, store: store, fake: fake, log: log, clock: clock}
}

// mustStart starts the service's loop.
func (h *harness) mustStart(t *testing.T) {
	t.Helper()
	if err := h.service.Start(context.Background()); err != nil {
		t.Fatalf("start service: %v", err)
	}
}

// now returns the harness clock's frozen instant; clockless harnesses read
// the real clock.
func (h *harness) now() time.Time {
	if h.clock == nil {
		return time.Now().UTC()
	}
	return h.clock.Now()
}

// seedSchedule writes a schedule and its first revision straight through the
// memory store, bypassing the service's validation: the loop must handle
// stored data exactly as it finds it.
func (h *harness) seedSchedule(t *testing.T, owner OwnerID, rules RuleSet, nextDue time.Time,
	policies RevisionPolicies) Schedule {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("mint schedule identifier: %v", err)
	}
	at := h.now()
	schedule := Schedule{
		ID:             ScheduleID(id),
		Owner:          owner,
		State:          ScheduleActive,
		RevisionNumber: 1,
		NextDue:        nextDue,
		CreatedAt:      at,
		UpdatedAt:      at,
	}
	revision := Revision{
		ScheduleID:       schedule.ID,
		Number:           1,
		Rules:            rules,
		Instruction:      testInstruction,
		MissedPolicy:     policies.Missed,
		OverlapPolicy:    policies.Overlap,
		UsefulnessWindow: policies.UsefulnessWindow,
	}
	if err := h.mem.Create(context.Background(), schedule, revision); err != nil {
		t.Fatalf("seed schedule: %v", err)
	}
	return schedule
}

// seedRecorded claims one occurrence directly through the store's firing
// transaction, the way another server would, leaving the schedule's stored
// due untouched.
func (h *harness) seedRecorded(t *testing.T, schedule Schedule, due, createdAt time.Time) Occurrence {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("mint occurrence identifier: %v", err)
	}
	occurrence := Occurrence{
		ID:             OccurrenceID(id),
		ScheduleID:     schedule.ID,
		RevisionNumber: schedule.RevisionNumber,
		Due:            due,
		State:          OccurrenceRecorded,
		CreatedAt:      createdAt,
	}
	fired, err := h.mem.Fire(context.Background(), FireRequest{
		ScheduleID:      schedule.ID,
		ExpectedNextDue: schedule.NextDue,
		Occurrence:      occurrence,
		NewNextDue:      schedule.NextDue,
	})
	if err != nil || !fired {
		t.Fatalf("seed recorded occurrence: fired=%v err=%v", fired, err)
	}
	return occurrence
}

// waitFor polls the condition until it holds, failing the test when the
// budget runs out first. Every condition describes a quiescent end state or a
// window the test itself holds open, never a race against the loop.
func waitFor(t *testing.T, what string, budget time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(budget)
	for !cond() {
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(500 * time.Microsecond)
	}
}

// faultCodeOf proves the error carries exactly the wanted fault code.
func faultCodeOf(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected a fault with code %s, got nil", want)
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != want {
		t.Fatalf("expected fault code %s, got %q (ok=%v)", want, code, ok)
	}
}

// expectedAfter derives the next occurrence after the reference with the same
// grammar the service uses.
func (h *harness) expectedAfter(t *testing.T, rules RuleSet, at time.Time) time.Time {
	t.Helper()
	next, ok, err := rules.NextAfter(at, h.service.grammarLimits())
	if err != nil || !ok {
		t.Fatalf("derive next occurrence: ok=%v err=%v", ok, err)
	}
	return next
}

// expectedPreview derives the upcoming occurrences with the same grammar the
// service uses.
func (h *harness) expectedPreview(t *testing.T, rules RuleSet, at time.Time) []time.Time {
	t.Helper()
	times, err := rules.Preview(at, h.service.settings.PreviewCount, h.service.grammarLimits())
	if err != nil {
		t.Fatalf("derive preview: %v", err)
	}
	return times
}

// expectedMissedWalk mirrors the missed-run walk's specification: the stored
// due leads, the walk advances one candidate per step, stops at now and
// never exceeds the recovery batch.
func (h *harness) expectedMissedWalk(t *testing.T, rules RuleSet, stored, now time.Time) []time.Time {
	t.Helper()
	limits := h.service.grammarLimits()
	batch := h.service.settings.RecoveryBatch
	missed := []time.Time{stored}
	cursor := stored
	for len(missed) < batch {
		next, ok, err := rules.NextAfter(cursor, limits)
		if err != nil {
			t.Fatalf("derive missed occurrence: %v", err)
		}
		if !ok || next.After(now) {
			break
		}
		missed = append(missed, next)
		cursor = next
	}
	return missed
}

// getSchedule reads a schedule through the raw store and proves it exists.
func (h *harness) getSchedule(t *testing.T, id ScheduleID) Schedule {
	t.Helper()
	schedule, err := h.mem.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("read schedule: %v", err)
	}
	return schedule
}

// occurrenceStates reads a schedule's occurrence counts by state.
func (h *harness) occurrenceStates(t *testing.T, id ScheduleID) map[OccurrenceState]int {
	t.Helper()
	states, err := h.mem.OccurrenceStates(context.Background(), id)
	if err != nil {
		t.Fatalf("read occurrence states: %v", err)
	}
	return states
}

// turnsFor snapshots the dispatch calls the fake received for one schedule.
func (h *harness) turnsFor(id ScheduleID) []Turn {
	var out []Turn
	for _, turn := range h.fake.dispatchedTurns() {
		if turn.ScheduleID == id {
			out = append(out, turn)
		}
	}
	return out
}

// skipDues maps the service's skip marks to the dues of the occurrences they
// skipped.
func (h *harness) skipDues() map[time.Time]SkipReason {
	byID := make(map[OccurrenceID]time.Time)
	for _, occurrence := range h.store.firedOccurrences() {
		byID[occurrence.ID] = occurrence.Due
	}
	dues := make(map[time.Time]SkipReason)
	for _, mark := range h.store.skipMarks() {
		dues[byID[mark.id]] = mark.reason
	}
	return dues
}

// loopDoneOf returns the loop's done channel, read under the service's lock.
func loopDoneOf(s *Service) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loopDone
}

// contains reports whether the captured log carries the fixed event or detail
// vocabulary, so assertions never match on free-form message text.
func contains(log, event string) bool {
	return strings.Contains(log, event)
}

// stepRules builds a single-rule set in UTC around the step.
func stepRules(step Step, start LocalDateTime) RuleSet {
	return RuleSet{Zone: testZoneUTC, Rules: []Rule{{Start: start, Step: step}}}
}

// hourlyRules steps every hour from the fixed past anchor, so the next
// occurrence always lands on a full hour.
func hourlyRules() RuleSet {
	return stepRules(Step{Count: 1, Unit: UnitHours}, pastAnchor)
}

// tenMinuteRules steps every ten minutes from the fixed past anchor, so a
// missed walk spans many instants on clean boundaries.
func tenMinuteRules() RuleSet {
	return stepRules(Step{Count: 10, Unit: UnitMinutes}, pastAnchor)
}

// dailyNineRules steps every day at the anchor's nine o'clock.
func dailyNineRules() RuleSet {
	return stepRules(Step{Count: 1, Unit: UnitDays}, pastAnchor)
}

// oneShotRules runs exactly once at the given local moment.
func oneShotRules(at LocalDateTime) RuleSet {
	return stepRules(Step{}, at)
}

// boundedHourlyRules fires three hourly occurrences starting shortly after
// the frozen clock, so the rules can be exhausted by advancing time.
func boundedHourlyRules() RuleSet {
	rules := stepRules(Step{Count: 1, Unit: UnitHours}, nearAnchor)
	rules.Rules[0].Count = 3
	return rules
}
