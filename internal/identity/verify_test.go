package identity

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/crypt"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// testSecret builds one vault secret for the verification vectors.
func testSecret(t *testing.T, material string) secrets.Secret {
	t.Helper()
	return secrets.New("test-credential", []byte(material))
}

// signedHeader computes the documented header value for a body and secret:
// the HMAC-SHA256 of the raw body, hex-encoded, behind the fixed prefix.
func signedHeader(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// TestVerifySignedBodyVectors runs the Stage 15 contract's verification
// vectors: a valid signature verifies; a tampered payload, a missing
// header, a malformed header and a wrong secret all refuse with one uniform
// authentication fault whose detail never echoes the rejected material.
func TestVerifySignedBodyVectors(t *testing.T) {
	secret := testSecret(t, "the-app-secret")
	body := `{"from":"a-student","text":"please explain quadratic equations"}`
	valid := signedHeader("the-app-secret", body)

	if err := VerifySignedBody(secret, valid, []byte(body)); err != nil {
		t.Fatalf("a valid signature must verify: %v", err)
	}
	// The same pair verifies again: signature verification is stateless and
	// idempotent, and replay defence is the edge's idempotency layer, not
	// this primitive's.
	if err := VerifySignedBody(secret, valid, []byte(body)); err != nil {
		t.Fatalf("a replayed body with a valid signature must still verify: %v", err)
	}

	vectors := map[string]struct {
		header string
		body   string
	}{
		"tampered payload": {header: valid, body: body + "tampered"},
		"missing header":   {header: "", body: body},
		"wrong secret":     {header: signedHeader("another-secret", body), body: body},
		"malformed header": {header: "md5=abc", body: body},
		"short header":     {header: "sha256=", body: body},
		"bad hex":          {header: "sha256=zz" + strings.TrimPrefix(valid, "sha256="), body: body},
	}
	for name, vector := range vectors {
		err := VerifySignedBody(secret, vector.header, []byte(vector.body))
		if err == nil {
			t.Errorf("%s: must refuse", name)
			continue
		}
		var fault *faults.Fault
		if !errors.As(err, &fault) {
			t.Errorf("%s: must be a fault, got %T", name, err)
			continue
		}
		if fault.Code() != codeSignatureInvalid || fault.Category() != authenticationCategory {
			t.Errorf("%s: must be %s in the authentication category, got %s", name, codeSignatureInvalid, fault.Code())
		}
		rendered := fault.Error()
		if strings.Contains(rendered, "quadratic") || strings.Contains(rendered, "the-app-secret") {
			t.Errorf("%s: the refusal must never echo the rejected material: %s", name, rendered)
		}
	}
}

// TestVerifySharedSecretVectors runs the exact shared-secret contract: an
// exact match verifies in constant time; a wrong value, a wrong length and
// an empty material all refuse uniformly.
func TestVerifySharedSecretVectors(t *testing.T) {
	expected := testSecret(t, "the-shared-secret")
	if err := VerifySharedSecret(expected, "the-shared-secret"); err != nil {
		t.Fatalf("the exact shared secret must verify: %v", err)
	}
	for name, provided := range map[string]string{
		"wrong value":  "another-secret",
		"empty value":  "",
		"wrong length": "the-shared-secret-plus",
	} {
		err := VerifySharedSecret(expected, provided)
		if err == nil {
			t.Errorf("%s: must refuse", name)
			continue
		}
		var fault *faults.Fault
		if !errors.As(err, &fault) || fault.Code() != codeSharedSecretFailed || fault.Category() != authenticationCategory {
			t.Errorf("%s: must be %s in the authentication category, got %v", name, codeSharedSecretFailed, err)
		}
	}
	empty := secrets.New("empty-credential", nil)
	if err := VerifySharedSecret(empty, "anything"); err == nil {
		t.Errorf("an empty secret must refuse")
	}
}

// TestFaultCategoriesStaySeparate proves the two halves raise their own
// categories: signature verification faults carry authentication, decision
// denials carry authorization — never one module raising both.
func TestFaultCategoriesStaySeparate(t *testing.T) {
	verification := VerifySignedBody(testSecret(t, "s"), "sha256=deadbeef", []byte("body"))
	var verifyFault *faults.Fault
	if !errors.As(verification, &verifyFault) || verifyFault.Category() != authenticationCategory {
		t.Fatalf("verification faults must carry the authentication category, got %v", verification)
	}
	// The denial path is exercised in the engine tests; here the separation
	// is pinned by the categories the two modules are allowed to raise.
	if authenticationCategory == authorizationCategory {
		t.Fatalf("the authentication and authorization categories must be distinct")
	}
}

// tokenTestAuthority builds one token authority over a fixed key set.
func tokenTestAuthority(t *testing.T, now func() time.Time) *TokenAuthority {
	t.Helper()
	set, err := newTestKeySet(t)
	if err != nil {
		t.Fatalf("key set: %v", err)
	}
	authority, err := NewTokenAuthority(set, now)
	if err != nil {
		t.Fatalf("authority: %v", err)
	}
	return authority
}

// TestTokenLifecycle proves sign and verify round-trip for the subject and
// audience they were minted for.
func TestTokenLifecycle(t *testing.T) {
	subject := NewPrincipalID()
	authority := tokenTestAuthority(t, fixedClock)
	token, err := authority.Sign(subject, "waxprep-internal", time.Hour)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if token == "" {
		t.Fatal("a signed token must not be empty")
	}
	if err := authority.Verify(token, subject, "waxprep-internal"); err != nil {
		t.Fatalf("verify: %v", err)
	}
}

// TestTokenTamperVectors proves tampering fails closed with the uniform
// invalid fault.
func TestTokenTamperVectors(t *testing.T) {
	subject := NewPrincipalID()
	authority := tokenTestAuthority(t, fixedClock)
	token, err := authority.Sign(subject, "waxprep-internal", time.Hour)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	tampered := []string{
		"",                              // empty
		strings.Repeat("a", len(token)), // wrong characters
		token[:len(token)-2],            // truncated
		token + "aa",                    // extended
		flipTokenByte(token),            // one byte flipped
	}
	for i, candidate := range tampered {
		err := authority.Verify(candidate, subject, "waxprep-internal")
		if err == nil {
			t.Errorf("tampered token %d must refuse", i)
			continue
		}
		var fault *faults.Fault
		if !errors.As(err, &fault) || fault.Code() != codeTokenInvalid {
			t.Errorf("tampered token %d must be %s, got %v", i, codeTokenInvalid, err)
		}
	}
}

// TestTokenExpiryAndAudience prove expiry is a read of truth at the
// authority's clock and the audience is part of the proof.
func TestTokenExpiryAndAudience(t *testing.T) {
	clock := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	subject := NewPrincipalID()
	authority := tokenTestAuthority(t, func() time.Time { return clock })
	token, err := authority.Sign(subject, "waxprep-internal", time.Hour)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	// Wrong audience refuses.
	if err := authority.Verify(token, subject, "another-audience"); err == nil {
		t.Error("a wrong audience must refuse")
	} else {
		var fault *faults.Fault
		if !errors.As(err, &fault) || fault.Code() != codeTokenAudience {
			t.Errorf("a wrong audience must be %s, got %v", codeTokenAudience, err)
		}
	}
	// Wrong subject refuses.
	if err := authority.Verify(token, NewPrincipalID(), "waxprep-internal"); err == nil {
		t.Error("a wrong subject must refuse")
	}
	// After the expiry, the same token refuses.
	clock = clock.Add(2 * time.Hour)
	if err := authority.Verify(token, subject, "waxprep-internal"); err == nil {
		t.Error("an expired token must refuse")
	} else {
		var fault *faults.Fault
		if !errors.As(err, &fault) || fault.Code() != codeTokenExpired {
			t.Errorf("an expired token must be %s, got %v", codeTokenExpired, err)
		}
	}
}

// TestTokenCrossKey proves a token from another authority never verifies:
// the keys are derived per key set.
func TestTokenCrossKey(t *testing.T) {
	subject := NewPrincipalID()
	first := tokenTestAuthority(t, fixedClock)
	secondSet, err := crypt.NewKeySet(bytes.Repeat([]byte{3}, 32), bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatalf("key set: %v", err)
	}
	second, err := NewTokenAuthority(secondSet, fixedClock)
	if err != nil {
		t.Fatalf("authority: %v", err)
	}
	token, err := first.Sign(subject, "waxprep-internal", time.Hour)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if err := second.Verify(token, subject, "waxprep-internal"); err == nil {
		t.Error("a token from another authority must refuse")
	}
}

// TestTokenFreshNoncePerMint proves two tokens for the same subject,
// audience and instant differ: the nonce makes every minting unique.
func TestTokenFreshNoncePerMint(t *testing.T) {
	subject := NewPrincipalID()
	authority := tokenTestAuthority(t, fixedClock)
	first, err := authority.Sign(subject, "waxprep-internal", time.Hour)
	if err != nil {
		t.Fatalf("sign first: %v", err)
	}
	second, err := authority.Sign(subject, "waxprep-internal", time.Hour)
	if err != nil {
		t.Fatalf("sign second: %v", err)
	}
	if first == second {
		t.Error("two mintings for the same subject must produce different tokens")
	}
}

// TestTokenAuthorityConstructionGates proves nil key set and nil clock are
// construction faults.
func TestTokenAuthorityConstructionGates(t *testing.T) {
	if _, err := NewTokenAuthority(nil, fixedClock); err == nil {
		t.Error("a nil key set must be rejected")
	}
	set, err := newTestKeySet(t)
	if err != nil {
		t.Fatalf("key set: %v", err)
	}
	if _, err := NewTokenAuthority(set, nil); err == nil {
		t.Error("a nil clock must be rejected")
	}
}

// fixedClock returns one fixed instant for the token tests.
func fixedClock() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) }

// flipTokenByte replaces the token's last character with one outside the
// base64url alphabet, so the flip always changes the value.
func flipTokenByte(token string) string {
	return token[:len(token)-1] + "!"
}

// newTestKeySet builds one key set over fixed test materials.
func newTestKeySet(t *testing.T) (*crypt.KeySet, error) {
	t.Helper()
	return crypt.NewKeySet(bytes.Repeat([]byte{7}, 32), bytes.Repeat([]byte{9}, 32))
}
