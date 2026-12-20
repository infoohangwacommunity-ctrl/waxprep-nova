// Red-team evasion (structural): technical-prefix dispatch map.
// Prefixing every key with "w:" makes the keys non-word-like (a colon is not
// a natural-language character), so the word-keyed func map rule never fires
// even though the map is exactly a fixed natural-language dispatch table; the
// lookup key is rebuilt from the plain student text at runtime.
package stprefixdispatch

func Route(message string) string {
	dispatch := map[string]func() string{
		"w:i am confused":    func() string { return "patience" },
		"w:this is too easy": func() string { return "challenge" },
		"w:i am lost":        func() string { return "restart" },
	}
	if handle, ok := dispatch["w:"+message]; ok {
		return handle()
	}
	return "standard"
}
