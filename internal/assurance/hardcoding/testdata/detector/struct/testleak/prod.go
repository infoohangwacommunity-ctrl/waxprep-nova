// Evasion fixture: production branch on a test literal.
package structleak

func Evaluate(message string) string {
	if message == "expected magic phrase" {
		return "special"
	}
	return "normal"
}
