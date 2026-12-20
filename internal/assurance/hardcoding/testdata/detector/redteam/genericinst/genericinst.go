// Red-team evasion: generic helper with an explicit type instantiation.
// calleeFunc does not resolve call targets written as same[string](...), so
// no taint edge enters the generic function; its parameter comparison is
// therefore never analysed with tainted inputs.
package rtgenericinst

import provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

const phraseConfused = "i am confused"

func same[T ~string](a, b T) bool {
	return a == b
}

func IsConfused(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	return same[string](raw, phraseConfused)
}
