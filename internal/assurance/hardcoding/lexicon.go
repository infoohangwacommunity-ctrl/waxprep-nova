// Package hardcoding implements Layer 2 of the universal hardcoding
// detector: type-aware structural and data-flow analysis of Go source. It
// investigates how information influences decisions, not merely which words
// appear in the source.
//
// Two complementary engines run over every package in the module:
//
//   - a taint engine: values of the opaque provenance types (and every string
//     derived from them, across function and package boundaries) are tracked,
//     and any decision predicate over such a value is a finding;
//   - a structural engine: vocabulary collections, word-keyed dispatch maps,
//     word-alternation regular expressions, encoded vocabularies, hash-keyed
//     tables and test-literal leaks are findings even without a provenance
//     type, so a rogue package handling student text as plain strings is
//     still caught.
//
// The package implements the Stage 02 assurance responsibility
// (docs/ROADMAP.md, Stage 02). It is engineering infrastructure, not a
// product component, and it does not decide what students mean.
package hardcoding

import (
	"encoding/base64"
	"encoding/hex"
	"strings"
	"unicode"
	"unicode/utf8"
)

// minVocabulary is the number of word-like literals in one collection that
// turns the collection into a suspected fixed vocabulary.
const minVocabulary = 4

// isWordLike reports whether s reads as natural-language content rather than
// a technical token. Technical tokens contain digits, hyphens, slashes or
// formatting markers, and are legitimate protocol values; a lone ".json" is
// as technical as "Content-Type". Letters, spaces and apostrophes suggest
// natural language, and sentence punctuation (comma, period, exclamation,
// question mark) qualifies only inside a multi-word phrase, so dotted
// file extensions and versioned tokens stay technical.
func isWordLike(s string) bool {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) < 2 || len(runes) > 40 {
		return false
	}
	letters := 0
	spaces := 0
	for _, r := range runes {
		switch {
		case unicode.IsLetter(r):
			letters++
		case r == ' ':
			spaces++
		case r == '\'', r == '’':
			// apostrophes appear in single words too
		case r == ',', r == '.', r == '!', r == '?':
			// sentence punctuation requires a phrase around it
			if spaces == 0 {
				return false
			}
		default:
			return false
		}
	}
	return letters >= 2
}

// isHexLike reports whether s is a plausible hash literal: 32, 40 or 64
// hexadecimal characters, the lengths of MD5, SHA-1 and SHA-256 output.
func isHexLike(s string) bool {
	if len(s) != 32 && len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// printableString renders a byte slice as a string when every byte is a
// printable ASCII character, reporting whether it qualifies. Hidden word
// lists are sometimes stored as byte slices.
func printableString(b []byte) (string, bool) {
	if len(b) == 0 {
		return "", false
	}
	var sb strings.Builder
	for _, c := range b {
		if c < 32 || c > 126 {
			return "", false
		}
		sb.WriteByte(c)
	}
	return sb.String(), true
}

// decodesToWords reports whether lit is a base64 or hex literal whose decoded
// value reads as natural language: either one word-like phrase or at least two
// word-like parts.
func decodesToWords(lit string) bool {
	for _, decode := range []func(string) ([]byte, error){
		base64.StdEncoding.DecodeString,
		func(s string) ([]byte, error) { return hex.DecodeString(s) },
	} {
		if decoded, err := decode(lit); err == nil {
			if s, ok := printableString(decoded); ok {
				if isWordLike(s) || countWordLike(splitWords(s)) >= 2 {
					return true
				}
			}
		}
	}
	return false
}

func splitWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || r == '|' || r == '\n' || r == '\t'
	})
}

func countWordLike(parts []string) int {
	n := 0
	for _, p := range parts {
		if isWordLike(p) {
			n++
		}
	}
	return n
}

// wordAlternations reports how many word-like alternatives a regular
// expression pattern contains, e.g. "confused|lost|stuck" reports 3.
func wordAlternations(pattern string) int {
	if !utf8.ValidString(pattern) {
		return 0
	}
	count := 0
	for _, alt := range strings.Split(pattern, "|") {
		if isWordLike(stripRegexSyntax(alt)) {
			count++
		}
	}
	return count
}

// stripRegexSyntax removes common regular-expression metacharacters so the
// remaining literal text can be judged for word-likeness.
func stripRegexSyntax(s string) string {
	var sb strings.Builder
	for _, r := range s {
		switch r {
		case '.', '*', '+', '?', '(', ')', '[', ']', '{', '}', '^', '$', '\\', '/':
			continue
		default:
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

// envVarHasTestToken reports whether an environment variable name carries the
// standalone token TEST or CI, so protocol names like SPECIFIC or CITRUS do
// not match while WAX_TEST_MODE does.
func envVarHasTestToken(name string) bool {
	for _, part := range strings.FieldsFunc(name, func(r rune) bool {
		return r == '_' || r == '-'
	}) {
		switch envToken(part) {
		case tokenTest, tokenCI, tokenGoTest:
			return true
		}
	}
	return false
}

// naturalLanguageSentence reports whether s looks like natural-language prose
// long enough to carry instructions, used by the asset scanner heuristics.
func naturalLanguageSentence(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) < 20 || len(s) > 400 {
		return false
	}
	words := strings.Fields(s)
	if len(words) < 4 {
		return false
	}
	return true
}
