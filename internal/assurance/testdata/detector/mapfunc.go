package sample

func table() map[string]func() int {
	return map[string]func() int{
		"hello":   func() int { return 1 },
		"goodbye": func() int { return 2 },
	}
}
