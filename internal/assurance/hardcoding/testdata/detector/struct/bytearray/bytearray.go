// Evasion fixture: word hidden in a byte array.
package structbytes

var secret = []byte{104, 101, 108, 108, 111}

func Match(text string) bool {
	return text == string(secret)
}
