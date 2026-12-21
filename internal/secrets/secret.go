// Package secrets owns the secure handling, acquisition, representation and
// release of credential material: the responsibility line "Secrets and
// credentials: owns how credential material is obtained, represented and
// consumed; its values cannot escape through ordinary logging, errors or
// serialization" in docs/ARCHITECTURE.md.
//
// It does not own: configuration (a secret's location is configuration; the
// material itself is a secret), or the decision of which component may use
// which credential (consumers scope themselves through Requirement and
// Scope).
//
// The representation rules are enforced by construction:
//   - String, GoString, MarshalJSON, MarshalText and LogValue all render a
//     redacted marker, never the material;
//   - the material leaves the type only inside Use, which hands an
//     independent temporary copy to a consumer function and clears that copy
//     the moment the callback returns; there is no accessor that returns the
//     bytes as a slice or string;
//   - constructors and loading errors never include file contents.
package secrets

import (
	"fmt"
	"log/slog"
)

// RedactedMarker is the fixed technical token every representation of a
// secret renders instead of its material.
const RedactedMarker = "[redacted secret]"

// Secret is opaque credential material with a name. It is safe to store,
// print, log, marshal and compare; every rendered representation is
// redacted. The zero value is an unnamed empty secret and is not a credential
// a consumer can use by accident.
type Secret struct {
	name     string
	material []byte
}

// New constructs a secret. The material is copied once into the secret's own
// buffer so the caller cannot retain a second reference it believes to be
// owned elsewhere.
func New(name string, material []byte) Secret {
	owned := make([]byte, len(material))
	copy(owned, material)
	return Secret{name: name, material: owned}
}

// Name returns the secret's name, which is operational metadata and safe to
// print.
func (s Secret) Name() string { return s.name }

// Size returns the length of the material without exposing it.
func (s Secret) Size() int { return len(s.material) }

// String returns the redacted representation.
func (s Secret) String() string { return RedactedMarker }

// GoString returns the redacted representation for the %#v verb.
func (s Secret) GoString() string { return RedactedMarker }

// Format keeps every printf verb redacted, so fmt.Sprintf("%v", secret),
// fmt.Sprintf("%+v", secret) and friends cannot leak the material.
func (s Secret) Format(f fmt.State, verb rune) {
	fmt.Fprint(f, RedactedMarker)
}

// MarshalJSON keeps accidental serialisation redacted and still useful:
// the document carries the name only.
func (s Secret) MarshalJSON() ([]byte, error) {
	return fmt.Appendf(nil, `{"name":%q,"material":%q}`, s.name, RedactedMarker), nil
}

// MarshalText keeps the redacted representation when the secret is encoded
// as text or placed in a map.
func (s Secret) MarshalText() ([]byte, error) {
	return []byte(RedactedMarker), nil
}

// LogValue renders the redacted representation for structured logging.
func (s Secret) LogValue() slog.Value { return slog.StringValue(RedactedMarker) }

// Use hands the material to the consumer function and returns its error.
// This is the only path by which the material can be consumed, and every use
// is an explicit, greppable statement of intent.
//
// The consumer never receives the secret's own buffer: it receives an
// independent temporary copy that is cleared the moment the callback
// returns. A consumer that retains the slice therefore sees zeroes, and a
// consumer that writes into the slice cannot alter the secret or any of its
// copies.
//
// Go cannot stop a consumer that deliberately makes a further copy inside
// the callback or converts the buffer to a string; that is a limit of the
// language, not of this type. What the type guarantees is that no *casual*
// escape exists: nothing short of a deliberate copy inside the callback can
// hold the material after Use returns.
func (s Secret) Use(fn func(material []byte) error) error {
	if len(s.material) == 0 {
		// An empty secret has no material to copy; the consumer observes the
		// same empty buffer a copy would carry.
		return fn(nil)
	}
	scratch := make([]byte, len(s.material))
	copy(scratch, s.material)
	defer wipeBytes(scratch)
	return fn(scratch)
}

// Equal reports whether two secrets carry the same name and material. The
// comparison is constant-time over the material so it does not become a
// timing oracle.
func (s Secret) Equal(other Secret) bool {
	if s.name != other.name || len(s.material) != len(other.material) {
		return false
	}
	var diff byte
	for i := range s.material {
		diff |= s.material[i] ^ other.material[i]
	}
	return diff == 0
}

// Wipe zeroes the material in place. Go cannot promise that no other copy
// ever existed (the garbage collector, string interning and copies during
// construction make absolute erasure impossible to promise), but the secret
// owns this buffer and clears it on demand. The secret is unusable afterwards.
func (s *Secret) Wipe() {
	wipeBytes(s.material)
	s.material = nil
}

// wipeBytes zeroes a buffer in place so the bytes cannot survive the
// buffer's own lifetime. It is the one erasure primitive the package uses,
// for both a single secret and the temporary copies Use hands out.
func wipeBytes(buf []byte) {
	for i := range buf {
		buf[i] = 0
	}
}
