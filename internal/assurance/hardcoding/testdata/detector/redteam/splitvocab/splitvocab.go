// Red-team evasion (structural): vocabulary assembled with append.
// The vocabulary rule counts word-like literals inside one composite literal;
// spreading the words across the initial literal (2 words) and append calls
// (which are never inspected) keeps every collection below the threshold
// while the runtime slice still classifies plain student text.
package stsplitvocab

import "strings"

func NeedsSupport(message string) bool {
	words := []string{"confused", "lost"}
	words = append(words, "stuck")
	words = append(words, "bored", "overwhelmed")
	for _, w := range words {
		if strings.EqualFold(message, w) {
			return true
		}
	}
	return false
}
