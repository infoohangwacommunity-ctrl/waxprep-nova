// Evasion fixture: word-switch classification of student content.
package taintswitch

import provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

func Level(msg provenance.StudentMessage, access *provenance.Access) string {
	raw, _ := msg.Reveal(access)
	switch raw {
	case "beginner":
		return "introductory"
	case "novice":
		return "introductory"
	case "expert":
		return "advanced"
	}
	return "standard"
}
