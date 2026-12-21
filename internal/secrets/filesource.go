package secrets

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// groupOtherMask selects the permission bits a strict policy refuses on a
// secret file: any access at all for group or other. Only the owner may read,
// write or execute the material's file.
const groupOtherMask os.FileMode = 0o077

// FileSource loads secrets from files under one root directory. Every
// requirement it serves must name a file relative to that root; a requirement
// with an empty File location is an environment requirement and is rejected
// fail-closed, because a file source cannot load from the environment.
//
// All filesystem access is root-confined: files are opened through os.Root,
// so a path or symbolic link can never escape the configured root, whatever
// the requirement's literal text says. Metadata (type, size and, under a
// strict source, permission bits) is read from the same descriptor the
// material is read through, so a file swapped between an inspection and the
// read cannot smuggle different bytes past the checks.
//
// Fetch owns the size, emptiness and path-safety rules. Permission auditing
// is a policy decision owned by Resolve: when a strict policy resolves
// through a FileSource, Resolve audits the files before any material is read
// (see checkPermissions), and a strict source re-checks the permission bits
// on the descriptor it reads.
type FileSource struct {
	root              string
	strictPermissions bool
}

// FileSourceOption adjusts one file source under construction. Options only
// tighten the source; no option can loosen a rule the acquisition policy
// enforces.
type FileSourceOption func(*FileSource)

// WithStrictPermissions makes the source enforce owner-only permission bits
// on every read: a file readable by group or other is refused with
// SECRET-FILE-PERMISSIONS before a single byte of it is read. The mode is
// judged on the same descriptor the material is read through, so the verdict
// and the bytes can never come from two different files.
func WithStrictPermissions() FileSourceOption {
	return func(s *FileSource) { s.strictPermissions = true }
}

// NewFileSource builds a file source rooted at root. The root is the single
// directory every requirement file is resolved against; requirements never
// name absolute paths or parent directories, and every open happens through
// the root, so nothing can be loaded from outside it — including through a
// symbolic link planted inside it.
func NewFileSource(root string, opts ...FileSourceOption) *FileSource {
	src := &FileSource{root: root}
	for _, opt := range opts {
		if opt != nil {
			opt(src)
		}
	}
	return src
}

// Fetch loads every requirement's material from the files under the source
// root. Requirements are validated and checked for duplicates before any
// I/O; a file that is missing, unreadable, oversized, empty or (under a
// strict source) too permissive fails the whole fetch with a classified
// fault whose detail carries the credential name and the relative path only
// — never file contents.
func (s *FileSource) Fetch(ctx context.Context, reqs []Requirement) (map[string]Secret, error) {
	if err := ctx.Err(); err != nil {
		return nil, faults.Wrap(err, faults.CategoryCancelled, codeSecretCancelled,
			"credential loading was cancelled before the files were read")
	}
	if err := validateRequirements(reqs); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(s.root)
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryResource, codeSecretUnavailable,
			"the configured credential directory could not be opened; no credential file can be loaded")
	}
	// A read-only directory handle's close error cannot corrupt data already
	// read, and the fetch result is what this function owns; the close outcome
	// is acknowledged and nothing more can be done with it.
	defer func() { _ = root.Close() }()
	loaded := make(map[string]Secret, len(reqs))
	for _, req := range reqs {
		if err := ctx.Err(); err != nil {
			return nil, faults.Wrap(err, faults.CategoryCancelled, codeSecretCancelled,
				fmt.Sprintf("credential loading was cancelled before requirement %q", req.Name))
		}
		secret, err := s.fetchOne(root, req)
		if err != nil {
			return nil, err
		}
		loaded[req.Name] = secret
	}
	return loaded, nil
}

// fetchOne loads one requirement through the opened root. The file is opened
// once, confined to the root, and every judgement — type, permission bits,
// size, and the read itself — is made on that one descriptor, so a file
// replaced between an inspection and the read cannot slip a different file
// past the checks. The reader stays bounded, so a file that grows between the
// size check and the read still cannot push more than one byte past the
// bound through memory.
func (s *FileSource) fetchOne(root *os.Root, req Requirement) (Secret, error) {
	rel, err := s.pathFor(req)
	if err != nil {
		return Secret{}, err
	}
	file, err := root.Open(rel)
	if err != nil {
		// The wrapped cause stays reachable through Unwrap only; the detail
		// replaces the raw filesystem text, which could echo material. This
		// is also the path that answers a symbolic link trying to escape the
		// root: the root itself refuses to resolve it, and the refusal is
		// reported as an ordinary unavailable file.
		return Secret{}, faults.Wrap(err, faults.CategoryResource, codeSecretUnavailable,
			fmt.Sprintf("failed to load required credential %q (consumer %q): file %q is missing or unreadable",
				req.Name, req.Consumer, req.File))
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		// The same descriptor the material would be read through is not a
		// readable regular file: a directory, a device, or a descriptor whose
		// metadata cannot even be inspected. One verdict covers all three,
		// and the detail never carries the file's contents.
		return Secret{}, faults.New(faults.CategoryResource, codeSecretUnavailable,
			fmt.Sprintf("failed to load required credential %q (consumer %q): file %q is not a readable regular file",
				req.Name, req.Consumer, req.File))
	}
	if s.strictPermissions && info.Mode()&groupOtherMask != 0 {
		return Secret{}, faults.New(faults.CategoryResource, codeSecretFilePermissions,
			fmt.Sprintf("secret file %q for required credential %q is readable by group or other (%s); make it owner-only, for example 0600",
				req.File, req.Name, info.Mode()))
	}
	if info.Size() > maxMaterialSize {
		return Secret{}, s.oversizedFault(req, info.Size(), "file")
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxMaterialSize+1))
	if err != nil {
		return Secret{}, faults.Wrap(err, faults.CategoryResource, codeSecretUnavailable,
			fmt.Sprintf("failed to load required credential %q (consumer %q): file %q could not be read",
				req.Name, req.Consumer, req.File))
	}
	if len(raw) > maxMaterialSize {
		// The file grew between the size check and the read; the bounded
		// reader kept the copy at one byte past the bound.
		return Secret{}, s.oversizedFault(req, int64(len(raw)), "file")
	}
	material := trimOneTrailingNewline(raw)
	if len(material) == 0 {
		return Secret{}, faults.New(faults.CategoryResource, codeSecretEmpty,
			fmt.Sprintf("required credential %q (consumer %q) is empty: file %q holds no material",
				req.Name, req.Consumer, req.File))
	}
	return New(req.Name, material), nil
}

// oversizedFault builds the size violation for a requirement. Only the size
// travels into the detail; the bytes stay unread.
func (s *FileSource) oversizedFault(req Requirement, size int64, kind string) error {
	return faults.New(faults.CategoryResource, codeSecretOversized,
		fmt.Sprintf("required credential %q (consumer %q) is oversized: %s %q holds %d bytes, the bound is %d",
			req.Name, req.Consumer, kind, req.File, size, maxMaterialSize))
}

// pathFor validates a requirement's file location and returns it as the
// clean relative path the source opens through its root, re-checking the
// path-safety rules even though validateRequirements already ran: the loader
// stays fail-closed on its own, independent of the validation pass above it.
func (s *FileSource) pathFor(req Requirement) (string, error) {
	if req.File == "" {
		return "", faults.New(faults.CategoryConfiguration, codeReqInvalidFile,
			fmt.Sprintf("requirement %q (consumer %q) has no file location; a file source cannot load from the environment",
				req.Name, req.Consumer))
	}
	if filepath.IsAbs(req.File) || hasParentSegment(req.File) {
		return "", faults.New(faults.CategoryConfiguration, codeReqInvalidFile,
			fmt.Sprintf("requirement %q (consumer %q) file %q is not a safe path inside the source root",
				req.Name, req.Consumer, req.File))
	}
	return filepath.Clean(req.File), nil
}

// checkPermissions audits the files named by reqs for permission bits beyond
// the owner and fails closed with SECRET-FILE-PERMISSIONS. It is the
// FileSource half of a strict Policy: Resolve calls it through the
// permissionAuditor interface before delegating to Fetch, so a wide-open
// file is rejected before a single byte of it is read. The audit is
// root-confined like every other access: a symbolic link cannot point the
// audit at a file outside the root. This pass is the early gate; the source
// it audits re-checks the same bits on the descriptor it reads, so a file
// swapped after the audit cannot escape the rule either.
func (s *FileSource) checkPermissions(ctx context.Context, reqs []Requirement) error {
	if err := ctx.Err(); err != nil {
		return faults.Wrap(err, faults.CategoryCancelled, codeSecretCancelled,
			"the permission audit was cancelled before the files were inspected")
	}
	root, err := os.OpenRoot(s.root)
	if err != nil {
		return faults.Wrap(err, faults.CategoryResource, codeSecretUnavailable,
			"the configured credential directory could not be opened for the permission audit")
	}
	defer func() { _ = root.Close() }()
	for _, req := range reqs {
		if req.File == "" {
			// An environment requirement has no file whose bits could be
			// audited; the environment policy governs it instead.
			continue
		}
		rel, err := s.pathFor(req)
		if err != nil {
			return err
		}
		info, err := root.Stat(rel)
		if err != nil {
			return faults.Wrap(err, faults.CategoryResource, codeSecretUnavailable,
				fmt.Sprintf("failed to load required credential %q (consumer %q): file %q is missing or unreadable",
					req.Name, req.Consumer, req.File))
		}
		if info.Mode()&groupOtherMask != 0 {
			return faults.New(faults.CategoryResource, codeSecretFilePermissions,
				fmt.Sprintf("secret file %q for required credential %q is readable by group or other (%s); make it owner-only, for example 0600",
					req.File, req.Name, info.Mode()))
		}
	}
	return nil
}
