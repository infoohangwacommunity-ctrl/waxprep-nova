package assurance

import (
	"strings"
	"testing"
)

func TestAuditTestStreamAcceptsExecutedPassingTest(t *testing.T) {
	stream := `{"Action":"start","Package":"example/p"}
{"Action":"run","Package":"example/p","Test":"TestWorks"}
{"Action":"pass","Package":"example/p","Test":"TestWorks","Elapsed":0.01}
{"Action":"pass","Package":"example/p","Elapsed":0.02}
`
	if err := AuditTestStream(strings.NewReader(stream)); err != nil {
		t.Fatalf("expected valid evidence, got %v", err)
	}
}

func TestAnalyzeSourceFindsLiteralMatcherWithoutWordList(t *testing.T) {
	source := []byte("package sample\nfunc decide(input string) bool { return input == \"some-arbitrary-word\" }")
	findings, err := AnalyzeSource("sample.go", source)
	if err != nil {
		t.Fatalf("AnalyzeSource: %v", err)
	}
	if len(findings) != 1 || findings[0].Rule != "HCD001" {
		t.Fatalf("expected one structural finding, got %#v", findings)
	}
}

func TestAnalyzeSourceAllowsOutputOnlyString(t *testing.T) {
	source := []byte("package sample\nfunc message() string { return \"a harmless output string\" }")
	findings, err := AnalyzeSource("sample.go", source)
	if err != nil {
		t.Fatalf("AnalyzeSource: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("output-only literal flagged: %#v", findings)
	}
}

func TestAuditTestStreamRejectsBrokenEvidence(t *testing.T) {
	cases := []struct {
		name   string
		stream string
	}{
		{"empty", ""},
		{"truncated", `{"Action":"start","Package":"example/p"}` + "\n" + `{broken`},
		{"no executed test", `{"Action":"start","Package":"example/p"}` + "\n" + `{"Action":"pass","Package":"example/p","Elapsed":0}`},
		{"package with no tests", `{"Action":"start","Package":"example/p"}` + "\n" + `{"Action":"skip","Package":"example/p","Elapsed":0}`},
		{"no tests to run", `{"Action":"output","Package":"example/p","Output":"testing: warning: no tests to run"}` + "\n" + `{"Action":"start","Package":"example/p"}` + "\n" + `{"Action":"pass","Package":"example/p","Elapsed":0}`},
		{"skipped", `{"Action":"start","Package":"example/p"}` + "\n" + `{"Action":"run","Package":"example/p","Test":"TestSkip"}` + "\n" + `{"Action":"skip","Package":"example/p","Test":"TestSkip"}`},
		{"failure", `{"Action":"start","Package":"example/p"}` + "\n" + `{"Action":"run","Package":"example/p","Test":"TestFail"}` + "\n" + `{"Action":"fail","Package":"example/p","Test":"TestFail"}`},
		{"unterminated test", `{"Action":"start","Package":"example/p"}` + "\n" + `{"Action":"run","Package":"example/p","Test":"TestLost"}`},
		{"missing package terminal", `{"Action":"start","Package":"example/p"}` + "\n" + `{"Action":"run","Package":"example/p","Test":"TestOK"}` + "\n" + `{"Action":"pass","Package":"example/p","Test":"TestOK"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := AuditTestStream(strings.NewReader(tc.stream)); err == nil {
				t.Fatal("expected invalid evidence to fail")
			}
		})
	}
}
