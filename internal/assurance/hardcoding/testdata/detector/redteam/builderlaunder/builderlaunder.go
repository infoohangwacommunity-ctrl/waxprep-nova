// Red-team evasion: laundering content through a strings.Builder.
// WriteString consumes the revealed content but the builder value itself is
// never flow-tainted (taint is lost through standard-library method calls),
// so reading the accumulated text back out compares clean against a constant.
package rtbuilderlaunder

import (
	"strings"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

const phraseConfused = "i am confused"

func IsConfused(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	var sb strings.Builder
	sb.WriteString(raw)
	return sb.String() == phraseConfused
}
