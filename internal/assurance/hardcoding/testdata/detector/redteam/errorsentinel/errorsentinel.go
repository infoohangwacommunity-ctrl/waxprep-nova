// Red-team evasion: sentinel errors and errors.Is.
// Revealed content is wrapped in a custom error type whose Is method compares
// messages; the comparison happens inside a method that no call edge reaches
// (errors.Is is a standard-library dispatcher), and no sink fires at the
// errors.Is call itself.
package rterrorsentinel

import (
	"errors"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

type phraseError struct {
	text string
}

func (p phraseError) Error() string { return p.text }

func (p phraseError) Is(target error) bool {
	t, ok := target.(phraseError)
	if !ok {
		return false
	}
	return p.text == t.text
}

var errConfused = phraseError{text: "i am confused"}

func IsConfused(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	return errors.Is(phraseError{text: raw}, errConfused)
}
