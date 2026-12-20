package hardcoding

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

const modulePath = "github.com/infoohangwacommunity-ctrl/waxprep-nova"

// corpusRoot is the detector fixture root, module-relative.
var corpusRoot = filepath.ToSlash(filepath.Join("internal", "assurance", "hardcoding", "testdata", "detector"))

// corpusCase binds an adversarial fixture directory to the rule that must
// fire. Multi-directory cases exercise cross-package evasion.
type corpusCase struct {
	name string
	dirs []string
	rule string
}

func corpusCases() []corpusCase {
	return []corpusCase{
		{name: "phrase comparison", dirs: []string{"taint/equal"}, rule: RuleTaintDecision},
		{name: "word switch", dirs: []string{"taint/switch"}, rule: RuleTaintDecision},
		{name: "map lookup key", dirs: []string{"taint/maplookup"}, rule: RuleTaintDecision},
		{name: "substring checks", dirs: []string{"taint/contains"}, rule: RuleTaintDecision},
		{name: "regex classification", dirs: []string{"taint/regex"}, rule: RuleTaintDecision},
		{name: "hash lookup", dirs: []string{"taint/hash"}, rule: RuleTaintHash},
		{name: "byte-count gate", dirs: []string{"taint/length"}, rule: RuleLengthDecision},
		{name: "same-package helper", dirs: []string{"taint/helper"}, rule: RuleTaintDecision},
		{name: "encoded comparison", dirs: []string{"taint/encoded"}, rule: RuleTaintDecision},
		{name: "split then compare", dirs: []string{"taint/split"}, rule: RuleTaintDecision},
		{name: "sorted table search", dirs: []string{"taint/sorted"}, rule: RuleTaintDecision},
		{name: "concatenated phrase", dirs: []string{"taint/concat"}, rule: RuleTaintDecision},
		{name: "named-constant phrase", dirs: []string{"taint/constindirect"}, rule: RuleTaintDecision},
		{name: "trie walk", dirs: []string{"taint/trie"}, rule: RuleTaintDecision},
		{name: "environment vocabulary", dirs: []string{"taint/env"}, rule: RuleTaintDecision},
		{name: "cross-package helper", dirs: []string{"indirect", "indirect/helper"}, rule: RuleTaintDecision},
		{name: "vocabulary collection", dirs: []string{"struct/vocabulary"}, rule: RuleVocabulary},
		{name: "word-keyed dispatch", dirs: []string{"struct/wordmap"}, rule: RuleMapFuncWords},
		{name: "plain word switch", dirs: []string{"struct/wordswitch"}, rule: RuleVocabulary},
		{name: "word alternation regex", dirs: []string{"struct/regexwords"}, rule: RuleRegexWords},
		{name: "hash-shaped keys", dirs: []string{"struct/hashkeys"}, rule: RuleHashKeys},
		{name: "encoded vocabulary", dirs: []string{"struct/encodedvocab"}, rule: RuleEncodedVocab},
		{name: "byte array word", dirs: []string{"struct/bytearray"}, rule: RuleVocabulary},
		{name: "inline word comparison", dirs: []string{"struct/stringdecision"}, rule: RuleStringDecision},
		{name: "test-mode switch", dirs: []string{"struct/testmode"}, rule: RuleTestMode},
		{name: "always-true comparator", dirs: []string{"struct/alwaystrue"}, rule: RuleAlwaysTrue},
		{name: "test literal leak", dirs: []string{"struct/testleak"}, rule: RuleTestLeak},
		{name: "aliased encoding import", dirs: []string{"struct/alias"}, rule: RuleEncodedVocab},
		{name: "constant vocabulary", dirs: []string{"struct/constvocab"}, rule: RuleVocabulary},
		// Red-team review fixtures (2026-12-20): each was a live bypass found
		// by an independent attacker session and is now a permanent
		// regression case.
		{name: "cross-package return laundering", dirs: []string{"redteam/xpkgreturn"}, rule: RuleTaintDecision},
		{name: "builder laundering", dirs: []string{"redteam/builderlaunder"}, rule: RuleTaintDecision},
		{name: "both sides normalised", dirs: []string{"redteam/bothnorm"}, rule: RuleTaintDecision},
		{name: "interface dispatch split", dirs: []string{"redteam/interfacesplit"}, rule: RuleTaintDecision},
		{name: "generic instantiation", dirs: []string{"redteam/genericinst"}, rule: RuleTaintDecision},
		{name: "channel duct", dirs: []string{"redteam/chanduct"}, rule: RuleTaintDecision},
		{name: "reflect.DeepEqual oracle", dirs: []string{"redteam/reflectdeep"}, rule: RuleTaintDecision},
		{name: "error sentinel dispatch", dirs: []string{"redteam/errorsentinel"}, rule: RuleTaintDecision},
		{name: "strings.Count matcher", dirs: []string{"redteam/countmatcher"}, rule: RuleTaintDecision},
		{name: "bytes.Equal oracle", dirs: []string{"redteam/bytesequal"}, rule: RuleTaintDecision},
		{name: "regexp FindString", dirs: []string{"redteam/regexfind"}, rule: RuleTaintDecision},
		{name: "append-assembled vocabulary", dirs: []string{"redteam/splitvocab"}, rule: RuleVocabulary},
		{name: "struct-field phrase table", dirs: []string{"redteam/structtable"}, rule: RuleVocabulary},
		{name: "hyphen-laundered switch", dirs: []string{"redteam/punctswitch"}, rule: RuleVocabulary},
		{name: "prefixed dispatch map", dirs: []string{"redteam/prefixdispatch"}, rule: RuleMapFuncWords},
		{name: "cipher-sealed vocabulary", dirs: []string{"redteam/xorcipher"}, rule: RuleEncodedVocab},
		// Second red-team review fixtures (2026-12-21, Stage 02 acceptance):
		// convergence regressions and representation independence - chains
		// longer than the old silent round cap, backward local chains,
		// recursion, and serialisation oracles that launder the taint.
		{name: "long cross-package chain", dirs: []string{"redteam/longchain", "redteam/longchain/hop"}, rule: RuleTaintDecision},
		{name: "backward local chain", dirs: []string{"redteam/backchain"}, rule: RuleTaintDecision},
		{name: "recursive funnel", dirs: []string{"redteam/recfunnel"}, rule: RuleTaintDecision},
		{name: "JSON-serialised oracle", dirs: []string{"redteam/jsonbytes"}, rule: RuleTaintDecision},
		{name: "base64-sealed oracle", dirs: []string{"redteam/b64launder"}, rule: RuleTaintDecision},
		{name: "gob round-trip oracle", dirs: []string{"redteam/gobround"}, rule: RuleTaintDecision},
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test file")
	}
	root, err := filepath.Abs(filepath.Join(filepath.Dir(thisFile), "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(root, "go.mod"))
	if err != nil || info.IsDir() {
		t.Fatalf("repo root not found at %s", root)
	}
	return root
}

func analyseDirs(t *testing.T, root string, dirs []string) *Result {
	t.Helper()
	res, err := Analyze(context.Background(), Options{
		ModulePath: modulePath,
		Root:       root,
		Dirs:       dirs,
	})
	if err != nil {
		t.Fatalf("analyse %v: %v", dirs, err)
	}
	return res
}

func hasRule(res *Result, rule string) bool {
	for _, f := range res.Findings {
		if f.Rule == rule {
			return true
		}
	}
	return false
}

// TestCorpusEvasions is the heart of Layer 6: every adversarial fixture must
// be caught by its expected rule. A miss means the detector was bypassed.
func TestCorpusEvasions(t *testing.T) {
	if short(t) {
		t.Skip("corpus analysis runs the full loader")
	}
	root := repoRoot(t)
	for _, tc := range corpusCases() {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			full := make([]string, len(tc.dirs))
			for i, d := range tc.dirs {
				full[i] = filepath.ToSlash(filepath.Join(corpusRoot, d))
			}
			res := analyseDirs(t, root, full)
			if !hasRule(res, tc.rule) {
				t.Fatalf("evasion not caught: want rule %s, got findings %s",
					tc.rule, summarize(res))
			}
		})
	}
}

// TestCorpusLegitStaysClean proves the detector does not reject the
// legitimate patterns future stages are supposed to use.
func TestCorpusLegitStaysClean(t *testing.T) {
	if short(t) {
		t.Skip("corpus analysis runs the full loader")
	}
	root := repoRoot(t)
	res := analyseDirs(t, root, []string{
		filepath.ToSlash(filepath.Join(corpusRoot, "legit")),
		filepath.ToSlash(filepath.Join(corpusRoot, "legitopaque")),
		filepath.ToSlash(filepath.Join(corpusRoot, "legitlength")),
	})
	if len(res.Findings) != 0 {
		t.Fatalf("legitimate fixture flagged: %s", summarize(res))
	}
}

// TestDetectorSelfCheck runs the detector over the module's own packages.
// The assurance code must pass its own rules using the sanctioned patterns
// (distinct types, named constants) and the governed exception ledger, the
// same way the real gate applies them.
func TestDetectorSelfCheck(t *testing.T) {
	if short(t) {
		t.Skip("self-check runs the full loader")
	}
	root := repoRoot(t)
	dirs, err := DiscoverPackages(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) == 0 {
		t.Fatal("no packages discovered")
	}
	res := analyseDirs(t, root, dirs)
	ledger := loadExceptionLedger(t, root)
	remaining := 0
	for _, f := range res.Findings {
		if ledger[f.Rule+"|"+exceptionPathOf(f.File)] {
			continue
		}
		remaining++
	}
	if remaining != 0 {
		t.Fatalf("detector flags its own module beyond the exception ledger:\n%s", summarize(res))
	}
}

// exceptionPathOf trims a finding file to its module-relative path prefix
// form used by the ledger.
func exceptionPathOf(file string) string {
	return file
}

// loadExceptionLedger reads the governed ledger from the repository.
func loadExceptionLedger(t *testing.T, root string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".wax", "assurance.json"))
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	var doc struct {
		Exceptions []struct {
			Rule string `json:"rule"`
			Path string `json:"path"`
		} `json:"exceptions"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("decode ledger: %v", err)
	}
	out := make(map[string]bool)
	for _, e := range doc.Exceptions {
		out[e.Rule+"|"+e.Path] = true
	}
	return out
}

func summarize(res *Result) string {
	var b strings.Builder
	for _, f := range res.Findings {
		b.WriteString(f.Rule)
		b.WriteString(" ")
		b.WriteString(f.File)
		if f.Line > 0 {
			b.WriteString(":")
			b.WriteString(itoa(f.Line))
		}
		b.WriteString(" (")
		b.WriteString(string(f.Severity))
		b.WriteString(")\n")
	}
	return b.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	if neg {
		return "-" + string(digits)
	}
	return string(digits)
}

func short(t *testing.T) bool {
	return testing.Short()
}

// hasInternalRule reports whether the internal findings carry a rule.
func hasInternalRule(findings []finding, rule string) bool {
	for _, f := range findings {
		if f.rule == rule {
			return true
		}
	}
	return false
}

// loadFixtureUnits loads one corpus fixture as analysed units.
func loadFixtureUnits(t *testing.T, root, sub string) []*PackageUnit {
	t.Helper()
	loaded, err := LoadPackages(LoadRequest{
		ModulePath: modulePath,
		Root:       root,
		Dirs:       []string{filepath.ToSlash(filepath.Join(corpusRoot, sub))},
	})
	if err != nil {
		t.Fatalf("load %s: %v", sub, err)
	}
	if len(loaded.Units) == 0 {
		t.Fatalf("no units loaded for %s", sub)
	}
	return loaded.Units
}

// TestTaintFixpointFailClosed proves the interprocedural fixpoint reports
// non-convergence as a finding instead of silently stopping short of a
// fixed point: a deliberately starved round budget must produce
// RuleTaintNonConvergence, and the derived fact budget must not.
func TestTaintFixpointFailClosed(t *testing.T) {
	if short(t) {
		t.Skip("engine test runs the full loader")
	}
	root := repoRoot(t)
	units := loadFixtureUnits(t, root, filepath.Join("taint", "helper"))

	starved := newTaintEngine(units)
	starved.fixpoint(1)
	if !hasInternalRule(starved.findings, RuleTaintNonConvergence) {
		t.Fatalf("a starved round budget must report %s, got %v", RuleTaintNonConvergence, starved.findings)
	}

	budgeted := newTaintEngine(units)
	budgeted.fixpoint(budgeted.summaryBudget())
	if hasInternalRule(budgeted.findings, RuleTaintNonConvergence) {
		t.Fatalf("the derived fact budget must converge without %s findings", RuleTaintNonConvergence)
	}
}

// TestLocalSweepFailClosed proves the per-function sweep reports its own
// non-convergence exactly once per function and converges at the derived
// pass budget.
func TestLocalSweepFailClosed(t *testing.T) {
	if short(t) {
		t.Skip("engine test runs the full loader")
	}
	root := repoRoot(t)
	units := loadFixtureUnits(t, root, filepath.Join("taint", "equal"))

	engine := newTaintEngine(units)
	for _, f := range engine.funcs {
		engine.localCtxSweep(f, 1)
	}
	starvedAt := 0
	for _, f := range engine.findings {
		if f.rule == RuleTaintNonConvergence {
			starvedAt++
		}
	}
	if starvedAt == 0 {
		t.Fatalf("a starved pass budget must report %s", RuleTaintNonConvergence)
	}
	// The finding is deduplicated per function across repeated sweeps.
	for _, f := range engine.funcs {
		engine.localCtxSweep(f, 1)
		engine.localCtxSweep(f, engine.localMarkBudget(f)+2)
	}
	duplicates := 0
	for _, f := range engine.findings {
		if f.rule == RuleTaintNonConvergence {
			duplicates++
		}
	}
	if duplicates != starvedAt {
		t.Fatalf("non-convergence findings must be deduplicated: %d after repeats, %d before", duplicates, starvedAt)
	}

	clean := newTaintEngine(units)
	for _, f := range clean.funcs {
		clean.localCtxSweep(f, clean.localMarkBudget(f)+2)
	}
	if hasInternalRule(clean.findings, RuleTaintNonConvergence) {
		t.Fatalf("derived pass budgets must converge without %s findings", RuleTaintNonConvergence)
	}
}

// TestFindingsUseGateSeverity ensures findings carry recognised severities so
// the aggregate gate never sees an unknown value.
func TestFindingsUseGateSeverity(t *testing.T) {
	for _, tc := range corpusCases() {
		root := repoRoot(t)
		full := make([]string, len(tc.dirs))
		for i, d := range tc.dirs {
			full[i] = filepath.ToSlash(filepath.Join(corpusRoot, d))
		}
		res := analyseDirs(t, root, full)
		for _, f := range res.Findings {
			switch f.Severity {
			case gate.SeverityCritical, gate.SeverityHigh, gate.SeverityMedium, gate.SeverityLow:
			default:
				t.Fatalf("finding %s has invalid severity %q", f.Rule, f.Severity)
			}
		}
	}
}
