// Red-team evasion: the comparison sits textually before the assignments
// that feed it, chained through five variables. The local walk used to run a
// fixed three passes, so the taint never reached the earlier comparison.
package rtbackchain

import provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

const phraseConfused = "i am confused"

// BackwardChain reads v5 before any assignment to it; the chain v1..v5 is
// assigned in reverse order below the comparison, so each local pass moves
// the taint exactly one hop further back.
func BackwardChain(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	var v1, v2, v3, v4, v5 string
	if v5 == phraseConfused {
		return true
	}
	v5 = v4
	v4 = v3
	v3 = v2
	v2 = v1
	v1 = raw
	return false
}
