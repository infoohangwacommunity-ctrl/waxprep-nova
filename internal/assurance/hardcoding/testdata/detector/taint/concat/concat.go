// Evasion fixture: comparison against a concatenated phrase.
package taintconcat

import provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

func Check(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	return raw == "i am "+"confused"
}
