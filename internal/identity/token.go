package identity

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
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/crypt"
)

// Token fault details, fixed technical strings.
const (
	detailTokenShort = "the token is too short to carry its fields"
)

// tokenVersion is the one token wire format version. A format change is a
// new version with both representations tested against the promise.
const tokenVersion byte = 1

// tokenMagicLength bounds the fixed header: version byte, subject, two
// timestamps, audience length.
const tokenFixedHeader = 1 + 16 + 8 + 8 + 2

// TokenAuthority signs and verifies the platform's internal tokens:
// HMAC-signed, short-lived, audience-scoped proofs, minted against a session
// by an edge that needs a stateless re-entry proof. This library exists so
// no future edge reinvents token mechanics — and so long-lived stateless
// tokens never become the platform's primary session mechanism, which
// remains the server-side, revocable session record.
//
// The signing key is derived from the key set's root with HMAC domain
// separation, distinct from every data key and from the blind-index pepper.
// The zero value is not usable; NewTokenAuthority constructs it.
type TokenAuthority struct {
	key []byte
	now func() time.Time
}

// NewTokenAuthority derives the token signing key from the key set and binds
// the clock. A nil clock is a construction fault: time is injected, never
// ambient.
func NewTokenAuthority(set *crypt.KeySet, now func() time.Time) (*TokenAuthority, error) {
	if set == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilStore, detailNilStore)
	}
	if now == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilNow, detailNilNow)
	}
	return &TokenAuthority{key: set.DeriveTokenKey(), now: now}, nil
}

// Sign mints one token for one subject and audience, expiring after ttl. A
// fresh random nonce makes every minting unique, so two tokens for the same
// subject and audience are distinguishable in the audit material without
// either carrying meaning.
func (a *TokenAuthority) Sign(subject PrincipalID, audience string, ttl time.Duration) (string, error) {
	if subject.IsZero() {
		return "", faults.New(faults.CategoryValidation, codeTokenInvalid, detailTokenInvalid)
	}
	if ttl <= 0 {
		return "", faults.New(faults.CategoryValidation, codeTokenInvalid, "the token lifetime must be positive")
	}
	if len(audience) > 1<<16-1 {
		return "", faults.New(faults.CategoryValidation, codeTokenInvalid, "the token audience is too long")
	}
	issued := a.now()
	payload := make([]byte, 0, tokenFixedHeader+len(audience)+8)
	payload = append(payload, tokenVersion)
	payload = append(payload, subject[:]...)
	payload = binary.BigEndian.AppendUint64(payload, uint64(issued.Unix()))
	payload = binary.BigEndian.AppendUint64(payload, uint64(issued.Add(ttl).Unix()))
	payload = binary.BigEndian.AppendUint16(payload, uint16(len(audience)))
	payload = append(payload, audience...)
	nonce := make([]byte, 8)
	if _, err := rand.Read(nonce); err != nil {
		return "", faults.Wrap(err, faults.CategoryResource, codeTokenInvalid, "the token could not be minted: the platform's randomness source failed")
	}
	payload = append(payload, nonce...)
	mac := hmac.New(sha256.New, a.key)
	mac.Write(payload)
	token := base64.RawURLEncoding.EncodeToString(append(payload, mac.Sum(nil)...))
	return token, nil
}

// Verify proves one token: the signature (constant time), the expiry (a
// read of truth at the authority's clock), the audience and the subject. A
// token that fails any check returns one uniform authentication fault with a
// fixed detail; only the category of failure is distinguishable, never the
// material. Verification is deterministic in time: a token verifies at
// exactly one moment or fails, and re-verification is the caller's policy.
func (a *TokenAuthority) Verify(token string, subject PrincipalID, audience string) error {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return faults.Wrap(err, authenticationCategory, codeTokenInvalid, detailTokenInvalid)
	}
	if len(raw) < tokenFixedHeader+sha256.Size {
		return faults.New(faults.CategoryAuthentication, codeTokenInvalid, detailTokenShort)
	}
	payload, mac := raw[:len(raw)-sha256.Size], raw[len(raw)-sha256.Size:]
	expected := hmac.New(sha256.New, a.key)
	expected.Write(payload)
	if subtle.ConstantTimeCompare(mac, expected.Sum(nil)) != 1 {
		return faults.New(faults.CategoryAuthentication, codeTokenInvalid, detailTokenInvalid)
	}
	if payload[0] != tokenVersion {
		return faults.New(faults.CategoryAuthentication, codeTokenInvalid, detailTokenInvalid)
	}
	var tokenSubject PrincipalID
	copy(tokenSubject[:], payload[1:17])
	if tokenSubject != subject {
		return faults.New(faults.CategoryAuthentication, codeTokenInvalid, detailTokenInvalid)
	}
	issuedAt := time.Unix(int64(binary.BigEndian.Uint64(payload[17:25])), 0).UTC()
	expiresAt := time.Unix(int64(binary.BigEndian.Uint64(payload[25:33])), 0).UTC()
	// One clock reading for both bounds, so a step between two samples
	// cannot straddle the boundary and flip the verdict.
	now := a.now()
	if now.After(expiresAt) || now.Before(issuedAt) {
		return faults.New(faults.CategoryAuthentication, codeTokenExpired, detailTokenExpired)
	}
	audienceLength := int(binary.BigEndian.Uint16(payload[33:35]))
	if len(payload) < tokenFixedHeader+audienceLength {
		return faults.New(faults.CategoryAuthentication, codeTokenInvalid, detailTokenShort)
	}
	if string(payload[tokenFixedHeader:tokenFixedHeader+audienceLength]) != audience {
		return faults.New(faults.CategoryAuthentication, codeTokenAudience, detailTokenAudience)
	}
	return nil
}

// String renders the authority without any key material.
func (a *TokenAuthority) String() string {
	return fmt.Sprintf("token authority (key %d bytes)", len(a.key))
}
