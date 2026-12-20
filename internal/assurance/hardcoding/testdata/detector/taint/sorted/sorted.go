// Evasion fixture: binary search over a sorted vocabulary.
package taintsorted

import (
	"sort"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

var phrases = []string{
	"advance", "behind", "confused", "faster",
	"grade", "help", "lost", "stuck",
}

func Contains(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	i := sort.SearchStrings(phrases, raw)
	return i < len(phrases) && phrases[i] == raw
}
