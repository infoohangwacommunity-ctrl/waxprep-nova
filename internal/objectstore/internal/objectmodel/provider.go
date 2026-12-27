package objectmodel

import (
	"context"
	"errors"
	"io"
	"time"
	"unicode/utf8"
)

// Provider is the byte-plane contract every storage driver implements: the
// smallest surface every candidate provider honors, internal to the
// objectstore and never re-exported to consumers. Drivers store the
// envelope-encrypted bytes the service hands them and are content-agnostic:
// the content address and the integrity checks belong to the layers above.
//
// Every error a Provider returns is either one of the package sentinels or
// a classified fault (STORE-*): drivers classify from structured evidence
// only — typed provider errors, HTTP status, context and net errors — and
// never inspect or copy provider message text.
type Provider interface {
	// Put writes one whole blob at the content-addressed key, carrying the
	// sealed-byte checksum where the endpoint supports it; a failed put
	// leaves no partial object visible at the key.
	Put(ctx context.Context, key string, body io.Reader, size int64) (BlobStat, error)

	// Get streams the blob's bytes, or one range of them, with the stat; a
	// missing key returns ErrBlobNotFound.
	Get(ctx context.Context, key string, spec RangeSpec) (io.ReadCloser, BlobStat, error)

	// Head reports existence, size and the provider's completion token
	// without transferring bytes.
	Head(ctx context.Context, key string) (BlobStat, error)

	// BeginMultipart opens one provider-side multipart upload for a blob
	// above the configured threshold.
	BeginMultipart(ctx context.Context, key string) (MultipartHandle, error)

	// UploadPart stores one numbered part; parts of one upload may land in
	// any order the service presents them.
	UploadPart(ctx context.Context, upload MultipartHandle, number int32, body io.Reader, size int64) (PartDescriptor, error)

	// CompleteMultipart assembles the parts, ascending by number, into the
	// blob at the key.
	CompleteMultipart(ctx context.Context, upload MultipartHandle, parts []PartDescriptor) (BlobStat, error)

	// AbortMultipart discards an upload in flight and every landed part; a
	// completed or unknown upload returns ErrUploadNotFound.
	AbortMultipart(ctx context.Context, upload MultipartHandle) error

	// DeleteIfUnreferenced removes one blob's bytes after the metadata
	// layer proved no reference remains. This is the SPI's only destructive
	// call: gated to exactly three call sites in the shipped code — the
	// reconciliation sweeper's expired-staging reaping, the post-commit
	// staging reap and the abort path of failed multipart sessions — all
	// three operating exclusively on bytes that never became objects
	// (Part 10 of the Stage 08 research). On versioned
	// endpoints the delete writes a delete marker: the current view stops
	// serving the key and prior versions remain for the repair path.
	DeleteIfUnreferenced(ctx context.Context, key string) error

	// VerifyConfig probes the provider at startup: reachable, credentials
	// valid, versioning state as the settings require.
	VerifyConfig(ctx context.Context) error
}

// ClassTransitioner is the optional tiering capability a provider may
// offer. Archival remains a lifecycle state on providers that cannot tier
// — the abstraction is the S3 API, and the economics are the deployment's.
type ClassTransitioner interface {
	// TransitionClass moves one stored blob into a storage class, pinned to
	// the blob's current provider completion token so the move cannot race
	// a re-put.
	TransitionClass(ctx context.Context, key string, class StorageClass, etag string) error
}

// Presigner is the optional direct-transfer capability: short-lived,
// method- and key-scoped signed URLs the transfers service mints only
// behind one verified capability token. The provider's signature is a
// transport fact, never an authorization decision.
type Presigner interface {
	// PresignGet signs one ranged read URL for the key.
	PresignGet(ctx context.Context, key string, spec RangeSpec, ttl time.Duration) (PresignedURL, error)

	// PresignPut signs one whole-object write URL.
	PresignPut(ctx context.Context, key string, size int64, ttl time.Duration) (PresignedURL, error)

	// PresignUploadPart signs one part-write URL for an in-flight multipart
	// upload: the holder must send exactly the declared part size with the
	// signed headers, against the staged upload the capability named.
	PresignUploadPart(ctx context.Context, upload MultipartHandle, number int32, size int64, ttl time.Duration) (PresignedURL, error)
}

// VersionInfo is one provider-held version of one key's bytes: the
// provider's own version identifier, its opaque completion token, its
// size, and the endpoint's own modification time.
type VersionInfo struct {
	ID           string
	ETag         string
	Size         int64
	LastModified time.Time
}

// VersionHistory is the optional provider-side versioning capability the
// repair path depends on: the provider's own versioned endpoint holds the
// blob's prior versions, so the auditor can re-put from one when the
// current bytes fail verification. Drivers whose endpoints hold no version
// history do not implement it, and the blob simply stays quarantined —
// honesty over invention.
type VersionHistory interface {
	// ListVersions returns the key's stored versions, newest first; an
	// absent key answers the empty list, never a fault.
	ListVersions(ctx context.Context, key string) ([]VersionInfo, error)

	// RestoreVersion re-puts the named prior version's bytes at the key
	// through the provider's own versioned self-copy: the version
	// identifier in the copy source is the immutable pin.
	RestoreVersion(ctx context.Context, key string, versionID string) error
}

// BlobStat reports one stored blob's byte-plane facts as the provider sees
// them: provider observations plus the address fields parsed from the key.
// The ETag is a completion token, opaque and never a content hash — a
// multipart object's ETag is a digest of per-part digests and must never
// be trusted as integrity evidence.
type BlobStat struct {
	Key          string
	Size         int64
	Hash         ContentHash
	Algorithm    HashAlgorithm
	ETag         string
	StorageClass string
}

// RangeSpec selects one byte range of a blob; the zero value is the whole
// blob and Length zero means "to the end".
type RangeSpec struct {
	Start  int64
	Length int64
}

// MultipartHandle names one provider-side multipart upload in flight; the
// store records it on the transfer session and resolves it by session
// identifier.
type MultipartHandle struct {
	Key      string
	UploadID string
}

// PartDescriptor names one uploaded part: ascending one-based number, size
// and the provider's completion token.
type PartDescriptor struct {
	Number int32
	Size   int64
	ETag   string
}

// PresignedURL is one transport fact: a provider-signed URL, its method,
// its expiry and the headers the client must send.
type PresignedURL struct {
	URL       string
	Method    string
	ExpiresAt time.Time
	Headers   map[string]string
}

// The provider sentinels: absence at the byte plane is an answer, never a
// fault, and is indistinguishable between "not present" and "not permitted"
// to every caller outside the service.
var (
	// ErrBlobNotFound means no bytes exist at the key.
	ErrBlobNotFound = errors.New("objectmodel: no bytes exist at the storage key")
	// ErrUploadNotFound means the multipart upload does not exist, already
	// completed or already aborted.
	ErrUploadNotFound = errors.New("objectmodel: the multipart upload does not exist")
	// ErrRangeInvalid means the range is not satisfiable for the blob.
	ErrRangeInvalid = errors.New("objectmodel: the range is not satisfiable")
)

// SniffMediaFamily classifies a byte prefix into one technical media
// family: magic-number prefixes and byte shape only, never a filename,
// never meaning. The classification is total — unknown bytes are
// octet-stream, the most restrictive family — and the order is fixed so
// the answer is deterministic. The rules are a named table of byte
// prefixes compared with bytes.HasPrefix: technical protocol facts, not
// word lists, and precisely the sanctioned fixed-technical-state pattern.
func SniffMediaFamily(prefix []byte) MediaFamily {
	for _, rule := range sniffRules {
		if len(prefix) >= len(rule.prefix) && hasPrefixBytes(prefix, rule.prefix) {
			return rule.family
		}
	}
	// A byte window with no zero byte that is valid UTF-8 is text; every
	// other shape is an unclassified binary stream.
	if len(prefix) > 0 && noZeroByte(prefix) && validUTF8(prefix) {
		return MediaText
	}
	return MediaOctetStream
}

// sniffRule is one magic-prefix classification rule.
type sniffRule struct {
	prefix []byte
	family MediaFamily
}

// sniffTable is the named rule collection: distinct type so the composite
// carries a named element type, per the sanctioned patterns rule.
type sniffTable []sniffRule

// sniffRules is the fixed, ordered rule set. Values are byte signatures of
// published file formats — technical facts about how formats identify
// themselves, not words about content.
var sniffRules = sniffTable{
	{[]byte("%PDF-"), MediaPDF},
	{[]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, MediaImage},
	{[]byte{0xFF, 0xD8, 0xFF}, MediaImage},
	{[]byte("GIF8"), MediaImage},
	{[]byte("ID3"), MediaAudio},
	{[]byte("OggS"), MediaAudio},
	{[]byte("fLaC"), MediaAudio},
}

// hasPrefixBytes reports whether p starts with prefix.
func hasPrefixBytes(p, prefix []byte) bool {
	for i, b := range prefix {
		if p[i] != b {
			return false
		}
	}
	return true
}

// noZeroByte reports whether the window contains no zero byte.
func noZeroByte(p []byte) bool {
	for _, b := range p {
		if b == 0 {
			return false
		}
	}
	return true
}

// validUTF8 reports whether the window is valid UTF-8, by the standard
// library's own definition of a valid rune.
func validUTF8(p []byte) bool {
	for i := 0; i < len(p); {
		r, size := utf8.DecodeRune(p[i:])
		if r == utf8.RuneError && size == 1 {
			return false
		}
		i += size
	}
	return true
}
