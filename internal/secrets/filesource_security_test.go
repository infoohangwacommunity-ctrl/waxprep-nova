package secrets

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/config"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// TestFileSourceRefusesSymlinkEscape is the reviewer's hostile case, made
// permanent: a symbolic link planted inside the root and pointing outside it
// must never be followed, whatever shape it takes — a direct link, a chain
// of links, or a linked directory — because every access runs through the
// root-confined filesystem. Real canary material sits outside the root to
// prove a followed link would not merely fault but actually load.
func TestFileSourceRefusesSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	outsideLeaf := filepath.Join(outside, "escape.pem")
	if err := os.WriteFile(outsideLeaf, []byte(canaryMaterial), 0o600); err != nil {
		t.Fatalf("could not plant outside material: %v", err)
	}
	dir := t.TempDir()
	// A direct link to the outside file.
	if err := os.Symlink(outsideLeaf, filepath.Join(dir, "leak-direct.pem")); err != nil {
		t.Fatalf("could not plant the direct link: %v", err)
	}
	// A chain: link -> link -> outside file.
	if err := os.Symlink(filepath.Join(dir, "leak-direct.pem"), filepath.Join(dir, "leak-chain.pem")); err != nil {
		t.Fatalf("could not plant the link chain: %v", err)
	}
	// A linked directory pointing outside the root.
	if err := os.Symlink(outside, filepath.Join(dir, "linkdir")); err != nil {
		t.Fatalf("could not plant the linked directory: %v", err)
	}
	src := NewFileSource(dir)
	for _, tc := range []struct {
		label string
		file  string
	}{
		{"direct link", "leak-direct.pem"},
		{"chain of links", "leak-chain.pem"},
		{"linked directory", "linkdir/escape.pem"},
	} {
		_, err := src.Fetch(context.Background(),
			[]Requirement{{Name: "model-gateway-api-key", Consumer: "runtime", File: tc.file}})
		f := requireFault(t, err, codeSecretUnavailable, faults.CategoryResource)
		requireNoCanary(t, f.Error())
	}
}

// TestFileSourceFollowsSymlinkInsideRoot proves the confinement does not
// break legitimate use: a link with a relative target that stays inside the
// root still resolves, because the root refuses only escapes, not links
// themselves. A link whose target is absolute is refused fail-closed even
// when the absolute path names a file inside the root: the rooted resolver
// refuses absolute resolution outright, and a source that may not resolve
// outside its root may not resolve absolute text either.
func TestFileSourceFollowsSymlinkInsideRoot(t *testing.T) {
	dir := t.TempDir()
	writeSecretFile(t, dir, "real.pem", canaryMaterial)
	if err := os.Symlink("real.pem", filepath.Join(dir, "alias.pem")); err != nil {
		t.Fatalf("could not plant the in-root link: %v", err)
	}
	if err := os.Symlink(filepath.Join(dir, "real.pem"), filepath.Join(dir, "alias-absolute.pem")); err != nil {
		t.Fatalf("could not plant the absolute-target link: %v", err)
	}
	fetched, err := NewFileSource(dir).Fetch(context.Background(),
		[]Requirement{{Name: "k", Consumer: "runtime", File: "alias.pem"}})
	if err != nil {
		t.Fatalf("an in-root link must still load: %v", err)
	}
	useAll(t, fetched["k"], canaryMaterial)

	_, err = NewFileSource(dir).Fetch(context.Background(),
		[]Requirement{{Name: "k", Consumer: "runtime", File: "alias-absolute.pem"}})
	f := requireFault(t, err, codeSecretUnavailable, faults.CategoryResource)
	requireNoCanary(t, f.Error())
}

// TestFileSourceStrictModeJudgesPermissionsOnTheReadDescriptor pins the
// same-handle rule: a strict source refuses a group-readable file from the
// descriptor it is about to read through, before a single byte of material
// is copied — so a file swapped between any earlier inspection and this read
// cannot smuggle permissive bytes past the check — while the same file loads
// through a lax source, and an owner-only file loads through both.
func TestFileSourceStrictModeJudgesPermissionsOnTheReadDescriptor(t *testing.T) {
	dir := t.TempDir()
	permissive := writeSecretFile(t, dir, "permissive.pem", canaryMaterial)
	if err := os.Chmod(permissive, 0o644); err != nil {
		t.Fatalf("could not make the file group-readable: %v", err)
	}
	strict := NewFileSource(dir, WithStrictPermissions())
	_, err := strict.Fetch(context.Background(),
		[]Requirement{{Name: "k", Consumer: "runtime", File: "permissive.pem"}})
	f := requireFault(t, err, codeSecretFilePermissions, faults.CategoryResource)
	requireNoCanary(t, f.Error())

	// The same permissive file loads through the lax source.
	fetched, err := NewFileSource(dir).Fetch(context.Background(),
		[]Requirement{{Name: "k", Consumer: "runtime", File: "permissive.pem"}})
	if err != nil {
		t.Fatalf("a lax source must load the permissive file: %v", err)
	}
	useAll(t, fetched["k"], canaryMaterial)

	// An owner-only file loads through the strict source too.
	writeSecretFile(t, dir, "owner-only.pem", canaryMaterial)
	fetched, err = strict.Fetch(context.Background(),
		[]Requirement{{Name: "k", Consumer: "runtime", File: "owner-only.pem"}})
	if err != nil {
		t.Fatalf("a strict source must load an owner-only file: %v", err)
	}
	useAll(t, fetched["k"], canaryMaterial)
}

// TestStrictReadJudgesTheSwappedFileBetweenAuditAndRead is the reviewer's
// replacement race, exercised as the literal sequence: the strict audit
// inspects a file with owner-only bits and passes, the file is then made
// group-readable on disk, and the strict source's read must still refuse
// it — because the read-time permission verdict is taken from the same
// descriptor the material would come through, not remembered from the
// earlier audit.
func TestStrictReadJudgesTheSwappedFileBetweenAuditAndRead(t *testing.T) {
	dir := t.TempDir()
	locked := writeSecretFile(t, dir, "swapped.pem", canaryMaterial)
	src := NewFileSource(dir, WithStrictPermissions())
	reqs := []Requirement{{Name: "k", Consumer: "runtime", File: "swapped.pem"}}
	if err := src.checkPermissions(context.Background(), reqs); err != nil {
		t.Fatalf("the audit must pass on the owner-only file: %v", err)
	}
	// The swap lands between the audit and the read.
	if err := os.Chmod(locked, 0o644); err != nil {
		t.Fatalf("could not make the audited file group-readable: %v", err)
	}
	_, err := src.Fetch(context.Background(), reqs)
	f := requireFault(t, err, codeSecretFilePermissions, faults.CategoryResource)
	requireNoCanary(t, f.Error())
}

// TestFileSourceMissingRootFaultsUnavailable pins the fail-closed root
// itself: a source whose configured directory cannot be opened refuses
// every requirement before any file is considered.
func TestFileSourceMissingRootFaultsUnavailable(t *testing.T) {
	src := NewFileSource(filepath.Join(t.TempDir(), "absent"))
	_, err := src.Fetch(context.Background(),
		[]Requirement{{Name: "k", Consumer: "runtime", File: "k.pem"}})
	if err == nil {
		t.Fatal("a source with no openable root must refuse the fetch")
	}
	f := requireFault(t, err, codeSecretUnavailable, faults.CategoryResource)
	requireNoCanary(t, f.Error())
}

// TestProductionAuditRefusesUnopenableRoot pins the fail-closed audit under
// the derived production wiring: Resolve audits before it fetches, so a root
// that cannot even be opened is refused by the audit, before any file is
// considered.
func TestProductionAuditRefusesUnopenableRoot(t *testing.T) {
	policy := PolicyFor(config.EnvironmentProduction)
	_, err := Resolve(context.Background(),
		FileSourceFor(filepath.Join(t.TempDir(), "absent"), policy),
		policy,
		Requirement{Name: "k", Consumer: "runtime", File: "k.pem"})
	if err == nil {
		t.Fatal("a production audit against a root that cannot be opened must refuse the resolve")
	}
	f := requireFault(t, err, codeSecretUnavailable, faults.CategoryResource)
	requireNoCanary(t, f.Error())
}
