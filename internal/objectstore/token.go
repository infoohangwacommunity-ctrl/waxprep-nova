package objectstore

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/crypt"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
)

// Presign token details, fixed technical strings.
const (
	detailTokenShort = "the capability token is too short to carry its fields"
	detailTokenTTL   = "the capability lifetime must be positive and within the ceiling"
)

// The capability-token wire format versions: version 1 carries the read
// claim (object, version, operation, audience, timestamps), version 2 adds
// the write claim's tail — the staged session's identifier and its declared
// content hash — so a write capability pins the hash a client may upload.
// A format change is a new version with both representations tested
// against the promise.
const (
	presignVersionRead  byte = 1
	presignVersionWrite byte = 2
)

// presignFixedHeader bounds the fixed fields: version byte, the object
// identifier, the object version, the operation byte, two timestamps and
// the audience length.
const presignFixedHeader = 1 + 16 + 8 + 1 + 8 + 8 + 2

// PresignOperation names the one transfer operation a capability token
// authorizes; the closed set is part of the wire format.
type PresignOperation byte

// The presign operations.
const (
	// PresignRead authorizes reading one object version's bytes.
	PresignRead PresignOperation = 0x01
	// PresignWritePart authorizes writing parts of one staged upload.
	PresignWritePart PresignOperation = 0x02
)

// Valid reports whether the operation belongs to the closed set.
func (o PresignOperation) Valid() bool {
	switch o {
	case PresignRead, PresignWritePart:
		return true
	}
	return false
}

// PresignAudience is the fixed audience of every storage capability token:
// the verifying domain, so a token minted for storage is redeemed nowhere
// else.
const PresignAudience = "objectstore-presign"

// PresignClaim names what one capability token binds: one object, one exact
// version, one operation, one audience and one lifetime. A token never
// authorizes metadata, listing, registration, transitions, re-issuance or
// any object, version or operation other than the ones it names. A write
// claim additionally binds the staged session and its declared content
// hash — the upload-poisoning pin (research section 9.3).
type PresignClaim struct {
	Object    objectmodel.ObjectID
	Version   int
	Operation PresignOperation
	Audience  string
	TTL       time.Duration
	// Session is the staged upload the write capability authorizes; zero on
	// read claims.
	Session objectmodel.TransferID
	// DeclaredHash pins the session's declared content hash; zero on read
	// claims.
	DeclaredHash objectmodel.ContentHash
}

// PresignAuthority signs and verifies the storage capability tokens:
// HMAC proofs under the objectstore key set's presign domain —
// version-bound, so a key rotation mass-revokes every outstanding token,
// which is the revocation mechanism. Issuance happens only behind an
// authorization decision (research section 9.3): the provider's signature
// is a transport fact, never the authorization itself.
//
// The zero value is not usable; NewPresignAuthority constructs it.
type PresignAuthority struct {
	key     []byte
	ceiling time.Duration
	now     func() time.Time
}

// NewPresignAuthority derives the signing key from the objectstore key set,
// bounds the lifetime ceiling (the configured presign TTL; no token may
// outlive it) and binds the clock. A nil key set or clock is a construction
// fault.
func NewPresignAuthority(keys *crypt.KeySet, ceiling time.Duration, now func() time.Time) (*PresignAuthority, error) {
	if keys == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilSettings, detailNilSettings)
	}
	if ceiling <= 0 {
		return nil, faults.New(faults.CategoryConfiguration, codeProviderConfig, detailProviderConfig)
	}
	if now == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilNow, detailNilNow)
	}
	return &PresignAuthority{key: keys.DerivePresignKey(), ceiling: ceiling, now: now}, nil
}

// Issue mints one capability token for one claim. A fresh random nonce
// makes every minting unique. The claim's lifetime must be positive and at
// or below the ceiling.
func (a *PresignAuthority) Issue(claim PresignClaim) (string, time.Time, error) {
	if claim.Object.IsZero() || claim.Version < 1 || !claim.Operation.Valid() {
		return "", time.Time{}, faults.New(faults.CategoryValidation, codePresignInvalid, detailPresignInvalid)
	}
	if claim.TTL <= 0 || claim.TTL > a.ceiling {
		return "", time.Time{}, faults.New(faults.CategoryValidation, codePresignInvalid, detailTokenTTL)
	}
	audience := claim.Audience
	if audience == "" {
		audience = PresignAudience
	}
	if len(audience) > 1<<16-1 {
		return "", time.Time{}, faults.New(faults.CategoryValidation, codePresignInvalid, detailPresignInvalid)
	}
	issued := a.now()
	expires := issued.Add(claim.TTL)
	version := presignVersionRead
	write := claim.Operation == PresignWritePart
	if write {
		if claim.Session.IsZero() || claim.DeclaredHash.IsZero() {
			return "", time.Time{}, faults.New(faults.CategoryValidation, codePresignInvalid, detailPresignInvalid)
		}
		version = presignVersionWrite
	}
	payload := make([]byte, 0, presignFixedHeader+len(audience)+8+48)
	payload = append(payload, version)
	payload = append(payload, claim.Object[:]...)
	payload = binary.BigEndian.AppendUint64(payload, uint64(claim.Version))
	payload = append(payload, byte(claim.Operation))
	payload = binary.BigEndian.AppendUint64(payload, uint64(issued.Unix()))
	payload = binary.BigEndian.AppendUint64(payload, uint64(expires.Unix()))
	payload = binary.BigEndian.AppendUint16(payload, uint16(len(audience)))
	payload = append(payload, audience...)
	if write {
		payload = append(payload, claim.Session[:]...)
		payload = append(payload, claim.DeclaredHash[:]...)
	}
	nonce := make([]byte, 8)
	if _, err := rand.Read(nonce); err != nil {
		return "", time.Time{}, faults.Wrap(err, faults.CategoryResource, codePresignInvalid, "the capability token could not be minted: the platform's randomness source failed")
	}
	payload = append(payload, nonce...)
	mac := hmac.New(sha256.New, a.key)
	mac.Write(payload)
	token := base64.RawURLEncoding.EncodeToString(append(payload, mac.Sum(nil)...))
	return token, expires, nil
}

// Verify proves one capability token against the expected claim — the
// signature (constant time), the object, the exact version, the operation
// and the audience — and returns the token's expiry so the caller can cap
// the presigned URL's lifetime. Time is judged at exactly one clock
// reading. Every failure is one uniform authentication fault with a fixed
// detail; only the category is distinguishable, never the material.
func (a *PresignAuthority) Verify(token string, expect PresignClaim) (time.Time, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return time.Time{}, faults.Wrap(err, faults.CategoryAuthentication, codePresignInvalid, detailPresignInvalid)
	}
	if len(raw) < presignFixedHeader+sha256.Size {
		return time.Time{}, faults.New(faults.CategoryAuthentication, codePresignInvalid, detailTokenShort)
	}
	payload, mac := raw[:len(raw)-sha256.Size], raw[len(raw)-sha256.Size:]
	expected := hmac.New(sha256.New, a.key)
	expected.Write(payload)
	if subtle.ConstantTimeCompare(mac, expected.Sum(nil)) != 1 {
		return time.Time{}, faults.New(faults.CategoryAuthentication, codePresignInvalid, detailPresignInvalid)
	}
	if payload[0] != presignVersionRead && payload[0] != presignVersionWrite {
		return time.Time{}, faults.New(faults.CategoryAuthentication, codePresignInvalid, detailPresignInvalid)
	}
	var tokenObject objectmodel.ObjectID
	copy(tokenObject[:], payload[1:17])
	tokenVersion := int(binary.BigEndian.Uint64(payload[17:25]))
	tokenOperation := PresignOperation(payload[25])
	issuedAt := time.Unix(int64(binary.BigEndian.Uint64(payload[26:34])), 0).UTC()
	expiresAt := time.Unix(int64(binary.BigEndian.Uint64(payload[34:42])), 0).UTC()
	audienceLength := int(binary.BigEndian.Uint16(payload[42:44]))
	if len(payload) < presignFixedHeader+audienceLength {
		return time.Time{}, faults.New(faults.CategoryAuthentication, codePresignInvalid, detailTokenShort)
	}
	// One clock reading for both bounds, so a step between two samples
	// cannot straddle the boundary and flip the verdict.
	now := a.now()
	if now.After(expiresAt) || now.Before(issuedAt) {
		return time.Time{}, faults.New(faults.CategoryAuthentication, codePresignInvalid, detailTransferExpired)
	}
	if string(payload[presignFixedHeader:presignFixedHeader+audienceLength]) != expect.Audience {
		return time.Time{}, faults.New(faults.CategoryAuthentication, codePresignInvalid, detailPresignInvalid)
	}
	if tokenObject != expect.Object || tokenVersion != expect.Version || tokenOperation != expect.Operation {
		return time.Time{}, faults.New(faults.CategoryAuthentication, codePresignInvalid, detailPresignInvalid)
	}
	// The write claim's tail: the session and the declared hash the
	// token pins — a token replayed against another session, or a
	// session whose declared hash differs, refuses.
	if payload[0] == presignVersionWrite {
		tail := presignFixedHeader + audienceLength
		if len(payload) < tail+16+32 {
			return time.Time{}, faults.New(faults.CategoryAuthentication, codePresignInvalid, detailTokenShort)
		}
		var tokenSession objectmodel.TransferID
		copy(tokenSession[:], payload[tail:tail+16])
		var tokenHash objectmodel.ContentHash
		copy(tokenHash[:], payload[tail+16:tail+48])
		if tokenSession != expect.Session || tokenHash != expect.DeclaredHash {
			return time.Time{}, faults.New(faults.CategoryAuthentication, codePresignInvalid, detailPresignInvalid)
		}
	}
	return expiresAt, nil
}

// Ceiling returns the lifetime ceiling every issued token respects.
func (a *PresignAuthority) Ceiling() time.Duration { return a.ceiling }

// String renders the authority without any key material.
func (a *PresignAuthority) String() string {
	return fmt.Sprintf("presign authority (key %d bytes, ceiling %s)", len(a.key), a.ceiling)
}
