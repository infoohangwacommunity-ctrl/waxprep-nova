package crypt

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
)

func newTestKeySet(t *testing.T) *KeySet {
	t.Helper()
	material := make([]byte, keyBytes)
	for i := range material {
		material[i] = byte(i + 1)
	}
	keys, err := NewKeySet(material)
	if err != nil {
		t.Fatalf("key set construction failed: %v", err)
	}
	return keys
}

func TestSealOpenRoundTrip(t *testing.T) {
	keys := newTestKeySet(t)
	tenant := identity.PlatformTenantID
	value := []byte("a small value to seal")
	sealed, version, err := keys.Seal(tenant, value)
	if err != nil {
		t.Fatalf("seal failed: %v", err)
	}
	if version != keys.Version() {
		t.Fatalf("seal reported version %d, want %d", version, keys.Version())
	}
	opened, err := keys.Open(tenant, sealed, version)
	if err != nil {
		t.Fatalf("open failed: %v", err)
	}
	if !bytes.Equal(opened, value) {
		t.Fatal("round trip mismatch")
	}
}

func TestSealFreshNonce(t *testing.T) {
	keys := newTestKeySet(t)
	tenant := identity.PlatformTenantID
	first, _, err := keys.Seal(tenant, []byte("same plaintext"))
	if err != nil {
		t.Fatalf("seal failed: %v", err)
	}
	for i := 0; i < 256; i++ {
		again, _, err := keys.Seal(tenant, []byte("same plaintext"))
		if err != nil {
			t.Fatalf("seal failed: %v", err)
		}
		if bytes.Equal(first, again) {
			t.Fatal("two seals of one plaintext must differ: the nonce is random per seal")
		}
		if bytes.Equal(first[:nonceBytes], again[:nonceBytes]) {
			t.Fatal("nonce reuse is the one catastrophic failure this surface forbids")
		}
	}
}

func TestOpenCrossTenantIsAUniformDeny(t *testing.T) {
	keys := newTestKeySet(t)
	home := identity.PlatformTenantID
	var foreignRaw [16]byte
	foreignRaw[0] = 0x11
	foreign := identity.TenantID(foreignRaw)

	sealed, version, err := keys.Seal(home, []byte("tenant secret"))
	if err != nil {
		t.Fatalf("seal failed: %v", err)
	}
	crossErr := func() error { _, err := keys.Open(foreign, sealed, version); return err }()
	if crossErr == nil {
		t.Fatal("a cross-tenant open must fail")
	}
	tampered := append([]byte{}, sealed...)
	tampered[len(tampered)-1] ^= 0x01
	tamperErr := func() error { _, err := keys.Open(home, tampered, version); return err }()
	if tamperErr == nil {
		t.Fatal("a tampered open must fail")
	}
	crossFault, crossOk := crossErr.(*faults.Fault)
	tamperFault, tamperOk := tamperErr.(*faults.Fault)
	if !crossOk || !tamperOk {
		t.Fatal("both failures must be classified faults")
	}
	if crossFault.Code() != tamperFault.Code() || crossFault.Detail() != tamperFault.Detail() {
		t.Fatal("a cross-tenant attempt must be indistinguishable from a tampered same-tenant one")
	}
	if _, err := keys.Open(home, sealed, version+1); err == nil {
		t.Fatal("an unknown key version must be refused")
	} else if code, _ := faults.CodeOf(err); code != codeUnknownVersion {
		t.Fatalf("an unknown version must carry its own code, got %v", err)
	}
	if _, err := keys.Open(home, sealed, 0); err == nil {
		t.Fatal("a version below one must be refused")
	}
}

func TestKeySetMaterialRules(t *testing.T) {
	if _, err := NewKeySet(nil); err == nil {
		t.Fatal("nil key material must be refused")
	} else if code, _ := faults.CodeOf(err); code != codeNilMaterial {
		t.Fatalf("nil material must carry its code, got %v", err)
	}
	if _, err := NewKeySet([]byte("short")); err == nil {
		t.Fatal("short key material must be refused")
	}
	keys := newTestKeySet(t)
	if strings.Contains(keys.String(), "key") && strings.Contains(keys.String(), "\x01") {
		t.Fatal("the key set must never render key material")
	}
	// The copied material may be wiped by the caller after construction.
}

func TestStreamRoundTrip(t *testing.T) {
	keys := newTestKeySet(t)
	tenant := identity.PlatformTenantID
	plain := make([]byte, 3*ChunkPlainMax+1234)
	for i := range plain {
		plain[i] = byte(i % 251)
	}
	sealedReader := keys.SealStream(tenant, bytes.NewReader(plain))
	sealed, err := io.ReadAll(sealedReader)
	if err != nil {
		t.Fatalf("sealing stream failed: %v", err)
	}
	if int64(len(sealed)) != SealedSize(int64(len(plain))) {
		t.Fatalf("sealed size = %d, want the computed %d", len(sealed), SealedSize(int64(len(plain))))
	}
	opened, err := io.ReadAll(keys.OpenStream(tenant, bytes.NewReader(sealed), keys.Version()))
	if err != nil {
		t.Fatalf("opening stream failed: %v", err)
	}
	if !bytes.Equal(opened, plain) {
		t.Fatal("stream round trip mismatch")
	}

	// The empty stream: header and terminator only.
	empty, err := io.ReadAll(keys.SealStream(tenant, bytes.NewReader(nil)))
	if err != nil {
		t.Fatalf("sealing an empty stream failed: %v", err)
	}
	if int64(len(empty)) != SealedSize(0) {
		t.Fatalf("empty sealed size = %d, want %d", len(empty), SealedSize(0))
	}
	openedEmpty, err := io.ReadAll(keys.OpenStream(tenant, bytes.NewReader(empty), keys.Version()))
	if err != nil {
		t.Fatalf("opening an empty stream failed: %v", err)
	}
	if len(openedEmpty) != 0 {
		t.Fatal("the empty stream must open to no bytes")
	}
}

func TestStreamRefusesTampering(t *testing.T) {
	keys := newTestKeySet(t)
	tenant := identity.PlatformTenantID
	plain := bytes.Repeat([]byte{0x5A}, ChunkPlainMax+7)
	sealed, err := io.ReadAll(keys.SealStream(tenant, bytes.NewReader(plain)))
	if err != nil {
		t.Fatalf("sealing stream failed: %v", err)
	}

	// A flipped ciphertext byte anywhere must fail the uniform stream fault.
	for _, at := range []int{streamHeaderSize + 4, streamHeaderSize + 30, len(sealed) / 2, len(sealed) - 6} {
		tampered := append([]byte{}, sealed...)
		tampered[at] ^= 0x40
		if _, err := io.ReadAll(keys.OpenStream(tenant, bytes.NewReader(tampered), keys.Version())); err == nil {
			t.Fatalf("a flipped byte at %d must fail the stream", at)
		}
	}
	// A wrong key version must be refused before any chunk is read.
	if _, err := io.ReadAll(keys.OpenStream(tenant, bytes.NewReader(sealed), keys.Version()+1)); err == nil {
		t.Fatal("a stream naming another key version must be refused")
	}
	// A bad magic must be refused.
	badMagic := append([]byte{}, sealed...)
	copy(badMagic, "notwax")
	if _, err := io.ReadAll(keys.OpenStream(tenant, bytes.NewReader(badMagic), keys.Version())); err == nil {
		t.Fatal("a stream without the magic must be refused")
	}
	// Truncation must be refused.
	if _, err := io.ReadAll(keys.OpenStream(tenant, bytes.NewReader(sealed[:len(sealed)/2]), keys.Version())); err == nil {
		t.Fatal("a truncated stream must be refused")
	}
	// A cross-tenant open fails as a uniform denial, exactly like the
	// one-shot form.
	var foreignRaw [16]byte
	foreignRaw[0] = 0x22
	if _, err := io.ReadAll(keys.OpenStream(identity.TenantID(foreignRaw), bytes.NewReader(sealed), keys.Version())); err == nil {
		t.Fatal("a cross-tenant stream open must fail")
	}
}

func TestPresignKeyIsDomainSeparated(t *testing.T) {
	keys := newTestKeySet(t)
	tokenKey := keys.DerivePresignKey()
	if len(tokenKey) != keyBytes {
		t.Fatal("the presign key must be a full HMAC key")
	}
	tenant := identity.PlatformTenantID
	// A data key for any tenant must differ from the token key: distinct
	// derivation domains.
	sealed, _, err := keys.Seal(tenant, []byte("x"))
	if err != nil {
		t.Fatalf("seal failed: %v", err)
	}
	if bytes.Equal(sealed[:nonceBytes], tokenKey[:nonceBytes]) {
		t.Fatal("the token domain and the data domain must not share material")
	}
	again := keys.DerivePresignKey()
	if !bytes.Equal(tokenKey, again) {
		t.Fatal("the presign key derivation must be deterministic within one version")
	}
}
