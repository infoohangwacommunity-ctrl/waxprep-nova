// Package fsprovider implements the objectstore's filesystem storage
// driver: the objectmodel.Provider whose bytes live in one root-confined
// directory tree, so a developer with no cloud account runs the full
// system and the provider contract suite runs in every job without
// services. It is the development driver by design — no network, no
// credentials, no tiering — and never a production selection.
//
// It does not own: content meaning (the bytes arrive envelope-sealed by
// the crypt layer and the driver is content-agnostic), the content address
// (the key carries it and the driver proves it), storage classes or
// presigned URLs (the optional provider capabilities the S3 driver alone
// will implement), or any deletion policy — DeleteIfUnreferenced only ever
// reaps bytes the metadata layer proved unreferenced.
//
// Every key is proved with objectmodel.ParseBlobKey before the filesystem
// is touched — the read side of the provider wall — and every path is
// resolved through the held *os.Root, so no key, however malformed, and no
// symbolic link, however planted, can address a file outside the root.
// Objects land atomically: bytes are written to a sibling temporary and
// renamed into place, so a failed put leaves no partial object visible at
// the key, and every blob carries a completion-token sidecar renamed into
// place before the bytes, so a torn write can leave a stale token but
// never a fresh token pinned to stale bytes.
package fsprovider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
)

// Filesystem provider fault codes, fixed technical identifiers inside the
// objectstore's STORE-* taxonomy. The details are fixed technical
// sentences: no failure ever echoes key text, stored bytes or an
// underlying filesystem message — the cause stays reachable through
// Unwrap only, per the faults package's privacy rules.
const (
	codeRootInvalid    = "STORE-FS-ROOT"
	codeRootOpen       = "STORE-FS-ROOT-OPEN"
	codeKeyInvalid     = "STORE-FS-KEY"
	codeIDFailed       = "STORE-FS-ID"
	codeCancelled      = "STORE-FS-CANCELLED"
	codeSizeRejected   = "STORE-FS-SIZE"
	codePartRejected   = "STORE-FS-PART"
	codePutFailed      = "STORE-FS-PUT"
	codeGetFailed      = "STORE-FS-GET"
	codeHeadFailed     = "STORE-FS-HEAD"
	codeTokenMissing   = "STORE-FS-TOKEN"
	codeUploadFailed   = "STORE-FS-UPLOAD"
	codePartFailed     = "STORE-FS-UPLOAD-PART"
	codeCompleteFailed = "STORE-FS-UPLOAD-COMPLETE"
	codeAbortFailed    = "STORE-FS-UPLOAD-ABORT"
	codeDeleteFailed   = "STORE-FS-DELETE"
	codeVerifyFailed   = "STORE-FS-VERIFY"
)

// The fixed technical detail sentences, one per failure shape.
const (
	detailRootInvalid    = "the filesystem provider requires a non-empty storage root directory"
	detailRootOpen       = "the configured storage root could not be created or opened"
	detailKeyInvalid     = "the storage key is not the content-address layout the provider serves"
	detailIDFailed       = "a fresh provider identifier could not be minted"
	detailCancelled      = "the storage operation was cancelled before it started"
	detailSizeRejected   = "the byte stream did not deliver exactly its declared size"
	detailPartRejected   = "the multipart part list is not a legal completion set"
	detailPutFailed      = "the blob could not be written into the storage root"
	detailGetFailed      = "the blob could not be opened for reading"
	detailHeadFailed     = "the blob could not be inspected"
	detailTokenMissing   = "the stored blob is missing its completion token"
	detailUploadFailed   = "the multipart upload could not be opened"
	detailPartFailed     = "the multipart part could not be written"
	detailCompleteFailed = "the multipart upload could not be assembled into its blob"
	detailAbortFailed    = "the multipart upload could not be discarded"
	detailDeleteFailed   = "the blob's bytes could not be removed"
	detailVerifyFailed   = "the storage root did not pass the write-read-delete probe"
	detailVerifyMismatch = "the storage probe read back different bytes than it wrote"
)

// The driver's fixed filesystem facts: owner-only permissions, the
// completion-token sidecar suffix, the multipart staging directory, the
// part manifest, the part file prefix, the temporary-landing infix, the
// upload's recorded key file and the VerifyConfig probe prefix. Named
// constants — technical protocol facts, never words about content.
const (
	dirPerm       fs.FileMode = 0o700
	blobPerm      fs.FileMode = 0o600
	tagSuffix                 = ".tag"
	uploadsName               = ".uploads"
	uploadKeyName             = "key"
	manifestName              = "manifest"
	partPrefix                = "part-"
	tempInfix                 = ".put-"
	probePrefix               = ".verify-"
)

// probeBody is the fixed technical byte string the startup probe writes,
// reads back and deletes; it names no key, no tenant and no content.
var probeBody = []byte("waxprep-fsprovider-verify-probe")

// The internal markers one Provider method hands another classification
// site; none ever escapes the package — every public failure is a sentinel
// or a classified fault.
var (
	errSizeRejected    = errors.New("fsprovider: the byte stream did not deliver exactly its declared size")
	errManifestCorrupt = errors.New("fsprovider: the part manifest is malformed")
	errPartDrift       = errors.New("fsprovider: a landed part drifted from its record")
	errTokenMissing    = errors.New("fsprovider: the completion token sidecar is missing")
)

// Driver is the filesystem objectmodel.Provider: one root-confined
// directory tree addressed by content key. The zero value is not usable;
// New constructs it. It is safe for concurrent use — the held *os.Root is,
// and every landing is an atomic rename — but it offers no cross-process
// locking: one directory, one reaping process, by construction.
type Driver struct {
	root *os.Root
}

// New validates the storage root and returns the driver rooted there. The
// root is created with owner-only permissions when missing, then opened
// once through os.OpenRoot and held for the driver's lifetime: every path
// the driver ever touches resolves through that root, so nothing can be
// addressed outside it.
func New(root string) (*Driver, error) {
	if strings.TrimSpace(root) == "" {
		return nil, faults.New(faults.CategoryConfiguration, codeRootInvalid, detailRootInvalid)
	}
	if err := os.MkdirAll(root, dirPerm); err != nil {
		return nil, faults.Wrap(err, faults.CategoryResource, codeRootOpen, detailRootOpen)
	}
	opened, err := os.OpenRoot(root)
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryResource, codeRootOpen, detailRootOpen)
	}
	return &Driver{root: opened}, nil
}

// Put writes one whole blob at the content-addressed key. The bytes land
// in a sibling temporary file and are renamed into place, and the
// completion token — the hex SHA-256 of exactly the bytes written, opaque
// and never content evidence — is renamed into its sidecar before the
// bytes, so a torn write leaves a stale token that can only make a pinned
// transition refuse, never a fresh token pinned to stale bytes. The copy
// is bounded to one byte past the declared size, so a stream that delivers
// anything else is refused without buffering; a failed put leaves no
// partial object visible at the key.
func (d *Driver) Put(ctx context.Context, key string, body io.Reader, size int64) (objectmodel.BlobStat, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return objectmodel.BlobStat{}, err
	}
	if size < 0 {
		return objectmodel.BlobStat{}, faults.New(faults.CategoryValidation, codeSizeRejected, detailSizeRejected)
	}
	rel := relFor(ref)
	if err := d.root.MkdirAll(filepath.Dir(rel), dirPerm); err != nil {
		return objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryDependency, codePutFailed, detailPutFailed)
	}
	id, err := mintID()
	if err != nil {
		return objectmodel.BlobStat{}, err
	}
	tempRel := rel + tempInfix + id
	token, err := d.writeAtomic(tempRel, body, size)
	if err != nil {
		return objectmodel.BlobStat{}, classifyWrite(err, codePutFailed, detailPutFailed)
	}
	tagRel := rel + tagSuffix
	if err := d.landToken(tagRel, id, token, codePutFailed, detailPutFailed); err != nil {
		// The landed temporary is residue, not a visible object; its
		// removal is best-effort and nothing more can be done with the
		// outcome.
		_ = d.root.Remove(tempRel)
		return objectmodel.BlobStat{}, err
	}
	if err := d.root.Rename(tempRel, rel); err != nil {
		// The token sidecar already names the new bytes, which never became
		// visible; the next successful put replaces both, and until then
		// the stale token can only make a pinned transition refuse — the
		// fail-closed direction.
		return objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryDependency, codePutFailed, detailPutFailed)
	}
	return statFor(ref, size, token), nil
}

// Get streams the blob's bytes, or one range of them, with the stat. The
// zero RangeSpec is the whole blob; a zero length means to the end; a
// positive length is clamped to the remainder; and a negative bound or a
// start beyond the blob's end is ErrRangeInvalid. The returned stream owns
// the open descriptor: closing it closes the file.
func (d *Driver) Get(ctx context.Context, key string, spec objectmodel.RangeSpec) (io.ReadCloser, objectmodel.BlobStat, error) {
	if err := ctx.Err(); err != nil {
		return nil, objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return nil, objectmodel.BlobStat{}, err
	}
	rel := relFor(ref)
	info, err := d.root.Stat(rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, objectmodel.BlobStat{}, objectmodel.ErrBlobNotFound
		}
		return nil, objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryDependency, codeGetFailed, detailGetFailed)
	}
	if !info.Mode().IsRegular() {
		return nil, objectmodel.BlobStat{}, faults.New(faults.CategoryDependency, codeGetFailed, detailGetFailed)
	}
	length, ok := rangeLength(spec, info.Size())
	if !ok {
		return nil, objectmodel.BlobStat{}, objectmodel.ErrRangeInvalid
	}
	token, err := d.readToken(rel)
	if err != nil {
		return nil, objectmodel.BlobStat{}, classifyToken(err, codeGetFailed, detailGetFailed)
	}
	file, err := d.root.Open(rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, objectmodel.BlobStat{}, objectmodel.ErrBlobNotFound
		}
		return nil, objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryDependency, codeGetFailed, detailGetFailed)
	}
	section := io.NewSectionReader(file, spec.Start, length)
	return readCloser{reader: section, closer: file}, statFor(ref, info.Size(), token), nil
}

// Head reports existence, size and the completion token without
// transferring bytes: one stat and one sidecar read.
func (d *Driver) Head(ctx context.Context, key string) (objectmodel.BlobStat, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return objectmodel.BlobStat{}, err
	}
	rel := relFor(ref)
	info, err := d.root.Stat(rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return objectmodel.BlobStat{}, objectmodel.ErrBlobNotFound
		}
		return objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryDependency, codeHeadFailed, detailHeadFailed)
	}
	if !info.Mode().IsRegular() {
		return objectmodel.BlobStat{}, faults.New(faults.CategoryDependency, codeHeadFailed, detailHeadFailed)
	}
	token, err := d.readToken(rel)
	if err != nil {
		return objectmodel.BlobStat{}, classifyToken(err, codeHeadFailed, detailHeadFailed)
	}
	return statFor(ref, info.Size(), token), nil
}

// BeginMultipart opens one provider-side multipart upload: a fresh
// UUIDv7-named staging directory under the key's algorithm branch, holding
// the recorded key, the landed parts and the part manifest.
func (d *Driver) BeginMultipart(ctx context.Context, key string) (objectmodel.MultipartHandle, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.MultipartHandle{}, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return objectmodel.MultipartHandle{}, err
	}
	id, err := mintID()
	if err != nil {
		return objectmodel.MultipartHandle{}, err
	}
	dir := uploadDir(relFor(ref), id)
	if err := d.root.MkdirAll(dir, dirPerm); err != nil {
		return objectmodel.MultipartHandle{}, faults.Wrap(err, faults.CategoryDependency, codeUploadFailed, detailUploadFailed)
	}
	if err := d.root.WriteFile(filepath.Join(dir, uploadKeyName), []byte(ref.Key()), blobPerm); err != nil {
		// The empty staging directory is not an upload; removing it restores
		// the not-found answer for the identifier just minted.
		_ = d.root.RemoveAll(dir)
		return objectmodel.MultipartHandle{}, faults.Wrap(err, faults.CategoryDependency, codeUploadFailed, detailUploadFailed)
	}
	return objectmodel.MultipartHandle{Key: ref.Key(), UploadID: id}, nil
}

// UploadPart stores one numbered part: the bytes land in a sibling
// temporary and are renamed into place, then the manifest record — number,
// size, completion token — is rewritten atomically, dropping any earlier
// record of the same number, so a part landed twice keeps exactly its
// newest bytes. Parts of one upload may land in any order.
func (d *Driver) UploadPart(ctx context.Context, upload objectmodel.MultipartHandle, number int32, body io.Reader, size int64) (objectmodel.PartDescriptor, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.PartDescriptor{}, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(upload.Key)
	if err != nil {
		return objectmodel.PartDescriptor{}, err
	}
	if number < 1 {
		return objectmodel.PartDescriptor{}, faults.New(faults.CategoryValidation, codePartRejected, detailPartRejected)
	}
	if size < 0 {
		return objectmodel.PartDescriptor{}, faults.New(faults.CategoryValidation, codeSizeRejected, detailSizeRejected)
	}
	dir, err := d.resolveUpload(ref, upload.UploadID)
	if err != nil {
		if errors.Is(err, errUploadIO) {
			return objectmodel.PartDescriptor{}, faults.Wrap(err, faults.CategoryDependency, codePartFailed, detailPartFailed)
		}
		return objectmodel.PartDescriptor{}, err
	}
	id, err := mintID()
	if err != nil {
		return objectmodel.PartDescriptor{}, err
	}
	partRel := filepath.Join(dir, partFileName(number))
	tempRel := partRel + tempInfix + id
	token, err := d.writeAtomic(tempRel, body, size)
	if err != nil {
		return objectmodel.PartDescriptor{}, classifyWrite(err, codePartFailed, detailPartFailed)
	}
	if err := d.root.Rename(tempRel, partRel); err != nil {
		_ = d.root.Remove(tempRel)
		return objectmodel.PartDescriptor{}, faults.Wrap(err, faults.CategoryDependency, codePartFailed, detailPartFailed)
	}
	if err := d.recordPart(dir, number, size, token); err != nil {
		// Removing the part file restores the manifest's truth: whatever
		// record exists still names bytes that exist.
		_ = d.root.Remove(partRel)
		return objectmodel.PartDescriptor{}, faults.Wrap(err, faults.CategoryDependency, codePartFailed, detailPartFailed)
	}
	return objectmodel.PartDescriptor{Number: number, Size: size, ETag: token}, nil
}

// CompleteMultipart assembles the parts, ascending by number, into the
// blob at the key: every listed part is verified against the manifest the
// driver recorded, the concatenation lands atomically like a put, and the
// staging directory is consumed. A completion list that is empty, carries
// a duplicate number, or names a part the upload never recorded is
// refused.
func (d *Driver) CompleteMultipart(ctx context.Context, upload objectmodel.MultipartHandle, parts []objectmodel.PartDescriptor) (objectmodel.BlobStat, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(upload.Key)
	if err != nil {
		return objectmodel.BlobStat{}, err
	}
	ordered, err := orderParts(parts)
	if err != nil {
		return objectmodel.BlobStat{}, err
	}
	dir, err := d.resolveUpload(ref, upload.UploadID)
	if err != nil {
		if errors.Is(err, errUploadIO) {
			return objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryDependency, codeCompleteFailed, detailCompleteFailed)
		}
		return objectmodel.BlobStat{}, err
	}
	records, err := d.readManifest(dir)
	if err != nil {
		return objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryDependency, codeCompleteFailed, detailCompleteFailed)
	}
	for _, part := range ordered {
		record, ok := records[part.Number]
		if !ok || record.size != part.Size || record.token != part.ETag {
			return objectmodel.BlobStat{}, faults.New(faults.CategoryValidation, codePartRejected, detailPartRejected)
		}
	}
	rel := relFor(ref)
	if err := d.root.MkdirAll(filepath.Dir(rel), dirPerm); err != nil {
		return objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryDependency, codeCompleteFailed, detailCompleteFailed)
	}
	id, err := mintID()
	if err != nil {
		return objectmodel.BlobStat{}, err
	}
	tempRel := rel + tempInfix + id
	total, err := d.concatenate(tempRel, dir, ordered)
	if err != nil {
		_ = d.root.Remove(tempRel)
		return objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryDependency, codeCompleteFailed, detailCompleteFailed)
	}
	token := compositeToken(ordered)
	tagRel := rel + tagSuffix
	if err := d.landToken(tagRel, id, token, codeCompleteFailed, detailCompleteFailed); err != nil {
		_ = d.root.Remove(tempRel)
		return objectmodel.BlobStat{}, err
	}
	if err := d.root.Rename(tempRel, rel); err != nil {
		return objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryDependency, codeCompleteFailed, detailCompleteFailed)
	}
	if err := d.root.RemoveAll(dir); err != nil {
		// The blob is already whole at the key; a staging directory that
		// could not be consumed leaves exactly the orphan bytes the
		// reconciliation sweeper's reaping path exists for, so the failure
		// is reported and the caller treats the completion as failed.
		return objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryDependency, codeCompleteFailed, detailCompleteFailed)
	}
	return statFor(ref, total, token), nil
}

// AbortMultipart discards an upload in flight and every landed part. A
// completed, already aborted or unknown upload — and a handle whose key is
// not the key the upload was begun for, which names an upload that does
// not exist — is ErrUploadNotFound.
func (d *Driver) AbortMultipart(ctx context.Context, upload objectmodel.MultipartHandle) error {
	if err := ctx.Err(); err != nil {
		return faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(upload.Key)
	if err != nil {
		return err
	}
	dir, err := d.resolveUpload(ref, upload.UploadID)
	if err != nil {
		if errors.Is(err, errUploadIO) {
			return faults.Wrap(err, faults.CategoryDependency, codeAbortFailed, detailAbortFailed)
		}
		return err
	}
	if err := d.root.RemoveAll(dir); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeAbortFailed, detailAbortFailed)
	}
	return nil
}

// DeleteIfUnreferenced removes one blob's bytes and its completion-token
// sidecar after the metadata layer proved no reference remains. Reaping is
// idempotent: an absent key is a no-op, never an error. The now-empty
// directories the key occupied are pruned best-effort, stopping at the
// first directory that still holds anything — a prune that cannot happen
// is residue, never a failure.
func (d *Driver) DeleteIfUnreferenced(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return err
	}
	rel := relFor(ref)
	for _, target := range []string{rel, rel + tagSuffix} {
		if err := d.root.Remove(target); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return faults.Wrap(err, faults.CategoryDependency, codeDeleteFailed, detailDeleteFailed)
		}
	}
	d.pruneEmpty(filepath.Dir(rel))
	return nil
}

// VerifyConfig probes the provider at startup: a fixed technical byte
// string is written inside the root, read back, compared and deleted. No
// blob key is ever touched — the probe lives in the root's own scratch
// namespace — and any failure is the provider-unavailable fault.
func (d *Driver) VerifyConfig(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	id, err := mintID()
	if err != nil {
		return err
	}
	probe := probePrefix + id
	if err := d.root.WriteFile(probe, probeBody, blobPerm); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeVerifyFailed, detailVerifyFailed)
	}
	raw, err := d.root.ReadFile(probe)
	if err != nil {
		_ = d.root.Remove(probe)
		return faults.Wrap(err, faults.CategoryDependency, codeVerifyFailed, detailVerifyFailed)
	}
	if !bytes.Equal(raw, probeBody) {
		_ = d.root.Remove(probe)
		return faults.New(faults.CategoryDependency, codeVerifyFailed, detailVerifyMismatch)
	}
	if err := d.root.Remove(probe); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeVerifyFailed, detailVerifyFailed)
	}
	return nil
}

// parseKey proves the key's shape and returns the blob reference it
// addresses — the read side of the provider wall: no filesystem path is
// ever built from an unproven key. Case-variant spellings of one identity
// are one blob; every path and every stat use the reference's canonical
// rendering.
func parseKey(key string) (objectmodel.BlobRef, error) {
	ref, err := objectmodel.ParseBlobKey(key)
	if err != nil {
		return objectmodel.BlobRef{}, faults.New(faults.CategoryValidation, codeKeyInvalid, detailKeyInvalid)
	}
	return ref, nil
}

// relFor maps one proved reference to its root-relative path: the key's
// own slash layout, verbatim, resolved through the held root.
func relFor(ref objectmodel.BlobRef) string {
	return filepath.FromSlash(ref.Key())
}

// statFor builds one blob's stat from its parsed reference, stored size
// and completion token. The filesystem has no storage classes: the field
// stays empty, and tiering remains the S3 driver's optional capability.
func statFor(ref objectmodel.BlobRef, size int64, token string) objectmodel.BlobStat {
	return objectmodel.BlobStat{
		Key:       ref.Key(),
		Size:      size,
		Hash:      ref.Hash,
		Algorithm: ref.Algorithm,
		ETag:      token,
	}
}

// mintID mints one fresh UUIDv7 identifier for upload and temporary file
// names: time-ordered, minted locally, never derived from any key or
// content.
func mintID() (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", faults.Wrap(err, faults.CategoryInternal, codeIDFailed, detailIDFailed)
	}
	return id.String(), nil
}

// rangeLength resolves one range specification against a blob's size: the
// zero specification is the whole blob, a zero length means to the end, a
// positive length is clamped to the remainder, and a negative bound or a
// start beyond the blob's end is not satisfiable.
func rangeLength(spec objectmodel.RangeSpec, size int64) (int64, bool) {
	if spec.Start < 0 || spec.Length < 0 || spec.Start > size {
		return 0, false
	}
	if spec.Length == 0 {
		return size - spec.Start, true
	}
	if remaining := size - spec.Start; spec.Length > remaining {
		return remaining, true
	}
	return spec.Length, true
}

// orderParts proves a completion list and returns it ascending by number:
// one-based numbers, no duplicates, at least one part. The landing order
// was arbitrary; the assembly order never is.
func orderParts(parts []objectmodel.PartDescriptor) ([]objectmodel.PartDescriptor, error) {
	if len(parts) == 0 {
		return nil, faults.New(faults.CategoryValidation, codePartRejected, detailPartRejected)
	}
	ordered := append([]objectmodel.PartDescriptor(nil), parts...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Number < ordered[j].Number })
	for i, part := range ordered {
		if part.Number < 1 || (i > 0 && part.Number == ordered[i-1].Number) {
			return nil, faults.New(faults.CategoryValidation, codePartRejected, detailPartRejected)
		}
	}
	return ordered, nil
}

// compositeToken computes an assembled multipart blob's completion token:
// the SHA-256 digest over the parts' completion tokens in ascending order
// — a digest of per-part digests, opaque like every token and never a
// content hash.
func compositeToken(ordered []objectmodel.PartDescriptor) string {
	digest := sha256.New()
	for _, part := range ordered {
		digest.Write([]byte(part.ETag))
	}
	return hex.EncodeToString(digest.Sum(nil))
}

// classifyWrite turns one landing failure into its classified fault: the
// declared-size refusal is a validation fault, everything else is the
// operation's own dependency fault.
func classifyWrite(err error, code, detail string) error {
	if errors.Is(err, errSizeRejected) {
		return faults.New(faults.CategoryValidation, codeSizeRejected, detailSizeRejected)
	}
	return faults.Wrap(err, faults.CategoryDependency, code, detail)
}

// errUploadIO marks a staging-read failure inside resolveUpload so its
// callers classify it with their own operation code.
var errUploadIO = errors.New("fsprovider: the upload's staging directory could not be read")

// resolveUpload resolves one multipart handle against the filesystem: the
// staging directory must exist and its recorded key must be the handle's
// own canonical key. A handle that names an upload by the wrong key finds
// no such upload — exactly the answer an identifier-only provider gives —
// and a staging directory that cannot be read is the internal I/O marker
// for the caller to classify.
func (d *Driver) resolveUpload(ref objectmodel.BlobRef, id string) (string, error) {
	dir := uploadDir(relFor(ref), id)
	raw, err := d.root.ReadFile(filepath.Join(dir, uploadKeyName))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", objectmodel.ErrUploadNotFound
		}
		return "", errUploadIO
	}
	if string(raw) != ref.Key() {
		return "", objectmodel.ErrUploadNotFound
	}
	return dir, nil
}

// uploadDir resolves one upload's staging directory from the blob path
// and the upload identifier: the algorithm branch keeps staging beside the
// shard tree the bytes will land in.
func uploadDir(rel, id string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(rel)), uploadsName, id)
}

// partFileName renders one part's staging file name.
func partFileName(number int32) string {
	return partPrefix + strconv.FormatInt(int64(number), 10)
}

// landToken writes one completion-token sidecar through its own temporary
// and renames it into place before any bytes are renamed, so a torn write
// can leave a stale token but never a fresh token on stale bytes. The
// failure classification belongs to the caller's operation; the caller owns
// removing the landed bytes on any later failure.
func (d *Driver) landToken(tagRel, id, token, code, detail string) error {
	tagTemp := tagRel + tempInfix + id
	if err := d.root.WriteFile(tagTemp, []byte(token), blobPerm); err != nil {
		return faults.Wrap(err, faults.CategoryDependency, code, detail)
	}
	if err := d.root.Rename(tagTemp, tagRel); err != nil {
		_ = d.root.Remove(tagTemp)
		return faults.Wrap(err, faults.CategoryDependency, code, detail)
	}
	return nil
}

// writeAtomic writes exactly size bytes from body into one freshly created
// temporary file and returns the hex SHA-256 of the bytes written — the
// deterministic completion token for a driver that writes precisely what
// it was handed, never content evidence. The copy is bounded to one byte
// past the declared size, so a stream that delivers anything else is
// refused; the temporary is removed on every failure path.
func (d *Driver) writeAtomic(tempRel string, body io.Reader, size int64) (string, error) {
	file, err := d.root.OpenFile(tempRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, blobPerm)
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	written, err := io.Copy(file, io.TeeReader(io.LimitReader(body, size+1), digest))
	if err != nil {
		_ = file.Close()
		_ = d.root.Remove(tempRel)
		return "", err
	}
	if err := file.Close(); err != nil {
		_ = d.root.Remove(tempRel)
		return "", err
	}
	if written != size {
		_ = d.root.Remove(tempRel)
		return "", errSizeRejected
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// readToken reads one blob's completion-token sidecar. A blob whose
// sidecar is absent or empty — the only writer puts it in place before the
// bytes — is tampered residue, and the read fails closed rather than
// inventing a token the provider never issued.
func (d *Driver) readToken(rel string) (string, error) {
	raw, err := d.root.ReadFile(rel + tagSuffix)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", errTokenMissing
		}
		return "", err
	}
	if len(raw) == 0 {
		return "", errTokenMissing
	}
	return string(raw), nil
}

// classifyToken turns one sidecar failure into its classified fault: the
// missing-token marker is the token fault; anything else is the caller's
// operation fault.
func classifyToken(err error, code, detail string) error {
	if errors.Is(err, errTokenMissing) {
		return faults.New(faults.CategoryDependency, codeTokenMissing, detailTokenMissing)
	}
	return faults.Wrap(err, faults.CategoryDependency, code, detail)
}

// concatenate copies the landed parts, ascending by number, into one
// temporary file and returns the total byte count. Each part is copied
// whole and its copied size must equal its recorded size, so a part file
// that drifted from its manifest record is refused instead of silently
// assembling something the caller did not upload.
func (d *Driver) concatenate(tempRel, dir string, ordered []objectmodel.PartDescriptor) (int64, error) {
	out, err := d.root.OpenFile(tempRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, blobPerm)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, part := range ordered {
		in, err := d.root.Open(filepath.Join(dir, partFileName(part.Number)))
		if err != nil {
			_ = out.Close()
			return 0, err
		}
		copied, err := io.Copy(out, in)
		closed := in.Close()
		if err != nil {
			_ = out.Close()
			return 0, err
		}
		if closed != nil {
			_ = out.Close()
			return 0, closed
		}
		if copied != part.Size {
			_ = out.Close()
			return 0, errPartDrift
		}
		total += copied
	}
	if err := out.Close(); err != nil {
		return 0, err
	}
	return total, nil
}

// partRecord is one landed part's manifest record.
type partRecord struct {
	size  int64
	token string
}

// readManifest loads the upload's part manifest as a number-keyed record
// map; when a number landed more than once the newest record wins, exactly
// the overwrite UploadPart applied to the part file. A missing manifest is
// an upload with no landed parts.
func (d *Driver) readManifest(dir string) (map[int32]partRecord, error) {
	raw, err := d.root.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return map[int32]partRecord{}, nil
		}
		return nil, err
	}
	records := make(map[int32]partRecord)
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return nil, errManifestCorrupt
		}
		number, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil || number < 1 {
			return nil, errManifestCorrupt
		}
		size, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || size < 0 {
			return nil, errManifestCorrupt
		}
		records[int32(number)] = partRecord{size: size, token: fields[2]}
	}
	return records, nil
}

// recordPart writes the upload's part manifest: one text line per landed
// part — number, size, completion token — rewritten atomically with any
// earlier record of the same number dropped, so the manifest and the part
// files always agree.
func (d *Driver) recordPart(dir string, number int32, size int64, token string) error {
	raw, err := d.root.ReadFile(filepath.Join(dir, manifestName))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var manifest strings.Builder
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return errManifestCorrupt
		}
		recorded, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil || recorded < 1 {
			return errManifestCorrupt
		}
		if int32(recorded) == number {
			continue
		}
		manifest.WriteString(line)
		manifest.WriteByte('\n')
	}
	fmt.Fprintf(&manifest, "%d %d %s\n", number, size, token)
	id, err := mintID()
	if err != nil {
		return err
	}
	temp := filepath.Join(dir, manifestName+tempInfix+id)
	if err := d.root.WriteFile(temp, []byte(manifest.String()), blobPerm); err != nil {
		return err
	}
	if err := d.root.Rename(temp, filepath.Join(dir, manifestName)); err != nil {
		_ = d.root.Remove(temp)
		return err
	}
	return nil
}

// pruneEmpty removes the now-empty directories one blob's key occupied,
// from its shard upward through the tenant branch, stopping at the first
// directory that still holds anything and never touching the root itself.
// Pruning is best-effort housekeeping: a directory that cannot be removed
// is residue, never a failure — the next put recreates whatever it needs.
func (d *Driver) pruneEmpty(dir string) {
	for {
		if err := d.root.Remove(dir); err != nil {
			return
		}
		parent := filepath.Dir(dir)
		if parent == dir || parent == "." {
			return
		}
		dir = parent
	}
}

// readCloser pairs one section reader with the file it reads from, so
// closing the stream closes the descriptor.
type readCloser struct {
	reader io.Reader
	closer io.Closer
}

// Read forwards to the section.
func (r readCloser) Read(p []byte) (int, error) { return r.reader.Read(p) }

// Close closes the descriptor the section reads from.
func (r readCloser) Close() error { return r.closer.Close() }
