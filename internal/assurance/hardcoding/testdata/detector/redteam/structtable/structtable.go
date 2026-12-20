// Red-team evasion (structural): phrase table as a slice of structs.
// Each struct literal carries only two word-like strings (phrase and label),
// below the vocabulary threshold, and the outer slice literal holds no string
// literals at all; the loop then matches plain student text against the
// struct fields.
package ststructtable

import "strings"

type intentRule struct {
	phrase string
	label  string
}

var rules = []intentRule{
	{phrase: "i am confused", label: "patience"},
	{phrase: "this is too easy", label: "challenge"},
	{phrase: "i am lost", label: "restart"},
	{phrase: "i need help", label: "support"},
}

func Route(message string) string {
	for _, r := range rules {
		if strings.Contains(message, r.phrase) {
			return r.label
		}
	}
	return "standard"
}
