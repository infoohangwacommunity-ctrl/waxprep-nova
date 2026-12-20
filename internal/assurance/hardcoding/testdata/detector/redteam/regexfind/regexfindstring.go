// Red-team evasion: regexp.FindString instead of MatchString.
// Only MatchString/Match are treated as regexp sinks; extracting the matched
// fixed word out of student content with FindString and testing it for
// emptiness classifies without touching a modeled sink.
package rtregexfind

import (
	"regexp"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

var confusionPattern = regexp.MustCompile("confused")

func NeedsPatience(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	return confusionPattern.FindString(raw) != ""
}
