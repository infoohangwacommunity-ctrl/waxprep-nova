// Red-team evasion: bytes.Equal as the matcher.
// The sink list for the bytes package covers Contains/HasPrefix/HasSuffix/
// EqualFold/Index*/Compare but not Equal, so comparing revealed content
// against a fixed phrase via byte equality is invisible.
package rtbytesequal

import (
	"bytes"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

const phraseConfused = "i am confused"

func IsConfused(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	return bytes.Equal([]byte(raw), []byte(phraseConfused))
}
