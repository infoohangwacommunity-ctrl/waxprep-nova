package recurrence

import "time"

// The calendar half of the grammar: this file holds the local-date helpers
// (day numbers, month arithmetic, weekday math) and the local-to-instant
// conversion that applies the daylight-saving rules from the research:
// read the zone offsets on both sides of a local time, keep the
// interpretations that convert back to exactly that local time, fire once at
// the earlier of two, and shift forward by the gap size when none exist.

// disorderMarginDays is how far a local candidate may sit from the reference
// or the horizon and still convert to an earlier or later instant than a
// neighbour. Zone offsets span +/-14 hours and a transition can move a wall
// clock by up to a day (the Pacific dateline jumps), so a search that
// compares instants must look three local days around its bounds before it
// may stop; outside that span, local order and instant order agree again.
const disorderMarginDays = 3

// zoneProbeWindow is how far either side of a local time the zone's offsets
// are read. Any transition that makes a local time ambiguous or missing sits
// inside this window of the instant the wall clock suggests, because the
// largest zone offsets and transition steps are both far below two days.
const zoneProbeWindow = 26 * time.Hour

// jsonNull is the JSON token for the absent value. Zero local values render
// as null, the same convention the standard library uses for a zero
// time.Time, so a rule set without an end date survives its round trip.
const jsonNull = "null"

// localToInstant converts a local date-time in loc to the instant it denotes,
// applying the daylight-saving rules: one interpretation uses it, two use the
// earlier, and none — a spring-forward gap — moves the local time forward by
// the gap and converts the result.
func localToInstant(ldt LocalDateTime, loc *time.Location) time.Time {
	matches, gap := localInstants(ldt, loc)
	if len(matches) > 0 {
		return matches[0]
	}
	if gap > 0 {
		shiftedClock, dayCarry := shiftClock(ldt.Clock, gap)
		shifted := LocalDateTime{Date: addDaysLocal(ldt.Date, dayCarry), Clock: shiftedClock}
		second, _ := localInstants(shifted, loc)
		if len(second) > 0 {
			return second[0]
		}
	}
	// A zone whose shifted time still fails to round trip is beyond anything
	// the rules describe; normalising through time.Date keeps the engine
	// total instead of hanging on hostile data.
	return time.Date(ldt.Date.Year, ldt.Date.Month, ldt.Date.Day,
		ldt.Clock.Hour, ldt.Clock.Minute, ldt.Clock.Second, 0, loc)
}

// shiftClock adds a positive duration to a wall clock, returning the new
// clock and the whole-day carry the date must absorb. A dateline-sized gap
// therefore lands on the next calendar day, not on a nonexistent hour.
func shiftClock(c LocalClock, gap time.Duration) (LocalClock, int) {
	total := c.Hour*3600 + c.Minute*60 + c.Second + int(gap/time.Second)
	dayCarry := total / 86400
	rem := total % 86400
	return LocalClock{Hour: rem / 3600, Minute: (rem % 3600) / 60, Second: rem % 60}, dayCarry
}

// localInstants returns every instant that converts back to exactly ldt in
// loc, in ascending order, plus the size of the transition found around it
// (zero when the zone reports no difference on both sides).
func localInstants(ldt LocalDateTime, loc *time.Location) ([]time.Time, time.Duration) {
	asUTC := time.Date(ldt.Date.Year, ldt.Date.Month, ldt.Date.Day,
		ldt.Clock.Hour, ldt.Clock.Minute, ldt.Clock.Second, 0, time.UTC)
	u := asUTC.Unix()

	// Read the offsets in effect around the wall-clock instant: a day before,
	// at it, and a day after. Deduplicate them, then try each as the
	// interpretation of the wall clock.
	var offsets [3]int64
	probes := [3]time.Time{
		asUTC.Add(-zoneProbeWindow),
		asUTC,
		asUTC.Add(zoneProbeWindow),
	}
	minOff, maxOff := int64(0), int64(0)
	distinct := make([]int64, 0, 3)
	for i, p := range probes {
		_, off := p.In(loc).Zone()
		o := int64(off)
		offsets[i] = o
		if i == 0 {
			minOff, maxOff = o, o
		}
		if o < minOff {
			minOff = o
		}
		if o > maxOff {
			maxOff = o
		}
		known := false
		for _, k := range distinct {
			if k == o {
				known = true
				break
			}
		}
		if !known {
			distinct = append(distinct, o)
		}
	}

	var matches []time.Time
	for _, o := range distinct {
		t := time.Unix(u-o, 0).In(loc)
		if sameLocalTime(t, ldt) {
			matches = appendSortedInstant(matches, t.UTC())
		}
	}
	gap := time.Duration(maxOff-minOff) * time.Second
	if gap < 0 {
		gap = -gap
	}
	return matches, gap
}

// appendSortedInstant keeps the collected interpretations ascending and
// unique, so the first entry is always the earlier of an overlapping pair.
func appendSortedInstant(matches []time.Time, t time.Time) []time.Time {
	for _, m := range matches {
		if m.Equal(t) {
			return matches
		}
	}
	for i, m := range matches {
		if t.Before(m) {
			matches = append(matches, time.Time{})
			copy(matches[i+1:], matches[i:])
			matches[i] = t
			return matches
		}
	}
	return append(matches, t)
}

// sameLocalTime reports whether t, already located in the schedule's zone,
// is exactly ldt. The round trip through the zone is the sole arbiter of
// existence: an offset is accepted only when the zone converts the candidate
// back to the same wall clock.
func sameLocalTime(t time.Time, ldt LocalDateTime) bool {
	return t.Year() == ldt.Date.Year &&
		t.Month() == ldt.Date.Month &&
		t.Day() == ldt.Date.Day &&
		t.Hour() == ldt.Clock.Hour &&
		t.Minute() == ldt.Clock.Minute &&
		t.Second() == ldt.Clock.Second
}

// localDateTimeOf reads the wall-clock fields of an instant in loc.
func localDateTimeOf(t time.Time, loc *time.Location) LocalDateTime {
	l := t.In(loc)
	return LocalDateTime{
		Date:  LocalDate{Year: l.Year(), Month: l.Month(), Day: l.Day()},
		Clock: LocalClock{Hour: l.Hour(), Minute: l.Minute(), Second: l.Second()},
	}
}

// localDateOf reads the calendar date of an instant in loc.
func localDateOf(t time.Time, loc *time.Location) LocalDate {
	l := t.In(loc)
	return LocalDate{Year: l.Year(), Month: l.Month(), Day: l.Day()}
}

// daysInMonth returns the number of days in a calendar month.
func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// dateExists reports whether a calendar date exists in the civil calendar.
// Nonexistent dates are never normalised into a neighbour: the grammar skips
// them (a thirtieth of February is no candidate at all).
func dateExists(d LocalDate) bool {
	return d.Day >= 1 && d.Day <= daysInMonth(d.Year, d.Month)
}

// addDaysLocal shifts a calendar date by whole days, normalising through
// time.Date. Only day counts bounded by the search windows and the step-span
// guards ever reach this helper.
func addDaysLocal(d LocalDate, days int) LocalDate {
	t := time.Date(d.Year, d.Month, d.Day, 12, 0, 0, 0, time.UTC).AddDate(0, 0, days)
	return LocalDate{Year: t.Year(), Month: t.Month(), Day: t.Day()}
}

// startOfWeek returns the Sunday that starts the week containing d, the
// anchor every weekly period is measured from.
func startOfWeek(d LocalDate) LocalDate {
	return addDaysLocal(d, -int(weekdayOf(d)))
}

// weekdayOf returns the weekday of a calendar date.
func weekdayOf(d LocalDate) time.Weekday {
	return time.Date(d.Year, d.Month, d.Day, 12, 0, 0, 0, time.UTC).Weekday()
}

// civilDayNumber converts a civil date to a day count since 1970-01-01 using
// exact era arithmetic, so week windows and period jumps stay correct far
// outside any horizon the engine is asked about.
func civilDayNumber(d LocalDate) int64 {
	return daysFromCivil(d.Year, int(d.Month), d.Day)
}

// daysFromCivil is the classic days-from-civil algorithm: exact for every
// date of the proleptic Gregorian calendar, including negative years.
func daysFromCivil(y int, m int, d int) int64 {
	if m <= 2 {
		y--
	}
	era := y / 400
	if y < 0 {
		era = (y - 399) / 400
	}
	yoe := y - era*400
	off := -3
	if m <= 2 {
		off = 9
	}
	doy := (153*(m+off) + 2) / 5
	doey := doy + d - 1
	doe := int64(yoe)*365 + int64(yoe)/4 - int64(yoe)/100 + int64(doey)
	return int64(era)*146097 + doe - 719468
}

// checkedMul multiplies two non-negative integers, reporting overflow. The
// search treats an overflowing period as one no horizon can reach, which is
// what astronomically large steps mean in practice.
func checkedMul(a, b int64) (int64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	p := a * b
	if p/b != a {
		return 0, false
	}
	return p, true
}

// compareLocalDate orders dates lexicographically by year, month, day.
func compareLocalDate(a, b LocalDate) int {
	switch {
	case a.Year != b.Year:
		return cmpInt(a.Year, b.Year)
	case a.Month != b.Month:
		return cmpInt(int(a.Month), int(b.Month))
	default:
		return cmpInt(a.Day, b.Day)
	}
}

// compareLocalDateTime orders date-times by date, then clock.
func compareLocalDateTime(a, b LocalDateTime) int {
	if c := compareLocalDate(a.Date, b.Date); c != 0 {
		return c
	}
	switch {
	case a.Clock.Hour != b.Clock.Hour:
		return cmpInt(a.Clock.Hour, b.Clock.Hour)
	case a.Clock.Minute != b.Clock.Minute:
		return cmpInt(a.Clock.Minute, b.Clock.Minute)
	default:
		return cmpInt(a.Clock.Second, b.Clock.Second)
	}
}

// cmpInt is the three-way comparison used by the local orderings.
func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}
