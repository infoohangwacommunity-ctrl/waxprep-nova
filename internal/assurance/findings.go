// Package assurance implements the WaxPrep engineering gates that run in
// CI. It owns gate decisions and findings; it does not own application
// behaviour.
package assurance

import "fmt"

// RuleID is a stable identifier for a gate finding.
type RuleID string

// Gate rule identifiers.
const (
	RuleHygieneDoc       RuleID = "HYG-DOCS"
	RuleHygieneLanguage  RuleID = "HYG-LANG"
	RuleHygieneRetired   RuleID = "HYG-RETIRED"
	RuleHygieneDeps      RuleID = "HYG-DEPS"
	RuleHygieneComment   RuleID = "HYG-PKGCOMMENT"
	RuleHygieneInit      RuleID = "HYG-INIT"
	RuleHygieneGlobal    RuleID = "HYG-GLOBAL"
	RuleHygieneCgo       RuleID = "HYG-CGO"
	RuleHygieneContext   RuleID = "HYG-CONTEXT"
	RuleHygieneEmpty     RuleID = "HYG-EMPTY"
	RuleHygieneTestProd  RuleID = "HYG-TESTPROD"
	RuleHygieneAssert    RuleID = "HYG-ASSERT"
	RuleFormat           RuleID = "FMT"
	RuleTestAudit        RuleID = "TEST-AUDIT"
	RuleTestSkip         RuleID = "TEST-SKIP"
	RuleTestCount        RuleID = "TEST-COUNT"
	RuleCoverage         RuleID = "COVERAGE"
	RuleArchUnclassified RuleID = "ARCH-UNCLASSIFIED"
	RuleArchImport       RuleID = "ARCH-IMPORT"
	RuleArchCapability   RuleID = "ARCH-CAPABILITY"
	RuleArchMatrix       RuleID = "ARCH-MATRIX"
	RuleDetList          RuleID = "DET-LIST"
	RuleDetVocab         RuleID = "DET-VOCAB"
	RuleDetSwitch        RuleID = "DET-SWITCH"
	RuleDetRegex         RuleID = "DET-REGEX"
	RuleDetMatchCall     RuleID = "DET-MATCHCALL"
	RuleDetMapFunc       RuleID = "DET-MAPFUNC"
	RuleDetHash          RuleID = "DET-HASH"
	RuleDetEncoding      RuleID = "DET-ENCODING"
	RuleDetEmbed         RuleID = "DET-EMBED"
	RuleDetTestLeak      RuleID = "DET-TESTLEAK"
	RuleDetAlwaysTrue    RuleID = "DET-ALWAYSTRUE"
	RuleDetTestMode      RuleID = "DET-TESTMODE"
	RuleWorkflow         RuleID = "WF"
	RuleRatchet          RuleID = "RATCHET"
	RuleException        RuleID = "EXCEPTION"
	RuleBehavior         RuleID = "BEHAVIOR"
	RuleNegativeControl  RuleID = "NEGATIVE"
)

// Finding is one gate failure with a stable rule, location and explanation.
type Finding struct {
	Rule    RuleID `json:"rule"`
	Path    string `json:"path,omitempty"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

// String renders a finding for human-readable gate output.
func (f Finding) String() string {
	if f.Line > 0 {
		return fmt.Sprintf("%s:%d: [%s] %s", f.Path, f.Line, f.Rule, f.Message)
	}
	if f.Path != "" {
		return fmt.Sprintf("%s: [%s] %s", f.Path, f.Rule, f.Message)
	}
	return fmt.Sprintf("[%s] %s", f.Rule, f.Message)
}

// Report is the result of one or more gates.
type Report struct {
	Gate     string    `json:"gate"`
	Findings []Finding `json:"findings,omitempty"`
	Checked  int       `json:"checked"`
}

// OK reports whether the gate produced no findings.
func (r Report) OK() bool {
	return len(r.Findings) == 0
}
