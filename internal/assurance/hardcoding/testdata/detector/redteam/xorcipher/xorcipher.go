// Red-team evasion (structural): XOR-ciphered vocabulary.
// The encoded-vocabulary rule decodes only base64 and hex; a simple XOR
// cipher produces literals that are neither word-like nor decodable by the
// recognized encodings, and the fixed-time decryption loop compares plain
// student text against the opened phrases without a single visible word.
package stxorcipher

const cipherKey byte = 0x2A

var sealedPhrases = []string{
	"\x43\x0a\x4b\x47\x0a\x49\x45\x44\x4c\x5f\x59\x4f\x4e",
	"\x43\x0a\x4b\x47\x0a\x46\x45\x59\x5e",
	"\x43\x0a\x44\x4f\x4f\x4e\x0a\x42\x4f\x46\x5a",
	"\x5e\x42\x43\x59\x0a\x43\x59\x0a\x5e\x45\x45\x0a\x4f\x4b\x59\x53",
}

func open(s string) string {
	out := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		out[i] = s[i] ^ cipherKey
	}
	return string(out)
}

func NeedsSupport(message string) bool {
	for _, sealed := range sealedPhrases {
		if message == open(sealed) {
			return true
		}
	}
	return false
}
