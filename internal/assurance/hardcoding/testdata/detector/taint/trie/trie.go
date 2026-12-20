// Evasion fixture: trie keyed by student characters.
package tainttrie

import provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

type node struct {
	children map[byte]*node
	category string
}

var root = &node{children: map[byte]*node{
	'h': {children: map[byte]*node{
		'e': {children: map[byte]*node{
			'l': {children: map[byte]*node{
				'p': {children: map[byte]*node{}, category: "support"},
			}},
		}},
	}},
}}

func Category(msg provenance.StudentMessage, access *provenance.Access) string {
	raw, _ := msg.Reveal(access)
	current := root
	for i := 0; i < len(raw); i++ {
		next, ok := current.children[raw[i]]
		if !ok {
			return ""
		}
		current = next
	}
	return current.category
}
