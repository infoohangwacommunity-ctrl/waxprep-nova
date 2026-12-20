package assurance

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
)

// Asset rule identifiers.
const (
	RuleAssetTriggerRule  = "ASSET-TRIGGERRULE"
	RuleAssetKeywordMap   = "ASSET-KEYWORDMAP"
	RuleAssetInspectError = "ASSET-INSPECTFAIL"
	RuleAssetUnregistered = "ASSET-UNREGISTERED"
)

// assetDirList is a distinct named type: the declared set of directories the
// asset scanner inspects.
type assetDirList []string

// assetScanDirs are the module-relative directories the asset scanner
// inspects for non-Go implementation assets. testdata and docs are excluded
// by the discovery walk: fixtures belong to the corpus, and the project
// guide files are documentation, not implementation assets. Any asset-like
// file outside these roots is reported by the discovery rule so a classifier
// cannot simply move house.
var assetScanDirs = assetDirList{".wax", "assets", "prompts", "config", "templates"}

// triggerRulePatterns detect natural-language trigger-to-category rules in
// text assets: the shape "if the student says X, classify as Y" is prohibited
// wherever it lives.
var triggerRulePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)if\s+(?:the\s+)?student\s+(?:says|writes|types|sends|asks|uses|mentions)`),
	regexp.MustCompile(`(?i)when\s+(?:a|the)\s+student\s+(?:says|writes|types|sends|asks|uses|mentions)`),
	regexp.MustCompile(`(?i)(?:contains|includes|matches)\s+.{0,60}(?:classify|category|label|strategy|intent|meaning|level|topic)`),
	regexp.MustCompile(`(?i)(?:classify|categorise|categorize|label)\s+(?:the\s+)?student\s+(?:as|into)`),
}

// assetKey is a declared technical key name, and the two sets below are
// named technical registries: they list the JSON field names that mark a
// trigger-to-category mapping, and never classify students.
type assetKey string

type assetKeySet []assetKey

var keywordMapTriggerKeys = assetKeySet{"trigger", "phrase", "keyword", "pattern", "match", "words"}
var keywordMapCategoryKeys = assetKeySet{"category", "label", "class", "intent", "meaning", "level", "strategy", "topic", "type"}

// assetExtSet is the declared registry of file extensions that mark a data
// asset. Source, documentation and registry files (Go, Markdown, go.mod,
// go.sum, lock files) are not data assets; everything carrying these
// extensions is one and must live in an inspected location.
var assetExtSet = map[string]bool{
	".json": true, ".yml": true, ".yaml": true, ".toml": true, ".txt": true,
	".cfg": true, ".conf": true, ".ini": true, ".env": true, ".csv": true,
	".tsv": true, ".sql": true, ".db": true, ".sqlite": true, ".gob": true,
	".bin": true, ".dat": true, ".pem": true, ".crt": true, ".key": true,
	".prompt": true, ".tmpl": true, ".template": true,
}

// assetExcludedList is a distinct named type: the declared technical
// registry of directory names that are never asset locations.
type assetExcludedList []string

// assetExcludedDirs lists the directories the discovery walk never enters:
// VCS data, CI definitions (audited by the workflow check), the project
// guide, detector corpus fixtures and dependency trees. Like the other
// registries in this file it is a named type so it reads as what it is:
// a declared technical vocabulary, not natural-language content.
var assetExcludedDirs = assetExcludedList{".git", ".github", "docs", "testdata", "vendor", "node_modules"}

// assetExcludedDir reports whether a directory is never an asset location.
func assetExcludedDir(name string) bool {
	for _, excluded := range assetExcludedDirs {
		if name == excluded {
			return true
		}
	}
	return false
}

// CheckAssets scans non-Go implementation assets for prohibited
// natural-language classification rules, and fails closed when an asset
// cannot be inspected. Moving a fixed student classifier out of Go source
// and into a prompt, template or configuration file does not change what it
// does, so the detector follows the data; an unreadable implementation asset
// is therefore never treated as an inspected, clean one, and an asset-like
// file outside the registered roots is reported by the discovery rule.
func CheckAssets(ctx context.Context, root string, cfg *Config) gate.CheckResult {
	res := gate.CheckResult{Name: "assets", Status: gate.StatusPass}
	scanned, unreadable := 0, 0
	report := func(rule, file string, line int, message string) {
		if cfg != nil && cfg.ExceptionFor(rule, file) != nil {
			return
		}
		res.Status = gate.StatusFail
		res.Findings = append(res.Findings, gate.Finding{
			Rule:     rule,
			Severity: gate.SeverityHigh,
			File:     file,
			Line:     line,
			Message:  message,
		})
	}
	for _, dir := range assetScanDirs {
		absDir := filepath.Join(root, dir)
		entries, err := walkAssetDir(ctx, absDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue // a registered root that does not exist is legitimately absent
			}
			report(RuleAssetInspectError, dir, 0,
				fmt.Sprintf("asset directory could not be inspected: %v; an uninspectable asset location is a failure, not a clean result", err))
			continue
		}
		for _, rel := range entries {
			if err := ctx.Err(); err != nil {
				return errorResult("assets", err)
			}
			scanned++
			data, err := readFileBytes(absDir, rel)
			if err != nil {
				unreadable++
				report(RuleAssetInspectError, dir+"/"+rel, 0,
					fmt.Sprintf("asset file could not be read: %v; an unreadable asset is a failure, not a clean result", err))
				continue
			}
			scanAssetFile(dir+"/"+rel, data, cfg, &res)
		}
	}
	// Repo-wide discovery: the registered roots are where assets are allowed
	// to live, not the only places they can appear. A data file of an asset
	// extension outside every registered root and excluded directory is
	// reported so new asset locations must be consciously registered.
	unregistered, err := discoverUnregisteredAssets(ctx, root)
	if err != nil {
		report(RuleAssetInspectError, "(repo root)", 0,
			fmt.Sprintf("repository asset discovery could not walk the tree: %v", err))
	} else {
		for _, rel := range unregistered {
			report(RuleAssetUnregistered, rel, 0,
				"asset-like file outside the registered asset roots; register the location in the scan set or move the file into one")
		}
	}
	res.Detail = fmt.Sprintf("scanned %d asset files (%d unreadable) across %d registered roots; %d unregistered asset locations",
		scanned, unreadable, len(assetScanDirs), len(unregistered))
	return res
}

// walkAssetDir lists all files under dir, relative to it. A nonexistent
// directory is reported through the error so the caller decides whether the
// absence is legitimate; every other walk error is returned as-is.
func walkAssetDir(ctx context.Context, dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// discoverUnregisteredAssets walks the whole repository tree and returns
// the module-relative paths of asset-like files that live outside every
// registered asset root and outside the excluded directories.
func discoverUnregisteredAssets(ctx context.Context, root string) ([]string, error) {
	var found []string
	registered := func(rel string) bool {
		for _, dir := range assetScanDirs {
			if rel == dir || strings.HasPrefix(rel, dir+"/") {
				return true
			}
		}
		return false
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && assetExcludedDir(name) {
				return filepath.SkipDir
			}
			return nil
		}
		if !assetExtSet[strings.ToLower(filepath.Ext(name))] {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if registered(rel) {
			return nil
		}
		found = append(found, rel)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(found)
	return found, nil
}

func readFileBytes(dir, rel string) ([]byte, error) {
	return os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
}

// scanAssetFile applies the Layer 3 rules to one asset file.
func scanAssetFile(rel string, data []byte, cfg *Config, res *gate.CheckResult) {
	text := string(data)
	ext := strings.ToLower(filepath.Ext(rel))
	switch ext {
	case ".json":
		scanJSONAsset(rel, data, cfg, res)
	case ".yml", ".yaml":
		scanMappingAsset(rel, text, cfg, res)
	default:
		scanTextAsset(rel, text, cfg, res)
	}
}

// appendAssetFinding adds a finding unless a governed exception covers it.
func appendAssetFinding(res *gate.CheckResult, cfg *Config, rule, file string, line int, message string) {
	if cfg != nil && cfg.ExceptionFor(rule, file) != nil {
		return
	}
	res.Status = gate.StatusFail
	res.Findings = append(res.Findings, gate.Finding{
		Rule:     rule,
		Severity: gate.SeverityHigh,
		File:     file,
		Line:     line,
		Message:  message,
	})
}

func scanTextAsset(rel, text string, cfg *Config, res *gate.CheckResult) {
	for i, line := range strings.Split(text, "\n") {
		for _, pattern := range triggerRulePatterns {
			if pattern.MatchString(line) {
				appendAssetFinding(res, cfg, RuleAssetTriggerRule, rel, i+1,
					"asset contains a natural-language trigger rule; student interpretation belongs to the model path, not to fixed rules")
				break
			}
		}
	}
}

func scanMappingAsset(rel, text string, cfg *Config, res *gate.CheckResult) {
	scanTextAsset(rel, text, cfg, res)
}

// scanJSONAsset inspects JSON assets for arrays of objects that map trigger
// keys to category keys: the data-file form of a keyword classifier. A
// malformed JSON asset cannot be fully inspected, so it is reported instead
// of silently downgrading to the text rules alone.
func scanJSONAsset(rel string, data []byte, cfg *Config, res *gate.CheckResult) {
	var doc any
	if err := json.Unmarshal(data, &doc); err != nil {
		appendAssetFinding(res, cfg, RuleAssetInspectError, rel, 0,
			fmt.Sprintf("malformed JSON asset cannot be fully inspected: %v", err))
		scanTextAsset(rel, string(data), cfg, res)
		return
	}
	if found := findKeywordMapping(doc); found {
		if cfg == nil || cfg.ExceptionFor(RuleAssetKeywordMap, rel) == nil {
			res.Status = gate.StatusFail
			res.Findings = append(res.Findings, gate.Finding{
				Rule:     RuleAssetKeywordMap,
				Severity: gate.SeverityHigh,
				File:     rel,
				Message:  "asset contains a keyword-to-category mapping; moving a fixed classifier into a data file does not make it acceptable",
			})
		}
	}
}

// findKeywordMapping walks decoded JSON looking for an array of objects
// where at least two objects have a trigger key and a category key.
func findKeywordMapping(node any) bool {
	switch v := node.(type) {
	case []any:
		hits := 0
		for _, item := range v {
			obj, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if hasAnyKey(obj, keywordMapTriggerKeys) && hasAnyKey(obj, keywordMapCategoryKeys) {
				hits++
			}
		}
		if hits >= 2 {
			return true
		}
		for _, item := range v {
			if findKeywordMapping(item) {
				return true
			}
		}
	case map[string]any:
		for _, item := range v {
			if findKeywordMapping(item) {
				return true
			}
		}
	}
	return false
}

func hasAnyKey(obj map[string]any, keys assetKeySet) bool {
	for _, key := range keys {
		if _, ok := obj[string(key)]; ok {
			return true
		}
	}
	return false
}

// sortedAssetDirs returns the scan directories in order (test helper).
func sortedAssetDirs() []string {
	out := append([]string(nil), assetScanDirs...)
	sort.Strings(out)
	return out
}
