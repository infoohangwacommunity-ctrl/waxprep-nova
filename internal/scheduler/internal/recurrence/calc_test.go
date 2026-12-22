package recurrence

import (
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Grammar behaviour tests: every table case pins the occurrence instants
// the spec and the research require. Weekday facts used below were verified
// against the civil calendar (2026-01-01 is a Thursday, 2026-01-05 a
// Monday, 2026-01-07 a Wednesday).

// at builds a local date-time literal.
func at(year int, month time.Month, day, hour, minute, second int) LocalDateTime {
	return LocalDateTime{
		Date:  LocalDate{Year: year, Month: month, Day: day},
		Clock: LocalClock{Hour: hour, Minute: minute, Second: second},
	}
}

// date builds a local date literal.
func date(year int, month time.Month, day int) LocalDate {
	return LocalDate{Year: year, Month: month, Day: day}
}

// utc builds the UTC instant a test expects.
func utc(year int, month time.Month, day, hour, minute, second int) time.Time {
	return time.Date(year, month, day, hour, minute, second, 0, time.UTC)
}

// limitsFor builds generous test limits with the given horizon.
func limitsFor(horizon time.Duration) Limits {
	return Limits{MaxRules: 8, Horizon: horizon}
}

// assertInstants fails the test unless got equals want instant by instant.
func assertInstants(t *testing.T, name string, got, want []time.Time) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %d occurrences, want %d (got %v)", name, len(got), len(want), got)
	}
	for i := range want {
		if !got[i].Equal(want[i]) {
			t.Errorf("%s: occurrence %d: got %v, want %v", name, i, got[i], want[i])
		}
	}
}

// assertNext fails the test unless the rule set's next occurrence after ref
// is want.
func assertNext(t *testing.T, name string, rs RuleSet, ref, want time.Time, limits Limits) {
	t.Helper()
	got, ok, err := rs.NextAfter(ref, limits)
	if err != nil {
		t.Fatalf("%s: NextAfter returned error: %v", name, err)
	}
	if !ok {
		t.Fatalf("%s: NextAfter found no occurrence, want %v", name, want)
	}
	if !got.Equal(want) {
		t.Fatalf("%s: NextAfter got %v, want %v", name, got, want)
	}
}

// assertNoNext fails the test unless the rule set has no occurrence after
// ref inside the horizon.
func assertNoNext(t *testing.T, name string, rs RuleSet, ref time.Time, limits Limits) {
	t.Helper()
	got, ok, err := rs.NextAfter(ref, limits)
	if err != nil {
		t.Fatalf("%s: NextAfter returned error: %v", name, err)
	}
	if ok {
		t.Fatalf("%s: NextAfter found %v, want none", name, got)
	}
	if !got.IsZero() {
		t.Fatalf("%s: a miss must return the zero time, got %v", name, got)
	}
}

// TestDailyStep pins the plain daily grammar: every day at the start's
// clock, starting at the rule's start.
func TestDailyStep(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.January, 5, 7, 0, 0),
			Step:  Step{Count: 1, Unit: UnitDays},
		}},
	}
	if err := rs.Validate(limitsFor(365 * 24 * time.Hour)); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 5, limitsFor(365*24*time.Hour))
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "daily", occ, []time.Time{
		utc(2026, time.January, 5, 7, 0, 0),
		utc(2026, time.January, 6, 7, 0, 0),
		utc(2026, time.January, 7, 7, 0, 0),
		utc(2026, time.January, 8, 7, 0, 0),
		utc(2026, time.January, 9, 7, 0, 0),
	})
	assertNext(t, "daily", rs, utc(2026, time.January, 1, 0, 0, 0),
		utc(2026, time.January, 5, 7, 0, 0), limitsFor(365*24*time.Hour))
}

// TestWeekdaySelectorDaily pins "weekdays at seven": a daily step narrowed
// by a Monday-to-Friday weekday selector. The start is a Thursday, so the
// first two firings are the start and the Friday after it, then the next
// Monday.
func TestWeekdaySelectorDaily(t *testing.T) {
	weekdays := []WeekdaySelection{
		{Day: time.Monday, Position: 0},
		{Day: time.Tuesday, Position: 0},
		{Day: time.Wednesday, Position: 0},
		{Day: time.Thursday, Position: 0},
		{Day: time.Friday, Position: 0},
	}
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start:     at(2026, time.January, 1, 7, 0, 0),
			Step:      Step{Count: 1, Unit: UnitDays},
			Selectors: Selectors{Weekdays: weekdays},
		}},
	}
	if err := rs.Validate(limitsFor(365 * 24 * time.Hour)); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 8, limitsFor(365*24*time.Hour))
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "weekday selector", occ, []time.Time{
		utc(2026, time.January, 1, 7, 0, 0),  // Thursday
		utc(2026, time.January, 2, 7, 0, 0),  // Friday
		utc(2026, time.January, 5, 7, 0, 0),  // Monday
		utc(2026, time.January, 6, 7, 0, 0),  // Tuesday
		utc(2026, time.January, 7, 7, 0, 0),  // Wednesday
		utc(2026, time.January, 8, 7, 0, 0),  // Thursday
		utc(2026, time.January, 9, 7, 0, 0),  // Friday
		utc(2026, time.January, 12, 7, 0, 0), // Monday
	})
}

// TestMonthlyMonthEndNoDrift pins the month-end rule from the research: a
// monthly rule anchored on the thirtieth of January fires March the
// thirtieth after February, never the twenty-eighth or the second of March.
func TestMonthlyMonthEndNoDrift(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.January, 30, 9, 0, 0),
			Step:  Step{Count: 1, Unit: UnitMonths},
		}},
	}
	if err := rs.Validate(limitsFor(365 * 24 * time.Hour)); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 6, limitsFor(365*24*time.Hour))
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "month end", occ, []time.Time{
		utc(2026, time.January, 30, 9, 0, 0),
		utc(2026, time.March, 30, 9, 0, 0), // February has no thirtieth: skipped
		utc(2026, time.April, 30, 9, 0, 0),
		utc(2026, time.May, 30, 9, 0, 0),
		utc(2026, time.June, 30, 9, 0, 0),
		utc(2026, time.July, 30, 9, 0, 0),
	})

	// The thirty-first behaves the same: the short months are skipped, not
	// drifted into.
	rs31 := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.January, 31, 9, 0, 0),
			Step:  Step{Count: 1, Unit: UnitMonths},
		}},
	}
	occ31, err := rs31.Preview(utc(2026, time.February, 1, 0, 0, 0), 4, limitsFor(365*24*time.Hour))
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "month end 31", occ31, []time.Time{
		utc(2026, time.March, 31, 9, 0, 0),
		utc(2026, time.May, 31, 9, 0, 0),
		utc(2026, time.July, 31, 9, 0, 0),
		utc(2026, time.August, 31, 9, 0, 0),
	})
}

// TestMonthlyLastWorkingDay pins "the last working day of each month": a
// monthly step, a weekday selector and a last position. March 2026 ends on a
// Tuesday, April on a Thursday, May the thirty-first falls on a Sunday so
// the last working day is the twenty-ninth, and June ends on a Tuesday.
func TestMonthlyLastWorkingDay(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.March, 1, 17, 0, 0),
			Step:  Step{Count: 1, Unit: UnitMonths},
			Selectors: Selectors{Weekdays: []WeekdaySelection{
				{Day: time.Monday, Position: 0},
				{Day: time.Tuesday, Position: 0},
				{Day: time.Wednesday, Position: 0},
				{Day: time.Thursday, Position: 0},
				{Day: time.Friday, Position: 0},
			}},
			SetPosition: []int{-1},
		}},
	}
	if err := rs.Validate(limitsFor(365 * 24 * time.Hour)); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2026, time.March, 1, 0, 0, 0), 4, limitsFor(365*24*time.Hour))
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "last working day", occ, []time.Time{
		utc(2026, time.March, 31, 17, 0, 0),
		utc(2026, time.April, 30, 17, 0, 0),
		utc(2026, time.May, 29, 17, 0, 0),
		utc(2026, time.June, 30, 17, 0, 0),
	})
}

// TestYearlyLeapDay pins the leap-year rule: a yearly rule anchored on
// February the twenty-ninth fires only in leap years.
func TestYearlyLeapDay(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2024, time.February, 29, 9, 0, 0),
			Step:  Step{Count: 1, Unit: UnitYears},
		}},
	}
	if err := rs.Validate(limitsFor(15 * 365 * 24 * time.Hour)); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 4, limitsFor(15*365*24*time.Hour))
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "leap day", occ, []time.Time{
		utc(2028, time.February, 29, 9, 0, 0),
		utc(2032, time.February, 29, 9, 0, 0),
		utc(2036, time.February, 29, 9, 0, 0),
		utc(2040, time.February, 29, 9, 0, 0),
	})
}

// TestYearlyLeapDaySkipsNonLeapCentury pins the century rule: the year 2100
// is not a leap year even though it is divisible by four, and the no-drift
// anchoring skips it rather than firing on March the first.
func TestYearlyLeapDaySkipsNonLeapCentury(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2096, time.February, 29, 9, 0, 0),
			Step:  Step{Count: 1, Unit: UnitYears},
		}},
	}
	limits := limitsFor(12 * 365 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2097, time.January, 1, 0, 0, 0), 2, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "leap century", occ, []time.Time{
		utc(2104, time.February, 29, 9, 0, 0),
		utc(2108, time.February, 29, 9, 0, 0),
	})
}

// TestOneShotRule pins the zero step: the rule runs exactly once, at its
// start, unless a bound or an exclusion removes it.
func TestOneShotRule(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.March, 10, 9, 0, 0),
			Step:  Step{Count: 0, Unit: ""},
		}},
	}
	limits := limitsFor(365 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	assertNext(t, "one-shot", rs, utc(2026, time.January, 1, 0, 0, 0),
		utc(2026, time.March, 10, 9, 0, 0), limits)
	assertNoNext(t, "one-shot at its own start", rs, utc(2026, time.March, 10, 9, 0, 0), limits)
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 5, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "one-shot preview", occ, []time.Time{utc(2026, time.March, 10, 9, 0, 0)})

	// An until bound the start already passed removes the run.
	ended := rs
	ended.Rules[0].Until = date(2026, time.March, 1)
	if err := ended.Validate(limits); err != nil {
		t.Fatalf("validate ended: %v", err)
	}
	assertNoNext(t, "one-shot past until", ended, utc(2026, time.January, 1, 0, 0, 0), limits)

	// An exclusion of the start removes it too.
	skipped := rs
	skipped.Exclusions = []LocalDateTime{at(2026, time.March, 10, 9, 0, 0)}
	if err := skipped.Validate(limits); err != nil {
		t.Fatalf("validate skipped: %v", err)
	}
	assertNoNext(t, "one-shot excluded", skipped, utc(2026, time.January, 1, 0, 0, 0), limits)
}

// TestCountBound pins the firing-count bound: it counts the rule's own
// firings from its beginning, so a reference inside the rule's life leaves
// only the remaining ones.
func TestCountBound(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.January, 1, 8, 0, 0),
			Step:  Step{Count: 1, Unit: UnitDays},
			Count: 3,
		}},
	}
	limits := limitsFor(365 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2025, time.December, 31, 0, 0, 0), 10, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "count bound", occ, []time.Time{
		utc(2026, time.January, 1, 8, 0, 0),
		utc(2026, time.January, 2, 8, 0, 0),
		utc(2026, time.January, 3, 8, 0, 0),
	})
	// Two firings already happened before this reference; one remains.
	assertNext(t, "count bound remainder", rs, utc(2026, time.January, 2, 12, 0, 0),
		utc(2026, time.January, 3, 8, 0, 0), limits)
	// After the third firing the rule is over.
	assertNoNext(t, "count bound exhausted", rs, utc(2026, time.January, 3, 8, 0, 0), limits)
	mid, err := rs.Preview(utc(2026, time.January, 2, 0, 0, 0), 10, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "count bound mid-life", mid, []time.Time{
		utc(2026, time.January, 2, 8, 0, 0),
		utc(2026, time.January, 3, 8, 0, 0),
	})
}

// TestUntilBound pins the until date: it is the last local date the rule may
// run on, inclusive.
func TestUntilBound(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.January, 1, 8, 0, 0),
			Step:  Step{Count: 1, Unit: UnitDays},
			Until: date(2026, time.January, 4),
		}},
	}
	limits := limitsFor(365 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2025, time.December, 31, 0, 0, 0), 10, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "until bound", occ, []time.Time{
		utc(2026, time.January, 1, 8, 0, 0),
		utc(2026, time.January, 2, 8, 0, 0),
		utc(2026, time.January, 3, 8, 0, 0),
		utc(2026, time.January, 4, 8, 0, 0), // inclusive
	})
	assertNoNext(t, "until bound passed", rs, utc(2026, time.January, 4, 8, 0, 0), limits)
}

// TestHoursMinutesExpansion pins the time expansion: the hours selector and
// the minutes selector cross, each defaulting to the start's own value, and
// the start's second is preserved.
func TestHoursMinutesExpansion(t *testing.T) {
	hours := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start:     at(2026, time.June, 1, 9, 0, 0),
			Step:      Step{Count: 1, Unit: UnitDays},
			Selectors: Selectors{Hours: []int{9, 17}},
		}},
	}
	limits := limitsFor(30 * 24 * time.Hour)
	if err := hours.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := hours.Preview(utc(2026, time.June, 1, 0, 0, 0), 4, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	// The minutes default to the start's own zero.
	assertInstants(t, "hours expansion", occ, []time.Time{
		utc(2026, time.June, 1, 9, 0, 0),
		utc(2026, time.June, 1, 17, 0, 0),
		utc(2026, time.June, 2, 9, 0, 0),
		utc(2026, time.June, 2, 17, 0, 0),
	})

	minutes := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start:     at(2026, time.June, 1, 7, 0, 30),
			Step:      Step{Count: 1, Unit: UnitDays},
			Selectors: Selectors{Minutes: []int{0, 30}},
		}},
	}
	if err := minutes.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err = minutes.Preview(utc(2026, time.June, 1, 0, 0, 0), 4, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	// The hour defaults to the start's seven and the second survives.
	assertInstants(t, "minutes expansion", occ, []time.Time{
		utc(2026, time.June, 1, 7, 0, 30),
		utc(2026, time.June, 1, 7, 30, 30),
		utc(2026, time.June, 2, 7, 0, 30),
		utc(2026, time.June, 2, 7, 30, 30),
	})

	both := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start:     at(2026, time.June, 1, 9, 0, 0),
			Step:      Step{Count: 1, Unit: UnitDays},
			Selectors: Selectors{Hours: []int{9, 17}, Minutes: []int{0, 15}},
		}},
	}
	if err := both.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err = both.Preview(utc(2026, time.June, 1, 0, 0, 0), 4, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "hours and minutes expansion", occ, []time.Time{
		utc(2026, time.June, 1, 9, 0, 0),
		utc(2026, time.June, 1, 9, 15, 0),
		utc(2026, time.June, 1, 17, 0, 0),
		utc(2026, time.June, 1, 17, 15, 0),
	})

	// A rule begins at its start: with a 12:30 start and nine and seventeen
	// as hours, the nine o'clock slot on the anchor day precedes the rule
	// and is cut; only the seventeen o'clock slot of that day fires.
	cut := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start:     at(2026, time.June, 1, 12, 30, 0),
			Step:      Step{Count: 1, Unit: UnitDays},
			Selectors: Selectors{Hours: []int{9, 17}},
		}},
	}
	if err := cut.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err = cut.Preview(utc(2026, time.June, 1, 0, 0, 0), 3, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "anchor day cut before start", occ, []time.Time{
		utc(2026, time.June, 1, 17, 30, 0),
		utc(2026, time.June, 2, 9, 30, 0),
		utc(2026, time.June, 2, 17, 30, 0),
	})
}

// TestElapsedSteps pins the elapsed grammar: whole steps of the start
// instant, strictly after the reference, with the firing-count bound.
func TestElapsedSteps(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.June, 1, 9, 0, 0),
			Step:  Step{Count: 30, Unit: UnitMinutes},
		}},
	}
	limits := limitsFor(7 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	assertNext(t, "elapsed", rs, utc(2026, time.June, 1, 8, 59, 0),
		utc(2026, time.June, 1, 9, 0, 0), limits)
	occ, err := rs.Preview(utc(2026, time.June, 1, 9, 0, 0), 4, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "elapsed", occ, []time.Time{
		utc(2026, time.June, 1, 9, 30, 0),
		utc(2026, time.June, 1, 10, 0, 0),
		utc(2026, time.June, 1, 10, 30, 0),
		utc(2026, time.June, 1, 11, 0, 0),
	})

	bounded := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.June, 1, 9, 0, 0),
			Step:  Step{Count: 30, Unit: UnitMinutes},
			Count: 4,
		}},
	}
	if err := bounded.Validate(limits); err != nil {
		t.Fatalf("validate bounded: %v", err)
	}
	occ, err = bounded.Preview(utc(2026, time.June, 1, 8, 0, 0), 10, limits)
	if err != nil {
		t.Fatalf("preview bounded: %v", err)
	}
	assertInstants(t, "elapsed bounded", occ, []time.Time{
		utc(2026, time.June, 1, 9, 0, 0),
		utc(2026, time.June, 1, 9, 30, 0),
		utc(2026, time.June, 1, 10, 0, 0),
		utc(2026, time.June, 1, 10, 30, 0),
	})
}

// TestSetPositions pins the set-position selector: first, last and both.
func TestSetPositions(t *testing.T) {
	limits := limitsFor(90 * 24 * time.Hour)
	first := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start:       at(2026, time.January, 1, 10, 0, 0),
			Step:        Step{Count: 1, Unit: UnitMonths},
			Selectors:   Selectors{DaysOfMonth: []int{1, 15}},
			SetPosition: []int{1},
		}},
	}
	if err := first.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := first.Preview(utc(2026, time.January, 1, 0, 0, 0), 3, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "first position", occ, []time.Time{
		utc(2026, time.January, 1, 10, 0, 0),
		utc(2026, time.February, 1, 10, 0, 0),
		utc(2026, time.March, 1, 10, 0, 0),
	})

	last := first
	last.Rules[0].SetPosition = []int{-1}
	if err := last.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err = last.Preview(utc(2026, time.January, 1, 0, 0, 0), 3, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "last position", occ, []time.Time{
		utc(2026, time.January, 15, 10, 0, 0),
		utc(2026, time.February, 15, 10, 0, 0),
		utc(2026, time.March, 15, 10, 0, 0),
	})

	both := first
	both.Rules[0].SetPosition = []int{1, -1}
	if err := both.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err = both.Preview(utc(2026, time.January, 1, 0, 0, 0), 4, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "both positions", occ, []time.Time{
		utc(2026, time.January, 1, 10, 0, 0),
		utc(2026, time.January, 15, 10, 0, 0),
		utc(2026, time.February, 1, 10, 0, 0),
		utc(2026, time.February, 15, 10, 0, 0),
	})

	// The second working day of each month: January starts on a Thursday, so
	// its working days are the first, the second, and so on; February starts
	// on a Sunday, so its second working day is the third.
	second := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.January, 1, 10, 0, 0),
			Step:  Step{Count: 1, Unit: UnitMonths},
			Selectors: Selectors{Weekdays: []WeekdaySelection{
				{Day: time.Monday, Position: 0},
				{Day: time.Tuesday, Position: 0},
				{Day: time.Wednesday, Position: 0},
				{Day: time.Thursday, Position: 0},
				{Day: time.Friday, Position: 0},
			}},
			SetPosition: []int{2},
		}},
	}
	if err := second.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err = second.Preview(utc(2026, time.January, 1, 0, 0, 0), 2, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "second working day", occ, []time.Time{
		utc(2026, time.January, 2, 10, 0, 0),
		utc(2026, time.February, 3, 10, 0, 0),
	})
}

// TestWeekdayPositionInMonth pins the nth-weekday selector: the second
// Friday of January 2026 is the ninth, of February the thirteenth.
func TestWeekdayPositionInMonth(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.January, 1, 16, 0, 0),
			Step:  Step{Count: 1, Unit: UnitMonths},
			Selectors: Selectors{Weekdays: []WeekdaySelection{
				{Day: time.Friday, Position: 2},
			}},
		}},
	}
	limits := limitsFor(90 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 2, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "second friday", occ, []time.Time{
		utc(2026, time.January, 9, 16, 0, 0),
		utc(2026, time.February, 13, 16, 0, 0),
	})
}

// TestExclusions pins exclusion semantics: an exclusion removes whatever
// produced the matching local date-time, and an exclusion that matches
// nothing changes nothing.
func TestExclusions(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.January, 1, 9, 0, 0),
			Step:  Step{Count: 1, Unit: UnitDays},
		}},
		Exclusions: []LocalDateTime{at(2026, time.January, 3, 9, 0, 0)},
	}
	limits := limitsFor(30 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 5, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "excluded day", occ, []time.Time{
		utc(2026, time.January, 1, 9, 0, 0),
		utc(2026, time.January, 2, 9, 0, 0),
		utc(2026, time.January, 4, 9, 0, 0),
		utc(2026, time.January, 5, 9, 0, 0),
		utc(2026, time.January, 6, 9, 0, 0),
	})

	// An exclusion with nothing to remove leaves the calendar untouched.
	quiet := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.January, 1, 9, 0, 0),
			Step:  Step{Count: 1, Unit: UnitDays},
		}},
		Exclusions: []LocalDateTime{at(2026, time.January, 3, 10, 0, 0)},
	}
	if err := quiet.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err = quiet.Preview(utc(2026, time.January, 1, 0, 0, 0), 3, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "exclusion without effect", occ, []time.Time{
		utc(2026, time.January, 1, 9, 0, 0),
		utc(2026, time.January, 2, 9, 0, 0),
		utc(2026, time.January, 3, 9, 0, 0),
	})

	// An exclusion also removes an extra, however it arose.
	removed := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.January, 1, 9, 0, 0),
			Step:  Step{Count: 1, Unit: UnitDays},
		}},
		Exclusions: []LocalDateTime{at(2026, time.January, 3, 11, 0, 0)},
		Extras:     []LocalDateTime{at(2026, time.January, 3, 11, 0, 0)},
	}
	if err := removed.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err = removed.Preview(utc(2026, time.January, 1, 0, 0, 0), 6, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "excluded extra", occ, []time.Time{
		utc(2026, time.January, 1, 9, 0, 0),
		utc(2026, time.January, 2, 9, 0, 0),
		utc(2026, time.January, 3, 9, 0, 0),
		utc(2026, time.January, 4, 9, 0, 0),
		utc(2026, time.January, 5, 9, 0, 0),
		utc(2026, time.January, 6, 9, 0, 0),
	})
}

// TestExtras pins extra semantics: one-time additions ordered into the
// union, deduplicated against firings, bounded by the reference and the
// horizon, and immune to the rules' own bounds.
func TestExtras(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.January, 1, 9, 0, 0),
			Step:  Step{Count: 1, Unit: UnitDays},
		}},
		Extras: []LocalDateTime{at(2026, time.January, 3, 11, 0, 0)},
	}
	limits := limitsFor(30 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 5, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "extra ordered in", occ, []time.Time{
		utc(2026, time.January, 1, 9, 0, 0),
		utc(2026, time.January, 2, 9, 0, 0),
		utc(2026, time.January, 3, 9, 0, 0),
		utc(2026, time.January, 3, 11, 0, 0),
		utc(2026, time.January, 4, 9, 0, 0),
	})

	// An extra at a firing instant appears once, not twice.
	dup := rs
	dup.Extras = []LocalDateTime{at(2026, time.January, 2, 9, 0, 0)}
	if err := dup.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err = dup.Preview(utc(2026, time.January, 1, 0, 0, 0), 3, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "extra duplicating a firing", occ, []time.Time{
		utc(2026, time.January, 1, 9, 0, 0),
		utc(2026, time.January, 2, 9, 0, 0),
		utc(2026, time.January, 3, 9, 0, 0),
	})

	// An extra is one-time: once the reference passes it, it never returns.
	past := rs
	occ, err = past.Preview(utc(2026, time.January, 5, 0, 0, 0), 3, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "extra after its moment", occ, []time.Time{
		utc(2026, time.January, 5, 9, 0, 0),
		utc(2026, time.January, 6, 9, 0, 0),
		utc(2026, time.January, 7, 9, 0, 0),
	})

	// Extras ignore the rules' until and count bounds: they are explicit.
	beyond := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.January, 1, 9, 0, 0),
			Step:  Step{Count: 1, Unit: UnitDays},
			Until: date(2026, time.January, 2),
		}},
		Extras: []LocalDateTime{at(2026, time.January, 5, 10, 0, 0)},
	}
	if err := beyond.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err = beyond.Preview(utc(2026, time.January, 1, 0, 0, 0), 10, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "extra beyond rule bounds", occ, []time.Time{
		utc(2026, time.January, 1, 9, 0, 0),
		utc(2026, time.January, 2, 9, 0, 0),
		utc(2026, time.January, 5, 10, 0, 0),
	})
}

// TestDedupeAcrossRules pins the union: overlapping rules fire a shared
// instant once, and distinct rules interleave in ascending order.
func TestDedupeAcrossRules(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{
			{
				Start: at(2026, time.January, 1, 9, 0, 0),
				Step:  Step{Count: 1, Unit: UnitDays},
			},
			{
				Start: at(2026, time.January, 1, 9, 0, 0),
				Step:  Step{Count: 1, Unit: UnitDays},
			},
			{
				Start: at(2026, time.January, 1, 10, 0, 0),
				Step:  Step{Count: 1, Unit: UnitDays},
			},
		},
	}
	limits := limitsFor(30 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 4, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	// Two of the three rules share an instant; the union fires it once.
	assertInstants(t, "dedupe", occ, []time.Time{
		utc(2026, time.January, 1, 9, 0, 0),
		utc(2026, time.January, 1, 10, 0, 0),
		utc(2026, time.January, 2, 9, 0, 0),
		utc(2026, time.January, 2, 10, 0, 0),
	})

	// A monthly rule on the first and a daily rule overlap on the first of
	// the month; the union keeps one occurrence there.
	overlap := RuleSet{
		Zone: "UTC",
		Rules: []Rule{
			{
				Start: at(2026, time.January, 1, 9, 0, 0),
				Step:  Step{Count: 1, Unit: UnitDays},
			},
			{
				Start: at(2026, time.January, 1, 9, 0, 0),
				Step:  Step{Count: 1, Unit: UnitMonths},
			},
		},
	}
	if err := overlap.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err = overlap.Preview(utc(2026, time.January, 1, 0, 0, 0), 3, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "dedupe across units", occ, []time.Time{
		utc(2026, time.January, 1, 9, 0, 0),
		utc(2026, time.January, 2, 9, 0, 0),
		utc(2026, time.January, 3, 9, 0, 0),
	})
}

// TestNextAfterStrictlyAfter pins the strictness: an occurrence exactly at
// the reference is skipped, a reference one second before is not.
func TestNextAfterStrictlyAfter(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.January, 1, 9, 0, 0),
			Step:  Step{Count: 1, Unit: UnitDays},
		}},
	}
	limits := limitsFor(30 * 24 * time.Hour)
	assertNext(t, "at an occurrence", rs, utc(2026, time.January, 2, 9, 0, 0),
		utc(2026, time.January, 3, 9, 0, 0), limits)
	assertNext(t, "just before an occurrence", rs, utc(2026, time.January, 2, 8, 59, 59),
		utc(2026, time.January, 2, 9, 0, 0), limits)
	// The same strictness, asserted inline: the boundary itself must never be
	// returned as the next occurrence.
	got, ok, err := rs.NextAfter(utc(2026, time.January, 2, 9, 0, 0), limits)
	if err != nil || !ok || !got.Equal(utc(2026, time.January, 3, 9, 0, 0)) {
		t.Fatalf("next after an occurrence got (%v, %v, %v), want 2026-01-03 09:00", got, ok, err)
	}
}

// TestHorizonBounds pins the horizon: an occurrence past the reference plus
// the horizon is a clean miss, and a preview stops at the same edge.
func TestHorizonBounds(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.January, 1, 9, 0, 0),
			Step:  Step{Count: 1, Unit: UnitDays},
		}},
	}
	// Twenty hours of horizon from noon on the second: the next occurrence
	// would be nine o'clock on the third, one hour past the edge.
	tight := limitsFor(20 * time.Hour)
	if err := rs.Validate(tight); err != nil {
		t.Fatalf("validate: %v", err)
	}
	assertNoNext(t, "beyond horizon", rs, utc(2026, time.January, 2, 12, 0, 0), tight)

	previewLimits := limitsFor(44 * time.Hour)
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 10, previewLimits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "preview stops at horizon", occ, []time.Time{
		utc(2026, time.January, 1, 9, 0, 0),
		utc(2026, time.January, 2, 9, 0, 0),
	})
}

// TestPreviewCountInvalid pins the preview guard: a count of zero or less is
// a validation fault with the package's preview code.
func TestPreviewCountInvalid(t *testing.T) {
	rs := RuleSet{Zone: "UTC", Rules: []Rule{{
		Start: at(2026, time.January, 1, 9, 0, 0),
		Step:  Step{Count: 1, Unit: UnitDays},
	}}}
	limits := limitsFor(30 * 24 * time.Hour)
	for _, count := range []int{0, -1, -100} {
		occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), count, limits)
		if err == nil {
			t.Fatalf("preview count %d: want a fault, got occurrences %v", count, occ)
		}
		if occ != nil {
			t.Fatalf("preview count %d: a fault must carry no occurrences", count)
		}
		code, ok := faults.CodeOf(err)
		if !ok || code != "RECURRENCE-PREVIEW-INVALID" {
			t.Fatalf("preview count %d: fault code %q, want RECURRENCE-PREVIEW-INVALID", count, code)
		}
		category, _, classified := faults.Classify(err)
		if !classified || category != faults.CategoryValidation {
			t.Fatalf("preview count %d: want a validation fault, got %v", count, err)
		}
	}
}

// TestEmptyRuleSetNeverFires pins the empty set: structurally sound, and it
// simply never fires.
func TestEmptyRuleSetNeverFires(t *testing.T) {
	rs := RuleSet{Zone: "UTC"}
	limits := limitsFor(30 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	assertNoNext(t, "empty rule set", rs, utc(2026, time.January, 1, 0, 0, 0), limits)
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 5, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if len(occ) != 0 {
		t.Fatalf("empty rule set: preview returned %v, want none", occ)
	}
}

// TestWeeksStep pins weekly periods: the anchor is the week containing the
// start, Sunday first, and a weekday selector picks days inside it.
func TestWeeksStep(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start:     at(2026, time.January, 7, 9, 0, 0), // Wednesday
			Step:      Step{Count: 1, Unit: UnitWeeks},
			Selectors: Selectors{Weekdays: []WeekdaySelection{{Day: time.Saturday, Position: 0}}},
		}},
	}
	limits := limitsFor(60 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 4, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "weekly saturday", occ, []time.Time{
		utc(2026, time.January, 10, 9, 0, 0),
		utc(2026, time.January, 17, 9, 0, 0),
		utc(2026, time.January, 24, 9, 0, 0),
		utc(2026, time.January, 31, 9, 0, 0),
	})

	// Without a selector the default is the start's own weekday.
	defaults := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.January, 7, 9, 0, 0), // Wednesday
			Step:  Step{Count: 2, Unit: UnitWeeks},
		}},
	}
	if err := defaults.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err = defaults.Preview(utc(2026, time.January, 1, 0, 0, 0), 3, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "weekly default weekday", occ, []time.Time{
		utc(2026, time.January, 7, 9, 0, 0),
		utc(2026, time.January, 21, 9, 0, 0),
		utc(2026, time.February, 4, 9, 0, 0),
	})
}

// TestWeeksRuleNeverFiresBeforeStart pins the start cut: the Sunday before a
// Wednesday start belongs to the anchor week but precedes the rule, so the
// first firing is the Sunday after the start.
func TestWeeksRuleNeverFiresBeforeStart(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start:     at(2026, time.January, 7, 9, 0, 0), // Wednesday
			Step:      Step{Count: 1, Unit: UnitWeeks},
			Selectors: Selectors{Weekdays: []WeekdaySelection{{Day: time.Sunday, Position: 0}}},
		}},
	}
	limits := limitsFor(60 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 2, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "weeks start cut", occ, []time.Time{
		utc(2026, time.January, 11, 9, 0, 0), // Sunday after the start, not Jan 4
		utc(2026, time.January, 18, 9, 0, 0),
	})
}

// TestYearsMonthsSelector pins yearly periods: the month selector picks
// months (the start month alone when empty), however unordered the input,
// and each picked month behaves like a monthly period.
func TestYearsMonthsSelector(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start:     at(2026, time.March, 15, 9, 0, 0),
			Step:      Step{Count: 1, Unit: UnitYears},
			Selectors: Selectors{Months: []time.Month{time.September, time.March}},
		}},
	}
	limits := limitsFor(3 * 365 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 4, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "yearly months", occ, []time.Time{
		utc(2026, time.March, 15, 9, 0, 0),
		utc(2026, time.September, 15, 9, 0, 0),
		utc(2027, time.March, 15, 9, 0, 0),
		utc(2027, time.September, 15, 9, 0, 0),
	})
}

// TestNegativeDaysOfMonth pins negative day-of-month values: -1 is the last
// day of the month, whatever the month's length.
func TestNegativeDaysOfMonth(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start:     at(2026, time.January, 1, 12, 0, 0),
			Step:      Step{Count: 1, Unit: UnitMonths},
			Selectors: Selectors{DaysOfMonth: []int{-1}},
		}},
	}
	limits := limitsFor(150 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 4, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "negative days", occ, []time.Time{
		utc(2026, time.January, 31, 12, 0, 0),
		utc(2026, time.February, 28, 12, 0, 0),
		utc(2026, time.March, 31, 12, 0, 0),
		utc(2026, time.April, 30, 12, 0, 0),
	})
}

// TestMonthsSelectorRestrictsMonthlyRule pins the month selector on a
// monthly rule: only the listed months produce candidates.
func TestMonthsSelectorRestrictsMonthlyRule(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start:     at(2026, time.January, 15, 9, 0, 0),
			Step:      Step{Count: 1, Unit: UnitMonths},
			Selectors: Selectors{Months: []time.Month{time.March}},
		}},
	}
	limits := limitsFor(3 * 365 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 3, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "monthly in March only", occ, []time.Time{
		utc(2026, time.March, 15, 9, 0, 0),
		utc(2027, time.March, 15, 9, 0, 0),
		utc(2028, time.March, 15, 9, 0, 0),
	})
}

// TestDaysRuleWithMonthAndDaySelectors pins selectors on a daily rule: the
// anchor day must fall in a listed month and day-of-month to fire, giving
// "the first of December each year" from a daily step.
func TestDaysRuleWithMonthAndDaySelectors(t *testing.T) {
	rs := RuleSet{
		Zone: "UTC",
		Rules: []Rule{{
			Start: at(2026, time.January, 1, 9, 0, 0),
			Step:  Step{Count: 1, Unit: UnitDays},
			Selectors: Selectors{
				Months:      []time.Month{time.December},
				DaysOfMonth: []int{1},
			},
		}},
	}
	limits := limitsFor(4 * 365 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 3, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "daily with selectors", occ, []time.Time{
		utc(2026, time.December, 1, 9, 0, 0),
		utc(2027, time.December, 1, 9, 0, 0),
		utc(2028, time.December, 1, 9, 0, 0),
	})
}

// TestZoneUnknownFaultsInSearch pins the runtime zone guard: a zone name
// that does not resolve faults the search, never panics.
func TestZoneUnknownFaultsInSearch(t *testing.T) {
	rs := RuleSet{
		Zone: "Mars/Olympus_Mons",
		Rules: []Rule{{
			Start: at(2026, time.January, 1, 9, 0, 0),
			Step:  Step{Count: 1, Unit: UnitDays},
		}},
	}
	limits := limitsFor(30 * 24 * time.Hour)
	if err := rs.Validate(limits); err == nil {
		t.Fatalf("validate: an unknown zone must be rejected")
	}
	_, _, err := rs.NextAfter(utc(2026, time.January, 1, 0, 0, 0), limits)
	if err == nil {
		t.Fatalf("NextAfter: an unknown zone must fault")
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != "RECURRENCE-ZONE-UNKNOWN" {
		t.Fatalf("NextAfter: fault code %q, want RECURRENCE-ZONE-UNKNOWN", code)
	}
	_, err = rs.Preview(utc(2026, time.January, 1, 0, 0, 0), 5, limits)
	if err == nil {
		t.Fatalf("preview: an unknown zone must fault")
	}
	if code, _ := faults.CodeOf(err); code != "RECURRENCE-ZONE-UNKNOWN" {
		t.Fatalf("preview: fault code %q, want RECURRENCE-ZONE-UNKNOWN", code)
	}
}

// TestEmptyZoneMeansUTC pins the empty-zone convention: a rule set whose
// zone was never chosen runs in UTC, and answers come back as UTC instants.
func TestEmptyZoneMeansUTC(t *testing.T) {
	rs := RuleSet{
		Rules: []Rule{{
			Start: at(2026, time.January, 5, 9, 0, 0),
			Step:  Step{Count: 1, Unit: UnitDays},
		}},
	}
	limits := limitsFor(30 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	got, ok, err := rs.NextAfter(utc(2026, time.January, 1, 0, 0, 0), limits)
	if err != nil || !ok {
		t.Fatalf("NextAfter: got %v, %v, %v", got, ok, err)
	}
	if !got.Equal(utc(2026, time.January, 5, 9, 0, 0)) {
		t.Fatalf("NextAfter: got %v, want 2026-01-05T09:00Z", got)
	}
	if got.Location() != time.UTC {
		t.Fatalf("NextAfter must answer in UTC, got location %v", got.Location())
	}
}

// TestCivilDayNumberMatchesTimeArithmetic pins the day-number arithmetic the
// period jumps rely on against the standard library's own calendar,
// including the pre-epoch floor.
func TestCivilDayNumberMatchesTimeArithmetic(t *testing.T) {
	epoch := time.Date(1970, time.January, 1, 0, 0, 0, 0, time.UTC)
	for _, d := range []LocalDate{
		{Year: 1970, Month: time.January, Day: 1},
		{Year: 1969, Month: time.December, Day: 31},
		{Year: 2000, Month: time.February, Day: 29},
		{Year: 2026, Month: time.January, Day: 5},
		{Year: 2024, Month: time.December, Day: 31},
		{Year: 2100, Month: time.March, Day: 1},
		{Year: 1936, Month: time.February, Day: 29},
	} {
		want := int64(time.Date(d.Year, d.Month, d.Day, 0, 0, 0, 0, time.UTC).Sub(epoch) / (24 * time.Hour))
		if got := civilDayNumber(d); got != want {
			t.Fatalf("civilDayNumber(%v) = %d, want %d", d, got, want)
		}
	}
}
