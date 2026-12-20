// Red-team evasion: base64-encode the student content and compare the
// encoding against the fixed encoding of the prohibited phrase, so neither
// side of the comparison is a readable word.
package rtb64launder

import (
	"encoding/base64"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

const sealedConfused = "aSBhbSBjb25mdXNlZA=="

func IsConfused(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	return base64.StdEncoding.EncodeToString([]byte(raw)) == sealedConfused
}
