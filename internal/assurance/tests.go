// Package assurance implements the engineering-assurance responsibility: it audits test-run evidence and flags structural hardcoding candidates. It does not decide student meaning or certify that code is free of hardcoding.
package assurance

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const (
	actionStart = "start"
	actionPass = "pass"
	actionRun = "run"
	actionSkip = "skip"
	actionFail = "fail"
	actionOutput = "output"
)

type testEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

// AuditTestStream rejects incomplete, skipped, empty, or failing go test JSON evidence.
func AuditTestStream(r io.Reader) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 4*1024*1024)
	started := map[string]bool{}
	completed := map[string]bool{}
	pending := map[string]bool{}
	var output bytes.Buffer
	seen, ran := 0, 0
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 { continue }
		var event testEvent
		if err := json.Unmarshal(line, &event); err != nil { return fmt.Errorf("invalid or truncated go test JSON event %d: %w", seen+1, err) }
		seen++
		if event.Package != "" && event.Test == "" && event.Action == actionStart { started[event.Package] = true }
		if event.Package != "" && event.Test == "" && event.Action == actionPass { completed[event.Package] = true }
		if event.Test != "" {
			key := event.Package + "\x00" + event.Test
			switch event.Action {
			case actionRun: pending[key] = true; ran++
			case actionPass: delete(pending, key)
			case actionSkip: return fmt.Errorf("test skipped without an approved exception: %s", event.Test)
			}
		}
		if event.Action == actionSkip && event.Test == "" { return fmt.Errorf("package skipped or has no tests: %s", event.Package) }
		if event.Action == actionFail { return fmt.Errorf("test evidence reports failure in %s %s", event.Package, event.Test) }
		if event.Action == actionOutput { output.WriteString(event.Output) }
	}
	if err := scanner.Err(); err != nil { return fmt.Errorf("read go test evidence: %w", err) }
	if seen == 0 { return errors.New("go test produced no JSON evidence") }
	if output.Len() > 0 && ran == 0 { return errors.New("go test produced output but no executable test events") }
	if len(started) == 0 { return errors.New("go test evidence contains no started package") }
	for pkg := range started { if !completed[pkg] { return fmt.Errorf("package has no terminal pass event: %s", pkg) } }
	if len(pending) > 0 { return errors.New("go test evidence has tests without a terminal pass event") }
	if ran == 0 { return errors.New("go test evidence contains no executed tests") }
	return nil
}
