package leak

import "testing"

const expected = "secretphrase"

func TestLeak(t *testing.T) {
	if !checkAnswer(expected) {
		t.Fatal("nope")
	}
}
