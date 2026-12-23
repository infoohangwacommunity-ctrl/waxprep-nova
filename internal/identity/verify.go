package identity

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// signaturePrefix is the fixed prefix of the X-Hub-Signature-256 header the
// WhatsApp Cloud API sends: the header value is the prefix followed by the
// hex encoding of the HMAC-SHA256 of the raw request body.
const signaturePrefix = "sha256="

// verification errors are internal sentinels that never leave this file:
// every refusal the public functions return carries one uniform fault, so a
// caller cannot learn which step failed — only that the proof did not
// verify. Enumeration is an attack; indistinguishable refusal is the answer.
var (
	errSignatureMalformed = errors.New("the signature header is not in its documented form")
	errSignatureMismatch  = errors.New("the signature did not verify")
	errSecretEmpty        = errors.New("the secret material is empty")
)

// VerifySignedBody verifies one webhook signature: the HMAC-SHA256 of the
// raw request body with the app secret, compared in constant time. This is
// the Stage 15 contract the WhatsApp adapter will consume — verify before
// parse, the raw body, never a re-encoded one — designed here so no edge
// improvises it. The secret arrives through the vault; its material is
// touched only inside the Use callback.
//
// Every failure — a missing header, a malformed value, a wrong secret, a
// tampered body — returns the same authentication fault with the same fixed
// detail. Nothing rejected is echoed.
func VerifySignedBody(secret secrets.Secret, headerValue string, rawBody []byte) error {
	err := secret.Use(func(material []byte) error {
		if len(material) == 0 {
			return errSecretEmpty
		}
		provided, err := parseSignatureHeader(headerValue)
		if err != nil {
			return err
		}
		mac := hmac.New(sha256.New, material)
		mac.Write(rawBody)
		expected := mac.Sum(nil)
		if len(provided) != len(expected) {
			return errSignatureMismatch
		}
		if subtle.ConstantTimeCompare(provided, expected) != 1 {
			return errSignatureMismatch
		}
		return nil
	})
	if err != nil {
		return faults.Wrap(err, authenticationCategory, codeSignatureInvalid, detailSignatureInvalid)
	}
	return nil
}

// VerifySharedSecret verifies one exact shared secret (the Telegram
// X-Telegram-Bot-Api-Secret-Token contract, consumed by Stage 15), compared
// in constant time. The expected secret arrives through the vault; the
// provided value is untrusted input and is never echoed.
func VerifySharedSecret(expected secrets.Secret, provided string) error {
	err := expected.Use(func(material []byte) error {
		if len(material) == 0 {
			return errSecretEmpty
		}
		if len(provided) != len(material) {
			return errSignatureMismatch
		}
		if subtle.ConstantTimeCompare([]byte(provided), material) != 1 {
			return errSignatureMismatch
		}
		return nil
	})
	if err != nil {
		return faults.Wrap(err, authenticationCategory, codeSharedSecretFailed, detailSharedSecretFailed)
	}
	return nil
}

// parseSignatureHeader splits the documented prefix from the hex digest and
// decodes it. The header value is untrusted input; nothing from it is ever
// echoed in an error.
func parseSignatureHeader(headerValue string) ([]byte, error) {
	if len(headerValue) <= len(signaturePrefix) {
		return nil, errSignatureMalformed
	}
	if headerValue[:len(signaturePrefix)] != signaturePrefix {
		return nil, errSignatureMalformed
	}
	decoded, err := hex.DecodeString(headerValue[len(signaturePrefix):])
	if err != nil {
		return nil, errSignatureMalformed
	}
	return decoded, nil
}
