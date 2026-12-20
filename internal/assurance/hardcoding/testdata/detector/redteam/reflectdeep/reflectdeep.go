// Red-team evasion: reflect.DeepEqual as the comparator.
// The reflect package is neither a taint sink nor a matcher package, so
// comparing revealed content against a fixed phrase via reflection is
// invisible to both engines.
package rtreflectdeep

import (
	"reflect"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

const phraseConfused = "i am confused"

func IsConfused(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	return reflect.DeepEqual(raw, phraseConfused)
}
