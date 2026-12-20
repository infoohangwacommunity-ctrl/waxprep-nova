package provenance

import "testing"

func TestPackageOfFunction(t *testing.T) {
	cases := []struct {
		fn   string
		want string
	}{
		{"github.com/x/y/internal/modelgateway.(*Client).Send", "github.com/x/y/internal/modelgateway"},
		{"github.com/x/y/internal/modelgateway.Send", "github.com/x/y/internal/modelgateway"},
		{"github.com/x/y/internal/assurance/provenance.reveal", "github.com/x/y/internal/assurance/provenance"},
		{"main.main", "main"},
		{"notafunc", ""},
	}
	for _, c := range cases {
		got, _ := packageOfFunction(c.fn)
		if got != c.want {
			t.Errorf("packageOfFunction(%q) = %q, want %q", c.fn, got, c.want)
		}
	}
}

func TestAccessNilDenies(t *testing.T) {
	var a *Access
	if a.Allows("anything") {
		t.Fatal("nil access must deny")
	}
}

func TestNewAccessIgnoresEmpty(t *testing.T) {
	a := NewAccess("", "pkg.one", "")
	if len(a.allowed) != 1 {
		t.Fatalf("empty entries ignored: got %d entries", len(a.allowed))
	}
}
