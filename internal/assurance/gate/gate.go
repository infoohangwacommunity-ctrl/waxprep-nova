// Package gate defines the assurance contract and the aggregate acceptance
// decision. It is the single place that turns independent check results into a
// pass or fail; it does not implement any check, does not run commands and does
// not read student content.
//
// The decision is fail-closed: a required check that is missing, did not start,
// was skipped or cancelled, reported an unknown status, or reported a finding
// is a failure. Nothing in this package honours `continue-on-error`, treats an
// absent result as success, or lets a caller override the outcome.
package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"
)

// SchemaVersion is the only assurance contract schema version this package
// understands. Any other value is rejected rather than guessed at.
const SchemaVersion = 1

// Severity classifies a finding. Unknown severities are rejected when a result
// is evaluated.
type Severity string

// Finding severities, ordered from most to least severe.
const (
	SeverityCritical Severity = "critical"
	SeverityHigh     Severity = "high"
	SeverityMedium   Severity = "medium"
	SeverityLow      Severity = "low"
)

// rank returns the severity level; ok is false for any value outside the
// closed set.
func (s Severity) rank() (int, bool) {
	switch s {
	case SeverityCritical:
		return 4, true
	case SeverityHigh:
		return 3, true
	case SeverityMedium:
		return 2, true
	case SeverityLow:
		return 1, true
	case "":
		// An unset severity on a finding is treated as high so a check cannot
		// silently downgrade a finding by omitting the field.
		return 3, true
	default:
		return 0, false
	}
}

// Status is the outcome a check reports for itself. It is only a claim: the
// gate independently validates it and fails closed on anything unexpected.
type Status string

// Check statuses.
const (
	StatusPass      Status = "pass"
	StatusFail      Status = "fail"
	StatusError     Status = "error"
	StatusSkipped   Status = "skipped"
	StatusCancelled Status = "cancelled"
)

// Finding is one problem reported by a check. Message must never contain
// student-authored content.
type Finding struct {
	Rule     string   `json:"rule"`
	Severity Severity `json:"severity"`
	Package  string   `json:"package,omitempty"`
	File     string   `json:"file,omitempty"`
	Line     int      `json:"line,omitempty"`
	Message  string   `json:"message"`
}

// CheckResult is what one independent check reports to the gate.
type CheckResult struct {
	Name     string    `json:"name"`
	Status   Status    `json:"status"`
	Detail   string    `json:"detail,omitempty"`
	Findings []Finding `json:"findings,omitempty"`
}

// ProtectedPath is a repository path whose change requires the owner's
// approval. Glob follows path.Match syntax with '/' as the separator and a
// trailing "/**" meaning the directory and everything below it.
type ProtectedPath struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Contract is the machine-readable assurance contract stored in
// `.wax/assurance.json`. It is loaded, validated and only then used; a contract
// that is absent, truncated, has unknown fields or fails validation is an
// error, never an empty default.
type Contract struct {
	SchemaVersion  int             `json:"schemaVersion"`
	RequiredChecks []string        `json:"requiredChecks"`
	ProtectedPaths []ProtectedPath `json:"protectedPaths"`
	// FailureOnSeverity is the lowest severity that fails the gate. It is
	// optional and defaults to high; "none" would be rejected because a gate
	// that cannot fail on any finding is not a gate.
	FailureOnSeverity Severity `json:"failureOnSeverity,omitempty"`
	// MinimumRequiredChecks is a floor checked after loading, so a contract
	// edit that removes checks is detected. It is optional.
	MinimumRequiredChecks int `json:"minimumRequiredChecks,omitempty"`
}

// ValidCheckName reports whether name is a non-empty lowercase kebab-case
// identifier: a letter followed by letters, digits or single hyphens between
// alphanumerics. It is exported so the assurance configuration can apply the
// same closed vocabulary to check names and suite names.
func ValidCheckName(name string) bool {
	if name == "" || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	prevHyphen := false
	for i := 1; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			prevHyphen = false
		case c == '-':
			if prevHyphen {
				return false
			}
			prevHyphen = true
		default:
			return false
		}
	}
	return !prevHyphen
}

// DefaultFailureOnSeverity is used when the contract leaves the field unset.
const DefaultFailureOnSeverity = SeverityHigh

// LoadFile reads, strictly decodes and validates an assurance contract from the
// filesystem. The context bounds reading; cancellation is returned as an error.
func LoadFile(ctx context.Context, path string) (*Contract, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("gate: load contract: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("gate: read contract: %w", err)
	}
	c, err := Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("gate: contract %s: %w", path, err)
	}
	return c, nil
}

// LoadFS reads and validates the contract from an fs.FS, for tests and for
// callers that embed the repository.
func LoadFS(ctx context.Context, fsys fs.FS, path string) (*Contract, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("gate: load contract: %w", err)
	}
	data, err := fs.ReadFile(fsys, path)
	if err != nil {
		return nil, fmt.Errorf("gate: read contract %s: %w", path, err)
	}
	c, err := Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("gate: contract %s: %w", path, err)
	}
	return c, nil
}

// Decode strictly decodes a single JSON contract document. Unknown fields,
// trailing data, duplicate check names and invalid values are errors.
func Decode(r io.Reader) (*Contract, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var c Contract
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	if err := dec.Decode(new(struct{})); !errors.Is(err, io.EOF) {
		return nil, errors.New("decode: trailing data after contract")
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Validate checks the contract against the rules the gate depends on.
func (c *Contract) Validate() error {
	if c == nil {
		return errors.New("contract is nil")
	}
	if c.SchemaVersion != SchemaVersion {
		return fmt.Errorf("schemaVersion %d is not supported (want %d)", c.SchemaVersion, SchemaVersion)
	}
	return c.ValidateContent()
}

// ValidateContent validates everything except the schema version, so an
// embedding configuration with its own versioning can reuse the same rules.
func (c *Contract) ValidateContent() error {
	if c == nil {
		return errors.New("contract is nil")
	}
	if len(c.RequiredChecks) == 0 {
		return errors.New("requiredChecks must not be empty")
	}
	seen := make(map[string]struct{}, len(c.RequiredChecks))
	for _, name := range c.RequiredChecks {
		if !ValidCheckName(name) {
			return fmt.Errorf("required check name %q is not a lowercase kebab-case name", name)
		}
		if _, dup := seen[name]; dup {
			return fmt.Errorf("required check %q is listed twice", name)
		}
		seen[name] = struct{}{}
	}
	if c.MinimumRequiredChecks > 0 && len(c.RequiredChecks) < c.MinimumRequiredChecks {
		return fmt.Errorf("contract lists %d required checks but the minimum is %d", len(c.RequiredChecks), c.MinimumRequiredChecks)
	}
	if _, err := c.EffectiveFailureOnSeverity(); err != nil {
		return err
	}
	if len(c.ProtectedPaths) == 0 {
		return errors.New("protectedPaths must not be empty")
	}
	for i, p := range c.ProtectedPaths {
		if strings.TrimSpace(p.Path) == "" {
			return fmt.Errorf("protectedPaths[%d]: path is empty", i)
		}
		if strings.TrimSpace(p.Reason) == "" {
			return fmt.Errorf("protectedPaths[%d] (%s): reason is empty", i, p.Path)
		}
		if _, err := matchProtected(p.Path, p.Path); err != nil {
			return fmt.Errorf("protectedPaths[%d] (%s): %w", i, p.Path, err)
		}
	}
	return nil
}

// EffectiveFailureOnSeverity returns the severity threshold that fails the gate.
func (c *Contract) EffectiveFailureOnSeverity() (Severity, error) {
	if c.FailureOnSeverity == "" {
		return DefaultFailureOnSeverity, nil
	}
	if _, ok := c.FailureOnSeverity.rank(); !ok {
		return "", fmt.Errorf("failureOnSeverity %q is not a known severity", c.FailureOnSeverity)
	}
	return c.FailureOnSeverity, nil
}

// Protects reports whether the contract marks the given slash-separated,
// module-root-relative path as protected. Matching is intentionally simple and
// fail-closed: a pattern is either an exact file, a directory prefix written
// with a trailing "/", or a trailing "/**" for the directory and everything
// below it.
func (c *Contract) Protects(path string) bool {
	p := strings.TrimPrefix(strings.ReplaceAll(path, "\\", "/"), "./")
	for _, entry := range c.ProtectedPaths {
		if ok, err := matchProtected(entry.Path, p); err == nil && ok {
			return true
		}
	}
	return false
}

func matchProtected(pattern, path string) (bool, error) {
	if path == "" {
		return false, errors.New("path is empty")
	}
	switch {
	case strings.HasSuffix(pattern, "/**"):
		prefix := strings.TrimSuffix(pattern, "/**") + "/"
		return strings.HasPrefix(path, prefix) || path == strings.TrimSuffix(prefix, "/"), nil
	case strings.HasSuffix(pattern, "/"):
		return strings.HasPrefix(path, pattern), nil
	case strings.Contains(pattern, "*") || strings.Contains(pattern, "?"):
		// path.Match does not treat '/' specially beyond not matching it with
		// '*', which is the behaviour we want for single-segment wildcards.
		return matchSegmentGlob(pattern, path)
	default:
		return path == pattern, nil
	}
}

func matchSegmentGlob(pattern, path string) (bool, error) {
	pSeg := strings.Split(pattern, "/")
	sSeg := strings.Split(path, "/")
	if len(pSeg) != len(sSeg) {
		return false, nil
	}
	for i := range pSeg {
		ok, err := pathMatch(pSeg[i], sSeg[i])
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

func pathMatch(pattern, name string) (bool, error) {
	// path.Match never matches beyond one segment because neither side contains
	// '/'.
	return matchGlob(pattern, name)
}

// matchGlob is a small, allocation-free glob supporting '*', '?' and literal
// characters, so protected path matching does not depend on os-specific rules.
func matchGlob(pattern, name string) (bool, error) {
	pi, ni := 0, 0
	star, match := -1, 0
	for ni < len(name) {
		switch {
		case pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == name[ni]):
			pi++
			ni++
		case pi < len(pattern) && pattern[pi] == '*':
			star = pi
			match = ni
			pi++
		case star != -1:
			pi = star + 1
			match++
			ni = match
		default:
			return false, nil
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern), nil
}

// Decision is the aggregate outcome of the gate. Every failing reason is kept
// so a reader can see all of them, not only the first.
type Decision struct {
	Passed   bool     `json:"passed"`
	Required []string `json:"required"`
	Missing  []string `json:"missing,omitempty"`
	Failed   []string `json:"failed,omitempty"`
	Reasons  []string `json:"reasons,omitempty"`
}

// Evaluate turns check results into the assurance decision. It is pure and
// deterministic. Results for checks that are not required are ignored, which
// keeps the contract the only source of what must run.
//
// Fail-closed rules:
//   - every required check must appear exactly once with a recognised status;
//   - a required check that is absent, duplicated or in any status other than
//     "pass" fails the gate;
//   - any finding at or above the contract's failure severity fails the gate;
//   - a finding with an unknown severity fails the gate;
//   - a result whose Status is "pass" but which carries a failing finding is
//     still a failure: the findings are authoritative, not the claim.
func Evaluate(ctx context.Context, contract *Contract, results []CheckResult) (Decision, error) {
	if err := ctx.Err(); err != nil {
		return Decision{}, fmt.Errorf("gate: evaluate: %w", err)
	}
	if contract == nil {
		return Decision{}, errors.New("gate: evaluate: contract is nil")
	}
	if err := contract.Validate(); err != nil {
		return Decision{}, fmt.Errorf("gate: evaluate: %w", err)
	}
	threshold, err := contract.EffectiveFailureOnSeverity()
	if err != nil {
		return Decision{}, fmt.Errorf("gate: evaluate: %w", err)
	}
	thresholdRank, _ := threshold.rank()

	required := append([]string(nil), contract.RequiredChecks...)
	requiredSet := make(map[string]struct{}, len(required))
	for _, name := range required {
		requiredSet[name] = struct{}{}
	}

	byName := make(map[string][]CheckResult, len(results))
	for _, r := range results {
		if _, wanted := requiredSet[r.Name]; !wanted {
			continue
		}
		byName[r.Name] = append(byName[r.Name], r)
	}

	d := Decision{Required: required}
	for _, name := range required {
		got := byName[name]
		switch len(got) {
		case 0:
			d.Missing = append(d.Missing, name)
			d.Reasons = append(d.Reasons, fmt.Sprintf("required check %q did not report a result", name))
			continue
		case 1:
			// fall through to status handling below
		default:
			d.Failed = append(d.Failed, name)
			d.Reasons = append(d.Reasons, fmt.Sprintf("required check %q reported %d results; exactly one is expected", name, len(got)))
			continue
		}
		r := got[0]
		statusOK := false
		switch r.Status {
		case StatusPass:
			statusOK = true
		case StatusFail:
			d.Reasons = append(d.Reasons, fmt.Sprintf("check %q failed", name))
		case StatusError:
			d.Reasons = append(d.Reasons, fmt.Sprintf("check %q errored: %s", name, sanitiseDetail(r.Detail)))
		case StatusSkipped:
			d.Reasons = append(d.Reasons, fmt.Sprintf("check %q was skipped", name))
		case StatusCancelled:
			d.Reasons = append(d.Reasons, fmt.Sprintf("check %q was cancelled", name))
		case "":
			d.Reasons = append(d.Reasons, fmt.Sprintf("check %q reported no status", name))
		default:
			d.Reasons = append(d.Reasons, fmt.Sprintf("check %q reported unknown status %q", name, string(r.Status)))
		}
		findingsFail := false
		for i, f := range r.Findings {
			rank, known := f.Severity.rank()
			if !known {
				findingsFail = true
				d.Reasons = append(d.Reasons, fmt.Sprintf("check %q finding %d (%s) has unknown severity %q", name, i, describeFinding(f), string(f.Severity)))
				continue
			}
			if rank >= thresholdRank {
				findingsFail = true
				d.Reasons = append(d.Reasons, fmt.Sprintf("check %q finding (%s) at severity %s: %s", name, describeFinding(f), effectiveSeverity(f), f.Message))
			}
		}
		if !statusOK || findingsFail {
			d.Failed = append(d.Failed, name)
		}
	}
	// The decision passes only when every required check passed on its own
	// report and nothing above has been recorded.
	d.Passed = len(d.Missing) == 0 && len(d.Failed) == 0 && len(d.Reasons) == 0
	sort.Strings(d.Missing)
	sort.Strings(d.Failed)
	return d, nil
}

func effectiveSeverity(f Finding) Severity {
	if f.Severity == "" {
		return SeverityHigh
	}
	return f.Severity
}

func describeFinding(f Finding) string {
	var b strings.Builder
	b.WriteString(f.Rule)
	switch {
	case f.File != "" && f.Line > 0:
		fmt.Fprintf(&b, " at %s:%d", f.File, f.Line)
	case f.File != "":
		fmt.Fprintf(&b, " at %s", f.File)
	case f.Package != "":
		fmt.Fprintf(&b, " in %s", f.Package)
	}
	return b.String()
}

func sanitiseDetail(s string) string {
	const max = 500
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len(s) > max {
		return s[:max] + "…"
	}
	return s
}
