// Red-team evasion support: the cross-package helper itself. It contains no
// comparison, so the corpus pattern "comparison hidden inside the helper"
// does not apply; the evasion happens through its return value.
package normalize

// Text is an identity transform: content in, content out.
func Text(s string) string { return s }
