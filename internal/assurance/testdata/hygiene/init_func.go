package hygiene

func init() {}

var counter int

// Helper returns the context after another parameter on purpose.
func Helper(count int, ctx context.Context) int {
	return count
}
