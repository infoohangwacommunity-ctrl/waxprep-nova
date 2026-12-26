// The presign authority's tests prove the capability token's whole contract:
// construction refuses a missing key set, a non-positive ceiling or a missing
// clock; issuance refuses an incomplete claim, an invalid operation, a
// non-positive lifetime and a lifetime above the ceiling; verification proves
// the signature, the exact object, version, operation and audience, and the
// one-clock time window — every failure the same authentication fault, with
// every single-byte tamper of the wire form refused.

package objectstore

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/crypt"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
)

// authorityKeys builds the test key set from the fixed test material: the
// key set is the value under test's only construction input.
func authorityKeys(t *testing.T) *crypt.KeySet {
	t.Helper()
	keys, err := crypt.NewKeySet([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatalf("construct key set: %v", err)
	}
	return keys
}

// newTestAuthority constructs one authority over the mutable clock with a
// one-minute ceiling.
func newTestAuthority(t *testing.T, clock *mutableClock) *PresignAuthority {
	t.Helper()
	authority, err := NewPresignAuthority(authorityKeys(t), time.Minute, clock.Now)
	if err != nil {
		t.Fatalf("construct authority: %v", err)
	}
	return authority
}

// testPresignClaim builds one complete, valid claim.
func testPresignClaim() PresignClaim {
	return PresignClaim{
		Object:    objectmodel.NewObjectID(),
		Version:   3,
		Operation: PresignRead,
		TTL:       30 * time.Second,
	}
}

// TestPresignAuthorityConstructionGates proves a missing key set, a
// non-positive ceiling and a missing clock are construction faults under
// their stable codes.
func TestPresignAuthorityConstructionGates(t *testing.T) {
	clock := newMutableClock()
	cases := []struct {
		name    string
		keys    *crypt.KeySet
		ceiling time.Duration
		now     func() time.Time
		want    string
	}{
		{name: "nil-keys", ceiling: time.Minute, now: clock.Now, want: codeNilSettings},
		{name: "zero-ceiling", keys: authorityKeys(t), ceiling: 0, now: clock.Now, want: codeProviderConfig},
		{name: "negative-ceiling", keys: authorityKeys(t), ceiling: -time.Minute, now: clock.Now, want: codeProviderConfig},
		{name: "nil-clock", keys: authorityKeys(t), ceiling: time.Minute, want: codeNilNow},
	}
	for _, c := range cases {
		_, err := NewPresignAuthority(c.keys, c.ceiling, c.now)
		if err == nil {
			t.Fatalf("%s: construction must fail", c.name)
		}
		if code, ok := faults.CodeOf(err); !ok || code != c.want {
			t.Fatalf("%s: fault code = %q (%v), want %q", c.name, code, err, c.want)
		}
	}
}

// TestPresignIssueAndVerifyRoundTrip proves the healthy path: one claim
// issues a token whose verification against the same claim succeeds and
// returns the recorded expiry, and the ceiling accessor reports the bound.
func TestPresignIssueAndVerifyRoundTrip(t *testing.T) {
	clock := newMutableClock()
	authority := newTestAuthority(t, clock)
	claim := testPresignClaim()
	issued := clock.Now()

	token, expires, err := authority.Issue(claim)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if token == "" {
		t.Fatal("the issued token must carry material")
	}
	if !expires.Equal(issued.Add(claim.TTL)) {
		t.Fatalf("expiry = %v, want %v", expires, issued.Add(claim.TTL))
	}
	if authority.Ceiling() != time.Minute {
		t.Fatalf("ceiling = %v, want %v", authority.Ceiling(), time.Minute)
	}
	if strings.Contains(authority.String(), "aaaa") || authority.String() == "" {
		t.Fatalf("the authority must render without key material: %q", authority.String())
	}

	verified, err := authority.Verify(token, PresignClaim{
		Object: claim.Object, Version: claim.Version, Operation: claim.Operation, Audience: PresignAudience,
	})
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !verified.Equal(expires) {
		t.Fatalf("verified expiry = %v, want %v", verified, expires)
	}
}

// TestPresignIssueRefusesBadClaims proves issuance fails closed on an
// incomplete claim, an unknown operation and a lifetime outside the
// (0, ceiling] window.
func TestPresignIssueRefusesBadClaims(t *testing.T) {
	clock := newMutableClock()
	authority := newTestAuthority(t, clock)
	cases := []struct {
		name  string
		claim PresignClaim
	}{
		{"zero-object", PresignClaim{Version: 1, Operation: PresignRead, TTL: time.Second}},
		{"zero-version", PresignClaim{Object: objectmodel.NewObjectID(), Operation: PresignRead, TTL: time.Second}},
		{"invalid-operation", PresignClaim{Object: objectmodel.NewObjectID(), Version: 1, Operation: PresignOperation(0x7f), TTL: time.Second}},
		{"zero-ttl", PresignClaim{Object: objectmodel.NewObjectID(), Version: 1, Operation: PresignRead}},
		{"negative-ttl", PresignClaim{Object: objectmodel.NewObjectID(), Version: 1, Operation: PresignRead, TTL: -time.Second}},
		{"ttl-above-ceiling", PresignClaim{Object: objectmodel.NewObjectID(), Version: 1, Operation: PresignRead, TTL: 2 * time.Minute}},
	}
	for _, c := range cases {
		_, _, err := authority.Issue(c.claim)
		if err == nil {
			t.Fatalf("%s: issuance must fail", c.name)
		}
		if code, ok := faults.CodeOf(err); !ok || code != codePresignInvalid {
			t.Fatalf("%s: fault code = %q (%v), want %q", c.name, code, err, codePresignInvalid)
		}
	}
}

// TestPresignVerifyRefusesEveryTamperedByte proves the wire form's integrity:
// flipping any single byte of the token — payload or signature — fails
// verification.
func TestPresignVerifyRefusesEveryTamperedByte(t *testing.T) {
	clock := newMutableClock()
	authority := newTestAuthority(t, clock)
	claim := testPresignClaim()
	token, _, err := authority.Issue(claim)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		t.Fatalf("decode issued token: %v", err)
	}
	expect := PresignClaim{
		Object: claim.Object, Version: claim.Version, Operation: claim.Operation, Audience: PresignAudience,
	}
	for i := range raw {
		tampered := append([]byte(nil), raw...)
		tampered[i] ^= 0x01
		candidate := base64.RawURLEncoding.EncodeToString(tampered)
		if _, err := authority.Verify(candidate, expect); err == nil {
			t.Fatalf("flipping wire byte %d must refuse verification", i)
		}
	}
}

// TestPresignVerifyRefusesWrongClaims proves the token binds one exact
// object, version and operation, and one audience: any other combination
// fails verification.
func TestPresignVerifyRefusesWrongClaims(t *testing.T) {
	clock := newMutableClock()
	authority := newTestAuthority(t, clock)
	claim := testPresignClaim()
	token, _, err := authority.Issue(claim)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	mismatch := func(name string, expect PresignClaim) {
		t.Helper()
		if _, err := authority.Verify(token, expect); err == nil {
			t.Fatalf("%s: verification must refuse", name)
		}
	}
	mismatch("wrong-object", PresignClaim{Object: objectmodel.NewObjectID(), Version: claim.Version, Operation: claim.Operation, Audience: PresignAudience})
	mismatch("wrong-version", PresignClaim{Object: claim.Object, Version: claim.Version + 1, Operation: claim.Operation, Audience: PresignAudience})
	mismatch("wrong-operation", PresignClaim{Object: claim.Object, Version: claim.Version, Operation: PresignWritePart, Audience: PresignAudience})
	mismatch("wrong-audience", PresignClaim{Object: claim.Object, Version: claim.Version, Operation: claim.Operation, Audience: "some-other-domain"})
	if _, err := authority.Verify("not-base64!!", PresignClaim{Object: claim.Object, Version: claim.Version, Operation: claim.Operation, Audience: PresignAudience}); err == nil {
		t.Fatal("a non-base64 token must refuse verification")
	}
	if _, err := authority.Verify(base64.RawURLEncoding.EncodeToString([]byte("short")), PresignClaim{Object: claim.Object, Version: claim.Version, Operation: claim.Operation, Audience: PresignAudience}); err == nil {
		t.Fatal("a token shorter than its fields must refuse verification")
	}
}

// TestPresignVerifyRefusesExpiredTokens proves the one-clock time window:
// a token verified after its expiry fails, and a clock rewound before the
// token's own issuance fails the same way.
func TestPresignVerifyRefusesExpiredTokens(t *testing.T) {
	clock := newMutableClock()
	authority := newTestAuthority(t, clock)
	claim := testPresignClaim()
	expect := PresignClaim{Object: claim.Object, Version: claim.Version, Operation: claim.Operation, Audience: PresignAudience}
	token, _, err := authority.Issue(claim)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	clock.advance(claim.TTL + time.Second)
	if _, err := authority.Verify(token, expect); err == nil {
		t.Fatal("an expired token must refuse verification")
	} else if code, ok := faults.CodeOf(err); !ok || code != codePresignInvalid {
		t.Fatalf("expiry must surface the presign fault, got %v", err)
	}
	// A clock before the token's own issuance is a forged window and fails
	// identically.
	clock.advance(-2 * (claim.TTL + time.Minute))
	if _, err := authority.Verify(token, expect); err == nil {
		t.Fatal("a token verified before its issuance must refuse verification")
	}
}
