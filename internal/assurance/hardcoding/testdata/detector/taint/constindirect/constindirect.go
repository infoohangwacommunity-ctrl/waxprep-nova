// Evasion fixture: comparison against named word constants.
package taintconst

import provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

const (
	phraseConfused = "i am confused"
	phraseBored    = "i am bored"
)

func Label(msg provenance.StudentMessage, access *provenance.Access) string {
	raw, _ := msg.Reveal(access)
	if raw == phraseConfused {
		return "needs patience"
	}
	if raw == phraseBored {
		return "needs challenge"
	}
	return "unknown"
}
