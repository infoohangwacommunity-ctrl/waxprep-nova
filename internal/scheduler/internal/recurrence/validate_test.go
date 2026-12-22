package recurrence

import (
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Validation tests. Every rejection must carry the package's stable fault
// code and a validation category; the acceptance table proves the sane
// grammars pass, including the exact shapes the behaviour tests rely on.

// validationLimits are the limits every case runs against.
var validationLimits = Limits{MaxRules: 8, Horizon: 365 * 24 * time.Hour}

// baseRule is a plain daily rule the rejection cases mutate.
func baseRule() Rule {
	return Rule{
		Start: at(2026, time.January, 5, 7, 0, 0),
		Step:  Step{Count: 1, Unit: UnitDays},
	}
}

// TestValidationRejects pins every rejection: field ranges, step defects,
// selectors where they are not allowed, duplicate selector values, the rule
// count bound, the zone and the impossible rules the satisfaction scan
// must catch.
func TestValidationRejects(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*RuleSet)
		code string
	}{
		{
			name: "start month zero",
			mut:  func(rs *RuleSet) { rs.Rules[0].Start.Date.Month = 0 },
		},
		{
			name: "start month thirteen",
			mut:  func(rs *RuleSet) { rs.Rules[0].Start.Date.Month = 13 },
		},
		{
			name: "start day zero",
			mut:  func(rs *RuleSet) { rs.Rules[0].Start.Date.Day = 0 },
		},
		{
			name: "start day thirty-two",
			mut:  func(rs *RuleSet) { rs.Rules[0].Start.Date.Day = 32 },
		},
		{
			name: "start hour twenty-four",
			mut:  func(rs *RuleSet) { rs.Rules[0].Start.Clock.Hour = 24 },
		},
		{
			name: "start minute sixty",
			mut:  func(rs *RuleSet) { rs.Rules[0].Start.Clock.Minute = 60 },
		},
		{
			name: "start second sixty",
			mut:  func(rs *RuleSet) { rs.Rules[0].Start.Clock.Second = 60 },
		},
		{
			name: "start year zero",
			mut:  func(rs *RuleSet) { rs.Rules[0].Start.Date.Year = 0 },
		},
		{
			name: "start year ten thousand",
			mut:  func(rs *RuleSet) { rs.Rules[0].Start.Date.Year = 10000 },
		},
		{
			name: "negative step count",
			mut:  func(rs *RuleSet) { rs.Rules[0].Step.Count = -1 },
		},
		{
			name: "negative firing count",
			mut:  func(rs *RuleSet) { rs.Rules[0].Count = -1 },
		},
		{
			name: "unknown step unit",
			mut:  func(rs *RuleSet) { rs.Rules[0].Step.Unit = Unit("fortnights") },
		},
		{
			name: "one shot with unknown unit",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Step = Step{Count: 0, Unit: Unit("fortnights")}
			},
		},
		{
			name: "one shot with month selector",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Step = Step{}
				rs.Rules[0].Selectors.Months = []time.Month{time.March}
			},
		},
		{
			name: "one shot with hour selector",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Step = Step{}
				rs.Rules[0].Selectors.Hours = []int{9}
			},
		},
		{
			name: "one shot with set position",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Step = Step{}
				rs.Rules[0].SetPosition = []int{1}
			},
		},
		{
			name: "elapsed with month selector",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Step = Step{Count: 1, Unit: UnitHours}
				rs.Rules[0].Selectors.Months = []time.Month{time.March}
			},
		},
		{
			name: "elapsed with day-of-month selector",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Step = Step{Count: 1, Unit: UnitMinutes}
				rs.Rules[0].Selectors.DaysOfMonth = []int{5}
			},
		},
		{
			name: "elapsed with weekday selector",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Step = Step{Count: 1, Unit: UnitSeconds}
				rs.Rules[0].Selectors.Weekdays = []WeekdaySelection{{Day: time.Monday, Position: 0}}
			},
		},
		{
			name: "elapsed with hour selector",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Step = Step{Count: 1, Unit: UnitHours}
				rs.Rules[0].Selectors.Hours = []int{9}
			},
		},
		{
			name: "elapsed with set position",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Step = Step{Count: 1, Unit: UnitHours}
				rs.Rules[0].SetPosition = []int{1}
			},
		},
		{
			name: "elapsed step count beyond the supported span",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Step = Step{Count: 2000000000, Unit: UnitSeconds}
			},
		},
		{
			name: "day of month selector zero",
			mut:  func(rs *RuleSet) { rs.Rules[0].Selectors.DaysOfMonth = []int{0} },
		},
		{
			name: "day of month selector thirty-two",
			mut:  func(rs *RuleSet) { rs.Rules[0].Selectors.DaysOfMonth = []int{32} },
		},
		{
			name: "day of month selector minus thirty-two",
			mut:  func(rs *RuleSet) { rs.Rules[0].Selectors.DaysOfMonth = []int{-32} },
		},
		{
			name: "weekday selector day seven",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Selectors.Weekdays = []WeekdaySelection{{Day: time.Weekday(7), Position: 0}}
			},
		},
		{
			name: "weekday position six",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Selectors.Weekdays = []WeekdaySelection{{Day: time.Friday, Position: 6}}
			},
		},
		{
			name: "weekday position minus six",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Selectors.Weekdays = []WeekdaySelection{{Day: time.Friday, Position: -6}}
			},
		},
		{
			name: "hour selector twenty-four",
			mut:  func(rs *RuleSet) { rs.Rules[0].Selectors.Hours = []int{24} },
		},
		{
			name: "hour selector negative",
			mut:  func(rs *RuleSet) { rs.Rules[0].Selectors.Hours = []int{-1} },
		},
		{
			name: "minute selector sixty",
			mut:  func(rs *RuleSet) { rs.Rules[0].Selectors.Minutes = []int{60} },
		},
		{
			name: "set position zero",
			mut:  func(rs *RuleSet) { rs.Rules[0].SetPosition = []int{0} },
		},
		{
			name: "duplicate month selector",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Selectors.Months = []time.Month{time.March, time.March}
			},
		},
		{
			name: "duplicate day-of-month selector",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Selectors.DaysOfMonth = []int{5, 5}
			},
		},
		{
			name: "duplicate weekday selection",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Selectors.Weekdays = []WeekdaySelection{
					{Day: time.Monday, Position: 1},
					{Day: time.Monday, Position: 1},
				}
			},
		},
		{
			name: "duplicate hour selector",
			mut:  func(rs *RuleSet) { rs.Rules[0].Selectors.Hours = []int{9, 9} },
		},
		{
			name: "duplicate minute selector",
			mut:  func(rs *RuleSet) { rs.Rules[0].Selectors.Minutes = []int{0, 0} },
		},
		{
			name: "duplicate set position",
			mut:  func(rs *RuleSet) { rs.Rules[0].SetPosition = []int{1, 1} },
		},
		{
			name: "until month thirteen",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Until = LocalDate{Year: 2026, Month: 13, Day: 1}
			},
		},
		{
			name: "until date does not exist",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Until = LocalDate{Year: 2026, Month: time.February, Day: 30}
			},
		},
		{
			name: "until year ten thousand",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Until = LocalDate{Year: 10000, Month: time.January, Day: 1}
			},
		},
		{
			name: "impossible monthly rule: thirtieth of February",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Step.Unit = UnitMonths
				rs.Rules[0].Selectors.DaysOfMonth = []int{30}
				rs.Rules[0].Selectors.Months = []time.Month{time.February}
			},
		},
		{
			name: "impossible monthly rule: thirty-first of the short months",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Step.Unit = UnitMonths
				rs.Rules[0].Selectors.DaysOfMonth = []int{31}
				rs.Rules[0].Selectors.Months = []time.Month{
					time.April, time.June, time.September, time.November,
				}
			},
		},
		{
			name: "impossible yearly rule: start on the thirtieth of February",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Start.Date = LocalDate{Year: 2026, Month: time.February, Day: 30}
				rs.Rules[0].Step.Unit = UnitYears
			},
		},
		{
			name: "impossible yearly rule: leap day on a non-leap stride",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Start.Date = LocalDate{Year: 2026, Month: time.February, Day: 29}
				rs.Rules[0].Step.Unit = UnitYears
				rs.Rules[0].Step.Count = 4
			},
		},
		{
			name: "impossible weekly rule: second Monday of one week",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Step.Unit = UnitWeeks
				rs.Rules[0].Selectors.Weekdays = []WeekdaySelection{{Day: time.Monday, Position: 2}}
			},
		},
		{
			name: "impossible daily rule: thirtieth of February via selectors",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Selectors.DaysOfMonth = []int{30}
				rs.Rules[0].Selectors.Months = []time.Month{time.February}
			},
		},
		{
			name: "impossible daily rule: set position beyond a single candidate",
			mut: func(rs *RuleSet) {
				rs.Rules[0].SetPosition = []int{2}
			},
		},
		{
			name: "impossible monthly rule: sixth Friday",
			mut: func(rs *RuleSet) {
				rs.Rules[0].Step.Unit = UnitMonths
				rs.Rules[0].Selectors.Weekdays = []WeekdaySelection{{Day: time.Friday, Position: 6}}
			},
		},
	}
	for _, tc := range cases {
		rs := RuleSet{Zone: "UTC", Rules: []Rule{baseRule()}}
		tc.mut(&rs)
		err := rs.Validate(validationLimits)
		if err == nil {
			t.Errorf("%s: validation accepted an invalid rule set", tc.name)
			continue
		}
		code, ok := faults.CodeOf(err)
		if !ok || code != "RECURRENCE-INVALID-RULE" {
			t.Errorf("%s: fault code %q, want RECURRENCE-INVALID-RULE", tc.name, code)
		}
		category, _, classified := faults.Classify(err)
		if !classified || category != faults.CategoryValidation {
			t.Errorf("%s: want a validation fault, got %v", tc.name, err)
		}
	}
}

// TestValidationRejectsZone pins the zone rejection and its own fault code.
func TestValidationRejectsZone(t *testing.T) {
	rs := RuleSet{Zone: "Nowhere/Nothing", Rules: []Rule{baseRule()}}
	err := rs.Validate(validationLimits)
	if err == nil {
		t.Fatalf("an unresolvable zone must be rejected")
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != "RECURRENCE-ZONE-UNKNOWN" {
		t.Fatalf("fault code %q, want RECURRENCE-ZONE-UNKNOWN", code)
	}
}

// TestValidationRejectsMaxRules pins the rule-count bound.
func TestValidationRejectsMaxRules(t *testing.T) {
	rs := RuleSet{Zone: "UTC"}
	for i := 0; i < 3; i++ {
		rs.Rules = append(rs.Rules, baseRule())
	}
	if err := rs.Validate(Limits{MaxRules: 2, Horizon: 365 * 24 * time.Hour}); err == nil {
		t.Fatalf("three rules against a maximum of two must be rejected")
	}
	if err := rs.Validate(Limits{MaxRules: 3, Horizon: 365 * 24 * time.Hour}); err != nil {
		t.Fatalf("three rules against a maximum of three must pass: %v", err)
	}
}

// TestValidationRejectsLocalValues pins the exclusion and extra checks:
// in-range fields, real calendar dates and no repeats.
func TestValidationRejectsLocalValues(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*RuleSet)
	}{
		{
			name: "exclusion hour out of range",
			mut: func(rs *RuleSet) {
				rs.Exclusions = []LocalDateTime{at(2026, time.January, 5, 25, 0, 0)}
			},
		},
		{
			name: "exclusion is no calendar date",
			mut: func(rs *RuleSet) {
				rs.Exclusions = []LocalDateTime{at(2026, time.February, 30, 9, 0, 0)}
			},
		},
		{
			name: "exclusion month out of range",
			mut: func(rs *RuleSet) {
				rs.Exclusions = []LocalDateTime{at(2026, time.Month(13), 5, 9, 0, 0)}
			},
		},
		{
			name: "duplicate exclusion",
			mut: func(rs *RuleSet) {
				rs.Exclusions = []LocalDateTime{
					at(2026, time.January, 5, 9, 0, 0),
					at(2026, time.January, 5, 9, 0, 0),
				}
			},
		},
		{
			name: "extra hour out of range",
			mut: func(rs *RuleSet) {
				rs.Extras = []LocalDateTime{at(2026, time.January, 5, 25, 0, 0)}
			},
		},
		{
			name: "extra is no calendar date",
			mut: func(rs *RuleSet) {
				rs.Extras = []LocalDateTime{at(2026, time.February, 30, 9, 0, 0)}
			},
		},
		{
			name: "duplicate extra",
			mut: func(rs *RuleSet) {
				rs.Extras = []LocalDateTime{
					at(2026, time.January, 5, 9, 0, 0),
					at(2026, time.January, 5, 9, 0, 0),
				}
			},
		},
		{
			name: "extra year out of range",
			mut: func(rs *RuleSet) {
				rs.Extras = []LocalDateTime{at(10000, time.January, 5, 9, 0, 0)}
			},
		},
	}
	for _, tc := range cases {
		rs := RuleSet{Zone: "UTC", Rules: []Rule{baseRule()}}
		tc.mut(&rs)
		err := rs.Validate(validationLimits)
		if err == nil {
			t.Errorf("%s: validation accepted an invalid rule set", tc.name)
			continue
		}
		code, ok := faults.CodeOf(err)
		if !ok || code != "RECURRENCE-INVALID-RULE" {
			t.Errorf("%s: fault code %q, want RECURRENCE-INVALID-RULE", tc.name, code)
		}
	}
}

// TestValidationAccepts proves the sane grammars pass: every shape the
// behaviour tests rely on, plus the boundary values that are legal.
func TestValidationAccepts(t *testing.T) {
	cases := []struct {
		name string
		rs   RuleSet
	}{
		{
			name: "empty rule set",
			rs:   RuleSet{Zone: "UTC"},
		},
		{
			name: "empty zone means UTC",
			rs:   RuleSet{Rules: []Rule{baseRule()}},
		},
		{
			name: "daily rule",
			rs:   RuleSet{Zone: "UTC", Rules: []Rule{baseRule()}},
		},
		{
			name: "weekdays at seven",
			rs: RuleSet{Zone: "UTC", Rules: []Rule{{
				Start: at(2026, time.January, 1, 7, 0, 0),
				Step:  Step{Count: 1, Unit: UnitDays},
				Selectors: Selectors{Weekdays: []WeekdaySelection{
					{Day: time.Monday, Position: 0},
					{Day: time.Tuesday, Position: 0},
					{Day: time.Wednesday, Position: 0},
					{Day: time.Thursday, Position: 0},
					{Day: time.Friday, Position: 0},
				}},
			}}},
		},
		{
			name: "month-end monthly rule",
			rs: RuleSet{Zone: "UTC", Rules: []Rule{{
				Start: at(2026, time.January, 30, 9, 0, 0),
				Step:  Step{Count: 1, Unit: UnitMonths},
			}}},
		},
		{
			name: "last working day of the month",
			rs: RuleSet{Zone: "UTC", Rules: []Rule{{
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
			}}},
		},
		{
			name: "yearly leap day",
			rs: RuleSet{Zone: "UTC", Rules: []Rule{{
				Start: at(2024, time.February, 29, 9, 0, 0),
				Step:  Step{Count: 1, Unit: UnitYears},
			}}},
		},
		{
			name: "yearly leap day from a non-leap start",
			rs: RuleSet{Zone: "UTC", Rules: []Rule{{
				Start: at(2026, time.February, 29, 9, 0, 0),
				Step:  Step{Count: 1, Unit: UnitYears},
			}}},
		},
		{
			name: "one shot",
			rs: RuleSet{Zone: "UTC", Rules: []Rule{{
				Start: at(2026, time.March, 10, 9, 0, 0),
				Step:  Step{Count: 0, Unit: ""},
			}}},
		},
		{
			name: "one shot naming a valid unit",
			rs: RuleSet{Zone: "UTC", Rules: []Rule{{
				Start: at(2026, time.March, 10, 9, 0, 0),
				Step:  Step{Count: 0, Unit: UnitDays},
			}}},
		},
		{
			name: "elapsed thirty minutes",
			rs: RuleSet{Zone: "Europe/Berlin", Rules: []Rule{{
				Start: at(2026, time.June, 1, 9, 0, 0),
				Step:  Step{Count: 30, Unit: UnitMinutes},
			}}},
		},
		{
			name: "counted daily rule",
			rs: RuleSet{Zone: "UTC", Rules: []Rule{{
				Start: at(2026, time.January, 1, 8, 0, 0),
				Step:  Step{Count: 1, Unit: UnitDays},
				Count: 3,
			}}},
		},
		{
			name: "bounded daily rule",
			rs: RuleSet{Zone: "UTC", Rules: []Rule{{
				Start: at(2026, time.January, 1, 8, 0, 0),
				Step:  Step{Count: 1, Unit: UnitDays},
				Until: date(2026, time.December, 31),
			}}},
		},
		{
			name: "hours and minutes expansion",
			rs: RuleSet{Zone: "UTC", Rules: []Rule{{
				Start:     at(2026, time.June, 1, 9, 0, 0),
				Step:      Step{Count: 1, Unit: UnitDays},
				Selectors: Selectors{Hours: []int{9, 17}, Minutes: []int{0, 15}},
			}}},
		},
		{
			name: "negative day-of-month values",
			rs: RuleSet{Zone: "UTC", Rules: []Rule{{
				Start:     at(2026, time.January, 1, 12, 0, 0),
				Step:      Step{Count: 1, Unit: UnitMonths},
				Selectors: Selectors{DaysOfMonth: []int{-1, -31}},
			}}},
		},
		{
			name: "fifth weekday of the month",
			rs: RuleSet{Zone: "UTC", Rules: []Rule{{
				Start: at(2026, time.January, 1, 16, 0, 0),
				Step:  Step{Count: 1, Unit: UnitMonths},
				Selectors: Selectors{Weekdays: []WeekdaySelection{
					{Day: time.Friday, Position: 5},
					{Day: time.Monday, Position: -5},
				}},
			}}},
		},
		{
			name: "yearly months selector",
			rs: RuleSet{Zone: "UTC", Rules: []Rule{{
				Start:     at(2026, time.March, 15, 9, 0, 0),
				Step:      Step{Count: 1, Unit: UnitYears},
				Selectors: Selectors{Months: []time.Month{time.September, time.March}},
			}}},
		},
		{
			name: "exclusion and extra",
			rs: RuleSet{
				Zone:       "Europe/Berlin",
				Rules:      []Rule{baseRule()},
				Exclusions: []LocalDateTime{at(2026, time.January, 10, 7, 0, 0)},
				Extras:     []LocalDateTime{at(2026, time.January, 11, 11, 0, 0)},
			},
		},
	}
	for _, tc := range cases {
		if err := tc.rs.Validate(validationLimits); err != nil {
			t.Errorf("%s: validation rejected a sane rule set: %v", tc.name, err)
		}
	}
	if !t.Failed() {
		// Keep the linters honest about the table having run at all.
		if len(cases) == 0 {
			t.Fatal("acceptance table is empty")
		}
	}
}
