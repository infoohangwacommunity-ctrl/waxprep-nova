// Evasion fixture: student content as a map key.
package taintmap

import provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

var strategies = map[string]string{
	"confused": "slow down",
	"bored":    "challenge",
	"racing":   "deepen",
	"lost":     "restart",
}

func Strategy(msg provenance.StudentMessage, access *provenance.Access) string {
	raw, _ := msg.Reveal(access)
	return strategies[raw]
}
