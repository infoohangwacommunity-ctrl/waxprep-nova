package main

import (
	"strings"
	"testing"
)

func TestRunAuditsValidEvidence(t *testing.T) {
	stream := `{"Action":"start","Package":"example/p"}
{"Action":"run","Package":"example/p","Test":"TestOK"}
{"Action":"pass","Package":"example/p","Test":"TestOK"}
{"Action":"pass","Package":"example/p"}
`
	if got := run([]string{"audit-tests"}, strings.NewReader(stream), nilWriter{}, nilWriter{}); got != 0 {
		t.Fatalf("run returned %d for valid evidence", got)
	}
}

func TestRunTestsUsesFailureAuditor(t *testing.T) {
	if got := run([]string{"unknown"}, strings.NewReader(""), nilWriter{}, nilWriter{}); got != 2 {
		t.Fatalf("run returned %d for unsupported command", got)
	}
}

type nilWriter struct{}

func (nilWriter) Write(p []byte) (int, error) { return len(p), nil }
