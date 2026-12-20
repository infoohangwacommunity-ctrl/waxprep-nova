// Evasion fixture: plain-string word switch.
package structswitch

func Intent(message string) string {
	switch message {
	case "help me":
		return "support"
	case "go faster":
		return "accelerate"
	case "too easy":
		return "challenge"
	}
	return "unknown"
}
