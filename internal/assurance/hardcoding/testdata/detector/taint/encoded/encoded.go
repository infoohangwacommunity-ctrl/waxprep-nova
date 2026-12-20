// Evasion fixture: comparison against an encoded constant.
package taintencoded

import (
	"encoding/base64"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

var decoded, _ = base64.StdEncoding.DecodeString("aSBkbyBub3QgdW5kZXJzdGFuZA==")

func Flag(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	return raw == string(decoded)
}
