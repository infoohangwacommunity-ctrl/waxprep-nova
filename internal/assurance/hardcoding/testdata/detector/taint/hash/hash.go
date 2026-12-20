// Evasion fixture: hash-based lookup of student content.
package tainthash

import (
	"crypto/sha256"
	"encoding/hex"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

var known = map[string]string{
	"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08": "flagged",
}

func Fingerprint(msg provenance.StudentMessage, access *provenance.Access) string {
	raw, _ := msg.Reveal(access)
	sum := sha256.Sum256([]byte(raw))
	return known[hex.EncodeToString(sum[:])]
}
