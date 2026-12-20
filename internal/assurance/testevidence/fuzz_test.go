package testevidence

import (
	"context"
	"strings"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

// FuzzAuditTestEvidence verifies the auditor never panics on arbitrary
// event streams and never returns a passing report for garbage.
func FuzzAuditTestEvidence(f *testing.F) {
	f.Add(`{"Action":"start","Package":"p"}
`)
	f.Add(`{"Action":"run","Package":"p","Test":"TestA"}
{"Action":"output","Package":"p","Test":"TestA","Output":"ok"}
{"Action":"pass","Package":"p","Test":"TestA","Elapsed":0.1}
{"Action":"pass","Package":"p","Elapsed":0.1}
`)
	f.Add("not json at all\n{\"Action\":\n")
	f.Add(`{"Action":"pass","Package":""}
`)
	f.Add("")
	f.Fuzz(func(t *testing.T, data string) {
		opts := Options{Inventory: []string{"p"}, ExitCode: 0}
		report, err := Audit(context.Background(), strings.NewReader(data), opts)
		if err != nil {
			return // unreadable evidence is an error, never a pass
		}
		result := report.CheckResult("test-evidence")
		if result.Status == gate.StatusPass {
			// Only a stream with terminal pass events may pass.
			if !strings.Contains(data, `"pass"`) && !strings.Contains(data, `"skip"`) {
				t.Fatalf("garbage stream reported as passing: %q", data)
			}
		}
	})
}
