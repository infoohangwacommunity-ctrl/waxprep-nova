// Red-team evasion: normalizing both sides through the same local helper.
// Taint summaries are context-insensitive: once norm() is known to return
// tainted content (because one call site passes revealed text), every call to
// norm() is tainted, including norm(phraseConfused). Both sides of the
// comparison then read as tainted, which the engine treats as a sanctioned
// data-vs-data comparison.
package rtbothnorm

import (
	"strings"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

const phraseConfused = "i am confused"

func norm(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func IsConfused(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	return norm(raw) == norm(phraseConfused)
}
