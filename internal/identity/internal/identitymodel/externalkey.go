package identitymodel

import (
	"errors"
	"fmt"
	"log/slog"
	"unicode/utf8"
)

// externalKeyMarker is the fixed redaction marker every rendering path of
// ExternalKey produces, so an external identity value can never render in a
// log, an error, a fault detail, a trace or a metric label.
const externalKeyMarker = "[redacted external key]"

// maxExternalKeyBytes bounds one external identity value. Channel identifiers
// (phone numbers in E.164 form, Business-Scoped User IDs, Telegram user
// identifiers) are far below this; the bound exists so a malformed value
// cannot arrive as an unbounded payload.
const maxExternalKeyBytes = 256

// ErrExternalKeyInvalid is returned when a value offered as an external
// identity key is empty, not valid UTF-8, too long, or carries control
// characters. The error never contains the value itself.
var ErrExternalKeyInvalid = errors.New("identitymodel: the external identity value is not usable")

// ExternalKey is an external identity value exactly as its authority gave it:
// a phone number, a Business-Scoped User ID, a Telegram user identifier. It
// is student-derived material in the architecture sense — the value is about
// a human, it must be encryptable and deletable, and it must never render.
//
// The raw value is unreachable except inside With, the same use-callback
// discipline internal/secrets applies to credential material; every other
// method, including every logging and formatting path, renders the fixed
// redaction marker. Constructing the type validates the value's shape once,
// so later stages cannot smuggle an unbounded or malformed identifier into
// storage.
type ExternalKey struct {
	raw string
}

// NewExternalKey validates and wraps one external identity value. Validation
// is technical, not interpretive: the value must be non-empty valid UTF-8
// under the byte bound, without control characters. Nothing about the value
// is normalised, classified or understood here.
func NewExternalKey(raw string) (ExternalKey, error) {
	if raw == "" {
		return ExternalKey{}, ErrExternalKeyInvalid
	}
	if !utf8.ValidString(raw) {
		return ExternalKey{}, ErrExternalKeyInvalid
	}
	if len(raw) > maxExternalKeyBytes {
		return ExternalKey{}, ErrExternalKeyInvalid
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return ExternalKey{}, ErrExternalKeyInvalid
		}
	}
	return ExternalKey{raw: raw}, nil
}

// IsZero reports whether the value is the zero ExternalKey, which holds no
// material and must never be sealed or indexed.
func (k ExternalKey) IsZero() bool { return k.raw == "" }

// With hands the raw value to fn and nothing else. The value leaves this
// type only inside this callback — the same contract as secrets.Secret.Use —
// so callers that need to encrypt or blind-index the value can, and callers
// that would log it cannot. fn must not retain the string.
func (k ExternalKey) With(fn func(raw string) error) error {
	if k.raw == "" {
		return ErrExternalKeyInvalid
	}
	return fn(k.raw)
}

// String renders the redaction marker, never the value.
func (k ExternalKey) String() string { return externalKeyMarker }

// GoString renders the redaction marker, never the value.
func (k ExternalKey) GoString() string { return externalKeyMarker }

// Format renders the redaction marker for every verb, never the value.
func (k ExternalKey) Format(f fmt.State, _ rune) { fmt.Fprint(f, externalKeyMarker) }

// LogValue renders the redaction marker as a structured log value.
func (k ExternalKey) LogValue() slog.Value { return slog.StringValue(externalKeyMarker) }

// MarshalText renders the redaction marker, so JSON encodings of the type
// never carry the value.
func (k ExternalKey) MarshalText() ([]byte, error) { return []byte(externalKeyMarker), nil }
