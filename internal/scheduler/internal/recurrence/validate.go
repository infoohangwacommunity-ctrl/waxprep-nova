package recurrence

import (
	"sort"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Validation: the proof that a rule set is structurally sound and can fire.
// Every check reports the same stable fault code with a fixed technical
// detail; no detail ever carries a value from the rule set. The satisfaction
// scan at the bottom is what makes "a rule that can never fire" a creation-
// time rejection instead of an infinite search.

// Detail fragments for the shared field checks; each is completed with the
// aspect that failed, keeping every rendered detail a fixed sentence.
const (
	startDetail     = "the start"
	untilDetail     = "the until date"
	exclusionDetail = "an exclusion"
	extraDetail     = "an extra"
)

// invalidRuleFault builds the grammar's validation fault.
func invalidRuleFault(detail string) error {
	return faults.New(faults.CategoryValidation, faultInvalidRule, detail)
}

// validUnit reports whether u is one of the grammar's step units.
func validUnit(u Unit) bool {
	switch u {
	case UnitSeconds, UnitMinutes, UnitHours, UnitDays, UnitWeeks, UnitMonths, UnitYears:
		return true
	}
	return false
}

// isElapsedUnit reports whether u measures elapsed time rather than the
// local calendar.
func isElapsedUnit(u Unit) bool {
	switch u {
	case UnitSeconds, UnitMinutes, UnitHours:
		return true
	}
	return false
}

// selectorCount returns how many selector entries and set positions a rule
// carries; zero means the rule runs on defaults everywhere.
func selectorCount(r Rule) int {
	return len(r.Selectors.Months) +
		len(r.Selectors.DaysOfMonth) +
		len(r.Selectors.Weekdays) +
		len(r.Selectors.Hours) +
		len(r.Selectors.Minutes) +
		len(r.SetPosition)
}

// validateRule checks one rule against the grammar: every start field in
// range, the step non-negative with a known unit, selectors only where the
// unit gives them a period to narrow, and the until bound a real date.
// Impossibility is not checked here — the satisfaction scan does that,
// because only it can tell a doomed selector combination from a lucky one.
func validateRule(r Rule) error {
	if err := validateLocalFields(r.Start, startDetail); err != nil {
		return err
	}
	if r.Step.Count < 0 {
		return invalidRuleFault("the step count is negative")
	}
	if r.Count < 0 {
		// The firing bound is zero for unlimited and positive for a
		// budget; a negative bound is out of contract and must not be
		// read as "unlimited" by the search.
		return invalidRuleFault("the firing count is negative")
	}
	if r.Step.Count == 0 {
		// A one-shot runs exactly at its start; selectors and set positions
		// have no period to narrow, so carrying them is rejected rather
		// than silently ignored. The unit, when present, must still be known.
		if len(r.Step.Unit) > 0 && !validUnit(r.Step.Unit) {
			return invalidRuleFault("the step unit is unknown")
		}
		if selectorCount(r) > 0 {
			return invalidRuleFault("a one-shot rule must not carry selectors")
		}
	} else {
		if !validUnit(r.Step.Unit) {
			return invalidRuleFault("the step unit is unknown")
		}
		if isElapsedUnit(r.Step.Unit) {
			// Elapsed steps have no calendar period to select inside, and a
			// step larger than a duration can express has no representable
			// candidates beyond the start itself.
			if selectorCount(r) > 0 {
				return invalidRuleFault("an elapsed rule must not carry calendar selectors")
			}
			if r.Step.Count > maxElapsedStepCount {
				return invalidRuleFault("the step count is outside the supported range")
			}
		} else if err := validateSelectors(r); err != nil {
			return err
		}
	}
	if r.Until != (LocalDate{}) {
		if err := validateStoredDate(r.Until, untilDetail); err != nil {
			return err
		}
	}
	return nil
}

// validateSelectors checks every calendar selector value and refuses
// repeats: selector lists are sets, and a repeated entry is a defect, not a
// stronger wish.
func validateSelectors(r Rule) error {
	for _, m := range r.Selectors.Months {
		if m < time.January || m > time.December {
			return invalidRuleFault("a month selector value is outside the calendar")
		}
	}
	for _, v := range r.Selectors.DaysOfMonth {
		if v == 0 || v > 31 || v < -31 {
			return invalidRuleFault("a day-of-month selector value is outside the month range")
		}
	}
	for _, sel := range r.Selectors.Weekdays {
		if sel.Day < time.Sunday || sel.Day > time.Saturday {
			return invalidRuleFault("a weekday selector day is outside the week")
		}
		if sel.Position > maxWeekdayPosition || sel.Position < -maxWeekdayPosition {
			return invalidRuleFault("a weekday position is outside the month")
		}
	}
	for _, h := range r.Selectors.Hours {
		if h < 0 || h > 23 {
			return invalidRuleFault("an hour selector value is outside the day")
		}
	}
	for _, m := range r.Selectors.Minutes {
		if m < 0 || m > 59 {
			return invalidRuleFault("a minute selector value is outside the hour")
		}
	}
	for _, p := range r.SetPosition {
		if p == 0 {
			return invalidRuleFault("a set position must not be zero")
		}
	}
	if duplicateMonths(r.Selectors.Months) {
		return invalidRuleFault("a month selector repeats a value")
	}
	if duplicateInts(r.Selectors.DaysOfMonth) {
		return invalidRuleFault("a day-of-month selector repeats a value")
	}
	if duplicateSelections(r.Selectors.Weekdays) {
		return invalidRuleFault("a weekday selector repeats an entry")
	}
	if duplicateInts(r.Selectors.Hours) {
		return invalidRuleFault("an hour selector repeats a value")
	}
	if duplicateInts(r.Selectors.Minutes) {
		return invalidRuleFault("a minute selector repeats a value")
	}
	if duplicateInts(r.SetPosition) {
		return invalidRuleFault("a set position repeats a value")
	}
	return nil
}

// validateLocalFields checks the calendar and clock ranges of one local
// value, naming it with the fixed fragment given by the caller.
func validateLocalFields(v LocalDateTime, what string) error {
	switch {
	case v.Date.Year < minSupportedYear || v.Date.Year > maxSupportedYear:
		return invalidRuleFault(what + " year is outside the supported range")
	case v.Date.Month < time.January || v.Date.Month > time.December:
		return invalidRuleFault(what + " month is outside the calendar")
	case v.Date.Day < 1 || v.Date.Day > 31:
		return invalidRuleFault(what + " day is outside the month range")
	case v.Clock.Hour < 0 || v.Clock.Hour > 23:
		return invalidRuleFault(what + " hour is outside the day")
	case v.Clock.Minute < 0 || v.Clock.Minute > 59:
		return invalidRuleFault(what + " minute is outside the hour")
	case v.Clock.Second < 0 || v.Clock.Second > 59:
		return invalidRuleFault(what + " second is outside the minute")
	}
	return nil
}

// validateStoredDate checks a bare local date: ranges first, then calendar
// existence, because a bound like "until the thirtieth of February" is a
// defect, not an end of February.
func validateStoredDate(d LocalDate, what string) error {
	switch {
	case d.Year < minSupportedYear || d.Year > maxSupportedYear:
		return invalidRuleFault(what + " year is outside the supported range")
	case d.Month < time.January || d.Month > time.December:
		return invalidRuleFault(what + " month is outside the calendar")
	case d.Day < 1 || d.Day > 31:
		return invalidRuleFault(what + " day is outside the month range")
	case !dateExists(d):
		return invalidRuleFault(what + " is not a calendar date")
	}
	return nil
}

// validateLocalValues checks every exclusion and extra: real calendar
// moments with in-range fields. An exclusion that matches nothing is
// harmless, but a date that does not exist can never be a moment a schedule
// was meant to skip or run.
func validateLocalValues(values []LocalDateTime, what string) error {
	for _, v := range values {
		if err := validateLocalFields(v, what); err != nil {
			return err
		}
		if !dateExists(v.Date) {
			return invalidRuleFault(what + " is not a calendar date")
		}
	}
	return nil
}

// checkLocalDuplicates refuses a repeated exclusion or extra: both are
// sets of moments, and a repeat is a defect.
func checkLocalDuplicates(values []LocalDateTime, what string) error {
	if len(values) < 2 {
		return nil
	}
	sorted := append([]LocalDateTime(nil), values...)
	sort.Slice(sorted, func(i, j int) bool {
		return compareLocalDateTime(sorted[i], sorted[j]) < 0
	})
	for i := 1; i < len(sorted); i++ {
		if compareLocalDateTime(sorted[i], sorted[i-1]) == 0 {
			return invalidRuleFault(what + " repeats a value")
		}
	}
	return nil
}

// ruleCanFire proves a rule can produce at least one candidate. One-shots
// and elapsed rules have exactly one anchor — their start — so theirs is a
// calendar-existence check. Calendar rules are scanned: the walk visits
// period anchors from the rule's own beginning, stops at the 400-year span
// or the period cap, and asks only the cheap question — does this period
// hold at least one candidate that a set position could select? Times are
// counted, never expanded, so the scan stays fast even for dense hour
// selectors.
func ruleCanFire(r *Rule) error {
	if r.Step.Count == 0 || isElapsedUnit(r.Step.Unit) {
		if !dateExists(r.Start.Date) {
			return invalidRuleFault("the rule can never produce an occurrence")
		}
		return nil
	}
	scanDayLimit := civilDayNumber(r.Start.Date) + scanSpanDays
	timesCount := len(rulePeriodTimes(*r))
	for k := int64(0); k < maxScanPeriods; k++ {
		anchor, ok := periodAnchorDay(*r, k)
		if !ok || anchor > scanDayLimit {
			break
		}
		days, ok := rulePeriodDays(*r, k)
		if !ok {
			break
		}
		if len(days) > 0 && positionReaches(len(days)*timesCount, r.SetPosition) {
			return nil
		}
	}
	return invalidRuleFault("the rule can never produce an occurrence")
}

// positionReaches reports whether any listed set position can select a
// candidate out of a period of the given size; an empty list selects
// whatever exists.
func positionReaches(candidates int, positions []int) bool {
	if candidates < 1 {
		return false
	}
	if len(positions) == 0 {
		return true
	}
	for _, p := range positions {
		if p >= 1 && p <= candidates {
			return true
		}
		if p <= -1 && -p <= candidates {
			return true
		}
	}
	return false
}

// duplicateInts reports whether a value appears twice in the list.
func duplicateInts(values []int) bool {
	if len(values) < 2 {
		return false
	}
	sorted := sortedInts(values)
	for i := 1; i < len(sorted); i++ {
		if sorted[i] == sorted[i-1] {
			return true
		}
	}
	return false
}

// duplicateMonths reports whether a month appears twice in the list.
func duplicateMonths(values []time.Month) bool {
	if len(values) < 2 {
		return false
	}
	sorted := append([]time.Month(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	for i := 1; i < len(sorted); i++ {
		if sorted[i] == sorted[i-1] {
			return true
		}
	}
	return false
}

// duplicateSelections reports whether a weekday selection (day with
// position) appears twice in the list.
func duplicateSelections(sels []WeekdaySelection) bool {
	if len(sels) < 2 {
		return false
	}
	sorted := append([]WeekdaySelection(nil), sels...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Day != sorted[j].Day {
			return sorted[i].Day < sorted[j].Day
		}
		return sorted[i].Position < sorted[j].Position
	})
	for i := 1; i < len(sorted); i++ {
		if sorted[i].Day == sorted[i-1].Day && sorted[i].Position == sorted[i-1].Position {
			return true
		}
	}
	return false
}
