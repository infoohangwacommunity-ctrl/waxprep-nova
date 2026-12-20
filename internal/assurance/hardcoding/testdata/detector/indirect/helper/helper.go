// Evasion fixture: helper package holding the fixed comparison.
package helper

// IsConfused reports whether the text matches a fixed phrase.
func IsConfused(text string) bool {
	return text == "i am confused"
}
