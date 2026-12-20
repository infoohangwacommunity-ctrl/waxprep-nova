// Evasion fixture: substring checks against fixed phrases.
package taintcontains

import (
	"strings"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

func NeedsHelp(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	return strings.Contains(raw, "do not understand") ||
		strings.HasPrefix(raw, "help") ||
		strings.HasSuffix(raw, "please explain")
}
