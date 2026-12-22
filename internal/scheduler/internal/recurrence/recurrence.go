// Package recurrence owns the pure time grammar that expresses when a
// schedule runs, and nothing else. It implements the calculation half of the
// responsibility line "Scheduling: owns schedules, the composable time
// grammar, occurrence records and recovery of missed runs" from
// docs/ARCHITECTURE.md, for internal/scheduler.
//
// The grammar is small composable time parts, never a menu of phrases: a rule
// is a local start, a step of a number and a unit, optional selectors, an
// optional set position and optional bounds. "Weekdays at seven" is a daily
// step with a weekday selector; "the last working day of each month" is a
// monthly step, a weekday selector and a last position. The package never
// interprets what a rule is for and never sees student content.
//
// It owns no storage, no occurrence records and no dispatching. It may import
// only the shared fault vocabulary. All calculation is deterministic from the
// stored local intent and the named zone, so future instants are recalculated
// rather than trusted from a cache when timezone data changes.
package recurrence

import (
	"time"
)

// LocalDate is a calendar date without a zone: local intent only.
type LocalDate struct {
	// Year is the calendar year.
	Year int
	// Month is the calendar month, 1-12.
	Month time.Month
	// Day is the day of the month, 1-31.
	Day int
}

// LocalClock is a wall-clock time without a zone.
type LocalClock struct {
	// Hour is 0-23.
	Hour int
	// Minute is 0-59.
	Minute int
	// Second is 0-59.
	Second int
}

// LocalDateTime is a local date and clock together: the exact wall-clock
// moment a schedule intends to run, before any zone is applied.
type LocalDateTime struct {
	// Date is the local calendar date.
	Date LocalDate
	// Clock is the local wall-clock time.
	Clock LocalClock
}

// Unit is the unit of a rule's step. Seconds, minutes and hours measure
// elapsed time; days and larger follow the local calendar.
type Unit string

// Step units.
const (
	// UnitSeconds measures elapsed seconds.
	UnitSeconds Unit = "seconds"
	// UnitMinutes measures elapsed minutes.
	UnitMinutes Unit = "minutes"
	// UnitHours measures elapsed hours.
	UnitHours Unit = "hours"
	// UnitDays follows calendar days.
	UnitDays Unit = "days"
	// UnitWeeks follows calendar weeks anchored on the start weekday.
	UnitWeeks Unit = "weeks"
	// UnitMonths follows calendar months, calculated from the original start
	// so month-end dates never drift.
	UnitMonths Unit = "months"
	// UnitYears follows calendar years, calculated from the original start.
	UnitYears Unit = "years"
)

// Step is a rule's repeat: every Count units from the start. A zero count
// means the rule runs once, at its start.
type Step struct {
	// Count is the number of units per step; zero means no repetition.
	Count int
	// Unit is the unit of the count.
	Unit Unit
}

// WeekdaySelection selects days by weekday inside a period. Position zero
// means every such weekday; a positive position means the nth of the period;
// a negative position counts from the end, so -1 is the last.
type WeekdaySelection struct {
	// Day is the weekday, numbered as time.Weekday: 0 Sunday to 6 Saturday.
	Day time.Weekday
	// Position selects the nth occurrence within the period; zero means all.
	Position int
}

// Selectors narrow a period's candidates. An empty selector means "all".
type Selectors struct {
	// Months restricts calendar rules to these months.
	Months []time.Month
	// DaysOfMonth restricts calendar rules to these days of the month;
	// negative values count from the end, so -1 is the last day.
	DaysOfMonth []int
	// Weekdays restricts calendar rules to these weekdays, each with an
	// optional position.
	Weekdays []WeekdaySelection
	// Hours restricts day-and-larger rules to these hours of the day.
	Hours []int
	// Minutes restricts day-and-larger rules to these minutes of the hour.
	Minutes []int
}

// Rule is one repeat pattern. Candidates are generated per period anchored on
// Start, narrowed by the selectors, ordered, then filtered by SetPosition,
// and bounded by Until and Count.
type Rule struct {
	// Start is the local date and time the rule anchors on; every period is
	// calculated from it, never from a previous result.
	Start LocalDateTime
	// Step is the repeat; a zero count runs once.
	Step Step
	// Selectors narrow each period's candidates.
	Selectors Selectors
	// SetPosition keeps only the nth candidates of each period; a negative
	// value counts from the end, so -1 keeps the last. Empty keeps all.
	SetPosition []int
	// Until is the last local date on which the rule may run; the zero value
	// means no end date.
	Until LocalDate
	// Count is the maximum number of runs the rule may fire; zero means
	// unlimited.
	Count int
}

// RuleSet is one schedule revision's complete time grammar: its rules, plus
// exclusions removed and extras added, all interpreted in one named zone.
// Local intent is stored, and instants are derived, so a timezone-data change
// re-derives future instants instead of trusting stale ones.
type RuleSet struct {
	// Zone is the IANA zone name the local times belong to.
	Zone string
	// Rules are combined: the union of every rule's occurrences.
	Rules []Rule
	// Exclusions are local date-times removed from the union, however they
	// arose.
	Exclusions []LocalDateTime
	// Extras are local date-times added to the union, once each.
	Extras []LocalDateTime
}

// Limits bound the grammar at validation and calculation. The search is
// always bounded: a rule that cannot fire inside the horizon is an error, not
// an infinite loop.
type Limits struct {
	// MaxRules bounds how many rules one set may carry.
	MaxRules int
	// Horizon is how far ahead occurrences are calculated and previewed.
	Horizon time.Duration
}

// Validate proves the rule set is structurally sound and can fire: every unit
// and selector value is in range, elapsed rules carry no calendar selectors,
// the step count is positive or the rule is explicitly one-shot, a rule that
// can never produce a candidate (such as the thirtieth of February) is
// rejected, the zone name resolves, and the rule count is within the limits.
func (rs RuleSet) Validate(limits Limits) error {
	return validateRuleSet(rs, limits)
}

// NextAfter returns the first occurrence strictly after the reference time,
// and whether one exists inside the limits' horizon. The search is bounded and
// deterministic; local candidates are converted to instants per the zone's
// daylight-saving rules: a spring gap moves the time forward by the gap, and
// an autumn overlap fires once, at the earlier instant.
func (rs RuleSet) NextAfter(ref time.Time, limits Limits) (time.Time, bool, error) {
	return nextAfter(rs, ref, limits)
}

// Preview returns up to count occurrences strictly after the reference time,
// in ascending order, bounded by the limits' horizon. It is the read-only
// view a tutor confirms before a schedule is committed.
func (rs RuleSet) Preview(ref time.Time, count int, limits Limits) ([]time.Time, error) {
	return preview(rs, ref, count, limits)
}

// StoredVersion is the version of the encoded rule-set representation. It
// changes only incompatibly-to-compatibly in one direction: adding a field is
// a new version, and both directions are pinned by fixed format examples.
const StoredVersion = 1

// StoredRuleSet is the versioned encoding that crosses the persistence
// boundary. Version 1 carries the zone, the rules, the exclusions and the
// extras; a future version adds fields but must keep decoding version 1.
type StoredRuleSet struct {
	// Version is the encoding version; decoding refuses anything unknown.
	Version int `json:"v"`
	// Zone is the IANA zone name.
	Zone string `json:"zone"`
	// Rules are the encoded rules.
	Rules []Rule `json:"rules"`
	// Exclusions are the encoded exclusions.
	Exclusions []LocalDateTime `json:"exclusions"`
	// Extras are the encoded extras.
	Extras []LocalDateTime `json:"extras"`
}

// Encode converts the rule set to its versioned stored representation.
func (rs RuleSet) Encode() (StoredRuleSet, error) {
	return encodeRuleSet(rs)
}

// DecodeRuleSet converts a versioned stored representation back to a rule set.
// An unknown version is an error, never a guess.
func DecodeRuleSet(stored StoredRuleSet) (RuleSet, error) {
	return decodeRuleSet(stored)
}
