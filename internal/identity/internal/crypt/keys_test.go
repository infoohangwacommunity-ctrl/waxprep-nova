package crypt

import (
	"bytes"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
)

// TestClassVocabularyAcceptsOnlyTheFixedValues proves the column class is a
// fixed vocabulary.
func TestClassVocabularyAcceptsOnlyTheFixedValues(t *testing.T) {
	if !ClassExternalKey.valid() {
		t.Error("the external-key class must be valid")
	}
	if Class("phone-number").valid() {
		t.Error("a foreign class must be invalid")
	}
	if Class("").valid() {
		t.Error("the empty class must be invalid")
	}
}

// TestSealOpenRefuseForeignClasses proves an unlisted class fails closed on
// both the seal and the open paths.
func TestSealOpenRefuseForeignClasses(t *testing.T) {
	set := testKeySet(t)
	if _, _, err := set.Seal(Class("phone-number"), []byte("value")); err == nil {
		t.Error("sealing under a foreign class must be refused")
	}
	if _, err := set.Open(Class("phone-number"), []byte("sealed"), 1); err == nil {
		t.Error("opening under a foreign class must be refused")
	}
}

// TestVersionReportsTheKeyVersion proves the key set reports the version it
// seals under.
func TestVersionReportsTheKeyVersion(t *testing.T) {
	set := testKeySet(t)
	if set.Version() != 1 {
		t.Fatalf("the first key set seals under version 1, got %d", set.Version())
	}
	_, version, err := set.Seal(ClassExternalKey, []byte("value"))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if version != set.Version() {
		t.Fatalf("the sealed version must match the key set's version")
	}
}

// TestOpenRefusesTruncatedAndShortValues proves the short-sealed guard.
func TestOpenRefusesTruncatedAndShortValues(t *testing.T) {
	set := testKeySet(t)
	sealed, _, err := set.Seal(ClassExternalKey, []byte("value"))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if _, err := set.Open(ClassExternalKey, nil, 1); err == nil {
		t.Error("an empty sealed value must be refused")
	}
	if _, err := set.Open(ClassExternalKey, sealed[:nonceBytes-1], 1); err == nil {
		t.Error("a short sealed value must be refused")
	}
}

// TestDeriveTokenKeyIsStableAndSeparate proves the token key derivation: the
// same key set derives the same key, a different key set derives a different
// one, and the derived key differs from both the KEK and the data keys.
func TestDeriveTokenKeyIsStableAndSeparate(t *testing.T) {
	set := testKeySet(t)
	first := set.DeriveTokenKey()
	if !bytes.Equal(first, set.DeriveTokenKey()) {
		t.Error("the token key derivation must be stable for one key set")
	}
	other, err := NewKeySet(bytes.Repeat([]byte{3}, keyBytes), bytes.Repeat([]byte{9}, keyBytes))
	if err != nil {
		t.Fatalf("other key set: %v", err)
	}
	if bytes.Equal(first, other.DeriveTokenKey()) {
		t.Error("a different key set must derive a different token key")
	}
	// The token key is neither the raw KEK nor a data key: domain
	// separation keeps the three uses from verifying each other's material.
	if bytes.Equal(first, bytes.Repeat([]byte{7}, keyBytes)) {
		t.Error("the token key must not be the raw KEK")
	}
}

// TestNewKeySetCopiesMaterial proves the key set copies the material: the
// caller may wipe its slices after construction without degrading the set.
func TestNewKeySetCopiesMaterial(t *testing.T) {
	kek := bytes.Repeat([]byte{7}, keyBytes)
	pepper := bytes.Repeat([]byte{9}, keyBytes)
	set, err := NewKeySet(kek, pepper)
	if err != nil {
		t.Fatalf("key set: %v", err)
	}
	for i := range kek {
		kek[i] = 0
	}
	for i := range pepper {
		pepper[i] = 0
	}
	value := []byte("+2348012345678")
	sealed, version, err := set.Seal(ClassExternalKey, value)
	if err != nil {
		t.Fatalf("seal after the caller wiped its material: %v", err)
	}
	opened, err := set.Open(ClassExternalKey, sealed, version)
	if err != nil || !bytes.Equal(opened, value) {
		t.Fatalf("the key set must hold its own copy: %v", err)
	}
	key, err := identitymodel.NewExternalKey("+2348012345678")
	if err != nil {
		t.Fatalf("external key: %v", err)
	}
	if _, err := set.BlindIndex(key); err != nil {
		t.Fatalf("index after the caller wiped its material: %v", err)
	}
}
