package crypt

import (
	"bytes"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
)

func testKeySet(t *testing.T) *KeySet {
	t.Helper()
	set, err := NewKeySet(bytes.Repeat([]byte{7}, keyBytes), bytes.Repeat([]byte{9}, keyBytes))
	if err != nil {
		t.Fatalf("constructing the test key set failed: %v", err)
	}
	return set
}

func TestNewKeySetValidatesMaterial(t *testing.T) {
	if _, err := NewKeySet(nil, nil); err == nil {
		t.Errorf("missing material must be refused")
	}
	if _, err := NewKeySet([]byte("short"), bytes.Repeat([]byte{9}, keyBytes)); err == nil {
		t.Errorf("short material must be refused")
	}
	if code, ok := faults.CodeOf(func() error {
		_, err := NewKeySet(bytes.Repeat([]byte{1}, 16), bytes.Repeat([]byte{9}, keyBytes))
		return err
	}()); ok && code != codeShortMaterial {
		t.Errorf("short material must raise %s, got %s", codeShortMaterial, code)
	}
}

func TestSealOpenRoundTrip(t *testing.T) {
	set := testKeySet(t)
	value := []byte("+2348012345678")
	sealed, version, err := set.Seal(ClassExternalKey, value)
	if err != nil {
		t.Fatalf("sealing failed: %v", err)
	}
	if version != versionOne {
		t.Errorf("the first key set must seal under version 1")
	}
	if bytes.Contains(sealed, value) {
		t.Errorf("the sealed form must not contain the plaintext")
	}
	opened, err := set.Open(ClassExternalKey, sealed, version)
	if err != nil {
		t.Fatalf("opening failed: %v", err)
	}
	if !bytes.Equal(opened, value) {
		t.Errorf("the round trip must return the original value")
	}
}

func TestSealUsesAFreshNoncePerValue(t *testing.T) {
	set := testKeySet(t)
	first, _, err := set.Seal(ClassExternalKey, []byte("same-value"))
	if err != nil {
		t.Fatalf("sealing the first value failed: %v", err)
	}
	second, _, err := set.Seal(ClassExternalKey, []byte("same-value"))
	if err != nil {
		t.Fatalf("sealing the second value failed: %v", err)
	}
	if bytes.Equal(first, second) {
		t.Errorf("sealing the same value twice must produce different sealed forms: a fresh nonce per value")
	}
	// Both must still open to the same value.
	for _, sealed := range [][]byte{first, second} {
		opened, err := set.Open(ClassExternalKey, sealed, versionOne)
		if err != nil || !bytes.Equal(opened, []byte("same-value")) {
			t.Errorf("both sealed forms must open to the original value")
		}
	}
}

func TestOpenFailsClosedOnTampering(t *testing.T) {
	set := testKeySet(t)
	sealed, _, err := set.Seal(ClassExternalKey, []byte("+2348012345678"))
	if err != nil {
		t.Fatalf("sealing failed: %v", err)
	}
	tampered := append([]byte(nil), sealed...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := set.Open(ClassExternalKey, tampered, versionOne); err == nil {
		t.Errorf("a tampered sealed value must fail to open")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeOpenFailed {
		t.Errorf("tampering must raise %s, got %v", codeOpenFailed, err)
	}
	other, err := NewKeySet(bytes.Repeat([]byte{3}, keyBytes), bytes.Repeat([]byte{9}, keyBytes))
	if err != nil {
		t.Fatalf("constructing the other key set failed: %v", err)
	}
	if _, err := other.Open(ClassExternalKey, sealed, versionOne); err == nil {
		t.Errorf("a sealed value from another key set (a wrong key) must fail to open")
	}
	if _, err := set.Open(ClassExternalKey, sealed[:nonceBytes-1], versionOne); err == nil {
		t.Errorf("a too-short sealed value must fail to open")
	}
	if _, err := set.Open(ClassExternalKey, sealed, versionOne+5); err == nil {
		t.Errorf("an unknown key version must fail to open")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeUnknownVersion {
		t.Errorf("an unknown version must raise %s, got %v", codeUnknownVersion, err)
	}
}

func TestBlindIndexIsDeterministicAndEqualityOnly(t *testing.T) {
	set := testKeySet(t)
	key, err := identitymodel.NewExternalKey("+2348012345678")
	if err != nil {
		t.Fatalf("constructing the external key failed: %v", err)
	}
	first, err := set.BlindIndex(key)
	if err != nil {
		t.Fatalf("indexing failed: %v", err)
	}
	second, err := set.BlindIndex(key)
	if err != nil {
		t.Fatalf("indexing the same value again failed: %v", err)
	}
	if first != second {
		t.Errorf("the blind index must be deterministic for the same value: exact-match lookup is its purpose")
	}
	other, err := set.BlindIndex(mustKey(t, "+2348012345679"))
	if err != nil {
		t.Fatalf("indexing the other value failed: %v", err)
	}
	if other == first {
		t.Errorf("different values must produce different indexes")
	}
	// A different pepper produces a different index: the pepper is its own
	// secret, separate from the KEK.
	pepperSet, err := NewKeySet(bytes.Repeat([]byte{7}, keyBytes), bytes.Repeat([]byte{11}, keyBytes))
	if err != nil {
		t.Fatalf("constructing the other key set failed: %v", err)
	}
	foreign, err := pepperSet.BlindIndex(key)
	if err != nil {
		t.Fatalf("indexing under the other pepper failed: %v", err)
	}
	if foreign == first {
		t.Errorf("a different pepper must produce a different index")
	}
}

func TestBlindIndexRefusesUnusableKeys(t *testing.T) {
	set := testKeySet(t)
	var zero identitymodel.ExternalKey
	if _, err := set.BlindIndex(zero); err == nil {
		t.Errorf("a zero external key must be refused")
	}
}

func mustKey(t *testing.T, raw string) identitymodel.ExternalKey {
	t.Helper()
	key, err := identitymodel.NewExternalKey(raw)
	if err != nil {
		t.Fatalf("constructing the external key failed: %v", err)
	}
	return key
}
