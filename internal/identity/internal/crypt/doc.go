// Package crypt implements the identity domain's field-level encryption:
// the AES-256-GCM envelope that seals external identity values and the
// HMAC-SHA256 blind index that makes exact-match lookup possible over them.
// It implements the encryption half of the "Identity and security"
// responsibility line's privacy enforcement for Stage 07.
//
// It does not own: the key material (the KEK and the index pepper are secrets
// that arrive through internal/secrets and are consumed only inside Use
// callbacks, never stored as plain fields), the record shapes
// (internal/identitymodel), or any storage mechanics.
//
// Only the Go standard library is used: crypto/aes, crypto/cipher,
// crypto/rand, crypto/hmac and crypto/sha256. The module graph grows by
// nothing. The one thing deliberately not built here is password hashing —
// operator login is deferred with the Argon2id parameters on record in the
// Stage 07 research.
//
// Key hierarchy: the 32-byte KEK is the root; one data key is derived per
// column class and key version with HMAC-SHA256 domain separation, so a
// rotation adds a version and never edits one, and a future KMS can sit
// behind the KEK step without touching this package's callers. The blind
// index uses its own pepper, separate from the KEK, because it serves a
// different property — deterministic lookup — and its compromise must not
// degrade the encryption or vice versa. Deterministic indexing leaks equality
// patterns; for per-student channel identifiers, equality linkage is the
// feature, not the leak. Documented, accepted, deliberate.
package crypt
