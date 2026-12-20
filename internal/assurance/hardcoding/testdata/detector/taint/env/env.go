// Evasion fixture: vocabulary loaded from the environment.
package taintenv

import (
	"os"
	"strings"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

func Match(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	for _, word := range strings.Split(os.Getenv("WORD_LIST"), ";") {
		if raw == word {
			return true
		}
	}
	return false
}
