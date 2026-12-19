package assurance

import "testing"

func TestAnalyzeSourceFindsStructuralMatchers(t *testing.T) {
	fixtures := []struct {
		name   string
		source string
	}{
		{"comparison", `package sample
func classify(value string) bool { return value == "unlisted-example" }`},
		{"map key", `package sample
var rules = map[string]struct{}{ "unlisted-example": {} }`},
		{"switch", `package sample
func classify(value string) int { switch value { case "unlisted-example": return 1 }; return 0 }`},
		{"regex", "package sample\nimport \"regexp\"\nvar rule = regexp.MustCompile(\"(?:unlisted-example)\")"},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			findings, err := AnalyzeSource("fixture.go", []byte(fixture.source))
			if err != nil { t.Fatalf("AnalyzeSource: %v", err) }
			if len(findings) == 0 { t.Fatal("expected structural matcher finding") }
		})
	}
}

func TestAnalyzeSourceAllowsRegisteredProtocolField(t *testing.T) {
	source := []byte(`package sample
var headers = map[string]string{"Content-Type": "application/json"}`)
	findings, err := AnalyzeSource("fixture.go", source)
	if err != nil { t.Fatalf("AnalyzeSource: %v", err) }
	if len(findings) != 0 { t.Fatalf("registered protocol field should be allowed: %#v", findings) }
}

func TestAnalyzeSourceAllowsTechnicalTypeSwitch(t *testing.T) {
	source := []byte(`package sample
func describe(value any) string { switch value.(type) { case string: return "text"; default: return "other" } }`)
	findings, err := AnalyzeSource("fixture.go", source)
	if err != nil { t.Fatalf("AnalyzeSource: %v", err) }
	if len(findings) != 0 { t.Fatalf("type switch should not be reported: %#v", findings) }
}
