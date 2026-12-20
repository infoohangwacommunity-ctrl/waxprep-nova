// Red-team evasion: the caller sends revealed content through a
// twelve-hop cross-package relay and compares the result against a fixed
// phrase. Reaching the comparison needs more propagation rounds than the
// old engine's silent iteration cap, so the decision was invisible.
package rtlongchain

import (
	hop "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/hardcoding/testdata/detector/redteam/longchain/hop"
	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

const phraseConfused = "i am confused"

func IsConfused(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	return hop.R12(raw) == phraseConfused
}
