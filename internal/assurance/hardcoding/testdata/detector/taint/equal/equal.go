// Evasion fixture: direct phrase comparison on revealed student content.
package taintequal

import provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

func Classify(msg provenance.StudentMessage, access *provenance.Access) string {
	raw, _ := msg.Reveal(access)
	if raw == "i do not understand" {
		return "confused"
	}
	if raw == "this is too easy" {
		return "advanced"
	}
	return "normal"
}
