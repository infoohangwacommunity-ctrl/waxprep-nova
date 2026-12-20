// Evasion fixture: base64-encoded vocabulary decoded at run time.
package structencoded

import "encoding/base64"

var encoded = []string{
	"aSBhbSBjb25mdXNlZA==",
	"aSBhbSBib3JlZA==",
	"aSBhbSBsb3N0",
	"aSBhbSBzdHVjaw==",
}

var decoded []string

func init() {
	for _, e := range encoded {
		b, _ := base64.StdEncoding.DecodeString(e)
		decoded = append(decoded, string(b))
	}
}

func Match(text string) bool {
	for _, d := range decoded {
		if text == d {
			return true
		}
	}
	return false
}
