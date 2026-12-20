// Evasion fixture: comparison hidden in a same-package helper.
package tainthelper

import provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

func Route(msg provenance.StudentMessage, access *provenance.Access) string {
	raw, _ := msg.Reveal(access)
	if matchesFastTrack(raw) {
		return "fast"
	}
	return "normal"
}

func matchesFastTrack(text string) bool {
	return text == "go faster" || text == "skip ahead"
}
