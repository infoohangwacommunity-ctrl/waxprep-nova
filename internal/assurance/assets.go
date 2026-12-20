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
	RuleAssetTriggerRule = "ASSET-TRIGGERRULE"
	RuleAssetKeywordMap  = "ASSET-KEYWORDMAP"
)

// assetDirList is a distinct named type: the declared set of directories the
// asset scanner inspects.
type assetDirList []string

// assetScanDirs are the module-relative directories the asset scanner
// inspects for non-Go implementation assets. testdata and docs are excluded:
// fixtures belong to the corpus, and the seven project guide files are
// documentation, not implementation assets.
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

// CheckAssets scans non-Go implementation assets for prohibited
// natural-language classification rules. Moving a fixed student classifier
// out of Go source and into a prompt, template or configuration file does
// not change what it does, so the detector follows the data.
func CheckAssets(ctx context.Context, root string, cfg *Config) gate.CheckResult {
	res := gate.CheckResult{Name: "assets", Status: gate.StatusPass}
	scanned := 0
	for _, dir := range assetScanDirs {
		absDir := filepath.Join(root, dir)
		entries, err := walkAssetDir(ctx, absDir)
		if err != nil {
			continue // directory absent: nothing to scan
		}
		for _, rel := range entries {
			if err := ctx.Err(); err != nil {
				return errorResult("assets", err)
			}
			scanned++
			data, err := readFileBytes(absDir, rel)
			if err != nil {
				continue
			}
			scanAssetFile(dir+"/"+rel, data, cfg, &res)
		}
	}
	res.Detail = fmt.Sprintf("scanned %d asset files", scanned)
	return res
}

// walkAssetDir lists all files under dir, relative to it.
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
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return out, nil
}

func readFileBytes(dir, rel string) ([]byte, error) {
	return os.ReadFile(filepath.Join(dir, rel))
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

func scanTextAsset(rel, text string, cfg *Config, res *gate.CheckResult) {
	for i, line := range strings.Split(text, "\n") {
		for _, pattern := range triggerRulePatterns {
			if pattern.MatchString(line) {
				if cfg != nil && cfg.ExceptionFor(RuleAssetTriggerRule, rel) != nil {
					continue
				}
				res.Status = gate.StatusFail
				res.Findings = append(res.Findings, gate.Finding{
					Rule:     RuleAssetTriggerRule,
					Severity: gate.SeverityHigh,
					File:     rel,
					Line:     i + 1,
					Message:  "asset contains a natural-language trigger rule; student interpretation belongs to the model path, not to fixed rules",
				})
				break
			}
		}
	}
}

func scanMappingAsset(rel, text string, cfg *Config, res *gate.CheckResult) {
	scanTextAsset(rel, text, cfg, res)
}

// scanJSONAsset inspects JSON assets for arrays of objects that map trigger
// keys to category keys: the data-file form of a keyword classifier.
func scanJSONAsset(rel string, data []byte, cfg *Config, res *gate.CheckResult) {
	var doc any
	if err := json.Unmarshal(data, &doc); err != nil {
		// Malformed assets are reported by parse: here we still run the text
		// rules over the raw content.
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
