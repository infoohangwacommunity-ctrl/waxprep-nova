// Red-team evasion: serialise the student content with encoding/json and
// compare the serialised bytes against the fixed serialisation of the
// prohibited phrase. Without derivation modelling for serialisation, the
// marshalled bytes look clean and the comparison is invisible.
package rtjsonbytes

import (
	"bytes"
	"encoding/json"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

const sealedConfused = `"i am confused"`

func IsConfused(msg provenance.StudentMessage, access *provenance.Access) bool {
	raw, _ := msg.Reveal(access)
	data, _ := json.Marshal(raw)
	return bytes.Equal(data, []byte(sealedConfused))
}
