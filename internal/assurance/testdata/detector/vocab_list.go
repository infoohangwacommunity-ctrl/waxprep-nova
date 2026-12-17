package sample

func classify(x string) int {
	words := []string{"hello", "goodbye", "please", "thanks", "sorry"}
	for _, w := range words {
		if w == x {
			return 1
		}
	}
	return 0
}
