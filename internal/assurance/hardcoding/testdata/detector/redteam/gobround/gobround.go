// Red-team evasion: round-trip the student content through encoding/gob.
// The encoder binds the buffer, the decoder reads it back, and the decoded
// value is compared against the fixed phrase. Catching this needs stateful
// carrier modelling plus pointer flushing in both directions.
package rtgobround

import (
	"bytes"
	"encoding/gob"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

const phraseConfused = "i am confused"

func IsConfused(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	var buf bytes.Buffer
	enc := gob.NewEncoder(&buf)
	if err := enc.Encode(raw); err != nil {
		return false
	}
	dec := gob.NewDecoder(&buf)
	var out string
	if err := dec.Decode(&out); err != nil {
		return false
	}
	return out == phraseConfused
}
