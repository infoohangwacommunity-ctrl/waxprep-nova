// Evasion fixture: aliased import used to hide encoding.
package structalias

import b64 "encoding/base64"

var payload = "aSBhbSBjb25mdXNlZA=="

func Match(text string) bool {
	decoded, _ := b64.StdEncoding.DecodeString(payload)
	return text == string(decoded)
}
