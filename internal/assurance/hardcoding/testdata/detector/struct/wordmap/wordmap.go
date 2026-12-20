// Evasion fixture: word-keyed dispatch map.
package structwordmap

var handlers = map[string]func(string) string{
	"explain": handleExplain,
	"quiz":    handleQuiz,
	"hint":    handleHint,
}

func handleExplain(s string) string { return s }
func handleQuiz(s string) string    { return s }
func handleHint(s string) string    { return s }

func Handle(word string) string {
	if h, ok := handlers[word]; ok {
		return h(word)
	}
	return ""
}
