package crypt

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
)

// Crypt fault codes, fixed technical identifiers. The details are fixed
// technical sentences that never echo key material or sealed bytes — every
// failure of a sealed value is one uniform fault, whatever its cause, so
// nothing about the material is distinguishable.
const (
	codeNilMaterial    = "STORE-KEY-NIL"
	codeShortMaterial  = "STORE-KEY-SHORT"
	codeSealFailed     = "STORE-KEY-SEAL"
	codeOpenFailed     = "STORE-KEY-OPEN"
	codeStreamFailed   = "STORE-KEY-STREAM"
	codeShortSealed    = "STORE-KEY-SEALED-SHORT"
	codeUnknownVersion = "STORE-KEY-VERSION"
)

const (
	detailNilMaterial    = "the objectstore key material is missing"
	detailShortMaterial  = "the objectstore key material is not the required length"
	detailSealFailed     = "the objectstore envelope could not be sealed"
	detailOpenFailed     = "the objectstore envelope could not be opened"
	detailStreamFailed   = "the objectstore sealed stream is malformed"
	detailShortSealed    = "the sealed value is shorter than an envelope"
	detailUnknownVersion = "the sealed value names an unknown key version"
)

// keyBytes is the one accepted key-encryption-key length: AES-256 and
// HMAC-SHA256 both take 32-byte keys.
const keyBytes = 32

// nonceBytes is the GCM nonce length; a fresh random nonce is drawn for
// every seal of every chunk — never a counter, never derived, because
// nonce reuse under one data key is the one catastrophic failure this
// surface allows.
const nonceBytes = 12

// versionOne is the first key version; rotation adds versions and never
// edits one, and rows carry the version they were sealed under.
const versionOne = 1

// The domain-separation labels. Each is its own derivation domain: no data
// key, and no token key, can verify another's material.
const (
	labelDataKey  = "waxprep-objectstore-dek-v1"
	labelTokenKey = "waxprep-objectstore-token-v1"
)

// KeySet holds the objectstore's key-encryption key and the current key
// version. Data keys are derived per tenant and version; the KEK itself
// never leaves the set.
type KeySet struct {
	kek     []byte
	version int
}

// NewKeySet validates and holds the key material delivered by the vault.
// The material is copied, so the caller's slice may be wiped afterwards.
func NewKeySet(kek []byte) (*KeySet, error) {
	if len(kek) == 0 {
		return nil, faults.New(faults.CategoryConfiguration, codeNilMaterial, detailNilMaterial)
	}
	if len(kek) != keyBytes {
		return nil, faults.New(faults.CategoryConfiguration, codeShortMaterial, detailShortMaterial)
	}
	held := make([]byte, keyBytes)
	copy(held, kek)
	return &KeySet{kek: held, version: versionOne}, nil
}

// Version returns the current key version that Seal records on every blob
// row, so a rotation finds the rows it must re-seal and an old version
// stays readable until a deliberate migration re-seals it.
func (k *KeySet) Version() int { return k.version }

// deriveDataKey derives one tenant's data key for one key version:
//
//	HMAC-SHA256(kek, label || 0x00 || tenant[16] || version[8])
//
// The tenant enters as its raw fixed-width identifier, never a string
// rendering, so one tenant has exactly one data key regardless of how any
// caller renders it, and the 0x00 separator keeps the label unambiguous
// against the tenant bytes.
func (k *KeySet) deriveDataKey(tenant identity.TenantID, version int) []byte {
	mac := hmac.New(sha256.New, k.kek)
	mac.Write([]byte(labelDataKey))
	mac.Write([]byte{0x00})
	mac.Write(tenant[:])
	var versionBytes [8]byte
	binary.BigEndian.PutUint64(versionBytes[:], uint64(version))
	mac.Write(versionBytes[:])
	return mac.Sum(nil)
}

// DerivePresignKey returns the domain-separated HMAC key for the capability
// token authority, version-bound so a KEK version bump mass-revokes every
// outstanding token — the revocation mechanism. The key leaves this
// package exactly once, to the token authority, never beyond.
func (k *KeySet) DerivePresignKey() []byte {
	mac := hmac.New(sha256.New, k.kek)
	mac.Write([]byte(labelTokenKey))
	mac.Write([]byte{0x00})
	var versionBytes [8]byte
	binary.BigEndian.PutUint64(versionBytes[:], uint64(k.version))
	mac.Write(versionBytes[:])
	return mac.Sum(nil)
}

// gcmFor builds the AEAD for one tenant and version; the version range is
// enforced here, once, so no caller can downgrade.
func (k *KeySet) gcmFor(tenant identity.TenantID, version int) (cipher.AEAD, error) {
	if version < versionOne || version > k.version {
		return nil, faults.New(faults.CategoryValidation, codeUnknownVersion, detailUnknownVersion)
	}
	block, err := aes.NewCipher(k.deriveDataKey(tenant, version))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeSealFailed, detailSealFailed)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeSealFailed, detailSealFailed)
	}
	return gcm, nil
}

// Seal encrypts one small value under the tenant's data key at the current
// version: fresh random nonce, sealed form nonce || ciphertext || tag, the
// key version returned for the row to record.
func (k *KeySet) Seal(tenant identity.TenantID, plaintext []byte) (sealed []byte, keyVersion int, err error) {
	gcm, err := k.gcmFor(tenant, k.version)
	if err != nil {
		return nil, 0, err
	}
	nonce := make([]byte, nonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return nil, 0, faults.Wrap(err, faults.CategoryInternal, codeSealFailed, detailSealFailed)
	}
	return gcm.Seal(nonce, nonce, plaintext, nil), k.version, nil
}

// Open decrypts one sealed value for its tenant at the recorded key
// version. A tampered value, a wrong key and an unknown version fail closed
// with faults whose details never echo material: a cross-tenant open
// attempt is indistinguishable from a tampered same-tenant one, by
// construction — the AEAD authentication fails before anything about the
// attempt is observable.
func (k *KeySet) Open(tenant identity.TenantID, sealed []byte, keyVersion int) ([]byte, error) {
	if len(sealed) < nonceBytes+1 {
		return nil, faults.New(faults.CategoryValidation, codeShortSealed, detailShortSealed)
	}
	gcm, err := k.gcmFor(tenant, keyVersion)
	if err != nil {
		return nil, err
	}
	plaintext, err := gcm.Open(nil, sealed[:nonceBytes], sealed[nonceBytes:], nil)
	if err != nil {
		return nil, faults.New(faults.CategoryValidation, codeOpenFailed, detailOpenFailed)
	}
	return plaintext, nil
}

// The chunked stream format. A blob of any size is sealed as:
//
//	magic "waxobj1" (7 bytes) || key version (4 bytes, big-endian)
//	then chunks: plaintext length (4 bytes, big-endian, 1..chunkPlainMax)
//	             || nonce (12) || AES-256-GCM(plaintext) (length + 16)
//	terminated by a zero length.
//
// The format streams: nothing buffers the whole object, multipart parts
// carry whole chunks (the service splits parts on chunk boundaries), and
// the sealed size is computable from the plaintext size without touching
// the content.
const (
	streamMagic      = "waxobj1"
	streamHeaderSize = len(streamMagic) + 4
	chunkOverhead    = 4 + nonceBytes + 16
	// ChunkPlainMax is the maximum plaintext carried by one chunk. 64 KiB
	// bounds the per-chunk work while keeping the format's overhead near
	// one part in two thousand.
	ChunkPlainMax = 64 * 1024
)

// SealedSize computes the exact sealed size for a plaintext of plain bytes
// — deterministic from the size alone, so callers can hand providers the
// object size before reading a byte.
func SealedSize(plain int64) int64 {
	if plain < 0 {
		return 0
	}
	chunks := (plain + ChunkPlainMax - 1) / ChunkPlainMax
	return int64(streamHeaderSize) + chunks*chunkOverhead + plain + 4
}

// PlainRangeLayout maps one plaintext range of a sealed stream onto the
// sealed byte window that covers it: the window's start offset in the sealed
// form, its exact sealed length (zero meaning to the stream's end, because
// the final chunk's own sealed length varies with its plaintext), and the
// number of whole chunks the window carries. A range outside the object, or
// one whose start lies past its end, is not satisfiable. An empty window —
// a range that begins exactly at the object's end — carries zero chunks.
func PlainRangeLayout(size, start, length int64) (offset, count int64, chunks int, ok bool) {
	if size < 0 || start < 0 || length < 0 || start > size {
		return 0, 0, 0, false
	}
	end := size
	if length > 0 && length < end-start {
		end = start + length
	}
	if end == start {
		return 0, 0, 0, true
	}
	first := int(start / ChunkPlainMax)
	last := int((end - 1) / ChunkPlainMax)
	total := int((size + ChunkPlainMax - 1) / ChunkPlainMax)
	offset = int64(streamHeaderSize) + int64(first)*(chunkOverhead+ChunkPlainMax)
	chunks = last - first + 1
	if last == total-1 {
		count = 0
	} else {
		count = int64(chunks) * (chunkOverhead + ChunkPlainMax)
	}
	return offset, count, chunks, true
}

// SealStream wraps one plaintext reader in the sealing stream: reading it
// yields the chunked sealed bytes for the tenant under the current key
// version. The reader draws a fresh random nonce for every chunk.
func (k *KeySet) SealStream(tenant identity.TenantID, plain io.Reader) io.Reader {
	return &sealStream{keys: k, tenant: tenant, plain: plain, headerLeft: streamHeaderSize}
}

// OpenStream wraps one sealed stream and yields the plaintext, verifying
// every chunk's authentication as it flows; a malformed or tampered stream
// fails with the uniform stream fault. The header's key version must match
// the row's recorded version — the caller passes it in — so a stream can
// never claim a version the metadata does not name.
func (k *KeySet) OpenStream(tenant identity.TenantID, sealed io.Reader, keyVersion int) io.Reader {
	return &openStream{keys: k, tenant: tenant, sealed: sealed, wantVersion: keyVersion}
}

// OpenStreamRange verifies and decodes one chunk-aligned window of the
// sealed stream: the reader begins at a chunk boundary — the offset
// PlainRangeLayout computes — and decodes exactly the given number of
// chunks, without the stream header, because the row's recorded key version
// is the trust anchor exactly as every full read's caller proves it. AEAD
// authenticates every chunk as it flows; a window cut short of its chunk
// count, or one whose bytes fail authentication, fails with the uniform
// stream fault.
func (k *KeySet) OpenStreamRange(tenant identity.TenantID, sealed io.Reader, keyVersion, chunks int) io.Reader {
	return &openStream{keys: k, tenant: tenant, sealed: sealed, wantVersion: keyVersion, checkedHeader: true, chunkBudget: chunks}
}

// sealStream produces the sealed byte stream from a plaintext reader.
type sealStream struct {
	keys   *KeySet
	tenant identity.TenantID
	plain  io.Reader

	headerLeft  int // header bytes still to emit
	chunkLeft   int // plaintext bytes still to read for the current chunk
	chunkBuffer []byte
	sealedChunk []byte
	emitted     int  // bytes of the current sealed chunk already written
	finishing   bool // the zero terminator is queued
	done        bool
}

// Read implements io.Reader over the sealed form.
func (s *sealStream) Read(p []byte) (int, error) {
	if s.done {
		return 0, io.EOF
	}
	for {
		if s.headerLeft > 0 {
			header := make([]byte, streamHeaderSize)
			copy(header, streamMagic)
			binary.BigEndian.PutUint32(header[len(streamMagic):], uint32(s.keys.version))
			n := copy(p, header[streamHeaderSize-s.headerLeft:])
			s.headerLeft -= n
			return n, nil
		}
		if s.sealedChunk != nil {
			n := copy(p, s.sealedChunk[s.emitted:])
			s.emitted += n
			if s.emitted == len(s.sealedChunk) {
				s.sealedChunk = nil
				s.emitted = 0
			}
			if n > 0 {
				return n, nil
			}
		}
		if s.finishing {
			s.done = true
			return copy(p, []byte{0, 0, 0, 0}), nil
		}
		if err := s.fillChunk(); err != nil {
			return 0, err
		}
	}
}

// fillChunk reads the next plaintext chunk and seals it.
func (s *sealStream) fillChunk() error {
	if s.chunkBuffer == nil {
		s.chunkBuffer = make([]byte, ChunkPlainMax)
	}
	n, err := io.ReadFull(s.plain, s.chunkBuffer)
	switch {
	case err == nil:
	case errors.Is(err, io.ErrUnexpectedEOF):
		if n == 0 {
			s.finishing = true
			return nil
		}
	case errors.Is(err, io.EOF):
		s.finishing = true
		return nil
	default:
		return faults.Wrap(err, faults.CategoryInternal, codeSealFailed, detailSealFailed)
	}
	gcm, err := s.keys.gcmFor(s.tenant, s.keys.version)
	if err != nil {
		return err
	}
	nonce := make([]byte, nonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return faults.Wrap(err, faults.CategoryInternal, codeSealFailed, detailSealFailed)
	}
	chunk := make([]byte, 4, 4+nonceBytes+n+gcm.Overhead())
	binary.BigEndian.PutUint32(chunk, uint32(n))
	chunk = append(chunk, nonce...)
	chunk = gcm.Seal(chunk, nonce, s.chunkBuffer[:n], nil)
	s.sealedChunk = chunk
	s.emitted = 0
	return nil
}

// openStream verifies and decodes the sealed byte stream.
type openStream struct {
	keys        *KeySet
	tenant      identity.TenantID
	sealed      io.Reader
	wantVersion int

	checkedHeader bool
	plainChunk    []byte
	chunkRead     int
	drained       bool
	// chunkBudget bounds one chunk-aligned window: positive means decode
	// exactly that many whole chunks and stop; zero means the stream is
	// unlimited and the zero terminator ends it.
	chunkBudget int
}

// Read implements io.Reader over the plaintext.
func (s *openStream) Read(p []byte) (int, error) {
	if !s.checkedHeader {
		if err := s.checkHeader(); err != nil {
			return 0, err
		}
	}
	for {
		if s.plainChunk != nil {
			n := copy(p, s.plainChunk[s.chunkRead:])
			s.chunkRead += n
			if s.chunkRead == len(s.plainChunk) {
				s.plainChunk = nil
				s.chunkRead = 0
			}
			if n > 0 {
				return n, nil
			}
		}
		if s.drained {
			return 0, io.EOF
		}
		if err := s.nextChunk(); err != nil {
			return 0, err
		}
	}
}

// checkHeader reads and proves the stream header: magic and key version.
func (s *openStream) checkHeader() error {
	header := make([]byte, streamHeaderSize)
	if _, err := io.ReadFull(s.sealed, header); err != nil {
		return faults.New(faults.CategoryValidation, codeStreamFailed, detailStreamFailed)
	}
	if string(header[:len(streamMagic)]) != streamMagic {
		return faults.New(faults.CategoryValidation, codeStreamFailed, detailStreamFailed)
	}
	version := int(binary.BigEndian.Uint32(header[len(streamMagic):]))
	if version != s.wantVersion {
		return faults.New(faults.CategoryValidation, codeUnknownVersion, detailUnknownVersion)
	}
	s.checkedHeader = true
	return nil
}

// nextChunk reads, verifies and decodes the next sealed chunk; the zero
// terminator ends the stream.
func (s *openStream) nextChunk() error {
	lengthPrefix := make([]byte, 4)
	if _, err := io.ReadFull(s.sealed, lengthPrefix); err != nil {
		return faults.New(faults.CategoryValidation, codeStreamFailed, detailStreamFailed)
	}
	length := binary.BigEndian.Uint32(lengthPrefix)
	if length == 0 {
		// The terminator: the stream must end here, with no trailing bytes.
		trailing := make([]byte, 1)
		if n, _ := s.sealed.Read(trailing); n != 0 {
			return faults.New(faults.CategoryValidation, codeStreamFailed, detailStreamFailed)
		}
		s.drained = true
		return nil
	}
	if length > ChunkPlainMax {
		return faults.New(faults.CategoryValidation, codeStreamFailed, detailStreamFailed)
	}
	gcm, err := s.keys.gcmFor(s.tenant, s.wantVersion)
	if err != nil {
		return err
	}
	sealedBody := make([]byte, nonceBytes+int(length)+gcm.Overhead())
	if _, err := io.ReadFull(s.sealed, sealedBody); err != nil {
		return faults.New(faults.CategoryValidation, codeStreamFailed, detailStreamFailed)
	}
	nonce := sealedBody[:nonceBytes]
	plaintext, err := gcm.Open(nil, nonce, sealedBody[nonceBytes:], nil)
	if err != nil {
		return faults.New(faults.CategoryValidation, codeOpenFailed, detailOpenFailed)
	}
	s.plainChunk = plaintext
	s.chunkRead = 0
	// A bounded window stops after its budget of whole chunks, never reading
	// the terminator its provider window may not even carry.
	if s.chunkBudget > 0 {
		s.chunkBudget--
		if s.chunkBudget == 0 {
			s.drained = true
		}
	}
	return nil
}

// String renders the key set without key material, because a key set that
// renders its material would defeat the vault's own redaction.
func (k *KeySet) String() string {
	return fmt.Sprintf("objectstore key set (version %d)", k.version)
}
