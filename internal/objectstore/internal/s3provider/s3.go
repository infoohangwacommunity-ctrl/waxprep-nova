// Package s3provider implements the objectstore's S3-compatible storage
// driver: the objectmodel.Provider whose bytes live behind one S3-compatible
// endpoint. The vendor is configuration — the same driver serves AWS S3,
// Cloudflare R2, Backblaze B2 and a self-hosted MinIO, because a custom base
// endpoint is the whole difference between them (decision D2). It is the
// sole importer of aws-sdk-go-v2 in the repository, and it imports exactly
// the service and core modules, never the config, credentials or manager
// packages: the client is constructed from an aws.Config built here, and the
// credentials arrive as a vault secret whose material is consumed only
// inside secrets.Secret.Use.
//
// It does not own: content meaning (the bytes arrive envelope-sealed by the
// crypt layer and the driver is content-agnostic), the content address (the
// key carries it and the driver proves it), integrity of the layers above
// (the checksum it sends is transport integrity of exactly the bytes handed
// to it — the ETag it reports is the provider's opaque completion token,
// never content evidence), or any deletion policy —
// DeleteIfUnreferenced only ever reaps bytes the metadata layer proved
// unreferenced, and on a versioned endpoint the delete writes a delete
// marker: the current view stops serving the key and prior versions remain
// for the repair path.
//
// Every key is proved with objectmodel.ParseBlobKey before the endpoint is
// touched — the read side of the provider wall — and every error the driver
// returns is either one of the package sentinels or a classified STORE-*
// fault, derived in classify.go from structured evidence only: typed SDK
// errors, the HTTP status, the caller's context and net errors, never
// provider message text.
package s3provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// Config is the driver's deployment facts: one base endpoint address, the
// region the endpoint signs with, the bucket every key lives in, and the two
// selection switches. ForcePathStyle addresses the bucket in the path — the
// form every non-AWS endpoint requires. RequireVersioning makes the startup
// probe refuse a bucket whose versioning is not enabled, the fail-closed
// answer to the repair path's dependence on prior versions.
type Config struct {
	Endpoint          string
	Region            string
	Bucket            string
	ForcePathStyle    bool
	RequireVersioning bool
}

// The endpoint's accepted URI schemes, named constants: technical protocol
// facts compared by value, never words about content.
const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

// Driver is the S3-compatible objectmodel.Provider: one endpoint, one
// bucket, one held client. The zero value is not usable; New constructs it.
// It is safe for concurrent use — the SDK client it holds is — and it keeps
// no per-upload state: the provider is the state, addressed by the handles
// it issued.
type Driver struct {
	client            *s3.Client
	presigner         *s3.PresignClient
	bucket            string
	requireVersioning bool
	now               func() time.Time
}

// errCredentialsShape is the internal marker for credential material that is
// not the fixed two-line shape; it never escapes the package — the public
// failure is the classified configuration fault.
var errCredentialsShape = errors.New("s3provider: the credential secret is not two non-empty lines")

// errSizeRejected is the internal marker for a stream that did not deliver
// exactly its declared size; it never escapes the package.
var errSizeRejected = errors.New("s3provider: the byte stream did not deliver exactly its declared size")

// New validates the configuration, consumes the credential secret once
// inside Use, and returns the driver pointed at the endpoint. The endpoint
// must be a base address — scheme http or https and a host, with no path,
// userinfo, query or fragment — the region and the bucket must be named, and
// the clock must be injected; a nil clock is never defaulted. The secret
// must carry exactly two non-empty lines, the access key then the secret
// key; anything else is a construction fault. The material leaves the secret
// only inside Use, where the two lines are copied into the private static
// credentials provider the SDK signs with — the deliberate, greppable
// consumption the secrets package documents, after which the temporary copy
// is wiped.
func New(cfg Config, credentials secrets.Secret, now func() time.Time) (*Driver, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	if now == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeConfigInvalid, detailClockMissing)
	}
	var held *staticCredentials
	if err := credentials.Use(func(material []byte) error {
		accessKey, secretKey, ok := parseCredentials(material)
		if !ok {
			return errCredentialsShape
		}
		held = &staticCredentials{value: aws.Credentials{
			AccessKeyID:     accessKey,
			SecretAccessKey: secretKey,
		}}
		return nil
	}); err != nil {
		if errors.Is(err, errCredentialsShape) {
			return nil, faults.New(faults.CategoryConfiguration, codeConfigInvalid, detailCredentials)
		}
		return nil, faults.Wrap(err, faults.CategoryConfiguration, codeConfigInvalid, detailCredentials)
	}
	client := s3.NewFromConfig(aws.Config{
		Region:      cfg.Region,
		Credentials: held,
	}, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(cfg.Endpoint)
		o.UsePathStyle = cfg.ForcePathStyle
	})
	return &Driver{
		client:            client,
		presigner:         s3.NewPresignClient(client),
		bucket:            cfg.Bucket,
		requireVersioning: cfg.RequireVersioning,
		now:               now,
	}, nil
}

// validateConfig proves the deployment facts are usable: a base-address
// endpoint, a named region, a named bucket. Each refusal is the fixed
// configuration fault for its own shape, so a misconfiguration names its
// rule without ever echoing the configured values.
func validateConfig(cfg Config) error {
	parsed, err := url.Parse(cfg.Endpoint)
	if err != nil {
		return faults.New(faults.CategoryConfiguration, codeConfigInvalid, detailEndpointShape)
	}
	if (parsed.Scheme != schemeHTTP && parsed.Scheme != schemeHTTPS) ||
		parsed.Hostname() == "" ||
		(parsed.Path != "" && parsed.Path != "/") ||
		parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
		return faults.New(faults.CategoryConfiguration, codeConfigInvalid, detailEndpointShape)
	}
	if strings.TrimSpace(cfg.Region) == "" {
		return faults.New(faults.CategoryConfiguration, codeConfigInvalid, detailRegionMissing)
	}
	if strings.TrimSpace(cfg.Bucket) == "" {
		return faults.New(faults.CategoryConfiguration, codeConfigInvalid, detailBucketMissing)
	}
	return nil
}

// Put writes one whole blob at the content-addressed key. The stream must
// deliver exactly its declared size — the read is bounded to one byte past
// it, so a stream that delivers anything else is refused and no request is
// sent. The SHA-256 checksum the request carries is transport integrity of
// exactly the bytes handed to the provider: base64 of the sealed bytes'
// digest, computed once while the bytes are held for the request, because a
// header checksum must exist before the body streams — the whole-blob path
// is for bounded writes, and larger blobs belong to multipart. The ETag the
// stat carries is the provider's opaque completion token, never trusted as
// content evidence.
func (d *Driver) Put(ctx context.Context, key string, body io.Reader, size int64) (objectmodel.BlobStat, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return objectmodel.BlobStat{}, err
	}
	held, err := readExactly(body, size)
	if err != nil {
		return objectmodel.BlobStat{}, classifyRead(err)
	}
	out, err := d.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:         aws.String(d.bucket),
		Key:            aws.String(ref.Key()),
		Body:           bytes.NewReader(held),
		ContentLength:  aws.Int64(size),
		ChecksumSHA256: aws.String(checksumOf(held)),
	})
	if err != nil {
		return objectmodel.BlobStat{}, classifyAnswer(err, sitePut)
	}
	token := aws.ToString(out.ETag)
	if token == "" {
		return objectmodel.BlobStat{}, faults.New(faults.CategoryDependency, codeTokenMissing, detailTokenMissing)
	}
	return statFor(ref, size, token, ""), nil
}

// Get streams the blob's bytes, or one range of them, with the stat. The
// zero RangeSpec is the whole blob; a zero length means to the end; a
// positive length is named to its last byte and the endpoint clamps it to
// the remainder, exactly the algebra the filesystem and memory drivers
// enforce locally; and a negative bound is the invalid-range sentinel before
// any request is sent. The endpoint is the size authority: a start beyond
// the blob is its unsatisfiable-range answer, and the driver maps that
// answer to the range sentinel. The stat always describes the whole blob —
// the ranged answer's content-range carries the total, and an endpoint that
// omits it is asked by one head rather than reported a slice as the whole.
// The returned stream owns the transport body: closing it closes the
// response.
func (d *Driver) Get(ctx context.Context, key string, spec objectmodel.RangeSpec) (io.ReadCloser, objectmodel.BlobStat, error) {
	if err := ctx.Err(); err != nil {
		return nil, objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return nil, objectmodel.BlobStat{}, err
	}
	if spec.Start < 0 || spec.Length < 0 {
		return nil, objectmodel.BlobStat{}, objectmodel.ErrRangeInvalid
	}
	input := &s3.GetObjectInput{
		Bucket: aws.String(d.bucket),
		Key:    aws.String(ref.Key()),
	}
	ranged := rangeHeader(spec) != ""
	if ranged {
		input.Range = aws.String(rangeHeader(spec))
	}
	out, err := d.client.GetObject(ctx, input)
	if err != nil {
		return nil, objectmodel.BlobStat{}, classifyAnswer(err, siteGet)
	}
	token := aws.ToString(out.ETag)
	if token == "" {
		_ = out.Body.Close()
		return nil, objectmodel.BlobStat{}, faults.New(faults.CategoryDependency, codeTokenMissing, detailTokenMissing)
	}
	size, err := d.wholeSize(ctx, ref, out, ranged)
	if err != nil {
		_ = out.Body.Close()
		return nil, objectmodel.BlobStat{}, err
	}
	return out.Body, statFor(ref, size, token, string(out.StorageClass)), nil
}

// Head reports existence, size and the provider's completion token without
// transferring bytes.
func (d *Driver) Head(ctx context.Context, key string) (objectmodel.BlobStat, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.BlobStat{}, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return objectmodel.BlobStat{}, err
	}
	out, err := d.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(d.bucket),
		Key:    aws.String(ref.Key()),
	})
	if err != nil {
		return objectmodel.BlobStat{}, classifyAnswer(err, siteHead)
	}
	if out.ContentLength == nil {
		return objectmodel.BlobStat{}, faults.New(faults.CategoryDependency, codeHeadFailed, detailHeadFailed)
	}
	token := aws.ToString(out.ETag)
	if token == "" {
		return objectmodel.BlobStat{}, faults.New(faults.CategoryDependency, codeTokenMissing, detailTokenMissing)
	}
	return statFor(ref, aws.ToInt64(out.ContentLength), token, string(out.StorageClass)), nil
}

// BeginMultipart opens one provider-side multipart upload for the key and
// returns the handle the provider issued.
func (d *Driver) BeginMultipart(ctx context.Context, key string) (objectmodel.MultipartHandle, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.MultipartHandle{}, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return objectmodel.MultipartHandle{}, err
	}
	out, err := d.client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: aws.String(d.bucket),
		Key:    aws.String(ref.Key()),
	})
	if err != nil {
		return objectmodel.MultipartHandle{}, classifyAnswer(err, siteUpload)
	}
	id := aws.ToString(out.UploadId)
	if id == "" {
		return objectmodel.MultipartHandle{}, faults.New(faults.CategoryDependency, codeUploadFailed, detailUploadFailed)
	}
	return objectmodel.MultipartHandle{Key: ref.Key(), UploadID: id}, nil
}

// UploadPart stores one numbered part: the stream must deliver exactly its
// declared size, and the request carries the base64 SHA-256 of exactly the
// part bytes handed to the provider — the same transport-integrity contract
// as a whole-blob put. Parts of one upload may land in any order, and the
// returned descriptor carries the provider's own completion token for the
// part. The driver holds no per-part state: the provider records the parts
// the handle names.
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
	held, err := readExactly(body, size)
	if err != nil {
		return objectmodel.PartDescriptor{}, classifyRead(err)
	}
	out, err := d.client.UploadPart(ctx, &s3.UploadPartInput{
		Bucket:         aws.String(d.bucket),
		Key:            aws.String(ref.Key()),
		UploadId:       aws.String(upload.UploadID),
		PartNumber:     aws.Int32(number),
		Body:           bytes.NewReader(held),
		ContentLength:  aws.Int64(size),
		ChecksumSHA256: aws.String(checksumOf(held)),
	})
	if err != nil {
		return objectmodel.PartDescriptor{}, classifyAnswer(err, sitePart)
	}
	token := aws.ToString(out.ETag)
	if token == "" {
		return objectmodel.PartDescriptor{}, faults.New(faults.CategoryDependency, codeTokenMissing, detailTokenMissing)
	}
	return objectmodel.PartDescriptor{Number: number, Size: size, ETag: token}, nil
}

// CompleteMultipart assembles the parts, ascending by number, into the blob
// at the key. The completion list may arrive in any order; it must carry at
// least one part, no duplicates and one-based numbers, and every entry names
// its part by the provider's own completion token — the descriptor the
// upload answered with. The driver claims no assembled checksum at
// completion: it never saw the assembled bytes, the parts assemble by the
// tokens the provider issued, and the stat describes the blob at the key by
// one head after the assembly, because the completion answer names the
// object but not its size.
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
	completed := make([]types.CompletedPart, 0, len(ordered))
	for _, part := range ordered {
		completed = append(completed, types.CompletedPart{
			PartNumber: aws.Int32(part.Number),
			ETag:       aws.String(part.ETag),
		})
	}
	_, err = d.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:   aws.String(d.bucket),
		Key:      aws.String(ref.Key()),
		UploadId: aws.String(upload.UploadID),
		MultipartUpload: &types.CompletedMultipartUpload{
			Parts: completed,
		},
	})
	if err != nil {
		return objectmodel.BlobStat{}, classifyAnswer(err, siteComplete)
	}
	// The assembly is done; the stat is the endpoint's own description of the
	// blob now sitting at the key.
	return d.Head(ctx, ref.Key())
}

// AbortMultipart discards an upload in flight and every landed part. A
// completed, already aborted or unknown upload — and a handle whose key is
// not the key the upload was begun for, which names an upload the provider
// does not know — is the upload-not-found sentinel, the endpoint's own
// answer for its own identifiers.
func (d *Driver) AbortMultipart(ctx context.Context, upload objectmodel.MultipartHandle) error {
	if err := ctx.Err(); err != nil {
		return faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(upload.Key)
	if err != nil {
		return err
	}
	_, err = d.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
		Bucket:   aws.String(d.bucket),
		Key:      aws.String(ref.Key()),
		UploadId: aws.String(upload.UploadID),
	})
	if err != nil {
		return classifyAnswer(err, siteAbort)
	}
	return nil
}

// DeleteIfUnreferenced removes one blob's bytes after the metadata layer
// proved no reference remains. On a versioned endpoint the delete writes a
// delete marker: the current view stops serving the key and prior versions
// remain for the repair path. Reaping is idempotent: the S3 delete is
// defined to succeed for an absent key, and an endpoint that instead answers
// absence has already achieved the operation's goal — no bytes exist at the
// key — so absence is a no-op, never an error.
func (d *Driver) DeleteIfUnreferenced(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return err
	}
	_, err = d.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(d.bucket),
		Key:    aws.String(ref.Key()),
	})
	if err != nil {
		if errors.Is(classifyAnswer(err, siteDelete), objectmodel.ErrBlobNotFound) {
			return nil
		}
		return classifyAnswer(err, siteDelete)
	}
	return nil
}

// VerifyConfig probes the provider at startup: the bucket must answer a head
// — a bucket that does not exist at the endpoint is a configuration fault,
// never a runtime surprise — and when the configuration requires versioning,
// the bucket's versioning state must be enabled, the fail-closed answer to
// the repair path's dependence on prior versions. A misbehaving or
// unreachable endpoint is classified like any other answer.
func (d *Driver) VerifyConfig(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	if _, err := d.client.HeadBucket(ctx, &s3.HeadBucketInput{
		Bucket: aws.String(d.bucket),
	}); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return faults.New(faults.CategoryConfiguration, codeConfigInvalid, detailBucketAbsent)
		}
		return classifyAnswer(err, siteVerify)
	}
	if !d.requireVersioning {
		return nil
	}
	out, err := d.client.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{
		Bucket: aws.String(d.bucket),
	})
	if err != nil {
		if statusOf(err) == http.StatusNotFound {
			return faults.New(faults.CategoryConfiguration, codeConfigInvalid, detailBucketAbsent)
		}
		return classifyAnswer(err, siteVerify)
	}
	if out.Status != types.BucketVersioningStatusEnabled {
		return faults.New(faults.CategoryConfiguration, codeProviderState, detailProviderState)
	}
	return nil
}

// TransitionClass moves one stored blob into a storage class through the
// provider's own self-copy: same bucket, the key as its own copy source,
// pinned by CopySourceIfMatch to the blob's current completion token so the
// move cannot race a re-put, and carrying the target class. Caveat the
// caller owns: a self-copy is a billable operation on every S3-compatible
// tariff — a read, a write and a request — so the decision to tier is an
// economics decision, and this capability only executes it.
func (d *Driver) TransitionClass(ctx context.Context, key string, class objectmodel.StorageClass, etag string) error {
	if err := ctx.Err(); err != nil {
		return faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return err
	}
	if !class.Valid() {
		return faults.New(faults.CategoryValidation, codeTransition, detailClassInvalid)
	}
	if etag == "" {
		return faults.New(faults.CategoryValidation, codeTransition, detailPinMissing)
	}
	_, err = d.client.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket:            aws.String(d.bucket),
		Key:               aws.String(ref.Key()),
		CopySource:        aws.String(copySource(d.bucket, ref.Key())),
		CopySourceIfMatch: aws.String(etag),
		StorageClass:      types.StorageClass(class),
	})
	if err != nil {
		return classifyAnswer(err, siteTransition)
	}
	return nil
}

// ListVersions returns the key's stored versions, newest first: the
// provider's own versioned endpoint answering its version inventory for
// the one key, filtered to the exact key because a prefix can over-match.
// An absent key answers the empty list — the versioned endpoint answers a
// successful listing with no versions, and that absence is not a fault.
func (d *Driver) ListVersions(ctx context.Context, key string) ([]objectmodel.VersionInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return nil, err
	}
	var out []objectmodel.VersionInfo
	var keyMarker, versionMarker *string
	for {
		answer, err := d.client.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{
			Bucket:          aws.String(d.bucket),
			Prefix:          aws.String(ref.Key()),
			KeyMarker:       keyMarker,
			VersionIdMarker: versionMarker,
		})
		if err != nil {
			return nil, classifyAnswer(err, siteVersionList)
		}
		for _, version := range answer.Versions {
			if aws.ToString(version.Key) != ref.Key() {
				continue
			}
			out = append(out, objectmodel.VersionInfo{
				ID:           aws.ToString(version.VersionId),
				ETag:         aws.ToString(version.ETag),
				Size:         aws.ToInt64(version.Size),
				LastModified: aws.ToTime(version.LastModified),
			})
		}
		// The pagination follows the endpoint's own truncation signal and
		// carries BOTH continuation markers: a key's versions page mid-key,
		// and the marker pair — next-key and next-version-id — is the only
		// form that resumes inside the key instead of skipping past it.
		// An endpoint that truncates without echoing a marker is answered
		// as complete: silence is never an infinite loop.
		if !aws.ToBool(answer.IsTruncated) {
			break
		}
		if answer.NextKeyMarker == nil && answer.NextVersionIdMarker == nil {
			break
		}
		keyMarker = answer.NextKeyMarker
		versionMarker = answer.NextVersionIdMarker
	}
	return out, nil
}

// RestoreVersion re-puts one prior version's bytes at the key through the
// provider's own versioned self-copy: the version identifier pinned in the
// copy source is the immutable pin, so the restore cannot race a re-put of
// different bytes. A missing version identifier refuses before the copy is
// built — the pin is the whole point of the operation.
func (d *Driver) RestoreVersion(ctx context.Context, key string, versionID string) error {
	if err := ctx.Err(); err != nil {
		return faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return err
	}
	if versionID == "" {
		return faults.New(faults.CategoryValidation, codeVersionRestore, detailVersionRestore)
	}
	_, err = d.client.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket:     aws.String(d.bucket),
		Key:        aws.String(ref.Key()),
		CopySource: aws.String(copySourceVersion(d.bucket, ref.Key(), versionID)),
	})
	if err != nil {
		return classifyAnswer(err, siteVersionRestore)
	}
	return nil
}

// copySourceVersion renders one versioned self-copy's source: the bucket
// and key with the version identifier pinned in the query — the S3 API's
// own form for copying one prior version's bytes onto the key.
func copySourceVersion(bucket, key, versionID string) string {
	return copySource(bucket, key) + "?versionId=" + url.QueryEscape(versionID)
}

// PresignGet signs one ranged read URL for the key: a short-lived,
// method- and key-scoped URL the client sends with the signed headers. A
// negative range bound is the range sentinel before anything is signed; the
// zero specification signs the whole object. The signature is a transport
// fact, never an authorization decision — the capability token that gates
// presigning belongs to the transfers service above.
func (d *Driver) PresignGet(ctx context.Context, key string, spec objectmodel.RangeSpec, ttl time.Duration) (objectmodel.PresignedURL, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.PresignedURL{}, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return objectmodel.PresignedURL{}, err
	}
	if spec.Start < 0 || spec.Length < 0 {
		return objectmodel.PresignedURL{}, objectmodel.ErrRangeInvalid
	}
	if ttl <= 0 {
		return objectmodel.PresignedURL{}, faults.New(faults.CategoryValidation, codePresignFailed, detailTTLInvalid)
	}
	input := &s3.GetObjectInput{
		Bucket: aws.String(d.bucket),
		Key:    aws.String(ref.Key()),
	}
	if header := rangeHeader(spec); header != "" {
		input.Range = aws.String(header)
	}
	request, err := d.presigner.PresignGetObject(ctx, input, s3.WithPresignExpires(ttl))
	if err != nil {
		return objectmodel.PresignedURL{}, classifyAnswer(err, sitePresign)
	}
	return presignedFrom(request, http.MethodGet, d.now().Add(ttl)), nil
}

// PresignPut signs one whole-object write URL for the key: the client must
// send exactly the declared size, and the signed headers the answer carries
// are the headers the client must send. The signature is a transport fact,
// never an authorization decision.
func (d *Driver) PresignPut(ctx context.Context, key string, size int64, ttl time.Duration) (objectmodel.PresignedURL, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.PresignedURL{}, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(key)
	if err != nil {
		return objectmodel.PresignedURL{}, err
	}
	if size < 0 {
		return objectmodel.PresignedURL{}, faults.New(faults.CategoryValidation, codeSizeRejected, detailSizeRejected)
	}
	if ttl <= 0 {
		return objectmodel.PresignedURL{}, faults.New(faults.CategoryValidation, codePresignFailed, detailTTLInvalid)
	}
	request, err := d.presigner.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(d.bucket),
		Key:           aws.String(ref.Key()),
		ContentLength: aws.Int64(size),
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return objectmodel.PresignedURL{}, classifyAnswer(err, sitePresign)
	}
	return presignedFrom(request, http.MethodPut, d.now().Add(ttl)), nil
}

// PresignUploadPart signs one part-write URL for an in-flight multipart
// upload: the holder must send exactly the declared part size with the
// signed headers, against the staged upload the capability named.
func (d *Driver) PresignUploadPart(ctx context.Context, upload objectmodel.MultipartHandle, number int32, size int64, ttl time.Duration) (objectmodel.PresignedURL, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.PresignedURL{}, faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailCancelled)
	}
	ref, err := parseKey(upload.Key)
	if err != nil {
		return objectmodel.PresignedURL{}, err
	}
	if number < 1 || size < 0 {
		return objectmodel.PresignedURL{}, faults.New(faults.CategoryValidation, codeSizeRejected, detailSizeRejected)
	}
	if ttl <= 0 {
		return objectmodel.PresignedURL{}, faults.New(faults.CategoryValidation, codePresignFailed, detailTTLInvalid)
	}
	request, err := d.presigner.PresignUploadPart(ctx, &s3.UploadPartInput{
		Bucket:        aws.String(d.bucket),
		Key:           aws.String(ref.Key()),
		UploadId:      aws.String(upload.UploadID),
		PartNumber:    aws.Int32(number),
		ContentLength: aws.Int64(size),
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return objectmodel.PresignedURL{}, classifyAnswer(err, sitePresign)
	}
	return presignedFrom(request, http.MethodPut, d.now().Add(ttl)), nil
}

// staticCredentials is the driver's private aws.CredentialsProvider: the two
// credential lines parsed once inside secrets.Secret.Use and held for the
// SDK's signer. Retrieve never fails — the shape was proved at construction
// — and the provider never refreshes: vault rotation is a restart, exactly
// like every other credential the vault hands an owner.
type staticCredentials struct {
	value aws.Credentials
}

// Retrieve hands the held credentials to the SDK's signer.
func (p *staticCredentials) Retrieve(context.Context) (aws.Credentials, error) {
	return p.value, nil
}

// parseCredentials proves the credential material's shape: exactly two
// non-empty lines, the access key then the secret key, neither padded with
// surrounding whitespace — a padded line is a copy-paste accident the
// endpoint would refuse anyway, and failing at construction names the rule.
func parseCredentials(material []byte) (string, string, bool) {
	lines := strings.Split(string(material), "\n")
	if len(lines) == 3 && lines[2] == "" {
		lines = lines[:2]
	}
	if len(lines) != 2 {
		return "", "", false
	}
	accessKey := strings.TrimSuffix(lines[0], "\r")
	secretKey := strings.TrimSuffix(lines[1], "\r")
	if accessKey == "" || secretKey == "" {
		return "", "", false
	}
	if strings.TrimSpace(accessKey) != accessKey || strings.TrimSpace(secretKey) != secretKey {
		return "", "", false
	}
	return accessKey, secretKey, true
}

// parseKey proves the key's shape and returns the blob reference it
// addresses — the read side of the provider wall: no request is ever built
// from an unproven key.
func parseKey(key string) (objectmodel.BlobRef, error) {
	ref, err := objectmodel.ParseBlobKey(key)
	if err != nil {
		return objectmodel.BlobRef{}, faults.New(faults.CategoryValidation, codeKeyInvalid, detailKeyInvalid)
	}
	return ref, nil
}

// statFor builds one blob's stat from its parsed reference, the endpoint's
// own size and completion token, and the storage class the endpoint
// reported — the capability the filesystem and memory drivers leave empty.
func statFor(ref objectmodel.BlobRef, size int64, token, class string) objectmodel.BlobStat {
	return objectmodel.BlobStat{
		Key:          ref.Key(),
		Size:         size,
		Hash:         ref.Hash,
		Algorithm:    ref.Algorithm,
		ETag:         token,
		StorageClass: class,
	}
}

// rangeHeader renders one range specification as the provider's byte-range
// request value: "bytes=start-end" for a bounded read, "bytes=start-" for a
// read to the end. The zero specification is the whole object and renders no
// header at all; negative bounds are refused by the callers before this
// renders anything.
func rangeHeader(spec objectmodel.RangeSpec) string {
	if spec.Length > 0 {
		return fmt.Sprintf("bytes=%d-%d", spec.Start, spec.Start+spec.Length-1)
	}
	if spec.Start > 0 {
		return fmt.Sprintf("bytes=%d-", spec.Start)
	}
	return ""
}

// wholeSize resolves the whole blob's size for one get answer. The
// whole-object answer carries it as the content length; the ranged answer
// carries it in the content-range's total, and an endpoint that omits the
// content-range is asked by one head — the stat always describes the whole
// blob, never the slice the range returned.
func (d *Driver) wholeSize(ctx context.Context, ref objectmodel.BlobRef, out *s3.GetObjectOutput, ranged bool) (int64, error) {
	if !ranged {
		if out.ContentLength == nil {
			return 0, faults.New(faults.CategoryDependency, codeGetFailed, detailGetFailed)
		}
		return aws.ToInt64(out.ContentLength), nil
	}
	if total, ok := contentRangeTotal(aws.ToString(out.ContentRange)); ok {
		return total, nil
	}
	stat, err := d.Head(ctx, ref.Key())
	if err != nil {
		return 0, err
	}
	return stat.Size, nil
}

// contentRangeTotal extracts the whole-object size from one content-range
// value — "bytes first-last/total" — refusing any other shape rather than
// guessing a total the endpoint never stated.
func contentRangeTotal(value string) (int64, bool) {
	pos := strings.LastIndex(value, "/")
	if pos < 0 {
		return 0, false
	}
	total, err := strconv.ParseInt(value[pos+1:], 10, 64)
	if err != nil || total < 0 {
		return 0, false
	}
	return total, true
}

// copySource renders one self-copy's source: the bucket and the key, each
// path segment escaped so no key shape can smuggle a query or a second
// path into the copy.
func copySource(bucket, key string) string {
	segments := strings.Split(key, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return bucket + "/" + strings.Join(segments, "/")
}

// readExactly drains exactly the declared count of bytes from one reader,
// bounded to one byte past it, so a stream that delivers anything else is
// refused; a negative declared size is refused outright. The bytes are held
// by the caller for the one request they were read for.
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

// checksumOf computes the transport-integrity checksum one write request
// carries: base64 of the SHA-256 digest of exactly the bytes handed to the
// provider. It is never content evidence — the content address belongs to
// the plaintext the key names, not to the sealed bytes.
func checksumOf(data []byte) string {
	sum := sha256.Sum256(data)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// orderParts proves a completion list and returns it ascending by number:
// one-based numbers, no duplicates, at least one part. The landing order was
// arbitrary; the assembly order never is.
func orderParts(parts []objectmodel.PartDescriptor) ([]objectmodel.PartDescriptor, error) {
	if len(parts) == 0 {
		return nil, faults.New(faults.CategoryValidation, codePartRejected, detailPartRejected)
	}
	ordered := append([]objectmodel.PartDescriptor(nil), parts...)
	for i := 1; i < len(ordered); i++ {
		for j := i; j > 0 && ordered[j].Number < ordered[j-1].Number; j-- {
			ordered[j], ordered[j-1] = ordered[j-1], ordered[j]
		}
	}
	for i, part := range ordered {
		if part.Number < 1 || (i > 0 && part.Number == ordered[i-1].Number) {
			return nil, faults.New(faults.CategoryValidation, codePartRejected, detailPartRejected)
		}
	}
	return ordered, nil
}

// presignedFrom converts one signed request into the objectmodel's
// presigned-URL fact: the URL, the method, the expiry computed from the
// injected clock, and the signed headers the client must send — each
// carried with its first value, the one the signature covers.
func presignedFrom(request *v4.PresignedHTTPRequest, method string, expires time.Time) objectmodel.PresignedURL {
	headers := make(map[string]string, len(request.SignedHeader))
	for name, values := range request.SignedHeader {
		if len(values) > 0 {
			headers[name] = values[0]
		}
	}
	return objectmodel.PresignedURL{
		URL:       request.URL,
		Method:    method,
		ExpiresAt: expires,
		Headers:   headers,
	}
}
