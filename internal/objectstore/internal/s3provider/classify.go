package s3provider

import (
	"errors"
	"net"
	"net/http"

	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
)

// S3 provider fault codes, fixed technical identifiers inside the
// objectstore's STORE-* taxonomy. The details below are fixed technical
// sentences: no failure ever echoes key text, stored bytes, credential
// material or an underlying provider message — the cause stays reachable
// through Unwrap only, per the faults package's privacy rules.
const (
	codeConfigInvalid  = "STORE-PROVIDER-CONFIG-INVALID"
	codeKeyInvalid     = "STORE-PROVIDER-KEY"
	codeCancelled      = "STORE-PROVIDER-CANCELLED"
	codeDeadline       = "STORE-PROVIDER-TIMEOUT"
	codeStreamFailed   = "STORE-PROVIDER-STREAM"
	codeSizeRejected   = "STORE-PROVIDER-SIZE"
	codePartRejected   = "STORE-PROVIDER-PART"
	codePutFailed      = "STORE-PROVIDER-PUT"
	codeGetFailed      = "STORE-PROVIDER-GET"
	codeHeadFailed     = "STORE-PROVIDER-HEAD"
	codeTokenMissing   = "STORE-PROVIDER-TOKEN"
	codeUploadFailed   = "STORE-PROVIDER-UPLOAD"
	codePartFailed     = "STORE-PROVIDER-UPLOAD-PART"
	codeCompleteFailed = "STORE-PROVIDER-UPLOAD-COMPLETE"
	codeAbortFailed    = "STORE-PROVIDER-UPLOAD-ABORT"
	codeDeleteFailed   = "STORE-PROVIDER-DELETE"
	codeVerifyFailed   = "STORE-PROVIDER-VERIFY"
	codeProviderState  = "STORE-PROVIDER-STATE"
	codeUnavailable    = "STORE-PROVIDER-UNAVAILABLE"
	codePresignFailed  = "STORE-PROVIDER-PRESIGN"
	codeTransition     = "STORE-PROVIDER-TRANSITION"
	codeVersionList    = "STORE-PROVIDER-VERSIONS"
	codeVersionRestore = "STORE-PROVIDER-RESTORE"
)

// The fixed technical detail sentences, one per failure shape.
const (
	detailConfigInvalid  = "the provider configuration is missing or malformed: endpoint, region, bucket, clock or credentials"
	detailEndpointShape  = "the endpoint must be a base address: scheme http or https and a host, with no path, userinfo, query or fragment"
	detailRegionMissing  = "the region must be named: the driver never guesses one"
	detailBucketMissing  = "the bucket must be named: the driver never guesses one"
	detailClockMissing   = "the clock must be injected: a nil clock is never defaulted"
	detailCredentials    = "the credential secret must carry exactly two non-empty lines: the access key, then the secret key"
	detailKeyInvalid     = "the storage key is not the content-address layout the provider serves"
	detailCancelled      = "the storage operation was cancelled before it started"
	detailInterrupted    = "the storage operation was cancelled before the endpoint answered"
	detailDeadline       = "the storage operation exceeded its deadline before the endpoint answered"
	detailStreamFailed   = "the byte stream could not be read"
	detailSizeRejected   = "the byte stream did not deliver exactly its declared size"
	detailPartRejected   = "the multipart part list is not a legal completion set"
	detailPutFailed      = "the blob could not be written to the storage endpoint"
	detailGetFailed      = "the blob could not be read from the storage endpoint"
	detailHeadFailed     = "the blob could not be inspected at the storage endpoint"
	detailTokenMissing   = "the storage endpoint's answer carried no completion token"
	detailUploadFailed   = "the multipart upload could not be opened at the storage endpoint"
	detailPartFailed     = "the multipart part could not be written to the storage endpoint"
	detailCompleteFailed = "the multipart upload could not be assembled at the storage endpoint"
	detailAbortFailed    = "the multipart upload could not be discarded at the storage endpoint"
	detailDeleteFailed   = "the blob's bytes could not be removed at the storage endpoint"
	detailVerifyFailed   = "the storage endpoint did not pass the startup probe"
	detailBucketAbsent   = "the configured bucket does not exist at the storage endpoint"
	detailProviderState  = "the storage endpoint's bucket does not have versioning enabled, which the configuration requires"
	detailUnavailable    = "the storage endpoint could not complete the operation"
	detailPresignFailed  = "the transfer URL could not be signed"
	detailTTLInvalid     = "the signed URL's lifetime must be positive"
	detailClassInvalid   = "the storage class is not one the transition step may target"
	detailPinMissing     = "the transition must be pinned to the blob's current completion token"
	detailTransition     = "the blob's storage class could not be transitioned at the storage endpoint"
	detailVersionList    = "the blob's stored versions could not be listed at the storage endpoint"
	detailVersionRestore = "the blob's prior version could not be re-put at the storage endpoint"
)

// answerSite names one provider answer's classification site: the
// operation's own dependency code and fixed detail sentence, the sentinel an
// absence answer means for it (nil when absence is not one of its answers),
// and whether an unsatisfiable-range answer is the range sentinel.
type answerSite struct {
	code   string
	detail string
	absent error
	ranged bool
}

// The per-operation classification sites: every provider call names its own
// dependency identity and its own absence answer, and the ranged read alone
// owns the range sentinel.
var (
	sitePut            = answerSite{code: codePutFailed, detail: detailPutFailed}
	siteGet            = answerSite{code: codeGetFailed, detail: detailGetFailed, absent: objectmodel.ErrBlobNotFound, ranged: true}
	siteHead           = answerSite{code: codeHeadFailed, detail: detailHeadFailed, absent: objectmodel.ErrBlobNotFound}
	siteUpload         = answerSite{code: codeUploadFailed, detail: detailUploadFailed}
	sitePart           = answerSite{code: codePartFailed, detail: detailPartFailed, absent: objectmodel.ErrUploadNotFound}
	siteComplete       = answerSite{code: codeCompleteFailed, detail: detailCompleteFailed, absent: objectmodel.ErrUploadNotFound}
	siteAbort          = answerSite{code: codeAbortFailed, detail: detailAbortFailed, absent: objectmodel.ErrUploadNotFound}
	siteDelete         = answerSite{code: codeDeleteFailed, detail: detailDeleteFailed, absent: objectmodel.ErrBlobNotFound}
	siteVerify         = answerSite{code: codeVerifyFailed, detail: detailVerifyFailed}
	sitePresign        = answerSite{code: codePresignFailed, detail: detailPresignFailed}
	siteTransition     = answerSite{code: codeTransition, detail: detailTransition, absent: objectmodel.ErrBlobNotFound}
	siteVersionList    = answerSite{code: codeVersionList, detail: detailVersionList}
	siteVersionRestore = answerSite{code: codeVersionRestore, detail: detailVersionRestore, absent: objectmodel.ErrBlobNotFound}
)

// classifyAnswer turns one provider answer failure into its classified
// error, from structured evidence only and in a fixed precedence — typed SDK
// errors first, then the transport's HTTP status, then the caller's context,
// then the network, and the unexplained remainder last. Nothing in the chain
// inspects or copies provider message text: the evidence is the error's type
// and its status, never its words.
//
// Precedence, in order:
//
//  1. the SDK's typed errors — *types.NoSuchKey and *types.NotFound mean the
//     site's own absence sentinel; *types.NoSuchUpload means the multipart
//     upload does not exist (completed, aborted or unknown);
//  2. *awshttp.ResponseError — 404 means the site's absence sentinel (or,
//     for the ranged read, 416 means the range sentinel); 401 and 403 are
//     configuration faults, credentials or access refused; 408, 429 and the
//     5xx family are dependency faults, the endpoint unavailable or
//     throttling;
//  3. the caller's context through faults.Classify — cancellation is the
//     cancelled fault, a deadline the timeout fault;
//  4. net errors — dependency faults, the endpoint could not be reached;
//  5. everything else — the dependency fault with unknown retry advice,
//     because silence is never upgraded into optimism.
//
// An error that already carries a fault is returned unchanged: translation
// never rewrites a fault.
func classifyAnswer(err error, site answerSite) error {
	var fault *faults.Fault
	if errors.As(err, &fault) {
		return err
	}
	if site.absent != nil {
		var noKey *types.NoSuchKey
		if errors.As(err, &noKey) {
			return site.absent
		}
		var notFound *types.NotFound
		if errors.As(err, &notFound) {
			return site.absent
		}
	}
	var noUpload *types.NoSuchUpload
	if errors.As(err, &noUpload) {
		return objectmodel.ErrUploadNotFound
	}
	var response *awshttp.ResponseError
	if errors.As(err, &response) {
		switch code := response.HTTPStatusCode(); {
		case site.absent != nil && code == http.StatusNotFound:
			return site.absent
		case site.ranged && code == http.StatusRequestedRangeNotSatisfiable:
			return objectmodel.ErrRangeInvalid
		case code == http.StatusUnauthorized || code == http.StatusForbidden:
			return faults.Wrap(err, faults.CategoryConfiguration, codeConfigInvalid, detailConfigInvalid)
		case code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || code >= http.StatusInternalServerError:
			return faults.Wrap(err, faults.CategoryDependency, codeUnavailable, detailUnavailable)
		}
	}
	if category, _, classified := faults.Classify(err); classified {
		switch category {
		case faults.CategoryCancelled:
			return faults.Wrap(err, faults.CategoryCancelled, codeCancelled, detailInterrupted)
		case faults.CategoryTimeout:
			return faults.Wrap(err, faults.CategoryTimeout, codeDeadline, detailDeadline)
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return faults.Wrap(err, faults.CategoryDependency, codeUnavailable, detailUnavailable)
	}
	return faults.Wrap(err, faults.CategoryDependency, codeUnavailable, detailUnavailable,
		faults.WithAdvice(faults.RetryUnknown))
}

// statusOf extracts the HTTP status one SDK error chain carries, zero when
// the chain holds no transport answer. The status is structured evidence:
// the number the endpoint answered with, never its prose.
func statusOf(err error) int {
	var response *awshttp.ResponseError
	if errors.As(err, &response) {
		return response.HTTPStatusCode()
	}
	return 0
}
