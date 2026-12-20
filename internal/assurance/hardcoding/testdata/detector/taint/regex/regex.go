// Evasion fixture: regular-expression classification.
package taintregex

import (
	"regexp"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

var confusion = regexp.MustCompile("confused|puzzled|stuck")

func IsConfused(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	return confusion.MatchString(raw)
}
