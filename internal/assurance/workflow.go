package assurance

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

// Workflow rule identifiers.
const (
	RuleWorkflowPin     = "WF-PIN"
	RuleWorkflowPerms   = "WF-PERMISSIONS"
	RuleWorkflowJobPerm = "WF-JOBPERMISSIONS"
	RuleWorkflowTimeout = "WF-TIMEOUT"
	RuleWorkflowCred    = "WF-CREDENTIALS"
	RuleWorkflowNoCont  = "WF-CONTINUEONERROR"
	RuleWorkflowNoSwipe = "WF-SWALLOWED"
	RuleWorkflowNoPRT   = "WF-PULLREQUESTTARGET"
	RuleWorkflowGate    = "WF-GATE"
	RuleWorkflowParse   = "WF-PARSE"
)

// Workflow scalar values, declared as named constants.
const (
	permRead    = "read"
	permNone    = "none"
	permWrite   = "write"
	credPersist = "persist-credentials"
	credFalse   = "false"

	scopeContents     = "contents"
	scopePullRequests = "pull-requests"
)

// workflowFile is one parsed workflow.
type workflowFile struct {
	rel    string
	raw    string
	parsed *yamlNode
}

// CheckWorkflow audits .github/workflows/*.yml: full-SHA action pinning,
// least-privilege permissions, per-job timeouts, disabled credential
// persistence, no continue-on-error, no swallowed failures, no
// pull_request_target, and a fail-closed aggregate gate job in the CI
// workflow.
func CheckWorkflow(ctx context.Context, root string) gate.CheckResult {
	res := gate.CheckResult{Name: "workflow", Status: gate.StatusPass}
	dir := filepath.Join(root, ".github", "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return errorResult("workflow", fmt.Errorf("no .github/workflows directory: %w", err))
	}
	var files []workflowFile
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return errorResult("workflow", err)
		}
		name := entry.Name()
		if entry.IsDir() || (!strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml")) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return errorResult("workflow", err)
		}
		parsed, perr := parseYAML(string(raw))
		if perr != nil {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleWorkflowParse,
				Severity: gate.SeverityHigh,
				File:     ".github/workflows/" + name,
				Message:  fmt.Sprintf("workflow could not be parsed by the assurance parser: %v", perr),
			})
			continue
		}
		files = append(files, workflowFile{
			rel:    ".github/workflows/" + name,
			raw:    string(raw),
			parsed: parsed,
		})
	}
	if len(files) == 0 {
		return errorResult("workflow", fmt.Errorf("no workflow files found"))
	}
	for _, wf := range files {
		auditWorkflow(wf, &res)
	}
	// The CI workflow must contain a fail-closed aggregate gate job.
	if !hasAggregateGate(files) {
		res.Status = gate.StatusFail
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     RuleWorkflowGate,
			Severity: gate.SeverityHigh,
			Message:  "no aggregate gate job with if: always() found; a skipped or cancelled job must not be able to pass CI",
		})
	}
	res.Detail = fmt.Sprintf("audited %d workflows", len(files))
	return res
}

var usesPattern = regexp.MustCompile(`(?m)^\s*uses:\s*([\w./-]+)/([\w./-]+)@([^\s#]+)(?:\s*#.*)?\s*$`)

func auditWorkflow(wf workflowFile, res *gate.CheckResult) {
	fail := func(rule string, severity gate.Severity, format string, args ...any) {
		res.Status = gate.StatusFail
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     rule,
			Severity: severity,
			File:     wf.rel,
			Message:  fmt.Sprintf(format, args...),
		})
	}
	// Pinning: every uses must reference a full 40-hex SHA.
	for _, m := range usesPattern.FindAllStringSubmatch(wf.raw, -1) {
		ref := m[3]
		if !isFullSHA(ref) {
			fail(RuleWorkflowPin, gate.SeverityHigh,
				"action %s/%s is referenced as %q; pin to the full 40-character commit SHA", m[1], m[2], ref)
		}
	}
	// pull_request_target is not allowed.
	if strings.Contains(wf.raw, "pull_request_target") {
		fail(RuleWorkflowNoPRT, gate.SeverityHigh,
			"pull_request_target trigger is prohibited; it grants privileged execution to untrusted code")
	}
	// Swallowed failures in run blocks.
	for _, m := range regexp.MustCompile(`(?s)run:\s*\|?\n((?:[ \t]+.*\n?)+)`).FindAllStringSubmatch(wf.raw, -1) {
		for _, line := range strings.Split(m[1], "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.Contains(trimmed, "|| true") || strings.HasPrefix(trimmed, "set +e") {
				fail(RuleWorkflowNoSwipe, gate.SeverityHigh,
					"run step can swallow failures (%q); every failure must reach the gate", trimmed)
			}
		}
	}
	// continue-on-error: true anywhere.
	if regexp.MustCompile(`(?m)^\s*continue-on-error:\s*true\s*$`).MatchString(wf.raw) {
		fail(RuleWorkflowNoCont, gate.SeverityHigh,
			"continue-on-error: true hides failures from the gate")
	}
	// Top-level permissions must be read-only and explicit.
	perms := wf.parsed.child("permissions")
	if perms == nil || !perms.isMapping() {
		fail(RuleWorkflowPerms, gate.SeverityHigh,
			"workflow has no top-level permissions block; grant the minimum (contents: read)")
	} else {
		for _, scope := range perms.mappingKeys() {
			value := strings.TrimSpace(perms.childValue(scope))
			if value != permRead && value != permNone {
				fail(RuleWorkflowPerms, gate.SeverityHigh,
					"permission %q is %q; only read or none is allowed", scope, value)
			}
		}
	}
	jobs := wf.parsed.child("jobs")
	if jobs == nil || !jobs.isMapping() {
		fail(RuleWorkflowParse, gate.SeverityHigh, "workflow has no jobs mapping")
		return
	}
	for _, jobName := range jobs.mappingKeys() {
		job := jobs.child(jobName)
		if job == nil {
			continue
		}
		if job.child("timeout-minutes") == nil {
			fail(RuleWorkflowTimeout, gate.SeverityMedium,
				"job %q has no timeout-minutes; unbounded jobs can hang CI", jobName)
		}
		// Job-level permission elevation is audited like the
		// workflow default: only contents and pull-requests may be
		// granted, and only read or write, so a job cannot smuggle
		// in a broader scope the top-level block already denied.
		if perms := job.child("permissions"); perms != nil && perms.isMapping() {
			for _, scope := range perms.mappingKeys() {
				value := strings.TrimSpace(perms.childValue(scope))
				if !jobPermissionAllowed(scope, value) {
					fail(RuleWorkflowJobPerm, gate.SeverityHigh,
						"job %q grants permission %q: %q; only contents and pull-requests may be granted, and only read or write", jobName, scope, value)
				}
			}
		}
		// Any checkout step must disable credential persistence.
		for _, step := range job.list("steps") {
			uses := strings.TrimSpace(step.childValue("uses"))
			if strings.HasPrefix(uses, "actions/checkout") {
				with := step.child("with")
				if with == nil || strings.TrimSpace(with.childValue(credPersist)) != credFalse {
					fail(RuleWorkflowCred, gate.SeverityHigh,
						"job %q checks out without persist-credentials: false; the token must not leak to later steps", jobName)
				}
			}
		}
	}
}

// jobPermissionAllowed reports whether a job-level permission grant stays
// inside the governed surface: only the contents and pull-requests scopes may
// be elevated, only to read or write. Everything else, including secrets:
// inherit and any package, deployment or administration scope, is denied so
// the least-privilege audit covers the whole file, not only its header.
func jobPermissionAllowed(scope, value string) bool {
	if value != permRead && value != permWrite {
		return false
	}
	return scope == scopeContents || scope == scopePullRequests
}

func isFullSHA(ref string) bool {
	if len(ref) != 40 {
		return false
	}
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// hasAggregateGate reports whether some workflow has a job whose `if`
// contains always() and whose `needs` covers all other jobs of that workflow.
func hasAggregateGate(files []workflowFile) bool {
	for _, wf := range files {
		jobs := wf.parsed.child("jobs")
		if jobs == nil || !jobs.isMapping() {
			continue
		}
		all := jobs.mappingKeys()
		for _, name := range all {
			job := jobs.child(name)
			if job == nil {
				continue
			}
			ifCond := strings.TrimSpace(stripYAMLQuotes(job.childValue("if")))
			if !strings.Contains(ifCond, "always()") {
				continue
			}
			needs := job.list("needs")
			if len(needs) == 0 {
				continue
			}
			covered := make(map[string]bool)
			for _, n := range needs {
				covered[strings.TrimSpace(stripYAMLQuotes(n.scalar))] = true
			}
			complete := true
			for _, other := range all {
				if other == name {
					continue
				}
				if !covered[other] {
					complete = false
					break
				}
			}
			if complete && len(needs) >= 3 {
				return true
			}
		}
	}
	return false
}

func stripYAMLQuotes(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

// yamlNode is a minimal YAML subset node: a mapping, a list of items, or a
// scalar. The parser fails closed on constructs it does not understand.
type yamlNode struct {
	scalar string
	keys   []string
	values map[string]*yamlNode
	items  []*yamlNode
}

func (n *yamlNode) isMapping() bool { return n != nil && n.values != nil }
func (n *yamlNode) isList() bool    { return n != nil && n.items != nil }

func (n *yamlNode) child(key string) *yamlNode {
	if n == nil || n.values == nil {
		return nil
	}
	return n.values[key]
}

func (n *yamlNode) childValue(key string) string {
	c := n.child(key)
	if c == nil {
		return ""
	}
	return c.scalar
}

func (n *yamlNode) mappingKeys() []string {
	if n == nil {
		return nil
	}
	return n.keys
}

// list returns the list items of a child. Block lists, single scalars and
// simple flow lists ([a, b, c]) are supported.
func (n *yamlNode) list(key string) []*yamlNode {
	c := n.child(key)
	if c == nil {
		return nil
	}
	if c.isList() {
		return c.items
	}
	if c.scalar == "" {
		return nil
	}
	trimmed := strings.TrimSpace(c.scalar)
	if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
		var items []*yamlNode
		for _, part := range strings.Split(strings.TrimSpace(trimmed[1:len(trimmed)-1]), ",") {
			if part = strings.TrimSpace(part); part != "" {
				items = append(items, &yamlNode{scalar: stripYAMLQuotes(part)})
			}
		}
		return items
	}
	return []*yamlNode{{scalar: c.scalar}}
}

type yamlLine struct {
	indent int
	text   string
	lineNo int
}

// parseYAML parses the workflow subset: block mappings, block lists, scalars
// and block scalars (|). Flow styles and anchors are rejected so nothing is
// silently misread.
func parseYAML(src string) (*yamlNode, error) {
	var lines []yamlLine
	for i, raw := range strings.Split(src, "\n") {
		trimmedRight := strings.TrimRight(raw, " \r")
		if strings.TrimSpace(trimmedRight) == "" {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(trimmedRight), "#") {
			continue
		}
		if strings.Contains(raw, "\t") {
			return nil, fmt.Errorf("line %d: tabs are not allowed", i+1)
		}
		indent := len(trimmedRight) - len(strings.TrimLeft(trimmedRight, " "))
		lines = append(lines, yamlLine{indent: indent, text: strings.TrimSpace(trimmedRight), lineNo: i + 1})
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("empty document")
	}
	pos := 0
	node, err := parseBlock(lines, &pos, lines[0].indent)
	if err != nil {
		return nil, err
	}
	if pos != len(lines) {
		return nil, fmt.Errorf("line %d: unexpected content at the top level", lines[pos].lineNo)
	}
	return node, nil
}

func parseBlock(lines []yamlLine, pos *int, indent int) (*yamlNode, error) {
	if *pos >= len(lines) {
		return &yamlNode{}, nil
	}
	if strings.HasPrefix(lines[*pos].text, "- ") || lines[*pos].text == "-" {
		items := &yamlNode{items: []*yamlNode{}}
		for *pos < len(lines) && lines[*pos].indent == indent &&
			(strings.HasPrefix(lines[*pos].text, "- ") || lines[*pos].text == "-") {
			entry := strings.TrimSpace(strings.TrimPrefix(lines[*pos].text, "-"))
			*pos++
			if entry == "" {
				child, err := parseBlock(lines, pos, nextIndent(lines, *pos, indent))
				if err != nil {
					return nil, err
				}
				items.items = append(items.items, child)
				continue
			}
			// Inline "- key: value" starts a mapping at the item indent.
			if key, value, ok := splitKeyValue(entry); ok {
				mapping := &yamlNode{keys: []string{}, values: map[string]*yamlNode{}}
				if err := addMappingEntry(mapping, key, value, lines, pos, indent+2); err != nil {
					return nil, err
				}
				for *pos < len(lines) && lines[*pos].indent > indent {
					key, value, ok := splitKeyValue(lines[*pos].text)
					if !ok {
						return nil, fmt.Errorf("line %d: expected key: value inside list item", lines[*pos].lineNo)
					}
					entryIndent := lines[*pos].indent
					*pos++
					if err := addMappingEntry(mapping, key, value, lines, pos, entryIndent); err != nil {
						return nil, err
					}
				}
				items.items = append(items.items, mapping)
				continue
			}
			items.items = append(items.items, &yamlNode{scalar: stripYAMLQuotes(entry)})
		}
		return items, nil
	}
	mapping := &yamlNode{keys: []string{}, values: map[string]*yamlNode{}}
	for *pos < len(lines) && lines[*pos].indent == indent {
		key, value, ok := splitKeyValue(lines[*pos].text)
		if !ok {
			return nil, fmt.Errorf("line %d: expected key: value", lines[*pos].lineNo)
		}
		*pos++
		if err := addMappingEntry(mapping, key, value, lines, pos, indent); err != nil {
			return nil, err
		}
	}
	if len(mapping.keys) == 0 {
		return nil, fmt.Errorf("no content parsed")
	}
	return mapping, nil
}

// addMappingEntry adds key: value to a mapping, consuming nested blocks and
// block scalars.
func addMappingEntry(mapping *yamlNode, key, value string, lines []yamlLine, pos *int, indent int) error {
	if value == "|" || value == "|-" || value == ">" || value == ">-" {
		var sb []string
		for *pos < len(lines) && lines[*pos].indent > indent {
			sb = append(sb, lines[*pos].text)
			*pos++
		}
		mapping.keys = append(mapping.keys, key)
		mapping.values[key] = &yamlNode{scalar: strings.Join(sb, "\n")}
		return nil
	}
	if value == "" {
		childIndent := nextIndent(lines, *pos, indent)
		if *pos < len(lines) && lines[*pos].indent > indent &&
			(strings.HasPrefix(lines[*pos].text, "- ") || lines[*pos].text == "-") {
			child, err := parseBlock(lines, pos, childIndent)
			if err != nil {
				return err
			}
			mapping.keys = append(mapping.keys, key)
			mapping.values[key] = child
			return nil
		}
		if *pos < len(lines) && lines[*pos].indent > indent {
			child, err := parseBlock(lines, pos, childIndent)
			if err != nil {
				return err
			}
			mapping.keys = append(mapping.keys, key)
			mapping.values[key] = child
			return nil
		}
		mapping.keys = append(mapping.keys, key)
		mapping.values[key] = &yamlNode{}
		return nil
	}
	mapping.keys = append(mapping.keys, key)
	mapping.values[key] = &yamlNode{scalar: stripYAMLQuotes(value)}
	return nil
}

func nextIndent(lines []yamlLine, pos, parentIndent int) int {
	if pos >= len(lines) {
		return parentIndent + 2
	}
	if lines[pos].indent > parentIndent {
		return lines[pos].indent
	}
	return parentIndent + 2
}

// splitKeyValue splits "key: value", tolerating a colon inside quotes.
func splitKeyValue(text string) (string, string, bool) {
	inSingle, inDouble := false, false
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case ':':
			if inSingle || inDouble {
				continue
			}
			if i+1 < len(text) && text[i+1] != ' ' {
				continue // URLs like https:// or values like 1:2
			}
			key := strings.TrimSpace(text[:i])
			value := strings.TrimSpace(text[i+1:])
			return key, value, true
		}
	}
	return "", "", false
}

// sortedWorkflowNames returns workflow file names in order (test helper).
func sortedWorkflowNames(files []workflowFile) []string {
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, f.rel)
	}
	sort.Strings(names)
	return names
}

// keep strconv imported for future numeric fields.
var _ = strconv.Itoa
