// Package memprovider implements the objectstore's memory storage driver:
// the objectmodel.Provider whose bytes live in mutex-guarded maps,
// deterministic and zero-IO, so the provider contract suite, the store
// suites and the service's own tests run without a filesystem or a
// network. It is the test driver by design — production refuses the memory
// selection — and it implements exactly the filesystem driver's
// semantics: the same key wall, the same range rules, the same completion
// tokens, the same multipart assembly.
//
// It does not own: durability (bytes live only as long as the process),
// content meaning (the bytes arrive envelope-sealed and the driver is
// content-agnostic), the content address (the key carries it and the
// driver proves it), or any storage class or presigning capability. The
// stored bytes are copied in and copied out: no caller ever aliases the
// driver's storage.
//
// Every key is proved with objectmodel.ParseBlobKey before any map is
// touched — the read side of the provider wall — and the canonical
// rendering the reference produces is the map's own key, so case-variant
// spellings of one identity are one blob.
package memprovider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"sort"
	"sync"

	"github.com/google/uuid"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
)

// Memory provider fault codes, fixed technical identifiers inside the
// objectstore's STORE-* taxonomy. The details are fixed technical
// sentences: no failure ever echoes key text or stored bytes.
const (
	codeKeyInvalid   = "STORE-MEM-KEY"
	codeIDFailed     = "STORE-MEM-ID"
	codeCancelled    = "STORE-MEM-CANCELLED"
	codeStreamFailed = "STORE-MEM-STREAM"
	codeSizeRejected = "STORE-MEM-SIZE"
	codePartRejected = "STORE-MEM-PART"
)

// The fixed technical detail sentences, one per failure shape.
const (
	detailKeyInvalid   = "the storage key is not the content-address layout the provider serves"
	detailIDFailed     = "a fresh provider identifier could not be minted"
	detailCancelled    = "the storage operation was cancelled before it started"
	detailStreamFailed = "the byte stream could not be read"
	detailSizeRejected = "the byte stream did not deliver exactly its declared size"
	detailPartRejected = "the multipart part list is not a legal completion set"
)

// errSizeRejected is the internal marker for a stream that did not deliver
// exactly its declared size; it never escapes the package.
var errSizeRejected = errors.New("memprovider: the byte stream did not deliver exactly its declared size")

// memBlob is one stored blob: its bytes — held, never aliased by a caller
// — and its completion token.
type memBlob struct {
	data  []byte
	token string
}

// memPart is one landed part of one upload.
type memPart struct {
	data  []byte
	token string
}

// memUpload is one multipart upload in flight: the canonical key it was
// begun for and its landed parts by number.
type memUpload struct {
	key   string
	parts map[int32]memPart
}

// Driver is the memory objectmodel.Provider. The zero value is not usable;
// New constructs it. It is safe for concurrent use: one mutex guards both
// maps, a put is a map assignment, and the single-process claim the
// filesystem driver gets from atomic renames this driver gets from the
// lock.
type Driver struct {
	mu      sync.Mutex
	blobs   map[string]memBlob
	uploads map[string]memUpload
}

// New constructs the driver. There is nothing to configure and nothing to
// probe: the memory provider is ready the moment it exists.
func New() *Driver {
	return &Driver{
		blobs:   make(map[string]memBlob),
		uploads: make(map[string]memUpload),
	}
}

// Put writes one whole blob at the content-addressed key. The stream must
// deliver exactly its declared size — the copy is bounded to one byte past
// it, so a stream that delivers anything else is refused and no partial
// object is stored. The bytes are copied in, and the completion token —
// the hex SHA-256 of exactly the bytes stored, opaque and never content
// evidence — is the token every later stat reports for those bytes.
func (d *Driver) Put(ctx context.Context, key string, body io.Reader, size int64) (objectmodel.BlobStat, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return objectmodel.BlobStat{}, err
	}
	data, err := readExactly(body, size)
	if err != nil {
		return objectmodel.BlobStat{}, classifyRead(err)
	}
	held := append([]byte(nil), data...)
	etag := tokenFor(held)
	d.mu.Lock()
	d.blobs[ref.Key()] = memBlob{data: held, token: etag}
	d.mu.Unlock()
	return statFor(ref, int64(len(held)), etag), nil
}

// Get streams the blob's bytes, or one range of them, with the stat. The
// zero RangeSpec is the whole blob; a zero length means to the end; a
// positive length is clamped to the remainder; and a negative bound or a
// start beyond the blob's end is ErrRangeInvalid. The returned stream is a
// fresh copy of the stored bytes: no caller ever aliases the storage.
func (d *Driver) Get(ctx context.Context, key string, spec objectmodel.RangeSpec) (io.ReadCloser, objectmodel.BlobStat, error) {
	if err := ctx.Err(); err != nil {
		return nil, objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return nil, objectmodel.BlobStat{}, err
	}
	d.mu.Lock()
	blob, ok := d.blobs[ref.Key()]
	d.mu.Unlock()
	if !ok {
		return nil, objectmodel.BlobStat{}, objectmodel.ErrBlobNotFound
	}
	length, ok := rangeLength(spec, int64(len(blob.data)))
	if !ok {
		return nil, objectmodel.BlobStat{}, objectmodel.ErrRangeInvalid
	}
	section := append([]byte(nil), blob.data[spec.Start:spec.Start+length]...)
	stat := statFor(ref, int64(len(blob.data)), blob.token)
	return io.NopCloser(bytes.NewReader(section)), stat, nil
}

// Head reports existence, size and the completion token without
// transferring bytes.
func (d *Driver) Head(ctx context.Context, key string) (objectmodel.BlobStat, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return objectmodel.BlobStat{}, err
	}
	d.mu.Lock()
	blob, ok := d.blobs[ref.Key()]
	d.mu.Unlock()
	if !ok {
		return objectmodel.BlobStat{}, objectmodel.ErrBlobNotFound
	}
	return statFor(ref, int64(len(blob.data)), blob.token), nil
}

// BeginMultipart opens one provider-side multipart upload under a fresh
// UUIDv7 identifier, recording the canonical key it was begun for.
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
	d.mu.Lock()
	d.uploads[id] = memUpload{key: ref.Key(), parts: make(map[int32]memPart)}
	d.mu.Unlock()
	return objectmodel.MultipartHandle{Key: ref.Key(), UploadID: id}, nil
}

// UploadPart stores one numbered part: the stream must deliver exactly its
// declared size, the bytes are copied in, and landing the same number
// twice keeps exactly the newest bytes. Parts of one upload may land in
// any order.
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
	data, err := readExactly(body, size)
	if err != nil {
		return objectmodel.PartDescriptor{}, classifyRead(err)
	}
	held := append([]byte(nil), data...)
	etag := tokenFor(held)
	d.mu.Lock()
	defer d.mu.Unlock()
	inFlight, ok := d.uploads[upload.UploadID]
	if !ok || inFlight.key != ref.Key() {
		return objectmodel.PartDescriptor{}, objectmodel.ErrUploadNotFound
	}
	inFlight.parts[number] = memPart{data: held, token: etag}
	return objectmodel.PartDescriptor{Number: number, Size: size, ETag: etag}, nil
}

// CompleteMultipart assembles the parts, ascending by number, into the
// blob at the key and consumes the upload. The completion list may arrive
// in any order; it must carry at least one part, no duplicates, and only
// parts the upload actually recorded with the sizes and tokens they
// landed with.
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
	d.mu.Lock()
	defer d.mu.Unlock()
	inFlight, ok := d.uploads[upload.UploadID]
	if !ok || inFlight.key != ref.Key() {
		return objectmodel.BlobStat{}, objectmodel.ErrUploadNotFound
	}
	for _, part := range ordered {
		landed, ok := inFlight.parts[part.Number]
		if !ok || int64(len(landed.data)) != part.Size || landed.token != part.ETag {
			return objectmodel.BlobStat{}, faults.New(faults.CategoryValidation, codePartRejected, detailPartRejected)
		}
	}
	assembled := make([]byte, 0, 64)
	for _, part := range ordered {
		assembled = append(assembled, inFlight.parts[part.Number].data...)
	}
	token := compositeToken(ordered)
	d.blobs[inFlight.key] = memBlob{data: assembled, token: token}
	delete(d.uploads, upload.UploadID)
	return statFor(ref, int64(len(assembled)), token), nil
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
	d.mu.Lock()
	defer d.mu.Unlock()
	inFlight, ok := d.uploads[upload.UploadID]
	if !ok || inFlight.key != ref.Key() {
		return objectmodel.ErrUploadNotFound
	}
	delete(d.uploads, upload.UploadID)
	return nil
}

// DeleteIfUnreferenced removes one blob's bytes after the metadata layer
// proved no reference remains. Reaping is idempotent: an absent key is a
// no-op, never an error.
func (d *Driver) DeleteIfUnreferenced(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return err
	}
	d.mu.Lock()
	delete(d.blobs, ref.Key())
	d.mu.Unlock()
	return nil
}

// VerifyConfig proves the provider at startup. The memory provider has no
// configuration and no dependency; a live caller context is the whole
// probe.
func (d *Driver) VerifyConfig(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	return nil
}

// parseKey proves the key's shape and returns the blob reference it
// addresses — the read side of the provider wall — whose canonical
// rendering is the map's own key.
func parseKey(key string) (objectmodel.BlobRef, error) {
	ref, err := objectmodel.ParseBlobKey(key)
	if err != nil {
		return objectmodel.BlobRef{}, faults.New(faults.CategoryValidation, codeKeyInvalid, detailKeyInvalid)
	}
	return ref, nil
}

// statFor builds one blob's stat from its parsed reference, stored size
// and completion token. The memory provider has no storage classes: the
// field stays empty, and tiering remains the S3 driver's optional
// capability.
func statFor(ref objectmodel.BlobRef, size int64, token string) objectmodel.BlobStat {
	return objectmodel.BlobStat{
		Key:       ref.Key(),
		Size:      size,
		Hash:      ref.Hash,
		Algorithm: ref.Algorithm,
		ETag:      token,
	}
}

// mintID mints one fresh UUIDv7 identifier for uploads: time-ordered,
// minted locally, never derived from any key or content.
func mintID() (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", faults.Wrap(err, faults.CategoryInternal, codeIDFailed, detailIDFailed)
	}
	return id.String(), nil
}

// readExactly drains exactly the declared count of bytes from one reader,
// bounded to one byte past it, so a stream that delivers anything else is
// refused; a negative declared size is refused outright.
func readExactly(body io.Reader, size int64) ([]byte, error) {
	if size < 0 {
		return nil, errSizeRejected
	}
	data, err := io.ReadAll(io.LimitReader(body, size+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != size {
		return nil, errSizeRejected
	}
	return data, nil
}

// classifyRead turns one body-read failure into its classified fault: the
// declared-size refusal is a validation fault; anything else means the
// caller's stream could not be read.
func classifyRead(err error) error {
	if errors.Is(err, errSizeRejected) {
		return faults.New(faults.CategoryValidation, codeSizeRejected, detailSizeRejected)
	}
	return faults.Wrap(err, faults.CategoryDependency, codeStreamFailed, detailStreamFailed)
}

// tokenFor computes one stored value's completion token: the hex SHA-256
// of exactly the bytes stored — opaque, deterministic for a driver that
// stores precisely what it was handed, and never content evidence.
func tokenFor(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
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
