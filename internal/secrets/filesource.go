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
// Fetch owns the size, emptiness and path-safety rules. Permission auditing
// is a policy decision owned by Resolve: when a strict policy resolves
// through a FileSource, Resolve audits the files before any material is read
// (see checkPermissions).
type FileSource struct {
	root string
}

// NewFileSource builds a file source rooted at root. The root is the single
// directory every requirement file is resolved against; requirements never
// name absolute paths or parent directories, so nothing can be loaded from
// outside it.
func NewFileSource(root string) *FileSource {
	return &FileSource{root: root}
}

// Fetch loads every requirement's material from the files under the source
// root. Requirements are validated and checked for duplicates before any
// I/O; a file that is missing, unreadable, oversized, empty or (under a
// strict policy audited by Resolve) too permissive fails the whole fetch
// with a classified fault whose detail carries the credential name and the
// relative path only — never file contents.
func (s *FileSource) Fetch(ctx context.Context, reqs []Requirement) (map[string]Secret, error) {
	if err := ctx.Err(); err != nil {
		return nil, faults.Wrap(err, faults.CategoryCancelled, codeSecretCancelled,
			"credential loading was cancelled before the files were read")
	}
	if err := validateRequirements(reqs); err != nil {
		return nil, err
	}
	loaded := make(map[string]Secret, len(reqs))
	for _, req := range reqs {
		if err := ctx.Err(); err != nil {
			return nil, faults.Wrap(err, faults.CategoryCancelled, codeSecretCancelled,
				fmt.Sprintf("credential loading was cancelled before requirement %q", req.Name))
		}
		secret, err := s.fetchOne(req)
		if err != nil {
			return nil, err
		}
		loaded[req.Name] = secret
	}
	return loaded, nil
}

// fetchOne loads one requirement. The stat-before-read order means size and
// type are judged on metadata, and the reader stays bounded so a file that
// grows between stat and read still cannot push more than one byte past the
// bound through memory.
func (s *FileSource) fetchOne(req Requirement) (Secret, error) {
	path, err := s.pathFor(req)
	if err != nil {
		return Secret{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		// The wrapped cause stays reachable through Unwrap only; the detail
		// replaces the raw filesystem text, which could echo material.
		return Secret{}, faults.Wrap(err, faults.CategoryResource, codeSecretUnavailable,
			fmt.Sprintf("failed to load required credential %q (consumer %q): file %q is missing or unreadable",
				req.Name, req.Consumer, req.File))
	}
	if !info.Mode().IsRegular() {
		return Secret{}, faults.New(faults.CategoryResource, codeSecretUnavailable,
			fmt.Sprintf("failed to load required credential %q (consumer %q): %q is not a regular file",
				req.Name, req.Consumer, req.File))
	}
	if info.Size() > maxMaterialSize {
		return Secret{}, s.oversizedFault(req, info.Size(), "file")
	}
	raw, err := readBounded(path)
	if err != nil {
		return Secret{}, faults.Wrap(err, faults.CategoryResource, codeSecretUnavailable,
			fmt.Sprintf("failed to load required credential %q (consumer %q): file %q could not be read",
				req.Name, req.Consumer, req.File))
	}
	if len(raw) > maxMaterialSize {
		// The file grew between stat and read; the bounded reader kept the
		// copy at one byte past the bound.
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

// pathFor joins a requirement's file onto the source root, re-checking the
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
	return filepath.Join(s.root, req.File), nil
}

// readBounded reads at most maxMaterialSize+1 bytes from path. The extra byte
// is what makes an oversized value detectable from the read itself without
// ever holding more than the bound in memory.
func readBounded(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	// A read-only handle's close error cannot corrupt data already read, and
	// the read result is what this function owns; the close outcome is
	// acknowledged and nothing more can be done with it.
	defer func() { _ = file.Close() }()
	return io.ReadAll(io.LimitReader(file, maxMaterialSize+1))
}

// checkPermissions audits the files named by reqs for permission bits beyond
// the owner and fails closed with SECRET-FILE-PERMISSIONS. It is the
// FileSource half of a strict Policy: Resolve calls it through the
// permissionAuditor interface before delegating to Fetch, so a wide-open
// file is rejected before a single byte of it is read.
func (s *FileSource) checkPermissions(ctx context.Context, reqs []Requirement) error {
	if err := ctx.Err(); err != nil {
		return faults.Wrap(err, faults.CategoryCancelled, codeSecretCancelled,
			"the permission audit was cancelled before the files were inspected")
	}
	for _, req := range reqs {
		if req.File == "" {
			// An environment requirement has no file whose bits could be
			// audited; the environment policy governs it instead.
			continue
		}
		path, err := s.pathFor(req)
		if err != nil {
			return err
		}
		info, err := os.Stat(path)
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
