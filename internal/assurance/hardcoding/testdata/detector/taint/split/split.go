// Evasion fixture: token comparison after splitting student content.
package taintsplit

import (
	"strings"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

func FirstIntent(msg provenance.StudentMessage, access *provenance.Access) string {
	raw, _ := msg.Reveal(access)
	words := strings.Split(raw, " ")
	if len(words) > 0 && words[0] == "explain" {
		return "explanation"
	}
	return "other"
}
