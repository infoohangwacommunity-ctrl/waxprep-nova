package sample

import "encoding/base64"

func hidden() []byte {
	_, _ = base64.StdEncoding.DecodeString("aGVsbG8=")
	return []byte{'h', 'e', 'l', 'l', 'o'}
}
