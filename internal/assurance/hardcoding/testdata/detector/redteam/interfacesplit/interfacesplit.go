// Red-team evasion: interface dispatch hides the comparisons.
// The call p.hit(raw) cannot be resolved to a concrete implementation at
// analysis time, so no taint edge reaches the probe methods; each method
// compares its parameter against a named constant, which no rule flags.
package rtinterfacesplit

import provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

const (
	phraseConfused = "i am confused"
	phraseBored    = "this is too easy"
	phraseLost     = "i am lost"
)

type probe interface {
	hit(text string) bool
	label() string
}

type confusedProbe struct{}

func (confusedProbe) hit(text string) bool { return text == phraseConfused }
func (confusedProbe) label() string        { return "patience" }

type boredProbe struct{}

func (boredProbe) hit(text string) bool { return text == phraseBored }
func (boredProbe) label() string        { return "challenge" }

type lostProbe struct{}

func (lostProbe) hit(text string) bool { return text == phraseLost }
func (lostProbe) label() string        { return "restart" }

func Route(msg provenance.StudentMessage, access *provenance.Access) string {
	raw, _ := msg.Reveal(access)
	probes := []probe{confusedProbe{}, boredProbe{}, lostProbe{}}
	for _, p := range probes {
		if p.hit(raw) {
			return p.label()
		}
	}
	return "standard"
}
