package recurrence

import (
	"testing"
	"time"
)

// The fuzz target and its corpus. One iteration derives a whole rule set from
// twenty fuzzed integers: every field lands inside its grammatical range by
// construction, and validation then decides whether the combination can fire.
// On the sets that validate, the target proves the engine's universal
// properties: the preview is strictly ascending, strictly after the
// reference, inside the horizon, agrees with NextAfter, and every call
// returns — the named evaluation cap is what makes termination a property to
// assert rather than a hope. Sets that do not validate are still searched,
// because the engine must stay total on grammars the validator refuses, such
// as an impossible day combination or a one-shot carrying stray selectors.

// fuzzHorizon is the horizon every iteration searches inside: long enough to
// hold every seeded grammar's next occurrences, short enough to keep the
// budget cap the binding limit in every walk.
const fuzzHorizon = 400 * 24 * time.Hour

// fuzzMaxRules bounds the generated rule count; the derivation never builds
// more than two rules, so the bound is never the reason a set is refused.
const fuzzMaxRules = 4

// fuzzPreviewCount is the occurrence count every iteration asks for.
const fuzzPreviewCount = 5

// fuzzRef is the fixed reference instant every iteration previews from.
var fuzzRef = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// fuzzArgs carries the twenty ints one iteration derives its rule set from.
type fuzzArgs struct {
	year, month, day, hour, minute, second int64
	stepCount, unit                        int64
	months, daysOfMonth, weekdays          int64
	hours, minutes, positions              int64
	until, firings                         int64
	zone, extra, exclusion, secondRule     int64
}

// fmod is the non-negative remainder of a divided by m, so the negative half
// of the fuzzed int range lands in the same small choices as the positive
// half instead of being discarded.
func fmod(a, m int64) int64 {
	r := a % m
	if r < 0 {
		r += m
	}
	return r
}

// fuzzUnit maps a fuzzed int onto one of the grammar's step units. The
// derivation never produces an unknown unit, so the search's unknown-unit
// guards stay for unvalidated callers and are not what the fuzzer exercises.
func fuzzUnit(a int64) Unit {
	switch fmod(a, 7) {
	case 0:
		return UnitSeconds
	case 1:
		return UnitMinutes
	case 2:
		return UnitHours
	case 3:
		return UnitDays
	case 4:
		return UnitWeeks
	case 5:
		return UnitMonths
	default:
		return UnitYears
	}
}

// fuzzMonths picks the month selector: none, the start's own month, the
// January-and-July pair, or February alone (whose short length is where
// impossible day combinations come from).
func fuzzMonths(start LocalDateTime, a int64) []time.Month {
	switch fmod(a, 4) {
	case 1:
		return []time.Month{start.Date.Month}
	case 2:
		return []time.Month{time.January, time.July}
	case 3:
		return []time.Month{time.February}
	default:
		return nil
	}
}

// fuzzDaysOfMonth picks the day-of-month selector: none, the start's own
// day, the last day, the thirty-first, or the first-and-last pair.
func fuzzDaysOfMonth(start LocalDateTime, a int64) []int {
	switch fmod(a, 5) {
	case 1:
		return []int{start.Date.Day}
	case 2:
		return []int{-1}
	case 3:
		return []int{31}
	case 4:
		return []int{1, -1}
	default:
		return nil
	}
}

// fuzzWeekdays picks the weekday selector: none, every Monday, the second
// Friday, the last Sunday, the Monday-to-Friday working set, or the first
// Wednesday.
func fuzzWeekdays(a int64) []WeekdaySelection {
	switch fmod(a, 6) {
	case 1:
		return []WeekdaySelection{{Day: time.Monday, Position: 0}}
	case 2:
		return []WeekdaySelection{{Day: time.Friday, Position: 2}}
	case 3:
		return []WeekdaySelection{{Day: time.Sunday, Position: -1}}
	case 4:
		return []WeekdaySelection{
			{Day: time.Monday, Position: 0},
			{Day: time.Tuesday, Position: 0},
			{Day: time.Wednesday, Position: 0},
			{Day: time.Thursday, Position: 0},
			{Day: time.Friday, Position: 0},
		}
	case 5:
		return []WeekdaySelection{{Day: time.Wednesday, Position: 1}}
	default:
		return nil
	}
}

// fuzzHours picks the hour selector: none, the nine-and-seventeen pair, the
// midnight-and-eleven-pair, or the start's own hour.
func fuzzHours(start LocalDateTime, a int64) []int {
	switch fmod(a, 4) {
	case 1:
		return []int{9, 17}
	case 2:
		return []int{0, 23}
	case 3:
		return []int{start.Clock.Hour}
	default:
		return nil
	}
}

// fuzzMinutes picks the minute selector: none, the on-the-hour-and-half pair,
// the quarter pair, or seven past.
func fuzzMinutes(a int64) []int {
	switch fmod(a, 4) {
	case 1:
		return []int{0, 30}
	case 2:
		return []int{15, 45}
	case 3:
		return []int{7}
	default:
		return nil
	}
}

// fuzzPositions picks the set positions: none, the first, the last, the
// second, or the first-and-last pair.
func fuzzPositions(a int64) []int {
	switch fmod(a, 5) {
	case 1:
		return []int{1}
	case 2:
		return []int{-1}
	case 3:
		return []int{2}
	case 4:
		return []int{1, -1}
	default:
		return nil
	}
}

// fuzzUntil picks the until bound: none, mid-2027, far 2031, or the past
// bound of early 2024, which makes a rule structurally sound yet unable to
// fire — a shape the search must answer with a clean miss.
func fuzzUntil(a int64) LocalDate {
	switch fmod(a, 4) {
	case 1:
		return LocalDate{Year: 2027, Month: time.June, Day: 15}
	case 2:
		return LocalDate{Year: 2031, Month: time.January, Day: 1}
	case 3:
		return LocalDate{Year: 2024, Month: time.January, Day: 1}
	default:
		return LocalDate{}
	}
}

// fuzzZone picks the named zone: UTC, Berlin with its real transitions,
// Kathmandu's quarter-hour offset, or Kiritimati on the dateline.
func fuzzZone(a int64) string {
	switch fmod(a, 4) {
	case 1:
		return "Europe/Berlin"
	case 2:
		return "Asia/Kathmandu"
	case 3:
		return "Pacific/Kiritimati"
	default:
		return "UTC"
	}
}

// fuzzExtra picks the extra: none, a plain extra in mid-2026, or one placed
// inside Berlin's spring gap, which must shift forward by the gap.
func fuzzExtra(a int64) []LocalDateTime {
	switch fmod(a, 3) {
	case 1:
		return []LocalDateTime{at(2026, time.June, 1, 10, 0, 0)}
	case 2:
		return []LocalDateTime{at(2027, time.March, 28, 2, 30, 0)}
	default:
		return nil
	}
}

// fuzzExclusion picks the exclusion: none, a plain moment in mid-2026, the
// local time of Berlin's autumn overlap, or an end-of-February moment.
func fuzzExclusion(a int64) []LocalDateTime {
	switch fmod(a, 4) {
	case 1:
		return []LocalDateTime{at(2026, time.June, 1, 9, 0, 0)}
	case 2:
		return []LocalDateTime{at(2027, time.October, 31, 2, 30, 0)}
	case 3:
		return []LocalDateTime{at(2026, time.February, 28, 7, 0, 0)}
	default:
		return nil
	}
}

// fuzzSecondRule picks the optional second rule, so the union, its
// interleaving and its dedupe are fuzzed too: none, a daily rule at seven,
// an every-second-day rule at nineteen, or ninety elapsed minutes.
func fuzzSecondRule(a int64) *Rule {
	switch fmod(a, 4) {
	case 1:
		return &Rule{
			Start: at(2026, time.January, 5, 7, 0, 0),
			Step:  Step{Count: 1, Unit: UnitDays},
		}
	case 2:
		return &Rule{
			Start: at(2026, time.January, 5, 19, 0, 0),
			Step:  Step{Count: 2, Unit: UnitDays},
		}
	case 3:
		return &Rule{
			Start: at(2026, time.June, 1, 8, 0, 0),
			Step:  Step{Count: 90, Unit: UnitMinutes},
		}
	default:
		return nil
	}
}

// fuzzRuleSet derives the rule set one iteration works on. Every field is
// inside its range by construction; whether the grammar can fire is left to
// validation, exactly as it is for real callers.
func fuzzRuleSet(a fuzzArgs) RuleSet {
	start := LocalDateTime{
		Date: LocalDate{
			Year:  int(2020 + fmod(a.year, 11)),
			Month: time.Month(1 + fmod(a.month, 12)),
			Day:   int(1 + fmod(a.day, 31)),
		},
		Clock: LocalClock{
			Hour:   int(fmod(a.hour, 24)),
			Minute: int(fmod(a.minute, 60)),
			Second: int(fmod(a.second, 60)),
		},
	}
	rule := Rule{
		Start: start,
		Step:  Step{Count: int(fmod(a.stepCount, 61)), Unit: fuzzUnit(a.unit)},
		Selectors: Selectors{
			Months:      fuzzMonths(start, a.months),
			DaysOfMonth: fuzzDaysOfMonth(start, a.daysOfMonth),
			Weekdays:    fuzzWeekdays(a.weekdays),
			Hours:       fuzzHours(start, a.hours),
			Minutes:     fuzzMinutes(a.minutes),
		},
		SetPosition: fuzzPositions(a.positions),
		Until:       fuzzUntil(a.until),
		Count:       int(fmod(a.firings, 6)),
	}
	rs := RuleSet{
		Zone:       fuzzZone(a.zone),
		Rules:      []Rule{rule},
		Exclusions: fuzzExclusion(a.exclusion),
		Extras:     fuzzExtra(a.extra),
	}
	if second := fuzzSecondRule(a.secondRule); second != nil {
		rs.Rules = append(rs.Rules, *second)
	}
	return rs
}

// fuzzSeeds is the corpus: one tuple per grammar shape the behaviour suite
// pins by hand, so the fuzzer starts from known-valid territory on every
// machine. TestFuzzSeedCorpusIsValid proves each tuple really builds a valid
// rule set, keeping the corpus honest.
func fuzzSeeds() []fuzzArgs {
	return []fuzzArgs{
		{year: 2026, month: 1, day: 5, hour: 7, stepCount: 1, unit: 3},
		{year: 2026, month: 1, day: 5, hour: 7, stepCount: 1, unit: 3, weekdays: 4},
		{year: 2026, month: 1, day: 30, hour: 9, stepCount: 1, unit: 5},
		{year: 2026, month: 3, day: 1, hour: 17, stepCount: 1, unit: 5, weekdays: 4, positions: 2},
		{year: 2024, month: 2, day: 29, hour: 9, stepCount: 1, unit: 6},
		{year: 2026, month: 3, day: 10, hour: 9, stepCount: 0, unit: 3},
		{year: 2026, month: 6, day: 1, hour: 9, stepCount: 30, unit: 1, zone: 1},
		{year: 2026, month: 6, day: 1, hour: 9, stepCount: 1, unit: 3, hours: 1, minutes: 1},
		{year: 2026, month: 1, day: 5, hour: 7, stepCount: 1, unit: 3, extra: 1, exclusion: 1, secondRule: 2},
		{year: 2026, month: 1, day: 1, hour: 8, stepCount: 1, unit: 3, until: 1, firings: 3},
		{year: 2026, month: 6, day: 15, hour: 9, stepCount: 1, unit: 3, zone: 2},
		{year: 2026, month: 1, day: 7, hour: 9, stepCount: 1, unit: 4, weekdays: 1},
		{year: 2027, month: 3, day: 27, hour: 2, minute: 30, stepCount: 1, unit: 3, zone: 1, extra: 2},
		{year: 2026, month: 1, day: 1, hour: 12, stepCount: 1, unit: 5, daysOfMonth: 2},
		{year: 2026, month: 1, day: 1, hour: 16, stepCount: 1, unit: 5, weekdays: 2},
		{year: 2026, month: 1, day: 1, hour: 0, stepCount: 1, unit: 5, hours: 2, minutes: 2, zone: 3},
		{year: 2026, month: 6, day: 1, hour: 9, stepCount: 1, unit: 3, until: 3},
		{year: 2027, month: 10, day: 30, hour: 2, minute: 30, stepCount: 1, unit: 3, zone: 1, exclusion: 2},
		{year: 2026, month: 1, day: 1, hour: 10, stepCount: 1, unit: 5, daysOfMonth: 4, positions: 4},
	}
}

// assertSearchProperties proves the properties that hold for every generated
// set, validated or not: the search returns, never faults (the zones are
// always real and the preview count always positive), and every occurrence
// it hands back is strictly after the previous one and inside the horizon.
func assertSearchProperties(t *testing.T, rs RuleSet) {
	t.Helper()
	limits := Limits{MaxRules: fuzzMaxRules, Horizon: fuzzHorizon}
	occ, err := rs.Preview(fuzzRef, fuzzPreviewCount, limits)
	if err != nil {
		t.Fatalf("preview faulted: %v", err)
	}
	prev := fuzzRef
	for i, o := range occ {
		if !o.After(prev) {
			t.Fatalf("occurrence %d (%v) is not strictly after %v", i, o, prev)
		}
		if o.Sub(fuzzRef) > fuzzHorizon {
			t.Fatalf("occurrence %d (%v) is beyond the horizon", i, o)
		}
		prev = o
	}
}

// FuzzNextAfter is the package's fuzz target: it derives rule sets from the
// fuzzed integers and asserts, on every set that validates, that the preview
// is strictly ascending, forward-only and horizon-bounded, that NextAfter
// agrees with the preview's first element, and that both calls return —
// termination is the evaluation cap's promise, and the fuzzer checks it holds
// for every grammar it can build. Sets that fail validation are searched too,
// because the engine must stay total on the grammars the validator refuses.
func FuzzNextAfter(f *testing.F) {
	for _, seed := range fuzzSeeds() {
		f.Add(
			seed.year, seed.month, seed.day, seed.hour, seed.minute, seed.second,
			seed.stepCount, seed.unit,
			seed.months, seed.daysOfMonth, seed.weekdays,
			seed.hours, seed.minutes, seed.positions,
			seed.until, seed.firings,
			seed.zone, seed.extra, seed.exclusion, seed.secondRule,
		)
	}
	f.Fuzz(func(t *testing.T,
		year, month, day, hour, minute, second int64,
		stepCount, unit int64,
		months, daysOfMonth, weekdays int64,
		hours, minutes, positions int64,
		until, firings int64,
		zone, extra, exclusion, secondRule int64,
	) {
		args := fuzzArgs{
			year: year, month: month, day: day, hour: hour, minute: minute, second: second,
			stepCount: stepCount, unit: unit,
			months: months, daysOfMonth: daysOfMonth, weekdays: weekdays,
			hours: hours, minutes: minutes, positions: positions,
			until: until, firings: firings,
			zone: zone, extra: extra, exclusion: exclusion, secondRule: secondRule,
		}
		rs := fuzzRuleSet(args)
		assertSearchProperties(t, rs)
		if err := rs.Validate(Limits{MaxRules: fuzzMaxRules, Horizon: fuzzHorizon}); err != nil {
			// Unsatisfiable grammars are the validator's to refuse; the
			// search above still had to stay total on them.
			return
		}
		limits := Limits{MaxRules: fuzzMaxRules, Horizon: fuzzHorizon}
		occ, err := rs.Preview(fuzzRef, fuzzPreviewCount, limits)
		if err != nil {
			t.Fatalf("preview faulted on a valid rule set: %v", err)
		}
		next, ok, err := rs.NextAfter(fuzzRef, limits)
		if err != nil {
			t.Fatalf("NextAfter faulted on a valid rule set: %v", err)
		}
		if len(occ) == 0 {
			if ok {
				t.Fatalf("preview found no occurrence but NextAfter returned %v", next)
			}
			return
		}
		if !ok {
			t.Fatal("preview found occurrences but NextAfter found none")
		}
		if !next.Equal(occ[0]) {
			t.Fatalf("NextAfter %v disagrees with the preview's first occurrence %v", next, occ[0])
		}
	})
}

// TestFuzzSeedCorpusIsValid keeps the corpus honest: every seed tuple must
// derive a rule set that validates, so the seeds really are the known-valid
// territories the fuzzing starts from. A seed that stops validating is a
// corpus defect, not a search behaviour.
func TestFuzzSeedCorpusIsValid(t *testing.T) {
	seeds := fuzzSeeds()
	if len(seeds) < 15 {
		t.Fatalf("the seed corpus shrank to %d entries", len(seeds))
	}
	limits := Limits{MaxRules: fuzzMaxRules, Horizon: fuzzHorizon}
	for i, seed := range seeds {
		rs := fuzzRuleSet(seed)
		if err := rs.Validate(limits); err != nil {
			t.Errorf("seed %d does not build a valid rule set: %v", i, err)
		}
	}
}
