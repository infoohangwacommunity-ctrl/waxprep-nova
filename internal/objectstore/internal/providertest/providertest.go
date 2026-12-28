// Package providertest holds the objectstore's shared provider contract
// suite: one suite, run against the filesystem driver and the memory
// driver alike (and, later, the S3 driver), so every storage driver is
// held to the same byte-plane contract — put/head/get fidelity, sentinel
// honesty, range semantics, idempotent re-puts, multipart assembly from an
// arbitrary landing order, abort cleanliness and idempotent reaping. The
// suite is a plain production package with no testing import, exactly the
// pattern the identity, jobs and scheduler store suites established: it
// declares its own TB interface, satisfied structurally by *testing.T.
//
// It does not own: driver behaviour (each driver owns its own), fault
// taxonomies (the suite asserts the objectmodel sentinels and nil-ness,
// never a driver's internal codes, so a driver may classify its own
// failures freely), or content meaning — the suite's bodies are generated
// technical fixtures, content-free by construction.
package providertest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
)

// TB is the suite's view of a test driver: the structural subset of
// *testing.T the suite needs, so the suite stays a production package.
type TB interface {
	// Helper marks the calling function as a test helper.
	Helper()
	// Fatalf fails the test with a formatted message and stops it.
	Fatalf(format string, args ...any)
	// Errorf records a formatted failure and lets the test continue.
	Errorf(format string, args ...any)
	// Fatal fails the test and stops it.
	Fatal(args ...any)
	// Cleanup registers a function to run when the test ends.
	Cleanup(f func())
}

// Factory builds one fresh provider for one suite section: the state a
// section sees is born with it, so no section can inherit another's bytes.
// A factory whose provider holds state the test framework does not already
// clean registers a Cleanup for it through the TB it is given.
type Factory func(tb TB) objectmodel.Provider

// Cleanup is the state-removal hook a factory registers with TB.Cleanup
// when its provider's state outlives the section — a distinct named type
// so the hook reads as what it is: the factory's own tidying, not the
// suite's.
type Cleanup func()

// RunContract runs the full provider contract suite as sequential
// sections, each against a fresh provider from the factory: put/head/get
// fidelity, the missing-key sentinels, range requests, the idempotent
// re-put, multipart assembly from an arbitrary landing order, abort
// cleanliness, idempotent reaping, and the startup probe.
func RunContract(tb TB, factory Factory) {
	tb.Helper()
	ctx := context.Background()
	putHeadGetFidelity(ctx, section(tb, "put-head-get-fidelity"), factory)
	missingKey(ctx, section(tb, "missing-key"), factory)
	rangeRequests(ctx, section(tb, "range-requests"), factory)
	idempotentRePut(ctx, section(tb, "idempotent-re-put"), factory)
	multipartAssembly(ctx, section(tb, "multipart"), factory)
	abortCleanliness(ctx, section(tb, "abort-cleanliness"), factory)
	deleteIfUnreferenced(ctx, section(tb, "delete-if-unreferenced"), factory)
	verifyConfig(ctx, section(tb, "verify-config"), factory)
}

// suiteTenant is the fixed technical tenant identifier the suite's keys
// address: a UUID-shaped constant, test data, never a real tenant.
const suiteTenant = "0193d2c6-0000-7000-8000-000000000001"

// suiteKey proves and returns one valid storage key for a label: the key
// is the content address of the label's digest, and the ParseBlobKey proof
// pins the layout — the suite never drives a key it did not prove.
func suiteKey(tb TB, label string) string {
	tb.Helper()
	sum := sha256.Sum256([]byte("providertest:" + label))
	rendered := hex.EncodeToString(sum[:])
	key := fmt.Sprintf("t/%s/b/%s/%s/%s", suiteTenant, string(objectmodel.AlgorithmSHA256), rendered[:2], rendered)
	ref, err := objectmodel.ParseBlobKey(key)
	if err != nil {
		tb.Fatalf("the suite fixture key must prove: %v", err)
	}
	return ref.Key()
}

// suiteBody generates one deterministic technical fixture body: a rising
// byte pattern seeded per call, content-free by construction.
func suiteBody(size int, seed byte) []byte {
	body := make([]byte, size)
	for i := range body {
		body[i] = seed + byte(i%251)
	}
	return body
}

// readAll drains one ranged get and closes the stream, returning the bytes
// and the stat the provider reported beside them.
func readAll(ctx context.Context, tb TB, provider objectmodel.Provider, key string, spec objectmodel.RangeSpec) ([]byte, objectmodel.BlobStat) {
	tb.Helper()
	stream, stat, err := provider.Get(ctx, key, spec)
	if err != nil {
		tb.Fatalf("get %q: %v", key, err)
	}
	got, err := io.ReadAll(stream)
	if err != nil {
		_ = stream.Close()
		tb.Fatalf("draining the get stream failed: %v", err)
	}
	if err := stream.Close(); err != nil {
		tb.Fatalf("closing the get stream failed: %v", err)
	}
	return got, stat
}

// putAll puts each body at its own key, refusing to continue on the first
// failure so a section's setup cannot half-land.
func putAll(ctx context.Context, tb TB, provider objectmodel.Provider, keys []string, bodies [][]byte) {
	tb.Helper()
	for i, key := range keys {
		if _, err := provider.Put(ctx, key, bytes.NewReader(bodies[i]), int64(len(bodies[i]))); err != nil {
			tb.Fatalf("put %d: %v", i, err)
		}
	}
}

// putHeadGetFidelity proves one put round-trips: the stat carries the
// exact key, the stored size and a non-empty completion token that stays
// stable across put, head and get, and the same bytes come back twice.
func putHeadGetFidelity(ctx context.Context, tb TB, factory Factory) {
	tb.Helper()
	provider := factory(tb)
	key := suiteKey(tb, "fidelity")
	body := suiteBody(257, 1)
	putStat, err := provider.Put(ctx, key, bytes.NewReader(body), int64(len(body)))
	if err != nil {
		tb.Fatalf("put: %v", err)
	}
	if putStat.Key != key || putStat.Size != int64(len(body)) || putStat.ETag == "" {
		tb.Fatalf("the put stat drifted from the written blob: %+v", putStat)
	}
	stat, err := provider.Head(ctx, key)
	if err != nil {
		tb.Fatalf("head after put: %v", err)
	}
	if stat.Key != key || stat.Size != int64(len(body)) || stat.ETag != putStat.ETag {
		tb.Fatalf("the head stat drifted from the put stat: %+v vs %+v", stat, putStat)
	}
	first, firstStat := readAll(ctx, tb, provider, key, objectmodel.RangeSpec{})
	if !bytes.Equal(first, body) {
		tb.Fatalf("the whole-blob get must return the written bytes")
	}
	if firstStat.Key != key || firstStat.Size != int64(len(body)) || firstStat.ETag != stat.ETag {
		tb.Fatalf("the get stat drifted from the head stat: %+v vs %+v", firstStat, stat)
	}
	second, _ := readAll(ctx, tb, provider, key, objectmodel.RangeSpec{})
	if !bytes.Equal(second, body) {
		tb.Fatalf("a second get must return the same bytes")
	}
}

// missingKey proves absence is the sentinel, never a fault, on both the
// streaming and the stat path — and that a failed get hands back no
// stream to leak.
func missingKey(ctx context.Context, tb TB, factory Factory) {
	tb.Helper()
	provider := factory(tb)
	key := suiteKey(tb, "absent")
	stream, _, err := provider.Get(ctx, key, objectmodel.RangeSpec{})
	if !errors.Is(err, objectmodel.ErrBlobNotFound) {
		tb.Fatalf("a get at an absent key must be the not-found sentinel, got %v", err)
	}
	if stream != nil {
		_ = stream.Close()
		tb.Fatalf("a failed get must hand back no stream")
	}
	if _, err := provider.Head(ctx, key); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		tb.Fatalf("a head at an absent key must be the not-found sentinel, got %v", err)
	}
}

// rangeCase is one range expectation: the specification under proof and
// the exact slice it must yield.
type rangeCase struct {
	name string
	spec objectmodel.RangeSpec
	want []byte
}

// rangeCaseTable is the named case collection: a distinct type so the
// composite carries a named element type, per the sanctioned patterns rule.
type rangeCaseTable []rangeCase

// rangeRequests proves the range algebra: the zero specification is the
// whole blob, a positive length may reach exactly the end, a longer length
// is clamped to the remainder, the stat always describes the whole blob,
// and a start beyond the blob is the invalid-range sentinel.
func rangeRequests(ctx context.Context, tb TB, factory Factory) {
	tb.Helper()
	provider := factory(tb)
	key := suiteKey(tb, "ranges")
	body := suiteBody(32, 2)
	putAll(ctx, tb, provider, []string{key}, [][]byte{body})
	cases := rangeCaseTable{
		{"whole blob", objectmodel.RangeSpec{}, body},
		{"prefix", objectmodel.RangeSpec{Start: 2, Length: 5}, body[2:7]},
		{"offset to end", objectmodel.RangeSpec{Start: 10}, body[10:]},
		{"exactly to end", objectmodel.RangeSpec{Start: 16, Length: 16}, body[16:]},
		{"clamped to remainder", objectmodel.RangeSpec{Start: 20, Length: 100}, body[20:]},
	}
	for _, tc := range cases {
		got, stat := readAll(ctx, tb, provider, key, tc.spec)
		if !bytes.Equal(got, tc.want) {
			tb.Fatalf("%s: the ranged bytes drifted from the expected slice", tc.name)
		}
		if stat.Key != key || stat.Size != int64(len(body)) {
			tb.Fatalf("%s: the ranged stat must still describe the whole blob: %+v", tc.name, stat)
		}
	}
	stream, _, err := provider.Get(ctx, key, objectmodel.RangeSpec{Start: int64(len(body)) + 1})
	if !errors.Is(err, objectmodel.ErrRangeInvalid) {
		tb.Fatalf("a start beyond the blob must be the invalid-range sentinel, got %v", err)
	}
	if stream != nil {
		_ = stream.Close()
	}
}

// idempotentRePut proves a re-put is a whole replace: the second body
// wins, no error is raised and no partial residue of the first survives.
func idempotentRePut(ctx context.Context, tb TB, factory Factory) {
	tb.Helper()
	provider := factory(tb)
	key := suiteKey(tb, "re-put")
	first := suiteBody(64, 3)
	second := suiteBody(48, 4)
	putAll(ctx, tb, provider, []string{key, key}, [][]byte{first, second})
	got, _ := readAll(ctx, tb, provider, key, objectmodel.RangeSpec{})
	if !bytes.Equal(got, second) {
		tb.Fatalf("the second put must win whole")
	}
	head, err := provider.Head(ctx, key)
	if err != nil || head.Size != int64(len(second)) {
		tb.Fatalf("the head after a re-put must report the new size: %v %+v", err, head)
	}
}

// multipartAssembly proves the multipart contract: the handle names its
// key and a fresh upload identifier, parts may land in any order (the
// suite lands 3, 1, 2), the completion list may arrive unsorted, the
// assembly is ascending and exact, the head reports the assembled size,
// and a consumed upload is the upload-not-found sentinel.
func multipartAssembly(ctx context.Context, tb TB, factory Factory) {
	tb.Helper()
	provider := factory(tb)
	key := suiteKey(tb, "multipart")
	handle, err := provider.BeginMultipart(ctx, key)
	if err != nil {
		tb.Fatalf("begin: %v", err)
	}
	if handle.Key != key || handle.UploadID == "" {
		tb.Fatalf("the multipart handle must name its key and upload: %+v", handle)
	}
	one := suiteBody(100, 5)
	two := suiteBody(50, 6)
	three := suiteBody(75, 7)
	third, err := provider.UploadPart(ctx, handle, 3, bytes.NewReader(three), int64(len(three)))
	if err != nil {
		tb.Fatalf("upload part 3: %v", err)
	}
	first, err := provider.UploadPart(ctx, handle, 1, bytes.NewReader(one), int64(len(one)))
	if err != nil {
		tb.Fatalf("upload part 1: %v", err)
	}
	second, err := provider.UploadPart(ctx, handle, 2, bytes.NewReader(two), int64(len(two)))
	if err != nil {
		tb.Fatalf("upload part 2: %v", err)
	}
	for _, part := range []objectmodel.PartDescriptor{first, second, third} {
		if part.Number < 1 || part.Size <= 0 || part.ETag == "" {
			tb.Fatalf("a landed part must carry its number, size and token: %+v", part)
		}
	}
	// The completion list deliberately arrives non-ascending: the landing
	// order and the list order are both arbitrary; the assembly is not.
	stat, err := provider.CompleteMultipart(ctx, handle, []objectmodel.PartDescriptor{third, first, second})
	if err != nil {
		tb.Fatalf("complete: %v", err)
	}
	want := append(append(append([]byte(nil), one...), two...), three...)
	if stat.Key != key || stat.Size != int64(len(want)) || stat.ETag == "" {
		tb.Fatalf("the completion stat drifted from the assembled blob: %+v", stat)
	}
	got, _ := readAll(ctx, tb, provider, key, objectmodel.RangeSpec{})
	if !bytes.Equal(got, want) {
		tb.Fatalf("the assembled bytes must be the parts ascending")
	}
	head, err := provider.Head(ctx, key)
	if err != nil || head.Size != int64(len(want)) {
		tb.Fatalf("the head after completion must report the assembled size: %v %+v", err, head)
	}
	if _, err := provider.CompleteMultipart(ctx, handle, []objectmodel.PartDescriptor{third, first, second}); !errors.Is(err, objectmodel.ErrUploadNotFound) {
		tb.Fatalf("completing a consumed upload must be the upload-not-found sentinel, got %v", err)
	}
}

// abortCleanliness proves an aborted upload leaves nothing behind: no
// bytes at the target key, a second abort is the upload-not-found
// sentinel, and so is any late completion.
func abortCleanliness(ctx context.Context, tb TB, factory Factory) {
	tb.Helper()
	provider := factory(tb)
	key := suiteKey(tb, "abort")
	handle, err := provider.BeginMultipart(ctx, key)
	if err != nil {
		tb.Fatalf("begin: %v", err)
	}
	part := suiteBody(40, 8)
	descriptor, err := provider.UploadPart(ctx, handle, 1, bytes.NewReader(part), int64(len(part)))
	if err != nil {
		tb.Fatalf("upload part: %v", err)
	}
	if err := provider.AbortMultipart(ctx, handle); err != nil {
		tb.Fatalf("abort: %v", err)
	}
	if _, _, err := provider.Get(ctx, key, objectmodel.RangeSpec{}); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		tb.Fatalf("an aborted upload must leave no bytes at the key, got %v", err)
	}
	if err := provider.AbortMultipart(ctx, handle); !errors.Is(err, objectmodel.ErrUploadNotFound) {
		tb.Fatalf("aborting a discarded upload must be the upload-not-found sentinel, got %v", err)
	}
	if _, err := provider.CompleteMultipart(ctx, handle, []objectmodel.PartDescriptor{descriptor}); !errors.Is(err, objectmodel.ErrUploadNotFound) {
		tb.Fatalf("completing a discarded upload must be the upload-not-found sentinel, got %v", err)
	}
}

// deleteIfUnreferenced proves reaping is idempotent: one delete removes
// the blob, the head confirms absence, and a second delete on the absent
// key is a no-op, never an error.
func deleteIfUnreferenced(ctx context.Context, tb TB, factory Factory) {
	tb.Helper()
	provider := factory(tb)
	key := suiteKey(tb, "reap")
	body := suiteBody(96, 9)
	putAll(ctx, tb, provider, []string{key}, [][]byte{body})
	if err := provider.DeleteIfUnreferenced(ctx, key); err != nil {
		tb.Fatalf("delete: %v", err)
	}
	if _, err := provider.Head(ctx, key); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		tb.Fatalf("a reaped key must be the not-found sentinel, got %v", err)
	}
	if err := provider.DeleteIfUnreferenced(ctx, key); err != nil {
		tb.Fatalf("reaping an absent key must be a no-op, got %v", err)
	}
}

// verifyConfig proves a freshly built provider passes its own startup
// probe.
func verifyConfig(ctx context.Context, tb TB, factory Factory) {
	tb.Helper()
	provider := factory(tb)
	if err := provider.VerifyConfig(ctx); err != nil {
		tb.Fatalf("a freshly built provider must verify: %v", err)
	}
}

// section returns the TB view that prefixes failures with the section
// name.
func section(tb TB, name string) TB {
	return sectionTB{tb: tb, name: name}
}

// sectionTB prefixes every failure with the contract section's name.
type sectionTB struct {
	tb   TB
	name string
}

// Helper forwards to the wrapped driver.
func (s sectionTB) Helper() { s.tb.Helper() }

// Fatalf fails with the section prefix.
func (s sectionTB) Fatalf(format string, args ...any) {
	s.tb.Fatalf(fmt.Sprintf("%s: %s", s.name, format), args...)
}

// Errorf reports with the section prefix.
func (s sectionTB) Errorf(format string, args ...any) {
	s.tb.Errorf(fmt.Sprintf("%s: %s", s.name, format), args...)
}

// Fatal fails with the section prefix.
func (s sectionTB) Fatal(args ...any) {
	s.tb.Fatal(append([]any{s.name + ":"}, args...)...)
}

// Cleanup registers cleanup with the wrapped driver.
func (s sectionTB) Cleanup(f func()) { s.tb.Cleanup(f) }
