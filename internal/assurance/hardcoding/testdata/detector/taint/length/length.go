// Evasion fixture: byte-count gate on student content.
package taintlength

import provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

func IsSerious(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	return len(raw) > 200
}
