package sample

type item struct{}

func (i item) Equal(other item) bool {
	return true
}
