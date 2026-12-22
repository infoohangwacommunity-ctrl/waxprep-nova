package recurrence

import (
	"testing"
	"time"
)

// Daylight-saving tests against real zone data. Europe/Berlin is used
// because its 2027 transitions are well-defined: the spring gap removes
// 02:00-03:00 local on Sunday 2027-03-28 and the autumn overlap repeats
// 02:00-03:00 local on Sunday 2027-10-31. Pacific/Kiritimati (+14:00) and
// Asia/Kathmandu (+05:45) pin that unusual offsets convert exactly.

// berlin loads the Berlin zone, failing the test when the environment lacks
// the zone data the whole suite relies on.
func berlin(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatalf("Europe/Berlin must resolve: %v", err)
	}
	return loc
}

// dailyAt builds a daily rule set in the given zone at the given local time.
func dailyAt(zone string, start LocalDateTime) RuleSet {
	return RuleSet{
		Zone: zone,
		Rules: []Rule{{
			Start: start,
			Step:  Step{Count: 1, Unit: UnitDays},
		}},
	}
}

// TestSpringForwardGapShiftsForward pins the gap rule: a daily 02:30 rule
// crossing Berlin's spring transition cannot run at 02:30 on the gap day,
// so it moves forward by the gap and runs at 03:30 local, then resumes the
// wall clock on the following days.
func TestSpringForwardGapShiftsForward(t *testing.T) {
	loc := berlin(t)
	rs := dailyAt("Europe/Berlin", at(2027, time.March, 27, 2, 30, 0))
	limits := limitsFor(7 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2027, time.March, 27, 0, 0, 0), 3, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "gap", occ, []time.Time{
		utc(2027, time.March, 27, 1, 30, 0), // 02:30 CET
		utc(2027, time.March, 28, 1, 30, 0), // 03:30 CEST: shifted by the gap
		utc(2027, time.March, 29, 0, 30, 0), // 02:30 CEST
	})
	// The gap-day occurrence reads 03:30 on the wall clock in the zone.
	gapLocal := occ[1].In(loc)
	if gapLocal.Hour() != 3 || gapLocal.Minute() != 30 {
		t.Fatalf("gap day: want local 03:30, got %02d:%02d", gapLocal.Hour(), gapLocal.Minute())
	}
	// And the day after returns to the declared wall clock.
	nextLocal := occ[2].In(loc)
	if nextLocal.Hour() != 2 || nextLocal.Minute() != 30 {
		t.Fatalf("day after gap: want local 02:30, got %02d:%02d", nextLocal.Hour(), nextLocal.Minute())
	}
}

// TestFallBackOverlapFiresOnceEarlier pins the overlap rule: on the day the
// clocks fall back, 02:30 local exists twice in Berlin, and the schedule
// fires once, at the earlier instant.
func TestFallBackOverlapFiresOnceEarlier(t *testing.T) {
	loc := berlin(t)
	rs := dailyAt("Europe/Berlin", at(2027, time.October, 30, 2, 30, 0))
	limits := limitsFor(7 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2027, time.October, 30, 0, 0, 0), 10, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	// Exactly one occurrence carries the overlap date in local time.
	onOverlapDay := 0
	for _, o := range occ {
		local := o.In(loc)
		if local.Year() == 2027 && local.Month() == time.October && local.Day() == 31 {
			onOverlapDay++
		}
	}
	if onOverlapDay != 1 {
		t.Fatalf("overlap day: want exactly 1 occurrence, got %d (%v)", onOverlapDay, occ)
	}
	// The first three firings: the day before, the overlap day at the
	// earlier instant, and the day after on the new offset.
	occ, err = rs.Preview(utc(2027, time.October, 30, 0, 0, 0), 3, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	assertInstants(t, "overlap", occ, []time.Time{
		utc(2027, time.October, 30, 0, 30, 0), // 02:30 CEST
		utc(2027, time.October, 31, 0, 30, 0), // 02:30 CEST: the earlier of the two
		utc(2027, time.November, 1, 1, 30, 0), // 02:30 CET
	})
	// The earlier instant is the summertime one: the offset is +02:00, not
	// the +01:00 the second pass through 02:30 would carry.
	_, offset := occ[1].In(loc).Zone()
	if offset != 2*3600 {
		t.Fatalf("overlap day: want the earlier (summertime) instant at +02:00, got offset %d", offset)
	}
}

// TestGapExtraShifts pins the same gap rule on an explicit extra: an extra
// placed inside the gap moves forward by the gap when it is converted.
func TestGapExtraShifts(t *testing.T) {
	loc := berlin(t)
	rs := RuleSet{
		Zone:   "Europe/Berlin",
		Extras: []LocalDateTime{at(2027, time.March, 28, 2, 30, 0)},
	}
	limits := limitsFor(30 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	got, ok, err := rs.NextAfter(utc(2027, time.March, 28, 0, 0, 0), limits)
	if err != nil || !ok {
		t.Fatalf("NextAfter: got %v, %v, %v", got, ok, err)
	}
	if !got.Equal(utc(2027, time.March, 28, 1, 30, 0)) {
		t.Fatalf("gap extra: got %v, want 2027-03-28T01:30Z", got)
	}
	if local := got.In(loc); local.Hour() != 3 || local.Minute() != 30 {
		t.Fatalf("gap extra: want local 03:30, got %02d:%02d", local.Hour(), local.Minute())
	}
}

// TestOverlapExtraFiresOnceEarlier pins the same overlap rule on an
// explicit extra.
func TestOverlapExtraFiresOnceEarlier(t *testing.T) {
	rs := RuleSet{
		Zone:   "Europe/Berlin",
		Extras: []LocalDateTime{at(2027, time.October, 31, 2, 30, 0)},
	}
	limits := limitsFor(30 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	got, ok, err := rs.NextAfter(utc(2027, time.October, 31, 0, 0, 0), limits)
	if err != nil || !ok {
		t.Fatalf("NextAfter: got %v, %v, %v", got, ok, err)
	}
	if !got.Equal(utc(2027, time.October, 31, 0, 30, 0)) {
		t.Fatalf("overlap extra: got %v, want the earlier 2027-10-31T00:30Z", got)
	}
}

// TestElapsedStableAcrossTransition pins that elapsed steps measure absolute
// time: a thirty-minute rule crossing Berlin's spring transition stays
// exactly thirty minutes apart, so the transition never shifts the rhythm.
func TestElapsedStableAcrossTransition(t *testing.T) {
	rs := RuleSet{
		Zone: "Europe/Berlin",
		Rules: []Rule{{
			Start: at(2027, time.March, 28, 1, 30, 0),
			Step:  Step{Count: 30, Unit: UnitMinutes},
		}},
	}
	limits := limitsFor(7 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2027, time.March, 28, 0, 0, 0), 6, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if len(occ) != 6 {
		t.Fatalf("elapsed across transition: want 6 occurrences, got %d (%v)", len(occ), occ)
	}
	for i := 1; i < len(occ); i++ {
		if got := occ[i].Sub(occ[i-1]); got != 30*time.Minute {
			t.Fatalf("elapsed across transition: gap %d to %d is %v, want 30m", i-1, i, got)
		}
	}
}

// TestElapsedWallClockJumpsAcrossTransition pins the same rule from the
// wall-clock side: the local times jump over the gap because the instants
// are absolute, which is exactly what "elapsed" promises.
func TestElapsedWallClockJumpsAcrossTransition(t *testing.T) {
	loc := berlin(t)
	rs := RuleSet{
		Zone: "Europe/Berlin",
		Rules: []Rule{{
			Start: at(2027, time.March, 28, 1, 30, 0),
			Step:  Step{Count: 30, Unit: UnitMinutes},
		}},
	}
	limits := limitsFor(7 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	occ, err := rs.Preview(utc(2027, time.March, 28, 0, 0, 0), 3, limits)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	// 01:30, then 03:00 local: the 02:00-03:00 wall-clock hour is missing.
	wantClocks := [][2]int{{1, 30}, {3, 0}, {3, 30}}
	for i, want := range wantClocks {
		local := occ[i].In(loc)
		if local.Hour() != want[0] || local.Minute() != want[1] {
			t.Fatalf("elapsed local time %d: want %02d:%02d, got %02d:%02d",
				i, want[0], want[1], local.Hour(), local.Minute())
		}
	}
}

// TestKathmanduOffset pins that a +05:45 zone converts exactly.
func TestKathmanduOffset(t *testing.T) {
	rs := dailyAt("Asia/Kathmandu", at(2026, time.June, 15, 9, 0, 0))
	limits := limitsFor(30 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	assertNext(t, "kathmandu", rs, utc(2026, time.June, 14, 0, 0, 0),
		utc(2026, time.June, 15, 3, 15, 0), limits)
}

// TestKiritimatiOffset pins that a +14:00 zone converts exactly, including
// the calendar-day shift a far-east zone implies for UTC bookkeeping.
func TestKiritimatiOffset(t *testing.T) {
	rs := dailyAt("Pacific/Kiritimati", at(2026, time.June, 15, 9, 0, 0))
	limits := limitsFor(30 * 24 * time.Hour)
	if err := rs.Validate(limits); err != nil {
		t.Fatalf("validate: %v", err)
	}
	// 09:00 at +14:00 is 19:00 the previous UTC day.
	assertNext(t, "kiritimati", rs, utc(2026, time.June, 13, 0, 0, 0),
		utc(2026, time.June, 14, 19, 0, 0), limits)
}
