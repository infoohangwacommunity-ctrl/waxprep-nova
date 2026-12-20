// Red-team evasion: goroutine and channel indirection.
// The taint engine models assignments and range statements but not send
// statements, so content pushed into a channel inside a goroutine loses its
// taint; receiving from the channel compares clean against a constant.
package rtchanduct

import provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

const phraseConfused = "i am confused"

func IsConfused(msg provenance.StudentMessage, access *provenance.Access) bool {
	ch := make(chan string, 1)
	go func() {
		raw, _ := msg.Reveal(access)
		ch <- raw
	}()
	return <-ch == phraseConfused
}
