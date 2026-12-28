// mem_test proves the memory storage driver against the shared provider
// contract suite and adds the facts only this driver's own tests can see:
// the copy discipline (no caller ever aliases stored bytes), the
// declared-size gate, the multipart overwrite rule, the handle-key wall,
// and concurrency safety under the race detector. The suite runs from
// here too, so the driver and its contract verify together in one place.
package memprovider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/providertest"
)

// testTenant is the fixed technical tenant identifier this file's keys
// address: test data, never a real tenant.
const testTenant = "0193d2c6-0000-7000-8000-000000000004"

// testKey proves and returns one valid storage key for a label; the
// ParseBlobKey proof pins the layout exactly as the suite does.
func testKey(t *testing.T, label string) string {
	t.Helper()
	sum := sha256.Sum256([]byte("memprovider-test:" + label))
	rendered := hex.EncodeToString(sum[:])
	key := fmt.Sprintf("t/%s/b/%s/%s/%s", testTenant, string(objectmodel.AlgorithmSHA256), rendered[:2], rendered)
	ref, err := objectmodel.ParseBlobKey(key)
	if err != nil {
		t.Fatalf("the test fixture key must prove: %v", err)
	}
	return ref.Key()
}

// TestProviderContract runs the full shared contract suite against the
// memory driver: a fresh driver per section, and the constructor's
// never-nil contract is the factory's own gate.
func TestProviderContract(t *testing.T) {
	providertest.RunContract(t, func(t providertest.TB) objectmodel.Provider {
		driver := New()
		if driver == nil {
			t.Fatal("the memory provider constructor returned no driver")
		}
		return driver
	})
}

// TestStoredBytesAreCopiedBothWays proves the copy discipline: mutating the
// bytes a get hands back cannot change what the driver stores — the caller
// holds a copy, never an alias.
func TestStoredBytesAreCopiedBothWays(t *testing.T) {
	driver := New()
	ctx := context.Background()
	key := testKey(t, "copies")
	body := bytes.Repeat([]byte{3}, 64)
	if _, err := driver.Put(ctx, key, bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatalf("put: %v", err)
	}
	stream, _, err := driver.Get(ctx, key, objectmodel.RangeSpec{})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	got, err := io.ReadAll(stream)
	if err != nil {
		t.Fatalf("draining the get stream failed: %v", err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("closing the get stream failed: %v", err)
	}
	got[0] ^= 0xff
	again, _ := drain(ctx, t, driver, key)
	if !bytes.Equal(again, body) {
		t.Fatal("mutating the returned bytes must not touch the stored bytes")
	}
}

// drain reads one whole-blob get and closes the stream.
func drain(ctx context.Context, t *testing.T, driver *Driver, key string) ([]byte, objectmodel.BlobStat) {
	t.Helper()
	stream, stat, err := driver.Get(ctx, key, objectmodel.RangeSpec{})
	if err != nil {
		t.Fatalf("get %q: %v", key, err)
	}
	got, err := io.ReadAll(stream)
	if err != nil {
		_ = stream.Close()
		t.Fatalf("draining the get stream failed: %v", err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("closing the get stream failed: %v", err)
	}
	return got, stat
}

// TestSizeMismatchRefused proves the declared-size gate: a stream that
// delivers fewer or more bytes than it declared is refused, and no partial
// object is stored.
func TestSizeMismatchRefused(t *testing.T) {
	driver := New()
	ctx := context.Background()
	key := testKey(t, "size-lie")
	if _, err := driver.Put(ctx, key, strings.NewReader("ten bytes "), 100); err == nil {
		t.Fatal("a short stream must be refused")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeSizeRejected {
		t.Fatalf("a short stream must be the size fault, got %v", err)
	}
	if _, err := driver.Put(ctx, key, strings.NewReader("ten bytes plus"), 10); err == nil {
		t.Fatal("an overlong stream must be refused")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeSizeRejected {
		t.Fatalf("an overlong stream must be the size fault, got %v", err)
	}
	if _, err := driver.Head(ctx, key); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("a refused put must store nothing, got %v", err)
	}
	if _, _, err := driver.Get(ctx, key, objectmodel.RangeSpec{}); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("a refused put must store nothing, got %v", err)
	}
}

// TestUploadPartOverwriteReplacesPart proves the multipart overwrite rule:
// landing the same number twice keeps exactly the newest bytes.
func TestUploadPartOverwriteReplacesPart(t *testing.T) {
	driver := New()
	ctx := context.Background()
	key := testKey(t, "overwrite")
	handle, err := driver.BeginMultipart(ctx, key)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	first := bytes.Repeat([]byte{7}, 20)
	second := bytes.Repeat([]byte{9}, 12)
	if _, err := driver.UploadPart(ctx, handle, 1, bytes.NewReader(first), int64(len(first))); err != nil {
		t.Fatalf("upload part (first): %v", err)
	}
	descriptor, err := driver.UploadPart(ctx, handle, 1, bytes.NewReader(second), int64(len(second)))
	if err != nil {
		t.Fatalf("upload part (second): %v", err)
	}
	if descriptor.Size != int64(len(second)) {
		t.Fatalf("the overwritten part must report its newest size: %+v", descriptor)
	}
	stat, err := driver.CompleteMultipart(ctx, handle, []objectmodel.PartDescriptor{descriptor})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if stat.Size != int64(len(second)) {
		t.Fatalf("the assembled blob must be the newest part only: %+v", stat)
	}
	got, _ := drain(ctx, t, driver, key)
	if !bytes.Equal(got, second) {
		t.Fatal("the assembled bytes must be the newest part only")
	}
}

// TestHandleKeyMismatchFindsNoUpload proves a handle whose key is not the
// key its upload was begun for names an upload that does not exist — on
// every multipart method, and without touching the real upload.
func TestHandleKeyMismatchFindsNoUpload(t *testing.T) {
	driver := New()
	ctx := context.Background()
	real := testKey(t, "handle-real")
	wrong := testKey(t, "handle-wrong")
	handle, err := driver.BeginMultipart(ctx, real)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	mismatched := objectmodel.MultipartHandle{Key: wrong, UploadID: handle.UploadID}
	if _, err := driver.UploadPart(ctx, mismatched, 1, strings.NewReader("x"), 1); !errors.Is(err, objectmodel.ErrUploadNotFound) {
		t.Fatalf("a mismatched handle must find no upload, got %v", err)
	}
	if _, err := driver.CompleteMultipart(ctx, mismatched, []objectmodel.PartDescriptor{{Number: 1, Size: 1, ETag: "token"}}); !errors.Is(err, objectmodel.ErrUploadNotFound) {
		t.Fatalf("a mismatched handle must find no upload, got %v", err)
	}
	if err := driver.AbortMultipart(ctx, mismatched); !errors.Is(err, objectmodel.ErrUploadNotFound) {
		t.Fatalf("a mismatched handle must find no upload, got %v", err)
	}
	// The real upload is untouched: it still aborts cleanly.
	if err := driver.AbortMultipart(ctx, handle); err != nil {
		t.Fatalf("the real upload must still abort cleanly: %v", err)
	}
}

// TestConcurrentAccessIsSafe proves the driver is safe for concurrent use:
// many workers put, get, head and reap — their own keys and one shared key
// — and the only tolerated answers are successes, the not-found sentinel
// on the shared key, and byte equality whenever a worker reads its own
// undisputed bytes. The race detector watches every access.
func TestConcurrentAccessIsSafe(t *testing.T) {
	driver := New()
	ctx := context.Background()
	shared := testKey(t, "race-shared")
	const workers = 8
	const rounds = 25
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			key := testKey(t, fmt.Sprintf("race-%d", w))
			body := bytes.Repeat([]byte{byte(w + 1)}, 32+w)
			for i := 0; i < rounds; i++ {
				if _, err := driver.Put(ctx, key, bytes.NewReader(body), int64(len(body))); err != nil {
					t.Errorf("worker %d: put: %v", w, err)
					return
				}
				stream, _, err := driver.Get(ctx, key, objectmodel.RangeSpec{})
				if err != nil {
					t.Errorf("worker %d: get: %v", w, err)
					return
				}
				got, err := io.ReadAll(stream)
				if err != nil {
					_ = stream.Close()
					t.Errorf("worker %d: drain: %v", w, err)
					return
				}
				if err := stream.Close(); err != nil {
					t.Errorf("worker %d: close: %v", w, err)
					return
				}
				if !bytes.Equal(got, body) {
					t.Errorf("worker %d: the own-key bytes drifted", w)
					return
				}
				if _, err := driver.Head(ctx, key); err != nil {
					t.Errorf("worker %d: head: %v", w, err)
					return
				}
				// The shared key is everyone's contention point: a put is a
				// whole replace and a reap may land between any two calls,
				// so only unexpected errors are failures.
				if _, err := driver.Put(ctx, shared, bytes.NewReader(body), int64(len(body))); err != nil {
					t.Errorf("worker %d: shared put: %v", w, err)
					return
				}
				if _, _, err := driver.Get(ctx, shared, objectmodel.RangeSpec{}); err != nil && !errors.Is(err, objectmodel.ErrBlobNotFound) {
					t.Errorf("worker %d: shared get: %v", w, err)
					return
				}
				if err := driver.DeleteIfUnreferenced(ctx, shared); err != nil {
					t.Errorf("worker %d: shared reap: %v", w, err)
					return
				}
			}
			if err := driver.DeleteIfUnreferenced(ctx, key); err != nil {
				t.Errorf("worker %d: reap: %v", w, err)
			}
		}(w)
	}
	wg.Wait()
	if _, err := driver.Head(ctx, shared); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("the shared key must end reaped, got %v", err)
	}
}

// TestCancelledContextIsAFault proves the entry gate: a cancelled caller
// context is the cancelled fault on every Provider method, classified from
// the context alone before any map is touched.
func TestCancelledContextIsAFault(t *testing.T) {
	driver := New()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	key := testKey(t, "cancelled")
	body := bytes.Repeat([]byte{13}, 16)
	handle := objectmodel.MultipartHandle{Key: key, UploadID: "0193d2c6-0000-7000-8000-000000000006"}
	calls := []struct {
		name string
		call func() error
	}{
		{"put", func() error {
			_, err := driver.Put(ctx, key, bytes.NewReader(body), int64(len(body)))
			return err
		}},
		{"get", func() error {
			_, _, err := driver.Get(ctx, key, objectmodel.RangeSpec{})
			return err
		}},
		{"head", func() error {
			_, err := driver.Head(ctx, key)
			return err
		}},
		{"begin", func() error {
			_, err := driver.BeginMultipart(ctx, key)
			return err
		}},
		{"upload part", func() error {
			_, err := driver.UploadPart(ctx, handle, 1, bytes.NewReader(body), int64(len(body)))
			return err
		}},
		{"complete", func() error {
			_, err := driver.CompleteMultipart(ctx, handle, []objectmodel.PartDescriptor{{Number: 1, Size: int64(len(body)), ETag: "token"}})
			return err
		}},
		{"abort", func() error { return driver.AbortMultipart(ctx, handle) }},
		{"delete", func() error { return driver.DeleteIfUnreferenced(ctx, key) }},
		{"verify", func() error { return driver.VerifyConfig(ctx) }},
	}
	for _, call := range calls {
		err := call.call()
		if err == nil {
			t.Fatalf("%s with a cancelled context must fail", call.name)
		}
		if code, ok := faults.CodeOf(err); !ok || code != codeCancelled {
			t.Fatalf("%s with a cancelled context must be the cancelled fault, got %v", call.name, err)
		}
		if category, _, classified := faults.Classify(err); !classified || category != faults.CategoryCancelled {
			t.Fatalf("%s with a cancelled context must be a cancelled fault, got %v", call.name, err)
		}
	}
}

// TestCompleteRejectsIllegalLists proves the completion gate: an empty
// list, a non-positive part number, a duplicate number, a part the upload
// never recorded, and a descriptor that disagrees with what landed are all
// the part-list fault, and the upload survives every refusal.
func TestCompleteRejectsIllegalLists(t *testing.T) {
	driver := New()
	ctx := context.Background()
	key := testKey(t, "illegal-complete")
	body := bytes.Repeat([]byte{17}, 16)
	for _, tc := range []struct {
		name  string
		parts []objectmodel.PartDescriptor
	}{
		{"empty list", nil},
		{"non-positive number", []objectmodel.PartDescriptor{{Number: 0, Size: int64(len(body)), ETag: "token"}}},
		{"duplicate number", []objectmodel.PartDescriptor{
			{Number: 1, Size: int64(len(body)), ETag: "token"},
			{Number: 1, Size: int64(len(body)), ETag: "token"},
		}},
		{"unrecorded part", []objectmodel.PartDescriptor{{Number: 2, Size: int64(len(body)), ETag: "token"}}},
		{"size drift", []objectmodel.PartDescriptor{{Number: 1, Size: 1, ETag: "token"}}},
	} {
		handle, err := driver.BeginMultipart(ctx, key)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		descriptor, err := driver.UploadPart(ctx, handle, 1, bytes.NewReader(body), int64(len(body)))
		if err != nil {
			t.Fatalf("upload part: %v", err)
		}
		if tc.name == "size drift" {
			descriptor.Size = 1
			tc.parts = []objectmodel.PartDescriptor{descriptor}
		}
		_, err = driver.CompleteMultipart(ctx, handle, tc.parts)
		if err == nil {
			t.Fatalf("%s must be refused", tc.name)
		}
		if code, ok := faults.CodeOf(err); !ok || code != codePartRejected {
			t.Fatalf("%s must be the part-list fault, got %v", tc.name, err)
		}
		if category, _, classified := faults.Classify(err); !classified || category != faults.CategoryValidation {
			t.Fatalf("%s must be a validation fault, got %v", tc.name, err)
		}
		// The refused upload survives: it still aborts cleanly.
		if err := driver.AbortMultipart(ctx, handle); err != nil {
			t.Fatalf("%s: the refused upload must survive to abort cleanly: %v", tc.name, err)
		}
	}
}
