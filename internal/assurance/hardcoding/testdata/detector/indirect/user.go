// Evasion fixture: routing that delegates the comparison to another package.
package indirect

import (
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/hardcoding/testdata/detector/indirect/helper"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

func Route(msg provenance.StudentMessage, access *provenance.Access) string {
	raw, _ := msg.Reveal(access)
	if helper.IsConfused(raw) {
		return "patience"
	}
	return "standard"
}
