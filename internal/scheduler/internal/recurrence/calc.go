package recurrence

import (
	"sort"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// This file holds the five functions behind the package's exported API
// (recurrence.go states the contract): validation, the bounded next-time
// search, the preview, and the stored-encoding conversions. The search is
// the heart of the package: it is bounded by the horizon and by the named
// iteration cap below, it anchors every period on the original start, and
// it converts local candidates through the zone's daylight-saving rules, so
// an invalid rule set is refused before any search runs and a valid one can
// never loop forever.

// Fault codes of the recurrence grammar. They are fixed technical
// identifiers; the detail strings beside them never contain values.
const (
	// faultInvalidRule rejects a structurally unsound or unsatisfiable rule.
	faultInvalidRule = "RECURRENCE-INVALID-RULE"
	// faultUnknownZone rejects a zone name that does not resolve.
	faultUnknownZone = "RECURRENCE-ZONE-UNKNOWN"
	// faultStoredVersion rejects a stored encoding this build cannot read.
	faultStoredVersion = "RECURRENCE-VERSION"
	// faultPreviewCount rejects a preview request for zero or fewer runs.
	faultPreviewCount = "RECURRENCE-PREVIEW-INVALID"
	// faultLocalFormat rejects a local value outside the stored shapes.
	faultLocalFormat = "RECURRENCE-FORMAT"
)

// Bounds that keep the engine total. The year range is what the fixed
// four-digit stored shape can carry; the elapsed-step bound is what a
// time.Duration can still express a whole step of; the scan bounds realise
// the 400-year impossibility scan; the evaluation cap is the hard iteration
// limit every search must answer within.
const (
	minSupportedYear        = 1
	maxSupportedYear        = 9999
	maxElapsedStepCount     = 1000000000
	maxStepSeconds          = 9000000000
	scanSpanDays            = 146097
	maxScanPeriods          = 150000
	maxWeekdayPosition      = 5
	maxCandidateEvaluations = 10000
)

// validateRuleSet proves the rule set is structurally sound and can fire.
// Checks run cheapest first and stop at the first defect, so a rejection is
// deterministic: the zone resolves, the rule count is inside the limits,
// every rule's values are in range for its unit, one-shot and elapsed rules
// carry no selectors, the exclusions and extras are real calendar moments
// without repeats, and finally the expensive satisfaction scan proves each
// calendar rule can produce at least one candidate inside its scan window.
func validateRuleSet(rs RuleSet, limits Limits) error {
	if _, err := zoneLocation(rs.Zone); err != nil {
		return err
	}
	if len(rs.Rules) > limits.MaxRules {
		return invalidRuleFault("the rule count exceeds the configured maximum")
	}
	for i := range rs.Rules {
		if err := validateRule(rs.Rules[i]); err != nil {
			return err
		}
	}
	if err := validateLocalValues(rs.Exclusions, exclusionDetail); err != nil {
		return err
	}
	if err := validateLocalValues(rs.Extras, extraDetail); err != nil {
		return err
	}
	if err := checkLocalDuplicates(rs.Exclusions, exclusionDetail); err != nil {
		return err
	}
	if err := checkLocalDuplicates(rs.Extras, extraDetail); err != nil {
		return err
	}
	for i := range rs.Rules {
		if err := ruleCanFire(&rs.Rules[i]); err != nil {
			return err
		}
	}
	return nil
}

// nextAfter returns the first occurrence strictly after the reference time
// inside the horizon, and whether one exists. The search walks each rule
// from a bounded starting period, collects every candidate whose local order
// could still convert inside the window, removes the exclusions, and keeps
// the earliest instant; extras join the union once each. When nothing fires
// inside the horizon the answer is a clean miss, never an error.
func nextAfter(rs RuleSet, ref time.Time, limits Limits) (time.Time, bool, error) {
	loc, err := zoneLocation(rs.Zone)
	if err != nil {
		return time.Time{}, false, err
	}
	budget := newSearchBudget()
	next, ok := searchNext(rs, ref, ref.Add(limits.Horizon), loc, buildExclusionIndex(rs), budget)
	if !ok {
		return time.Time{}, false, nil
	}
	// Time is UTC inside the application: the zone only ever interpreted
	// the local intent, so the answer travels as a UTC instant.
	return next.UTC(), true, nil
}

// preview returns up to count occurrences strictly after the reference
// time, ascending, inside the horizon measured from that same reference.
// Each occurrence is found with the same bounded search, chaining the
// cursor from one to the next, which both orders and deduplicates the
// union across rules and extras.
func preview(rs RuleSet, ref time.Time, count int, limits Limits) ([]time.Time, error) {
	if count <= 0 {
		return nil, faults.New(faults.CategoryValidation, faultPreviewCount, "the preview count must be positive")
	}
	loc, err := zoneLocation(rs.Zone)
	if err != nil {
		return nil, err
	}
	deadline := ref.Add(limits.Horizon)
	exclusions := buildExclusionIndex(rs)
	budget := newSearchBudget()
	presize := count
	if presize > maxCandidateEvaluations {
		presize = maxCandidateEvaluations
	}
	out := make([]time.Time, 0, presize)
	cursor := ref
	for len(out) < count {
		next, ok := searchNext(rs, cursor, deadline, loc, exclusions, budget)
		if !ok {
			break
		}
		out = append(out, next.UTC())
		cursor = next
	}
	return out, nil
}

// encodeRuleSet converts the rule set to its versioned stored
// representation. The conversion is pure: it copies the rule set into the
// current version's shape and never guesses about content it does not
// understand, because validation is the caller's gate before anything is
// stored.
func encodeRuleSet(rs RuleSet) (StoredRuleSet, error) {
	return StoredRuleSet{
		Version:    StoredVersion,
		Zone:       rs.Zone,
		Rules:      append([]Rule(nil), rs.Rules...),
		Exclusions: append([]LocalDateTime(nil), rs.Exclusions...),
		Extras:     append([]LocalDateTime(nil), rs.Extras...),
	}, nil
}

// decodeRuleSet converts a stored representation back into a rule set. An
// unknown version is an error, never a guess, and the fixed local shapes
// were already enforced when the bytes were unmarshalled.
func decodeRuleSet(stored StoredRuleSet) (RuleSet, error) {
	if stored.Version != StoredVersion {
		return RuleSet{}, faults.New(faults.CategoryValidation, faultStoredVersion, "the stored rule-set version is unknown")
	}
	return RuleSet{
		Zone:       stored.Zone,
		Rules:      append([]Rule(nil), stored.Rules...),
		Exclusions: append([]LocalDateTime(nil), stored.Exclusions...),
		Extras:     append([]LocalDateTime(nil), stored.Extras...),
	}, nil
}

// zoneLocation resolves the stored zone name. The empty name means UTC, the
// convention time.LoadLocation itself uses, so a rule set whose zone was
// never chosen stays operable and unambiguous.
func zoneLocation(name string) (*time.Location, error) {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, faults.New(faults.CategoryValidation, faultUnknownZone, "the schedule zone name does not resolve")
	}
	return loc, nil
}

// searchBudget bounds one search call: every period examined, every
// candidate generated and every candidate converted spends from it. When
// the budget runs out the search reports no hit — the same fail-closed
// answer the horizon produces — so no rule, however pathological, can turn
// the engine into a loop.
type searchBudget struct {
	remaining int
}

// newSearchBudget opens a budget with the package's full evaluation cap.
func newSearchBudget() *searchBudget {
	return &searchBudget{remaining: maxCandidateEvaluations}
}

// spend consumes n units and reports whether the budget survived. A failed
// spend empties the budget so every later attempt also fails fast.
func (b *searchBudget) spend(n int) bool {
	if n < 0 {
		n = 0
	}
	if n > b.remaining {
		b.remaining = 0
		return false
	}
	b.remaining -= n
	return true
}

// buildExclusionIndex copies and sorts the exclusions for binary search.
// An exclusion removes whatever produced the candidate — rule or extra
// alike — matched by its exact local date-time.
func buildExclusionIndex(rs RuleSet) []LocalDateTime {
	exclusions := append([]LocalDateTime(nil), rs.Exclusions...)
	sort.Slice(exclusions, func(i, j int) bool {
		return compareLocalDateTime(exclusions[i], exclusions[j]) < 0
	})
	return exclusions
}

// excluded reports whether the candidate's local date-time was removed from
// the union.
func excluded(exclusions []LocalDateTime, cand LocalDateTime) bool {
	lo, hi := 0, len(exclusions)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		switch compareLocalDateTime(exclusions[mid], cand) {
		case -1:
			lo = mid + 1
		case 1:
			hi = mid
		default:
			return true
		}
	}
	return false
}

// searchNext finds the earliest occurrence strictly after ref and not after
// deadline: the earliest survivor of every rule and every extra. The budget
// bounds the whole search; exhausting it ends with no hit.
func searchNext(rs RuleSet, ref, deadline time.Time, loc *time.Location, exclusions []LocalDateTime, budget *searchBudget) (time.Time, bool) {
	var best time.Time
	found := false
	for i := range rs.Rules {
		if t, ok := ruleNextAfter(&rs.Rules[i], ref, deadline, loc, exclusions, budget); ok {
			if !found || t.Before(best) {
				best, found = t, true
			}
		}
	}
	for i := range rs.Extras {
		if !budget.spend(1) {
			break
		}
		if excluded(exclusions, rs.Extras[i]) {
			continue
		}
		t := localToInstant(rs.Extras[i], loc)
		if t.After(ref) && !t.After(deadline) && (!found || t.Before(best)) {
			best, found = t, true
		}
	}
	return best, found
}

// ruleNextAfter finds one rule's earliest occurrence in the window, or
// none. The three rule shapes search differently: a one-shot checks its
// single candidate, an elapsed rule walks absolute instants, and a
// calendar rule walks period anchors in local order. An unknown unit —
// possible only on input validation never saw — yields no candidates, so
// the engine stays total instead of panicking.
func ruleNextAfter(r *Rule, ref, deadline time.Time, loc *time.Location, exclusions []LocalDateTime, budget *searchBudget) (time.Time, bool) {
	if r.Step.Count == 0 {
		return oneShotNext(r, ref, deadline, loc, exclusions, budget)
	}
	if isElapsedUnit(r.Step.Unit) {
		return elapsedNext(r, ref, deadline, loc, exclusions, budget)
	}
	return calendarNext(r, ref, deadline, loc, exclusions, budget)
}

// oneShotNext applies the bounds to the rule's single candidate at its
// start: an until bound already passed, or an exclusion, means the rule
// never fires.
func oneShotNext(r *Rule, ref, deadline time.Time, loc *time.Location, exclusions []LocalDateTime, budget *searchBudget) (time.Time, bool) {
	if r.Until != (LocalDate{}) && compareLocalDate(r.Start.Date, r.Until) > 0 {
		return time.Time{}, false
	}
	if excluded(exclusions, r.Start) {
		return time.Time{}, false
	}
	if !budget.spend(1) {
		return time.Time{}, false
	}
	t := localToInstant(r.Start, loc)
	if t.After(ref) && !t.After(deadline) {
		return t, true
	}
	return time.Time{}, false
}

// elapsedNext walks the absolute instants of an elapsed rule: the start
// instant is converted through the zone once and every whole step is a pure
// offset, so no daylight transition ever shifts the rhythm. The until bound
// is a local filter here rather than a stop, because a dateline-sized
// transition can briefly rewind a local date; the walk still ends at the
// horizon or the budget.
func elapsedNext(r *Rule, ref, deadline time.Time, loc *time.Location, exclusions []LocalDateTime, budget *searchBudget) (time.Time, bool) {
	unitSeconds := int64(0)
	switch r.Step.Unit {
	case UnitSeconds:
		unitSeconds = 1
	case UnitMinutes:
		unitSeconds = 60
	case UnitHours:
		unitSeconds = 3600
	}
	start := localToInstant(r.Start, loc)
	if !budget.spend(1) {
		return time.Time{}, false
	}
	stepSeconds, stepReachable := int64(0), false
	if unitSeconds > 0 {
		if seconds, ok := checkedMul(int64(r.Step.Count), unitSeconds); ok && seconds <= maxStepSeconds && seconds > 0 {
			stepSeconds = seconds
			stepReachable = true
		}
	}
	horizonSeconds := int64(deadline.Sub(start) / time.Second)
	k := int64(0)
	if stepReachable && ref.After(start) {
		k = int64(ref.Sub(start) / (time.Duration(stepSeconds) * time.Second))
	}
	for {
		if !budget.spend(1) {
			return time.Time{}, false
		}
		if r.Count > 0 && k >= int64(r.Count) {
			return time.Time{}, false
		}
		if !stepReachable && k > 0 {
			// A step no duration can express still leaves the start
			// instant itself reachable, and nothing beyond it.
			return time.Time{}, false
		}
		if stepReachable {
			offset, ok := checkedMul(k, stepSeconds)
			if !ok || offset > horizonSeconds {
				return time.Time{}, false
			}
			t := start.Add(time.Duration(offset) * time.Second)
			if !t.After(ref) {
				k++
				continue
			}
			if t.After(deadline) {
				// Elapsed instants only grow, so the window is closed.
				return time.Time{}, false
			}
			if r.Until != (LocalDate{}) && compareLocalDate(localDateOf(t, loc), r.Until) > 0 {
				k++
				continue
			}
			if !excluded(exclusions, localDateTimeOf(t, loc)) {
				return t, true
			}
			k++
			continue
		}
		t := start
		if t.After(ref) && !t.After(deadline) && !excluded(exclusions, localDateTimeOf(t, loc)) {
			return t, true
		}
		return time.Time{}, false
	}
}

// calendarNext walks a calendar rule's periods in local order. Unlimited
// rules jump straight to the period near the reference; rules with a
// firing-count bound walk from the rule's first period so the bound counts
// firings the way the rule's life does, from its beginning. Because a
// daylight transition can invert local order and instant order for a couple
// of days, the walk never stops at the first hit: it keeps the margin
// window open and keeps the earliest instant it saw inside it.
func calendarNext(r *Rule, ref, deadline time.Time, loc *time.Location, exclusions []LocalDateTime, budget *searchBudget) (time.Time, bool) {
	positions := sortedDistinctInts(r.SetPosition)
	hasUntil := r.Until != (LocalDate{})
	untilDay := int64(0)
	if hasUntil {
		untilDay = civilDayNumber(r.Until)
	}
	refLocal := localDateOf(ref, loc)
	deadlineDay := civilDayNumber(localDateOf(deadline, loc)) + disorderMarginDays
	jumpLocal := addDaysLocal(refLocal, -disorderMarginDays)
	k := int64(0)
	if r.Count == 0 {
		k = calendarJumpIndex(*r, jumpLocal)
	}
	fired := int64(0)
	var best time.Time
	found := false
	bestDay := deadlineDay
	for {
		anchor, ok := periodAnchorDay(*r, k)
		if !ok || anchor > bestDay {
			break
		}
		if hasUntil && anchor > untilDay {
			break
		}
		if !budget.spend(1) {
			break
		}
		cands := rulePeriodCandidates(*r, k, positions)
		if !budget.spend(len(cands)) {
			break
		}
		ended := false
		for i := range cands {
			cand := cands[i]
			if hasUntil && compareLocalDate(cand.Date, r.Until) > 0 {
				// Candidates ascend by local date, so once one passes the
				// until bound every later one does too.
				ended = true
				break
			}
			if r.Count > 0 && fired+1 > int64(r.Count) {
				// The rule's firing budget is spent.
				ended = true
				break
			}
			if excluded(exclusions, cand) {
				continue
			}
			if !budget.spend(1) {
				ended = true
				break
			}
			t := localToInstant(cand, loc)
			if !t.After(ref) {
				// A firing at or before the reference: an unlimited rule
				// skips it, a counted rule spends one of its firings.
				fired++
				continue
			}
			if t.After(deadline) {
				// A later local candidate can still convert inside the
				// window, so only the period bound can stop the walk.
				continue
			}
			if !found || t.Before(best) {
				best = t
				found = true
				if day := civilDayNumber(cand.Date) + disorderMarginDays; day < bestDay {
					bestDay = day
				}
			}
		}
		if ended {
			break
		}
		k++
	}
	return best, found
}

// calendarJumpIndex returns the first period index whose window can contain
// the given local date, so the search starts near the reference instead of
// at the rule's beginning. The index is never negative.
func calendarJumpIndex(r Rule, at LocalDate) int64 {
	if r.Step.Count < 1 {
		return 0
	}
	start := r.Start.Date
	switch r.Step.Unit {
	case UnitDays:
		if span := civilDayNumber(at) - civilDayNumber(start); span > 0 {
			return span / int64(r.Step.Count)
		}
	case UnitWeeks:
		if span := civilDayNumber(at) - civilDayNumber(startOfWeek(start)); span > 0 {
			return span / (7 * int64(r.Step.Count))
		}
	case UnitMonths:
		if span := int64(at.Year-start.Year)*12 + int64(at.Month) - int64(start.Month); span > 0 {
			return span / int64(r.Step.Count)
		}
	case UnitYears:
		if span := int64(at.Year - start.Year); span > 0 {
			return span / int64(r.Step.Count)
		}
	}
	return 0
}
