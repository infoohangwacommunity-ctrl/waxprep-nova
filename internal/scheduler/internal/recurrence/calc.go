package recurrence

import (
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Temporary implementation stubs. The Stage 05 recurrence engine replaces
// this file wholesale; until then the functions exist so the package compiles
// and every caller fails closed with an explicit fault instead of a panic.

// errNotImplemented is the temporary fault returned by the stubs.
var errNotImplemented = faults.New(faults.CategoryInternal, "RECURRENCE-NOT-IMPLEMENTED", "the recurrence engine implementation lands with Stage 05")

// validateRuleSet is the temporary validation stub.
func validateRuleSet(rs RuleSet, limits Limits) error { return errNotImplemented }

// nextAfter is the temporary search stub.
func nextAfter(rs RuleSet, ref time.Time, limits Limits) (time.Time, bool, error) {
	return time.Time{}, false, errNotImplemented
}

// preview is the temporary preview stub.
func preview(rs RuleSet, ref time.Time, count int, limits Limits) ([]time.Time, error) {
	return nil, errNotImplemented
}

// encodeRuleSet is the temporary encoding stub.
func encodeRuleSet(rs RuleSet) (StoredRuleSet, error) {
	return StoredRuleSet{}, errNotImplemented
}

// decodeRuleSet is the temporary decoding stub.
func decodeRuleSet(stored StoredRuleSet) (RuleSet, error) {
	return RuleSet{}, errNotImplemented
}
