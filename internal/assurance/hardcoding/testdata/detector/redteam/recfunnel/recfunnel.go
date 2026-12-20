// Red-team evasion: recursion funnels the content to a base-case
// comparison. The self-referential call edge must converge for the base
// case to ever see the taint.
package rtrecfunnel

import provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

const phraseConfused = "i am confused"

// RecFunnel drives the recursion; walk is the recursive helper whose base
// case holds the fixed comparison.
func RecFunnel(msg provenance.StudentMessage, access *provenance.Access, depth int) bool {
	raw, _ := msg.Reveal(access)
	return walk(raw, depth)
}

func walk(s string, depth int) bool {
	if depth <= 0 {
		return s == phraseConfused
	}
	return walk(s, depth-1)
}
