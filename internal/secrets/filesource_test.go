package secrets

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// writeSecretFile stores material under a leaf path inside dir with
// owner-only permissions, creating any missing subdirectories.
func writeSecretFile(t *testing.T, dir, leaf, material string) string {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(leaf))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatalf("could not create directory for %s: %v", leaf, err)
	}
	if err := os.WriteFile(full, []byte(material), 0o600); err != nil {
		t.Fatalf("could not write secret file %s: %v", leaf, err)
	}
	if err := os.Chmod(full, 0o600); err != nil {
		t.Fatalf("could not set owner-only mode on %s: %v", leaf, err)
	}
	return full
}

// useAll asserts the secret's material equals want inside the Use callback,
// the only place material is visible.
func useAll(t *testing.T, s Secret, want string) {
	t.Helper()
	var captured []byte
	err := s.Use(func(material []byte) error {
		captured = append(captured, material...)
		return nil
	})
	if err != nil {
		t.Fatalf("Use failed: %v", err)
	}
	if !bytes.Equal(captured, []byte(want)) {
		t.Fatalf("material = %q, want %q", captured, want)
	}
}

func TestFileSourceLoadsValidFile(t *testing.T) {
	dir := t.TempDir()
	writeSecretFile(t, dir, "model-gateway-api-key.pem", canaryMaterial+"\n")
	src := NewFileSource(dir)
	reqs := []Requirement{{Name: "model-gateway-api-key", Consumer: "runtime", File: "model-gateway-api-key.pem"}}
	fetched, err := src.Fetch(context.Background(), reqs)
	if err != nil {
		t.Fatalf("valid file must load: %v", err)
	}
	secret, ok := fetched["model-gateway-api-key"]
	if !ok {
		t.Fatal("fetched set missing the requested name")
	}
	if secret.Name() != "model-gateway-api-key" {
		t.Fatalf("Name = %q", secret.Name())
	}
	if secret.Size() != len(canaryMaterial) {
		t.Fatalf("Size = %d, want %d (one trailing newline trimmed)", secret.Size(), len(canaryMaterial))
	}
	useAll(t, secret, canaryMaterial)
}

func TestFileSourceLoadsNestedFile(t *testing.T) {
	dir := t.TempDir()
	writeSecretFile(t, dir, "secrets/nested/service-token.pem", canaryMaterial)
	src := NewFileSource(dir)
	reqs := []Requirement{{Name: "service-token", Consumer: "modelgateway", File: "secrets/nested/service-token.pem"}}
	fetched, err := src.Fetch(context.Background(), reqs)
	if err != nil {
		t.Fatalf("nested file must load: %v", err)
	}
	useAll(t, fetched["service-token"], canaryMaterial)
}

func TestFileSourceTrimsExactlyOneTrailingNewline(t *testing.T) {
	cases := []struct {
		label  string
		stored string
		want   string
	}{
		{"trailing newline", canaryMaterial + "\n", canaryMaterial},
		{"trailing carriage return and newline", canaryMaterial + "\r\n", canaryMaterial},
		{"two trailing newlines keep one", canaryMaterial + "\n\n", canaryMaterial + "\n"},
		{"internal newline kept", canaryMaterial + "\n" + canaryMaterial + "\n", canaryMaterial + "\n" + canaryMaterial},
		{"lone carriage return is material", canaryMaterial + "\r", canaryMaterial + "\r"},
		{"no trailing newline", canaryMaterial, canaryMaterial},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		writeSecretFile(t, dir, "k.pem", tc.stored)
		fetched, err := NewFileSource(dir).Fetch(context.Background(),
			[]Requirement{{Name: "k", Consumer: "runtime", File: "k.pem"}})
		if err != nil {
			t.Fatalf("%s: fetch failed: %v", tc.label, err)
		}
		secret := fetched["k"]
		if secret.Size() != len(tc.want) {
			t.Fatalf("%s: Size = %d, want %d", tc.label, secret.Size(), len(tc.want))
		}
		useAll(t, secret, tc.want)
	}
}

func TestFileSourceMissingFile(t *testing.T) {
	dir := t.TempDir()
	src := NewFileSource(dir)
	_, err := src.Fetch(context.Background(),
		[]Requirement{{Name: "model-gateway-api-key", Consumer: "runtime", File: "absent.pem"}})
	f := requireFault(t, err, codeSecretUnavailable, faults.CategoryResource)
	if !strings.Contains(f.Error(), "absent.pem") {
		t.Fatalf("SECRET-UNAVAILABLE detail must carry the relative path, got %s", f.Error())
	}
	if !strings.Contains(f.Error(), "model-gateway-api-key") {
		t.Fatalf("SECRET-UNAVAILABLE detail must carry the credential name, got %s", f.Error())
	}
	requireNoCanary(t, f.Error())
}

func TestFileSourceOversizedRejected(t *testing.T) {
	dir := t.TempDir()
	stored := strings.Repeat(canaryMaterial+",", (maxMaterialSize/len(canaryMaterial))+2)
	writeSecretFile(t, dir, "big.pem", stored)
	_, err := NewFileSource(dir).Fetch(context.Background(),
		[]Requirement{{Name: "model-gateway-api-key", Consumer: "runtime", File: "big.pem"}})
	if err == nil {
		t.Fatal("an oversized file must be refused")
	}
	f := requireFault(t, err, codeSecretOversized, faults.CategoryResource)
	requireNoCanary(t, f.Error())
}

func TestFileSourceAcceptsBoundarySize(t *testing.T) {
	dir := t.TempDir()
	stored := strings.Repeat("K", maxMaterialSize)
	writeSecretFile(t, dir, "bound.pem", stored)
	fetched, err := NewFileSource(dir).Fetch(context.Background(),
		[]Requirement{{Name: "k", Consumer: "runtime", File: "bound.pem"}})
	if err != nil {
		t.Fatalf("a file of exactly the bound must load: %v", err)
	}
	if secret := fetched["k"]; secret.Size() != maxMaterialSize {
		t.Fatalf("Size = %d, want %d", secret.Size(), maxMaterialSize)
	}
}

func TestFileSourceEmptyFileRejected(t *testing.T) {
	cases := []struct {
		label  string
		stored string
	}{
		{"only a newline", "\n"},
		{"only a carriage return and newline", "\r\n"},
		{"zero bytes", ""},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		writeSecretFile(t, dir, "empty.pem", tc.stored)
		_, err := NewFileSource(dir).Fetch(context.Background(),
			[]Requirement{{Name: "model-gateway-api-key", Consumer: "runtime", File: "empty.pem"}})
		f := requireFault(t, err, codeSecretEmpty, faults.CategoryResource)
		if !strings.Contains(f.Error(), "empty.pem") {
			t.Fatalf("%s: SECRET-EMPTY detail must carry the path, got %s", tc.label, f.Error())
		}
	}
}

func TestFileSourceDirectoryIsNotASecret(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "hole"), 0o700); err != nil {
		t.Fatalf("could not create directory: %v", err)
	}
	_, err := NewFileSource(dir).Fetch(context.Background(),
		[]Requirement{{Name: "k", Consumer: "runtime", File: "hole"}})
	f := requireFault(t, err, codeSecretUnavailable, faults.CategoryResource)
	if !strings.Contains(f.Error(), "regular file") {
		t.Fatalf("the not-a-regular-file verdict must name the reason, got %s", f.Error())
	}
}

func TestFileSourceRejectsEscapingRequirements(t *testing.T) {
	outside := t.TempDir()
	// Plant real material outside the root to prove the loader never reads
	// it: the fault fires before any open, and no error carries the bytes.
	if err := os.WriteFile(filepath.Join(outside, "escape.pem"), []byte(canaryMaterial), 0o600); err != nil {
		t.Fatalf("could not plant outside material: %v", err)
	}
	dir := t.TempDir()
	src := NewFileSource(dir)
	for _, tc := range []struct {
		label string
		file  string
	}{
		{"parent escape", "../escape.pem"},
		{"hidden parent segment", "sub/../../escape.pem"},
		{"absolute path", filepath.Join(outside, "escape.pem")},
	} {
		_, err := src.Fetch(context.Background(),
			[]Requirement{{Name: "model-gateway-api-key", Consumer: "runtime", File: tc.file}})
		f := requireFault(t, err, codeReqInvalidFile, faults.CategoryConfiguration)
		requireNoCanary(t, f.Error())
	}
}

func TestFileSourceRejectsEnvShapedRequirement(t *testing.T) {
	dir := t.TempDir()
	_, err := NewFileSource(dir).Fetch(context.Background(),
		[]Requirement{{Name: "model-gateway-api-key", Consumer: "runtime"}})
	if err == nil {
		t.Fatal("a file source must refuse a requirement with no file location")
	}
	requireFault(t, err, codeReqInvalidFile, faults.CategoryConfiguration)
}

func TestFileSourceDuplicateNamesRejected(t *testing.T) {
	dir := t.TempDir()
	writeSecretFile(t, dir, "a.pem", canaryMaterial)
	writeSecretFile(t, dir, "b.pem", canaryMaterial)
	_, err := NewFileSource(dir).Fetch(context.Background(), []Requirement{
		{Name: "model-gateway-api-key", Consumer: "runtime", File: "a.pem"},
		{Name: "model-gateway-api-key", Consumer: "modelgateway", File: "b.pem"},
	})
	if err == nil {
		t.Fatal("duplicate requirement names must be refused")
	}
	requireFault(t, err, codeReqDuplicateName, faults.CategoryValidation)
}

func TestFileSourceInvalidRequirementRejected(t *testing.T) {
	dir := t.TempDir()
	_, err := NewFileSource(dir).Fetch(context.Background(),
		[]Requirement{{Name: "model-gateway-api-key", Consumer: "   ", File: "a.pem"}})
	if err == nil {
		t.Fatal("a requirement without a consumer must be refused")
	}
	requireFault(t, err, codeReqInvalidName, faults.CategoryConfiguration)
}

func TestFileSourceCancelledContext(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := NewFileSource(dir).Fetch(ctx,
		[]Requirement{{Name: "model-gateway-api-key", Consumer: "runtime", File: "a.pem"}})
	if err == nil {
		t.Fatal("a cancelled context must stop the fetch")
	}
	requireFault(t, err, codeSecretCancelled, faults.CategoryCancelled)
}

// delayedCancelContext reports no error on its first Err call and
// context.Canceled afterwards, letting a test observe how a source behaves
// when cancellation lands between requirements instead of before the fetch.
type delayedCancelContext struct {
	errCalls int
}

func (c *delayedCancelContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *delayedCancelContext) Done() <-chan struct{}       { return nil }
func (c *delayedCancelContext) Value(key any) any           { return nil }
func (c *delayedCancelContext) Err() error {
	c.errCalls++
	if c.errCalls > 1 {
		return context.Canceled
	}
	return nil
}

func TestFileSourceFetchCancelsBetweenRequirements(t *testing.T) {
	dir := t.TempDir()
	writeSecretFile(t, dir, "a.pem", canaryMaterial)
	writeSecretFile(t, dir, "b.pem", canaryMaterial)
	ctx := &delayedCancelContext{}
	_, err := NewFileSource(dir).Fetch(ctx, []Requirement{
		{Name: "a", Consumer: "runtime", File: "a.pem"},
		{Name: "b", Consumer: "runtime", File: "b.pem"},
	})
	if err == nil {
		t.Fatal("a context cancelled between requirements must stop the fetch")
	}
	requireFault(t, err, codeSecretCancelled, faults.CategoryCancelled)
}

func TestFileSourceUnreadableFileRejected(t *testing.T) {
	if os.Geteuid() == 0 {
		// Root reads files regardless of permission bits, so permission-based
		// unreadability cannot be represented under this uid; the unprivileged
		// environments where the assertion is real exercise it.
		t.Log("running as root: an unreadable regular file cannot be represented")
		return
	}
	dir := t.TempDir()
	full := writeSecretFile(t, dir, "locked.pem", canaryMaterial)
	if err := os.Chmod(full, 0o000); err != nil {
		t.Fatalf("could not lock the secret file: %v", err)
	}
	_, err := NewFileSource(dir).Fetch(context.Background(),
		[]Requirement{{Name: "model-gateway-api-key", Consumer: "runtime", File: "locked.pem"}})
	f := requireFault(t, err, codeSecretUnavailable, faults.CategoryResource)
	if !strings.Contains(f.Error(), "locked.pem") {
		t.Fatalf("unreadable-file detail must carry the path, got %s", f.Error())
	}
	requireNoCanary(t, f.Error())
}

func TestFilePathForRechecksSafetyIndependently(t *testing.T) {
	src := NewFileSource(t.TempDir())
	for _, tc := range []struct {
		label string
		req   Requirement
	}{
		{"no file location", Requirement{Name: "k", Consumer: "runtime"}},
		{"absolute", Requirement{Name: "k", Consumer: "runtime", File: "/etc/passwd"}},
		{"parent segment", Requirement{Name: "k", Consumer: "runtime", File: "../out.pem"}},
	} {
		_, err := src.pathFor(tc.req)
		requireFault(t, err, codeReqInvalidFile, faults.CategoryConfiguration)
	}
	path, err := src.pathFor(Requirement{Name: "k", Consumer: "runtime", File: "sub/k.pem"})
	if err != nil {
		t.Fatalf("a safe relative path must join under the root: %v", err)
	}
	if !strings.HasSuffix(path, filepath.Join("sub", "k.pem")) {
		t.Fatalf("joined path = %q", path)
	}
}

func TestFileSourcePermissionAuditPaths(t *testing.T) {
	dir := t.TempDir()
	writeSecretFile(t, dir, "k.pem", canaryMaterial)
	src := NewFileSource(dir)
	// An environment requirement has no file to audit and is skipped, while
	// the file-backed requirement in the same set is still audited.
	err := src.checkPermissions(context.Background(), []Requirement{
		{Name: "env-shaped", Consumer: "runtime"},
		{Name: "k", Consumer: "runtime", File: "k.pem"},
	})
	if err != nil {
		t.Fatalf("owner-only file must pass the audit: %v", err)
	}
	// An escaping requirement is refused by the audit itself, independently
	// of the validation Resolve runs first.
	err = src.checkPermissions(context.Background(),
		[]Requirement{{Name: "k", Consumer: "runtime", File: "../out.pem"}})
	requireFault(t, err, codeReqInvalidFile, faults.CategoryConfiguration)
	// A cancelled context stops the audit before any file is inspected.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	err = src.checkPermissions(cancelled,
		[]Requirement{{Name: "k", Consumer: "runtime", File: "k.pem"}})
	requireFault(t, err, codeSecretCancelled, faults.CategoryCancelled)
}
