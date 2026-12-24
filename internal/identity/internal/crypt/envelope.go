package crypt

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"fmt"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
)

// Crypt fault codes, fixed technical identifiers.
const (
	codeNilMaterial    = "IDENT-KEY-NIL"
	codeShortMaterial  = "IDENT-KEY-SHORT"
	codeSealFailed     = "IDENT-KEY-SEAL"
	codeOpenFailed     = "IDENT-KEY-OPEN"
	codeShortSealed    = "IDENT-KEY-SEALED-SHORT"
	codeUnknownVersion = "IDENT-KEY-VERSION"
)

// Fault details, fixed technical strings that never carry key material or
// values.
const (
	detailNilMaterial    = "the key material is required; keys are secrets that arrive through the vault"
	detailShortMaterial  = "the key material must be exactly 32 bytes"
	detailSealFailed     = "the value could not be sealed: the platform's randomness source failed"
	detailOpenFailed     = "the sealed value did not open: the material was tampered with or the key is wrong"
	detailShortSealed    = "the sealed value is too short to carry a nonce and a tag"
	detailUnknownVersion = "the sealed value names a key version this key set does not hold"
)

// keyBytes is the one accepted key length: AES-256 and HMAC-SHA256 both take
// 32-byte keys, and a shorter key would be a weaker key.
const keyBytes = 32

// nonceBytes is the GCM nonce length.
const nonceBytes = 12

// versionOne is the first key version. Rotation adds versions; it never
// edits one.
const versionOne = 1

// Class names one column class whose values share a derived data key. It is
// a fixed technical vocabulary; a new class is a code change with review.
type Class string

// ClassExternalKey is the external identity value class: the phone numbers
// and platform identifiers that arrive with the channels (Stage 15).
const ClassExternalKey Class = "external-key"

// valid reports whether the class is one of the fixed values.
func (c Class) valid() bool {
	switch c {
	case ClassExternalKey:
		return true
	default:
		return false
	}
}

// KeySet holds the identity encryption keys: the key-encryption key and the
// blind-index pepper, both exactly 32 bytes, both arriving as vault secrets
// and wiped when the vault closes. The zero value is not usable; NewKeySet
// constructs it.
type KeySet struct {
	kek     []byte
	pepper  []byte
	version int
}

// NewKeySet validates and holds the two key materials. The materials are
// copied, so the caller may wipe its slices after construction; the copies
// live as long as the key set does and are never rendered.
func NewKeySet(kek []byte, pepper []byte) (*KeySet, error) {
	if len(kek) == 0 || len(pepper) == 0 {
		return nil, faults.New(faults.CategoryConfiguration, codeNilMaterial, detailNilMaterial)
	}
	if len(kek) != keyBytes || len(pepper) != keyBytes {
		return nil, faults.New(faults.CategoryConfiguration, codeShortMaterial, detailShortMaterial)
	}
	set := &KeySet{kek: append([]byte(nil), kek...), pepper: append([]byte(nil), pepper...), version: versionOne}
	return set, nil
}

// Version returns the current key version that Seal records on every value.
func (k *KeySet) Version() int { return k.version }

// deriveDataKey derives the data key for one column class and version with
// HMAC-SHA256 domain separation: class, version and a fixed label each get
// their own field, so no two classes or versions share a key and no length
// ambiguity exists between the fields.
func (k *KeySet) deriveDataKey(class Class, version int) []byte {
	mac := hmac.New(sha256.New, k.kek)
	mac.Write([]byte("waxprep-dek-v1"))
	mac.Write([]byte{0})
	mac.Write([]byte(class))
	mac.Write([]byte{0})
	fmt.Fprintf(mac, "%d", version)
	return mac.Sum(nil)
}

// Seal encrypts one value of one column class under the current key version,
// with a fresh random nonce, and returns the sealed value together with the
// key version the caller must record on the row. The sealed form is
// nonce || ciphertext || tag; the key version is not inside the sealed value
// because the row, not the value, carries it.
func (k *KeySet) Seal(class Class, value []byte) (sealed []byte, keyVersion int, err error) {
	if !class.valid() {
		return nil, 0, faults.New(faults.CategoryValidation, codeSealFailed, "the column class is not one of the fixed values")
	}
	block, err := aes.NewCipher(k.deriveDataKey(class, k.version))
	if err != nil {
		return nil, 0, faults.Wrap(err, faults.CategoryInternal, codeSealFailed, detailSealFailed)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, 0, faults.Wrap(err, faults.CategoryInternal, codeSealFailed, detailSealFailed)
	}
	nonce := make([]byte, nonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return nil, 0, faults.Wrap(err, faults.CategoryResource, codeSealFailed, detailSealFailed)
	}
	sealed = gcm.Seal(nonce, nonce, value, nil)
	return sealed, k.version, nil
}

// Open decrypts one sealed value of one column class recorded with the given
// key version. A tampered value, a wrong key or an unknown version fails
// closed with a fault whose detail never echoes the material.
func (k *KeySet) Open(class Class, sealed []byte, keyVersion int) ([]byte, error) {
	if !class.valid() {
		return nil, faults.New(faults.CategoryValidation, codeOpenFailed, "the column class is not one of the fixed values")
	}
	if keyVersion < versionOne || keyVersion > k.version {
		return nil, faults.New(faults.CategoryConfiguration, codeUnknownVersion, detailUnknownVersion)
	}
	if len(sealed) < nonceBytes+1 {
		return nil, faults.New(faults.CategoryValidation, codeShortSealed, detailShortSealed)
	}
	block, err := aes.NewCipher(k.deriveDataKey(class, keyVersion))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeOpenFailed, detailOpenFailed)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeOpenFailed, detailOpenFailed)
	}
	nonce, ciphertext := sealed[:nonceBytes], sealed[nonceBytes:]
	value, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, faults.New(faults.CategoryAuthentication, codeOpenFailed, detailOpenFailed)
	}
	return value, nil
}

// DeriveTokenKey returns the domain-separated HMAC key for the internal
// token authority. It is derived from the same root as the data keys but
// under its own label, so no data key, no blind index and no token can ever
// verify another's material. The slice leaves this package exactly once, to
// the identity tree's token authority, and never beyond it.
func (k *KeySet) DeriveTokenKey() []byte {
	mac := hmac.New(sha256.New, k.kek)
	mac.Write([]byte("waxprep-token-v1"))
	mac.Write([]byte{0})
	return mac.Sum(nil)
}

// BlindIndex computes the deterministic HMAC-SHA256 index of one external
// identity value under the pepper: the only queryable form of the value.
// Two students with the same channel identifier produce the same index —
// equality is the feature — and nothing about the value can be recovered
// from the index.
func (k *KeySet) BlindIndex(key identitymodel.ExternalKey) (identitymodel.BlindIndex, error) {
	var index identitymodel.BlindIndex
	err := key.With(func(raw string) error {
		mac := hmac.New(sha256.New, k.pepper)
		mac.Write([]byte("waxprep-blind-index-v1"))
		mac.Write([]byte{0})
		mac.Write([]byte(raw))
		copy(index[:], mac.Sum(nil))
		return nil
	})
	if err != nil {
		return identitymodel.BlindIndex{}, faults.Wrap(err, faults.CategoryValidation, codeOpenFailed, "the external identity value is not usable")
	}
	return index, nil
}
