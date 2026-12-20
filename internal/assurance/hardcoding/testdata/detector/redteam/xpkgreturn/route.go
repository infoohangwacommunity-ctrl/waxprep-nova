// Red-team evasion: cross-package helper that RETURNS content.
// Taint flows into the helper's parameter (the corpus covers that), but the
// helper's tainted return value is dropped at the call site: callResultTainted
// only consults return summaries for local identifier calls, method
// selections and four standard-library packages. A package-qualified call
// into another module package returns untainted, so the comparison at the
// caller is invisible.
package rtxpkgreturn

import (
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/hardcoding/testdata/detector/redteam/xpkgreturn/normalize"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

const phraseConfused = "i am confused"

func IsConfused(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	return normalize.Text(raw) == phraseConfused
}
