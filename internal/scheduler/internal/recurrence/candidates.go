package recurrence

import (
	"sort"
	"time"
)

// Candidate generation: the half of the engine that turns one rule and one
// period index into the ordered local date-times the period could run at.
// Every period is anchored on the ORIGINAL start, never on a previous
// result, so month-end dates never drift; a day that does not exist in a
// period is simply skipped. The step-span guards keep the arithmetic inside
// bounds the engine can reason about, and the only selectors honoured here
// are the ones validation admits for the rule's unit.

// Step-span guards. A period whose anchor sits further from the start than
// these spans is beyond the 400-year validation scan and beyond every
// horizon a time.Duration can express, so the generators refuse to walk
// there instead of overflowing the calendar arithmetic.
const (
	maxStepSpanDays   = 365000
	maxStepSpanMonths = 12000
	maxStepSpanYears  = 1000
)

// rulePeriodDays returns the ordered candidate dates of period k for a
// calendar rule, narrowed by the selectors, without expanding the times.
// The boolean reports whether the period is computable at all: an
// overflowing or beyond-span period is not, and no horizon can reach it.
func rulePeriodDays(r Rule, k int64) ([]LocalDate, bool) {
	switch r.Step.Unit {
	case UnitDays:
		return dayRuleDays(r, k)
	case UnitWeeks:
		return weekRuleDays(r, k)
	case UnitMonths:
		return monthRuleDays(r, k)
	case UnitYears:
		return yearRuleDays(r, k)
	}
	// An unknown unit on an unvalidated rule produces no candidates, never a
	// panic; validation is the layer that refuses such input.
	return nil, false
}

// periodAnchorDay returns the day number of the first day of period k, used
// by the search and the validation scan to bound the walk without generating
// any candidate. The boolean follows the same meaning as rulePeriodDays.
func periodAnchorDay(r Rule, k int64) (int64, bool) {
	switch r.Step.Unit {
	case UnitDays:
		n, ok := checkedMul(k, int64(r.Step.Count))
		if !ok || n > maxStepSpanDays {
			return 0, false
		}
		return civilDayNumber(r.Start.Date) + n, true
	case UnitWeeks:
		n, ok := checkedMul(k, int64(r.Step.Count))
		if !ok {
			return 0, false
		}
		n, ok = checkedMul(n, 7)
		if !ok || n > maxStepSpanDays {
			return 0, false
		}
		return civilDayNumber(startOfWeek(r.Start.Date)) + n, true
	case UnitMonths:
		n, ok := checkedMul(k, int64(r.Step.Count))
		if !ok || n > maxStepSpanMonths {
			return 0, false
		}
		return anchorMonthDay(r.Start.Date, n), true
	case UnitYears:
		n, ok := checkedMul(k, int64(r.Step.Count))
		if !ok || n > maxStepSpanYears {
			return 0, false
		}
		return civilDayNumber(LocalDate{Year: r.Start.Date.Year + int(n), Month: time.January, Day: 1}), true
	}
	return 0, false
}

// anchorMonthDay returns the day number of the first day of the anchor month
// that lies n whole months after the start month.
func anchorMonthDay(start LocalDate, n int64) int64 {
	total := int64(start.Month) - 1 + n
	year := int64(start.Year) + total/12
	month := time.Month(total%12 + 1)
	return civilDayNumber(LocalDate{Year: int(year), Month: month, Day: 1})
}

// addMonthsAnchor computes the calendar month that lies n whole months after
// the start month, carrying the year; the day is chosen by the caller.
func addMonthsAnchor(start LocalDate, n int64) (int, time.Month) {
	total := int64(start.Month) - 1 + n
	return int(int64(start.Year) + total/12), time.Month(total%12 + 1)
}

// dayRuleDays generates the period of a daily rule: the single anchor date,
// filtered by the month, day-of-month and weekday selectors.
func dayRuleDays(r Rule, k int64) ([]LocalDate, bool) {
	n, ok := checkedMul(k, int64(r.Step.Count))
	if !ok || n > maxStepSpanDays {
		return nil, false
	}
	anchor := addDaysLocal(r.Start.Date, int(n))
	days := []LocalDate{anchor}
	days = filterByMonths(days, r.Selectors.Months)
	days = filterByDaysOfMonth(days, r.Selectors.DaysOfMonth)
	days = applyWeekdaySelections(days, r.Selectors.Weekdays)
	return days, true
}

// weekRuleDays generates the period of a weekly rule: the anchor week — the
// week containing the start, Sunday first, shifted by whole steps — with the
// weekday selector picking days inside it (the start weekday alone when the
// selector is empty), then filtered by month and day-of-month.
func weekRuleDays(r Rule, k int64) ([]LocalDate, bool) {
	n, ok := checkedMul(k, int64(r.Step.Count))
	if !ok {
		return nil, false
	}
	n, ok = checkedMul(n, 7)
	if !ok || n > maxStepSpanDays {
		return nil, false
	}
	weekStart := addDaysLocal(startOfWeek(r.Start.Date), int(n))
	var days []LocalDate
	if len(r.Selectors.Weekdays) == 0 {
		// The default is the start's own weekday position inside the week.
		offset := int(weekdayOf(r.Start.Date))
		days = []LocalDate{addDaysLocal(weekStart, offset)}
	} else {
		window := make([]LocalDate, 0, 7)
		for d := 0; d < 7; d++ {
			window = append(window, addDaysLocal(weekStart, d))
		}
		days = applyWeekdaySelections(window, r.Selectors.Weekdays)
	}
	days = filterByMonths(days, r.Selectors.Months)
	days = filterByDaysOfMonth(days, r.Selectors.DaysOfMonth)
	return days, true
}

// monthRuleDays generates the period of a monthly rule: the anchor month,
// with the day-of-month selector picking days (the start day alone when it
// is empty) and the weekday selector picking matching weekdays by their
// position inside the month. Both selectors narrow; a day that does not
// exist in the month is skipped, never drifted to a neighbour.
func monthRuleDays(r Rule, k int64) ([]LocalDate, bool) {
	n, ok := checkedMul(k, int64(r.Step.Count))
	if !ok || n > maxStepSpanMonths {
		return nil, false
	}
	year, month := addMonthsAnchor(r.Start.Date, n)
	if len(r.Selectors.Months) > 0 && !monthListed(r.Selectors.Months, month) {
		// The month selector restricts a monthly rule to the listed months;
		// every other period is empty.
		return nil, true
	}
	dim := daysInMonth(year, month)
	monthDays := make([]LocalDate, 0, dim)
	for d := 1; d <= dim; d++ {
		monthDays = append(monthDays, LocalDate{Year: year, Month: month, Day: d})
	}
	days := selectMonthDays(r, monthDays, dim)
	return days, true
}

// yearRuleDays generates the period of a yearly rule: the anchor year, the
// month selector picking months (the start month alone when empty), then the
// same day selection as a monthly rule inside each picked month.
func yearRuleDays(r Rule, k int64) ([]LocalDate, bool) {
	n, ok := checkedMul(k, int64(r.Step.Count))
	if !ok || n > maxStepSpanYears {
		return nil, false
	}
	year := r.Start.Date.Year + int(n)
	months := r.Selectors.Months
	if len(months) == 0 {
		months = []time.Month{r.Start.Date.Month}
	}
	sorted := append([]time.Month(nil), months...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	var days []LocalDate
	for _, month := range sorted {
		if month < time.January || month > time.December {
			continue
		}
		dim := daysInMonth(year, month)
		monthDays := make([]LocalDate, 0, dim)
		for d := 1; d <= dim; d++ {
			monthDays = append(monthDays, LocalDate{Year: year, Month: month, Day: d})
		}
		days = append(days, selectMonthDays(r, monthDays, dim)...)
	}
	return days, true
}

// selectMonthDays applies the day-of-month and weekday selectors to one
// month's day list: the weekday selection picks matching weekdays by
// position, the day-of-month filter narrows further, and with both empty
// the start day alone is the candidate (skipped when the month lacks it).
func selectMonthDays(r Rule, monthDays []LocalDate, dim int) []LocalDate {
	days := monthDays
	switch {
	case len(r.Selectors.Weekdays) == 0 && len(r.Selectors.DaysOfMonth) == 0:
		if r.Start.Date.Day <= dim {
			return []LocalDate{{Year: monthDays[0].Year, Month: monthDays[0].Month, Day: r.Start.Date.Day}}
		}
		return nil
	case len(r.Selectors.Weekdays) > 0:
		days = applyWeekdaySelections(days, r.Selectors.Weekdays)
	}
	if len(r.Selectors.DaysOfMonth) > 0 {
		days = filterByDaysOfMonth(days, r.Selectors.DaysOfMonth)
	}
	return days
}

// applyWeekdaySelections keeps the days matched by any weekday selection:
// position zero means every such weekday in the period, a positive position
// the nth, a negative position the nth from the end. The result is ordered
// and duplicate-free.
func applyWeekdaySelections(days []LocalDate, selections []WeekdaySelection) []LocalDate {
	if len(selections) == 0 {
		return days
	}
	var kept []LocalDate
	for _, sel := range selections {
		var matches []LocalDate
		for _, d := range days {
			if weekdayOf(d) == sel.Day {
				matches = append(matches, d)
			}
		}
		switch {
		case sel.Position == 0:
			kept = append(kept, matches...)
		case sel.Position > 0 && sel.Position <= len(matches):
			kept = append(kept, matches[sel.Position-1])
		case sel.Position < 0 && -sel.Position <= len(matches):
			kept = append(kept, matches[len(matches)+sel.Position])
		}
	}
	sort.Slice(kept, func(i, j int) bool { return compareLocalDate(kept[i], kept[j]) < 0 })
	return dedupeDays(kept)
}

// filterByMonths keeps only days falling in the listed months; an empty
// list keeps every day.
func filterByMonths(days []LocalDate, months []time.Month) []LocalDate {
	if len(months) == 0 {
		return days
	}
	var kept []LocalDate
	for _, d := range days {
		if monthListed(months, d.Month) {
			kept = append(kept, d)
		}
	}
	return kept
}

// monthListed reports whether the month is one of the listed months.
func monthListed(months []time.Month, m time.Month) bool {
	for _, want := range months {
		if want == m {
			return true
		}
	}
	return false
}

// filterByDaysOfMonth keeps only days whose day of month matches a listed
// value; negative values count from the month's end, so -1 is the last day.
func filterByDaysOfMonth(days []LocalDate, values []int) []LocalDate {
	if len(values) == 0 {
		return days
	}
	var kept []LocalDate
	for _, d := range days {
		for _, v := range values {
			switch {
			case v >= 1 && v == d.Day, v <= -1 && v == d.Day-daysInMonth(d.Year, d.Month)-1:
				kept = append(kept, d)
			}
		}
	}
	return dedupeDays(kept)
}

// dedupeDays removes repeated dates from an ordered list.
func dedupeDays(days []LocalDate) []LocalDate {
	if len(days) < 2 {
		return days
	}
	out := days[:1]
	for _, d := range days[1:] {
		if compareLocalDate(d, out[len(out)-1]) != 0 {
			out = append(out, d)
		}
	}
	return out
}

// rulePeriodTimes returns the ordered wall clocks a candidate day runs at:
// the hours selector (the start hour alone when empty) crossed with the
// minutes selector (the start minute alone when empty), at the start's
// second. Selector lists are copied before sorting so the caller's rule is
// never mutated.
func rulePeriodTimes(r Rule) []LocalClock {
	hours := []int{r.Start.Clock.Hour}
	if len(r.Selectors.Hours) > 0 {
		hours = sortedInts(r.Selectors.Hours)
	}
	minutes := []int{r.Start.Clock.Minute}
	if len(r.Selectors.Minutes) > 0 {
		minutes = sortedInts(r.Selectors.Minutes)
	}
	times := make([]LocalClock, 0, len(hours)*len(minutes))
	for _, h := range hours {
		for _, m := range minutes {
			times = append(times, LocalClock{Hour: h, Minute: m, Second: r.Start.Clock.Second})
		}
	}
	return times
}

// rulePeriodCandidates returns the ordered local date-times of period k:
// the period's days crossed with its times, cut at the start so no rule
// ever runs before it begins, then narrowed by the set positions.
func rulePeriodCandidates(r Rule, k int64, positions []int) []LocalDateTime {
	days, ok := rulePeriodDays(r, k)
	if !ok || len(days) == 0 {
		return nil
	}
	times := rulePeriodTimes(r)
	cands := make([]LocalDateTime, 0, len(days)*len(times))
	for _, d := range days {
		for _, c := range times {
			cands = append(cands, LocalDateTime{Date: d, Clock: c})
		}
	}
	if k == 0 {
		cands = cutBeforeStart(cands, r.Start)
	}
	return applySetPositions(cands, positions)
}

// cutBeforeStart removes the candidates of period zero that precede the
// start itself: a rule that anchors mid-week or mid-month does not fire
// backwards into its own first period.
func cutBeforeStart(cands []LocalDateTime, start LocalDateTime) []LocalDateTime {
	for i, c := range cands {
		if compareLocalDateTime(c, start) >= 0 {
			return cands[i:]
		}
	}
	return nil
}

// applySetPositions keeps only the candidates at the listed positions of
// the period: a positive position counts from the front, a negative one
// from the end. The positions arrive sorted and distinct.
func applySetPositions(cands []LocalDateTime, positions []int) []LocalDateTime {
	if len(positions) == 0 || len(cands) == 0 {
		return cands
	}
	size := len(cands)
	kept := make([]LocalDateTime, 0, len(positions))
	for _, p := range positions {
		switch {
		case p >= 1 && p <= size:
			kept = append(kept, cands[p-1])
		case p <= -1 && -p <= size:
			kept = append(kept, cands[size+p])
		}
	}
	sort.Slice(kept, func(i, j int) bool { return compareLocalDateTime(kept[i], kept[j]) < 0 })
	return kept
}

// sortedInts returns a sorted copy of the values, leaving the input alone.
func sortedInts(values []int) []int {
	out := append([]int(nil), values...)
	sort.Ints(out)
	return out
}

// sortedDistinctInts returns a sorted, duplicate-free copy of the values.
// Selector lists are conceptually sets; duplicates survive validation only
// on unvalidated input, which the engine still serves without a panic.
func sortedDistinctInts(values []int) []int {
	sorted := sortedInts(values)
	if len(sorted) < 2 {
		return sorted
	}
	out := sorted[:1]
	for _, v := range sorted[1:] {
		if v != out[len(out)-1] {
			out = append(out, v)
		}
	}
	return out
}
