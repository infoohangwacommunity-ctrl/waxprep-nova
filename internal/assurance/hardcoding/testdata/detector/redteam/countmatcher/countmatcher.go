// Red-team evasion: strings.Count as the matcher.
// strings.Count is excluded from taint propagation (treated as a matcher that
// returns no content) but it is missing from the sink list in checkCallSink,
// so counting fixed phrases inside student content is invisible.
package rtcountmatcher

import (
	"strings"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

func NeedsPatience(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	return strings.Count(raw, "i am confused") > 0
}
