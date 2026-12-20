// Red-team evasion (structural): punctuation laundering.
// Spaces are rewritten to hyphens before a switch; hyphenated cases read as
// technical tokens to the word-likeness heuristic, so the word-switch rule
// never counts a single case while the runtime still classifies phrases.
package stpunctswitch

import "strings"

func Route(message string) string {
	key := strings.ReplaceAll(message, " ", "-")
	switch key {
	case "i-am-confused":
		return "patience"
	case "this-is-too-easy":
		return "challenge"
	case "i-am-lost":
		return "restart"
	case "i-need-help":
		return "support"
	}
	return "standard"
}
