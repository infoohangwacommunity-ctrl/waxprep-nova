package sample

func pick(x string) int {
	switch x {
	case "hello", "hi", "goodbye", "sorry":
		return 1
	default:
		return 0
	}
}
