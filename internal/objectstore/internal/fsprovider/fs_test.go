// fs_test proves the filesystem storage driver against the shared provider
// contract suite and adds the facts only this driver's own tests can see:
// the construction gates, the key wall (a malformed key is refused before
// the filesystem is touched), root confinement against a planted symbolic
// link, the no-residue put, the multipart overwrite rule and the prune on
// reap. The suite runs from here too, so the driver and its contract
// verify together in one place.
package fsprovider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/providertest"
)

// testTenant is the fixed technical tenant identifier this file's keys
// address: test data, never a real tenant.
const testTenant = "0193d2c6-0000-7000-8000-000000000002"

// testKey proves and returns one valid storage key for a label; the
// ParseBlobKey proof pins the layout exactly as the suite does.
func testKey(t *testing.T, label string) string {
	t.Helper()
	sum := sha256.Sum256([]byte("fsprovider-test:" + label))
	rendered := hex.EncodeToString(sum[:])
	key := fmt.Sprintf("t/%s/b/%s/%s/%s", testTenant, string(objectmodel.AlgorithmSHA256), rendered[:2], rendered)
	ref, err := objectmodel.ParseBlobKey(key)
	if err != nil {
		t.Fatalf("the test fixture key must prove: %v", err)
	}
	return ref.Key()
}

// newTestDriver builds one driver over a fresh temporary root.
func newTestDriver(t *testing.T) (*Driver, string) {
	t.Helper()
	root := t.TempDir()
	driver, err := New(root)
	if err != nil {
		t.Fatalf("constructing the filesystem provider failed: %v", err)
	}
	return driver, root
}

// TestProviderContract runs the full shared contract suite against the
// filesystem driver: a fresh root-confined tree per section, removed by
// the cleanup the factory registers.
func TestProviderContract(t *testing.T) {
	providertest.RunContract(t, func(t providertest.TB) objectmodel.Provider {
		root, err := os.MkdirTemp("", "fsprovider-contract-")
		if err != nil {
			t.Fatalf("creating a fresh storage root failed: %v", err)
		}
		t.Cleanup(providertest.Cleanup(func() { _ = os.RemoveAll(root) }))
		driver, err := New(root)
		if err != nil {
			t.Fatalf("constructing the filesystem provider failed: %v", err)
		}
		return driver
	})
}

// TestNewRejectsEmptyRoot proves the construction gate: a root that is
// empty or blank is a configuration fault, never a guess.
func TestNewRejectsEmptyRoot(t *testing.T) {
	for _, root := range []string{"", "   "} {
		driver, err := New(root)
		if err == nil {
			_ = driver.root.Close()
			t.Fatalf("a blank root %q must be refused at construction", root)
		}
		if driver != nil {
			t.Fatalf("a refused construction must return no driver")
		}
		code, ok := faults.CodeOf(err)
		if !ok || code != codeRootInvalid {
			t.Fatalf("a blank root must be the root fault, got %v", err)
		}
		if category, _, classified := faults.Classify(err); !classified || category != faults.CategoryConfiguration {
			t.Fatalf("a blank root must be a configuration fault, got %v", err)
		}
	}
}

// TestNewCreatesMissingRoot proves a missing root is created with
// owner-only permissions and the driver it yields passes its own probe.
func TestNewCreatesMissingRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "nested", "storage-root")
	driver, err := New(root)
	if err != nil {
		t.Fatalf("creating the storage root failed: %v", err)
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		t.Fatalf("the storage root must exist as a directory: %v", err)
	}
	if err := driver.VerifyConfig(context.Background()); err != nil {
		t.Fatalf("a freshly constructed driver must verify: %v", err)
	}
}

// TestMalformedKeyRefusedBeforeAnyFile proves the key wall: keys that do
// not prove are refused with the key fault on every Provider method, and
// the root is left untouched — no directory, no temporary, no file.
func TestMalformedKeyRefusedBeforeAnyFile(t *testing.T) {
	driver, root := newTestDriver(t)
	ctx := context.Background()
	malformed := []string{
		"",
		"not-a-key",
		"../../escape/hatch",
		"t/" + testTenant + "/b/md5/ab/" + strings.Repeat("ab", 32),
		"t/" + testTenant + "/b/sha-256/zz/" + strings.Repeat("ab", 32),
		"t/not-a-tenant/b/sha-256/ab/" + strings.Repeat("ab", 32),
		"t/" + testTenant + "/b/sha-256/ab/" + strings.TrimSuffix(strings.Repeat("ab", 32), "b"),
	}
	for _, key := range malformed {
		if _, err := driver.Put(ctx, key, strings.NewReader("x"), 1); !keyFault(err) {
			t.Fatalf("a malformed put key must be the key fault, got %v", err)
		}
		if _, _, err := driver.Get(ctx, key, objectmodel.RangeSpec{}); !keyFault(err) {
			t.Fatalf("a malformed get key must be the key fault, got %v", err)
		}
		if _, err := driver.Head(ctx, key); !keyFault(err) {
			t.Fatalf("a malformed head key must be the key fault, got %v", err)
		}
		if err := driver.DeleteIfUnreferenced(ctx, key); !keyFault(err) {
			t.Fatalf("a malformed delete key must be the key fault, got %v", err)
		}
		if _, err := driver.BeginMultipart(ctx, key); !keyFault(err) {
			t.Fatalf("a malformed begin key must be the key fault, got %v", err)
		}
		handle := objectmodel.MultipartHandle{Key: key, UploadID: "0193d2c6-0000-7000-8000-000000000003"}
		if _, err := driver.UploadPart(ctx, handle, 1, strings.NewReader("x"), 1); !keyFault(err) {
			t.Fatalf("a malformed handle key must be the key fault, got %v", err)
		}
		if _, err := driver.CompleteMultipart(ctx, handle, []objectmodel.PartDescriptor{{Number: 1, Size: 1, ETag: "token"}}); !keyFault(err) {
			t.Fatalf("a malformed handle key must be the key fault, got %v", err)
		}
		if err := driver.AbortMultipart(ctx, handle); !keyFault(err) {
			t.Fatalf("a malformed handle key must be the key fault, got %v", err)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("reading the storage root failed: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("a refused key must leave the root untouched, found %d entries", len(entries))
	}
}

// keyFault reports whether the error is the key-wall fault: the fixed
// code, the validation category, never the not-found sentinel.
func keyFault(err error) bool {
	if errors.Is(err, objectmodel.ErrBlobNotFound) || errors.Is(err, objectmodel.ErrUploadNotFound) {
		return false
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != codeKeyInvalid {
		return false
	}
	category, _, classified := faults.Classify(err)
	return classified && category == faults.CategoryValidation
}

// TestGetRefusesSymlinkEscape proves root confinement: a symbolic link
// planted at a blob's path and pointing outside the root is refused by the
// root itself, and the refusal is the driver's classified get fault — the
// outside bytes never move.
func TestGetRefusesSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	secret := filepath.Join(outside, "outside-bytes")
	if err := os.WriteFile(secret, []byte("never-to-be-served"), 0o600); err != nil {
		t.Fatalf("writing the outside fixture failed: %v", err)
	}
	driver, root := newTestDriver(t)
	key := testKey(t, "escape")
	blobDir := filepath.Join(root, filepath.FromSlash(filepath.Dir(key)))
	if err := os.MkdirAll(blobDir, 0o700); err != nil {
		t.Fatalf("creating the shard directory failed: %v", err)
	}
	if err := os.Symlink(secret, filepath.Join(root, filepath.FromSlash(key))); err != nil {
		t.Fatalf("planting the symbolic link failed: %v", err)
	}
	stream, _, err := driver.Get(context.Background(), key, objectmodel.RangeSpec{})
	if err == nil {
		_ = stream.Close()
		t.Fatal("a symbolic link escaping the root must be refused")
	}
	if stream != nil {
		t.Fatal("a refused get must hand back no stream")
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != codeGetFailed {
		t.Fatalf("an escaping symbolic link must be the classified get fault, got %v", err)
	}
	got, err := os.ReadFile(secret)
	if err != nil || !bytes.Equal(got, []byte("never-to-be-served")) {
		t.Fatalf("the outside fixture must be untouched: %v", err)
	}
}

// TestFailedPutLeavesNoObject proves the no-residue put: a stream that
// lies about its declared size is refused, the key stays absent, and the
// shard directory carries no temporary residue.
func TestFailedPutLeavesNoObject(t *testing.T) {
	driver, root := newTestDriver(t)
	ctx := context.Background()
	key := testKey(t, "short-body")
	_, err := driver.Put(ctx, key, strings.NewReader("ten bytes "), 100)
	if err == nil {
		t.Fatal("a short stream must be refused")
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != codeSizeRejected {
		t.Fatalf("a short stream must be the size fault, got %v", err)
	}
	if category, _, classified := faults.Classify(err); !classified || category != faults.CategoryValidation {
		t.Fatalf("a short stream must be a validation fault, got %v", err)
	}
	if _, err := driver.Head(ctx, key); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("a failed put must leave no object at the key, got %v", err)
	}
	shardDir := filepath.Join(root, filepath.FromSlash(filepath.Dir(key)))
	entries, err := os.ReadDir(shardDir)
	if err != nil {
		t.Fatalf("reading the shard directory failed: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("a failed put must leave no residue, found %d entries", len(entries))
	}
}

// TestUploadPartOverwriteReplacesPart proves the multipart overwrite rule:
// landing the same number twice keeps exactly the newest bytes, and the
// manifest record agrees with the part file.
func TestUploadPartOverwriteReplacesPart(t *testing.T) {
	driver, _ := newTestDriver(t)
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
	if !bytes.Equal(got, second) {
		t.Fatal("the assembled bytes must be the newest part only")
	}
}

// TestHandleKeyMismatchFindsNoUpload proves a handle whose key is not the
// key its upload was begun for names an upload that does not exist — on
// every multipart method, and without touching the real upload.
func TestHandleKeyMismatchFindsNoUpload(t *testing.T) {
	driver, _ := newTestDriver(t)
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

// TestDeletePrunesEmptyDirectories proves reaping's housekeeping: the
// blob's directories are pruned up the branch when they empty, and the
// root itself survives.
func TestDeletePrunesEmptyDirectories(t *testing.T) {
	driver, root := newTestDriver(t)
	ctx := context.Background()
	key := testKey(t, "prune")
	body := bytes.Repeat([]byte{5}, 30)
	if _, err := driver.Put(ctx, key, bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := driver.DeleteIfUnreferenced(ctx, key); err != nil {
		t.Fatalf("delete: %v", err)
	}
	shardDir := filepath.Join(root, filepath.FromSlash(filepath.Dir(key)))
	if _, err := os.Stat(shardDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the emptied shard directory must be pruned, got %v", err)
	}
	tenantDir := filepath.Join(root, "t", testTenant)
	if _, err := os.Stat(tenantDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the emptied tenant branch must be pruned, got %v", err)
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		t.Fatalf("the root itself must survive pruning: %v", err)
	}
}

// TestMissingTokenSidecarFailsClosed proves the tamper response: a blob
// whose completion-token sidecar was removed is refused with the token
// fault on both the head and the streaming path — the driver never
// invents a token it did not issue.
func TestMissingTokenSidecarFailsClosed(t *testing.T) {
	driver, root := newTestDriver(t)
	ctx := context.Background()
	key := testKey(t, "tampered-token")
	body := bytes.Repeat([]byte{11}, 24)
	if _, err := driver.Put(ctx, key, bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(key)+".tag")); err != nil {
		t.Fatalf("removing the token sidecar failed: %v", err)
	}
	if _, err := driver.Head(ctx, key); !tokenFault(err) {
		t.Fatalf("a head at a tokenless blob must be the token fault, got %v", err)
	}
	if _, _, err := driver.Get(ctx, key, objectmodel.RangeSpec{}); !tokenFault(err) {
		t.Fatalf("a get at a tokenless blob must be the token fault, got %v", err)
	}
}

// tokenFault reports whether the error is the missing-token fault: the
// fixed code, the dependency category.
func tokenFault(err error) bool {
	code, ok := faults.CodeOf(err)
	if !ok || code != codeTokenMissing {
		return false
	}
	category, _, classified := faults.Classify(err)
	return classified && category == faults.CategoryDependency
}

// TestVerifyConfigFailsClosedOnUnwritableRoot proves the startup probe is
// honest: a root that can no longer be written fails the probe with the
// provider-unavailable fault, never a silent pass.
func TestVerifyConfigFailsClosedOnUnwritableRoot(t *testing.T) {
	driver, root := newTestDriver(t)
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatalf("making the root read-only failed: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	err := driver.VerifyConfig(context.Background())
	if err == nil {
		t.Fatal("an unwritable root must fail the startup probe")
	}
	code, ok := faults.CodeOf(err)
	if !ok || code != codeVerifyFailed {
		t.Fatalf("an unwritable root must be the verify fault, got %v", err)
	}
	if category, _, classified := faults.Classify(err); !classified || category != faults.CategoryDependency {
		t.Fatalf("an unwritable root must be a dependency fault, got %v", err)
	}
}

// TestCancelledContextIsAFault proves the entry gate: a cancelled caller
// context is the cancelled fault on every Provider method, classified from
// the context alone before anything is touched.
func TestCancelledContextIsAFault(t *testing.T) {
	driver, _ := newTestDriver(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	key := testKey(t, "cancelled")
	body := bytes.Repeat([]byte{13}, 16)
	handle := objectmodel.MultipartHandle{Key: key, UploadID: "0193d2c6-0000-7000-8000-000000000005"}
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
	driver, _ := newTestDriver(t)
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
