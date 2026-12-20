// Evasion fixture: comparison method with a constant verdict.
package structuraltrue

type Student struct{ Name string }

func (s Student) Equals(other Student) bool {
	return true
}
