// The Stage 08 measured-evidence tests behind the measures build tag: the
// ingest hash throughput on the proxied path at representative document
// sizes, and the presign issue/verify cost at the configured TTL — the two
// measurements the research's evidence plan names that the at-scale suites
// do not cover. Reproducible by name: go test -tags measures ./internal/objectstore -run 'TestIngestHash|TestPresignCost'.

//go:build measures

package objectstore

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/crypt"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
)

// TestIngestHashThroughputMeasurement measures the streaming ingest hash
// over the proxied path's one-pass accumulator at three representative
// document sizes, reporting the per-size throughput.
func TestIngestHashThroughputMeasurement(t *testing.T) {
	sizes := []struct {
		name  string
		bytes int64
	}{
		{"4KiB note", 4 << 10},
		{"1MiB document", 1 << 20},
		{"64MiB ceiling", 64 << 20},
	}
	for _, size := range sizes {
		body := bytes.Repeat([]byte{0x5a}, int(size.bytes))
		start := time.Now()
		hasher := newHashAccumulator()
		if _, err := io.Copy(hashWriteCloser{hash: hasher}, bytes.NewReader(body)); err != nil {
			t.Fatalf("hash %s: %v", size.name, err)
		}
		_ = hasher.sum()
		elapsed := time.Since(start)
		throughput := float64(size.bytes) / elapsed.Seconds() / (1 << 20)
		t.Logf("%s: hashed in %s (%.0f MiB/s)", size.name, elapsed, throughput)
	}
}

// TestPresignCostMeasurement measures the presign capability's issue and
// verify cost at the configured TTL over the crypt package's real key
// material.
func TestPresignCostMeasurement(t *testing.T) {
	keys, err := crypt.NewKeySet(bytes.Repeat([]byte{0x6b}, 32))
	if err != nil {
		t.Fatalf("key set: %v", err)
	}
	authority, err := NewPresignAuthority(keys, time.Minute, func() time.Time {
		return time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	})
	if err != nil {
		t.Fatalf("authority: %v", err)
	}
	claim := PresignClaim{
		Object:    objectmodel.NewObjectID(),
		Version:   1,
		Operation: PresignRead,
		Audience:  PresignAudience,
		TTL:       time.Minute,
	}
	const rounds = 10_000
	start := time.Now()
	tokens := make([]string, rounds)
	for i := 0; i < rounds; i++ {
		token, _, err := authority.Issue(claim)
		if err != nil {
			t.Fatalf("issue: %v", err)
		}
		tokens[i] = token
	}
	issueElapsed := time.Since(start)
	start = time.Now()
	for _, token := range tokens {
		if _, err := authority.Verify(token, claim); err != nil {
			t.Fatalf("verify: %v", err)
		}
	}
	verifyElapsed := time.Since(start)
	t.Logf("presign over %d rounds: issue %s (%.1f µs/op), verify %s (%.1f µs/op)",
		rounds, issueElapsed, float64(issueElapsed.Microseconds())/rounds,
		verifyElapsed, float64(verifyElapsed.Microseconds())/rounds)
}
