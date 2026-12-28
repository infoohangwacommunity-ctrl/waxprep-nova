// s3_test proves the S3-compatible storage driver against the shared
// provider contract suite, run against a minimal in-test S3-compatible HTTP
// server so the driver's real SigV4 signing, checksums and request shapes
// exercise a real HTTP round trip, and adds the facts only this driver's own
// tests can see: the construction gates (endpoint shape, credential shape,
// injected clock), the key wall (a malformed key is refused before any
// request is sent), the classification table (the typed and status answers
// the endpoint gives), the versioning gate, the presigned URLs, the
// self-copy transition and the delete idempotence. A real-endpoint run of
// the whole contract suite exists behind the environment's endpoint
// variables and skips when they are absent.
package s3provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/providertest"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// testTenant is the fixed technical tenant identifier this file's keys
// address: test data, never a real tenant.
const testTenant = "0193d2c6-0000-7000-8000-000000000007"

// The fixed test deployment facts: a region the fake accepts, the bucket
// name the tests address, the versioning document's statuses, the XML
// namespace the endpoint's documents carry, and the credential material
// shape the tests inject. Test fixtures, never production vocabulary.
const (
	testRegion         = "us-east-1"
	testBucket         = "waxprep-test-bucket"
	versioningEnabled  = "Enabled"
	xmlNamespace       = "http://s3.amazonaws.com/doc/2006-03-01/"
	testAccessKey      = "waxprep-test-access-key"
	testSecretKey      = "waxprep-test-secret-key"
	checksumHeader     = "x-amz-checksum-sha256"
	copySourceHeader   = "x-amz-copy-source"
	copySourceIfHeader = "x-amz-copy-source-if-match"
	storageClassHeader = "x-amz-storage-class"
)

// testKey proves and returns one valid storage key for a label; the
// ParseBlobKey proof pins the layout exactly as the suite does.
func testKey(t *testing.T, label string) string {
	t.Helper()
	sum := sha256.Sum256([]byte("s3provider-test:" + label))
	rendered := hex.EncodeToString(sum[:])
	key := fmt.Sprintf("t/%s/b/%s/%s/%s", testTenant, string(objectmodel.AlgorithmSHA256), rendered[:2], rendered)
	ref, err := objectmodel.ParseBlobKey(key)
	if err != nil {
		t.Fatalf("the test fixture key must prove: %v", err)
	}
	return ref.Key()
}

// testSecret builds the fixed two-line credential secret the driver accepts.
func testSecret() secrets.Secret {
	return secrets.New("object-storage-credentials", []byte(testAccessKey+"\n"+testSecretKey))
}

// fixedClock returns one clock that always answers the fixed instant, so
// presign expiry is asserted exactly.
func fixedClock() func() time.Time {
	moment := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	return func() time.Time { return moment }
}

// fakeBlob is one stored object: its bytes, its opaque completion token and
// its storage class.
type fakeBlob struct {
	data  []byte
	etag  string
	class string
}

// fakeVersion is one prior version of one key the fake's versioned endpoint
// holds: the provider's own version identifier, its bytes and its token.
type fakeVersion struct {
	id   string
	data []byte
	etag string
}

// serveVersions answers the versioned listing: the current version first,
// the priors behind it, filtered by the exact prefix the SDK sends (a
// prefix can over-match, so exact-key entries are the honest shape).
func (f *fakeS3) serveVersions(w http.ResponseWriter, r *http.Request, bucket, prefix string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/xml")
	// The SDK sends the bare key as the prefix; the fake's map keys carry
	// the bucket, so the comparison strips it first.
	match := func(key string) bool {
		return prefix == "" || strings.TrimPrefix(key, bucket+"/") == prefix
	}
	// The full inventory: the current version first, the priors behind
	// it — the same newest-first shape the real endpoint answers.
	type entry struct {
		key  string
		id   string
		etag string
		size int
	}
	var inventory []entry
	for key, blob := range f.blobs {
		if !match(key) {
			continue
		}
		inventory = append(inventory, entry{key: key, id: "current", etag: blob.etag, size: len(blob.data)})
	}
	for key, priors := range f.versions {
		if !match(key) {
			continue
		}
		for _, prior := range priors {
			inventory = append(inventory, entry{key: key, id: prior.id, etag: prior.etag, size: len(prior.data)})
		}
	}
	// The pagination honors the SDK's markers (the pair a key's versions
	// need) and the configured page size — the default mirrors the real
	// endpoint's own 1000.
	pageSize := f.versionPage
	if requested := r.URL.Query().Get("max-keys"); requested != "" {
		if parsed, err := strconv.Atoi(requested); err == nil && parsed > 0 && (pageSize == 0 || parsed < pageSize) {
			pageSize = parsed
		}
	}
	keyMarker := r.URL.Query().Get("key-marker")
	versionMarker := r.URL.Query().Get("version-id-marker")
	// Resume after the marker pair when either marker is present.
	start := 0
	if keyMarker != "" || versionMarker != "" {
		for i, e := range inventory {
			if e.id == versionMarker || (versionMarker == "" && e.key == strings.TrimPrefix(keyMarker, bucket+"/")) {
				start = i + 1
				break
			}
		}
	}
	truncated := false
	end := len(inventory)
	if pageSize > 0 && start+pageSize < len(inventory) {
		end = start + pageSize
		truncated = true
	}
	page := inventory[start:end]
	var entries strings.Builder
	entries.WriteString(`<ListVersionsResult xmlns="` + xmlNamespace + `">`)
	for _, e := range page {
		bare := strings.TrimPrefix(e.key, bucket+"/")
		entries.WriteString(`<Version><Key>` + bare + `</Key><VersionId>` + e.id + `</VersionId><ETag>` + e.etag + `</ETag><Size>` + fmt.Sprintf("%d", e.size) + `</Size><IsLatest>` + fmt.Sprintf("%t", e.id == "current") + `</IsLatest></Version>`)
	}
	if truncated && len(page) > 0 {
		last := page[len(page)-1]
		bare := strings.TrimPrefix(last.key, bucket+"/")
		entries.WriteString(`<IsTruncated>true</IsTruncated>`)
		entries.WriteString(`<NextKeyMarker>` + bare + `</NextKeyMarker>`)
		entries.WriteString(`<NextVersionIdMarker>` + last.id + `</NextVersionIdMarker>`)
	} else {
		entries.WriteString(`<IsTruncated>false</IsTruncated>`)
	}
	entries.WriteString(`</ListVersionsResult>`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(entries.String()))
}

// fakePart is one landed part of one upload.
type fakePart struct {
	data []byte
	etag string
}

// fakeUpload is one multipart upload in flight: the key it was begun for
// and its landed parts by number.
type fakeUpload struct {
	key   string
	parts map[int32]fakePart
}

// fakeS3 is a minimal S3-compatible HTTP server: exactly the surface the
// provider contract suite drives — object put/get/head/delete, the range
// protocol, the four multipart calls, HeadBucket and GetBucketVersioning —
// and nothing else. Authentication is deliberately ignored: the driver's
// SigV4 signing still runs against the real HTTP transport, so the signing
// path is exercised while the fake stays a content-free test fixture. The
// knobs let tests wire specific answers (a failure status, a delay, a bare
// 404, a missing content-range, a versioning status) and count requests, so
// the classification table and the key wall are proved against the wire.
type fakeS3 struct {
	mu             sync.Mutex
	blobs          map[string]fakeBlob
	uploads        map[string]fakeUpload
	versions       map[string][]fakeVersion
	versionPage    int
	sequence       int
	requests       int
	failStatus     int
	delay          time.Duration
	bareErrors     bool
	bucketMissing  bool
	noContentRange bool
	deleteNotFound bool
	versioning     string
}

// newFakeS3 builds the fake with versioning enabled by default.
func newFakeS3() *fakeS3 {
	return &fakeS3{
		blobs:      make(map[string]fakeBlob),
		uploads:    make(map[string]fakeUpload),
		versions:   make(map[string][]fakeVersion),
		versioning: versioningEnabled,
	}
}

// setFailStatus wires every request to answer one fixed status.
func (f *fakeS3) setFailStatus(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failStatus = status
}

// setDelay wires a sleep before every answer, for deadline tests.
func (f *fakeS3) setDelay(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.delay = d
}

// setBareErrors wires error answers to carry no XML body, so the status
// alone — not a typed error document — is the evidence.
func (f *fakeS3) setBareErrors() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bareErrors = true
}

// setBucketMissing wires HeadBucket to answer 404.
func (f *fakeS3) setBucketMissing() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bucketMissing = true
}

// setNoContentRange wires ranged answers to omit the content-range header,
// proving the whole-size head fallback.
func (f *fakeS3) setNoContentRange() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.noContentRange = true
}

// setDeleteNotFound wires deletes of absent keys to answer 404, proving the
// idempotence mapping.
func (f *fakeS3) setDeleteNotFound() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteNotFound = true
}

// setVersioning wires the versioning status the bucket reports.
func (f *fakeS3) setVersioning(status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.versioning = status
}

// setVersionPage forces the versioned listing's page size, so the
// pagination markers are exercised at test scale.
func (f *fakeS3) setVersionPage(size int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.versionPage = size
}

// requestCount reports how many requests reached the fake.
func (f *fakeS3) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

// cleanupTB is the smallest surface the fake's start needs: the cleanup
// hook both *testing.T and the suite's structural TB provide.
type cleanupTB interface {
	Cleanup(f func())
}

// start serves the fake at one fresh httptest endpoint.
func (f *fakeS3) start(t cleanupTB) *httptest.Server {
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	return server
}

// tokenFor mints the fake's opaque completion token for one stored value.
func tokenFor(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// ServeHTTP routes one request through the fake's minimal S3 surface. Every
// answer is technical: statuses, headers, and the XML documents the SDK
// parses.
func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests++
	failStatus := f.failStatus
	delay := f.delay
	bare := f.bareErrors
	bucketMissing := f.bucketMissing
	noContentRange := f.noContentRange
	deleteNotFound := f.deleteNotFound
	versioning := f.versioning
	f.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if failStatus > 0 {
		w.WriteHeader(failStatus)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/")
	bucket, key, found := strings.Cut(rest, "/")
	if !found {
		f.serveBucket(w, r, bucket, bucketMissing, versioning, bare)
		return
	}
	f.serveObject(w, r, bucket, key, noContentRange, deleteNotFound, bare)
}

// serveBucket answers the bucket-level surface: HeadBucket and
// GetBucketVersioning.
func (f *fakeS3) serveBucket(w http.ResponseWriter, r *http.Request, bucket string, bucketMissing bool, versioning string, bare bool) {
	if bucketMissing {
		f.writeError(w, http.StatusNotFound, "NoSuchBucket", bare)
		return
	}
	switch r.Method {
	case http.MethodHead:
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		if r.URL.Query().Has("versioning") {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			if versioning == "" {
				_, _ = w.Write([]byte(`<VersioningConfiguration xmlns="` + xmlNamespace + `"/>`))
				return
			}
			_, _ = w.Write([]byte(`<VersioningConfiguration xmlns="` + xmlNamespace + `"><Status>` + versioning + `</Status></VersioningConfiguration>`))
			return
		}
		if r.URL.Query().Has("versions") {
			f.serveVersions(w, r, bucket, r.URL.Query().Get("prefix"))
			return
		}
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// serveObject answers the object surface: put (and the self-copy), get with
// the range protocol, head, delete, and the four multipart calls.
func (f *fakeS3) serveObject(w http.ResponseWriter, r *http.Request, bucket, key string, noContentRange, deleteNotFound, bare bool) {
	switch r.Method {
	case http.MethodPut:
		if source := r.Header.Get(copySourceHeader); source != "" {
			f.serveCopy(w, r, bucket, key, source, bare)
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if sent := r.Header.Get(checksumHeader); sent != "" {
			sum := sha256.Sum256(data)
			if sent != base64.StdEncoding.EncodeToString(sum[:]) {
				f.writeError(w, http.StatusBadRequest, "BadDigest", bare)
				return
			}
		}
		query := r.URL.Query()
		if id := query.Get("uploadId"); id != "" {
			number, err := strconv.ParseInt(query.Get("partNumber"), 10, 32)
			if err != nil || number < 1 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			upload, ok := f.uploads[id]
			if !ok || upload.key != bucket+"/"+key {
				f.writeErrorLocked(w, http.StatusNotFound, "NoSuchUpload", bare)
				return
			}
			etag := tokenFor(data)
			upload.parts[int32(number)] = fakePart{data: data, etag: etag}
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusOK)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		etag := tokenFor(data)
		full := bucket + "/" + key
		if prior, ok := f.blobs[full]; ok {
			f.sequence++
			f.versions[full] = append([]fakeVersion{{id: fmt.Sprintf("v%d", f.sequence), data: prior.data, etag: prior.etag}}, f.versions[full]...)
		}
		f.blobs[full] = fakeBlob{data: data, etag: etag, class: r.Header.Get(storageClassHeader)}
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		f.mu.Lock()
		blob, ok := f.blobs[bucket+"/"+key]
		f.mu.Unlock()
		if !ok {
			f.writeError(w, http.StatusNotFound, "NoSuchKey", bare)
			return
		}
		if header := r.Header.Get("Range"); header != "" {
			start, end, ok := parseByteRange(header, int64(len(blob.data)))
			if !ok {
				f.writeError(w, http.StatusRequestedRangeNotSatisfiable, "InvalidRange", bare)
				return
			}
			slice := blob.data[start : end+1]
			if !noContentRange {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(blob.data)))
			}
			w.Header().Set("ETag", blob.etag)
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(slice)
			return
		}
		w.Header().Set("ETag", blob.etag)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(blob.data)
	case http.MethodHead:
		f.mu.Lock()
		blob, ok := f.blobs[bucket+"/"+key]
		f.mu.Unlock()
		if !ok {
			f.writeError(w, http.StatusNotFound, "NoSuchKey", bare)
			return
		}
		w.Header().Set("ETag", blob.etag)
		w.Header().Set("Content-Length", strconv.Itoa(len(blob.data)))
		if blob.class != "" {
			w.Header().Set(storageClassHeader, blob.class)
		}
		w.WriteHeader(http.StatusOK)
	case http.MethodDelete:
		query := r.URL.Query()
		if id := query.Get("uploadId"); id != "" {
			f.mu.Lock()
			defer f.mu.Unlock()
			upload, ok := f.uploads[id]
			if !ok || upload.key != bucket+"/"+key {
				f.writeErrorLocked(w, http.StatusNotFound, "NoSuchUpload", bare)
				return
			}
			delete(f.uploads, id)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		f.mu.Lock()
		_, present := f.blobs[bucket+"/"+key]
		delete(f.blobs, bucket+"/"+key)
		f.mu.Unlock()
		if !present && deleteNotFound {
			f.writeError(w, http.StatusNotFound, "NoSuchKey", bare)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case http.MethodPost:
		query := r.URL.Query()
		if query.Has("uploads") {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.sequence++
			id := "upload-" + strconv.Itoa(f.sequence)
			f.uploads[id] = fakeUpload{key: bucket + "/" + key, parts: make(map[int32]fakePart)}
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<InitiateMultipartUploadResult xmlns="` + xmlNamespace + `"><Bucket>` + bucket + `</Bucket><Key>` + key + `</Key><UploadId>` + id + `</UploadId></InitiateMultipartUploadResult>`))
			return
		}
		id := query.Get("uploadId")
		if id == "" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var completion struct {
			Parts []struct {
				PartNumber int32  `xml:"PartNumber"`
				ETag       string `xml:"ETag"`
			} `xml:"Part"`
		}
		if err := xml.NewDecoder(r.Body).Decode(&completion); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		upload, ok := f.uploads[id]
		if !ok || upload.key != bucket+"/"+key {
			f.writeErrorLocked(w, http.StatusNotFound, "NoSuchUpload", bare)
			return
		}
		if len(completion.Parts) == 0 {
			f.writeErrorLocked(w, http.StatusBadRequest, "InvalidPart", bare)
			return
		}
		assembled := make([]byte, 0, 64)
		var tokens strings.Builder
		for _, part := range completion.Parts {
			landed, ok := upload.parts[part.PartNumber]
			if !ok || landed.etag != part.ETag {
				f.writeErrorLocked(w, http.StatusBadRequest, "InvalidPart", bare)
				return
			}
			assembled = append(assembled, landed.data...)
			tokens.WriteString(landed.etag)
		}
		etag := tokenFor([]byte(tokens.String()))
		f.blobs[bucket+"/"+key] = fakeBlob{data: assembled, etag: etag}
		delete(f.uploads, id)
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<CompleteMultipartUploadResult xmlns="` + xmlNamespace + `"><Location>http://example/` + bucket + `/` + key + `</Location><Bucket>` + bucket + `</Bucket><Key>` + key + `</Key><ETag>` + etag + `</ETag></CompleteMultipartUploadResult>`))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// serveCopy answers the self-copy transition: the source must be the
// blob's own key, the blob must exist, the pinned token must match it, and
// the copy lands the same bytes at the same key with the requested storage
// class.
func (f *fakeS3) serveCopy(w http.ResponseWriter, r *http.Request, bucket, key, source string, bare bool) {
	// The versioned copy source carries its pin in the query; the plain
	// source compares without it.
	sourceKey, versionID, _ := strings.Cut(source, "?versionId=")
	if sourceKey != bucket+"/"+key {
		f.writeError(w, http.StatusNotFound, "NoSuchKey", bare)
		return
	}
	if versionID != "" {
		f.mu.Lock()
		var found *fakeVersion
		for i, version := range f.versions[bucket+"/"+key] {
			if version.id == versionID {
				found = &f.versions[bucket+"/"+key][i]
			}
		}
		f.mu.Unlock()
		if found == nil {
			f.writeError(w, http.StatusNotFound, "NoSuchVersion", bare)
			return
		}
		// The prior version's bytes become the current version: the
		// displaced current lands in the history in its turn.
		f.mu.Lock()
		f.sequence++
		f.versions[bucket+"/"+key] = append([]fakeVersion{{id: fmt.Sprintf("v%d", f.sequence), data: f.blobs[bucket+"/"+key].data, etag: f.blobs[bucket+"/"+key].etag}}, f.versions[bucket+"/"+key]...)
		f.blobs[bucket+"/"+key] = fakeBlob{data: found.data, etag: found.etag}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<CopyObjectResult xmlns="` + xmlNamespace + `"><ETag>` + found.etag + `</ETag></CopyObjectResult>`))
		return
	}
	f.mu.Lock()
	blob, ok := f.blobs[bucket+"/"+key]
	f.mu.Unlock()
	if !ok {
		f.writeError(w, http.StatusNotFound, "NoSuchKey", bare)
		return
	}
	if pinned := r.Header.Get(copySourceIfHeader); pinned != "" && pinned != blob.etag {
		f.writeError(w, http.StatusPreconditionFailed, "PreconditionFailed", bare)
		return
	}
	class := r.Header.Get(storageClassHeader)
	f.mu.Lock()
	f.blobs[bucket+"/"+key] = fakeBlob{data: blob.data, etag: blob.etag, class: class}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`<CopyObjectResult xmlns="` + xmlNamespace + `"><ETag>` + blob.etag + `</ETag></CopyObjectResult>`))
}

// writeError answers one error status with the endpoint's error document;
// the bare form carries no body so the status alone is the evidence.
func (f *fakeS3) writeError(w http.ResponseWriter, status int, code string, bare bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writeErrorLocked(w, status, code, bare)
}

// writeErrorLocked is writeError for call sites already holding the fake's
// mutex.
func (f *fakeS3) writeErrorLocked(w http.ResponseWriter, status int, code string, bare bool) {
	if bare {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`<Error><Code>` + code + `</Code><Message>the request could not be served</Message></Error>`))
}

// parseByteRange resolves one "bytes=start-end" or "bytes=start-" request
// against the blob's size, mirroring the S3 range protocol: a start at or
// beyond the size is unsatisfiable, an end past the size is clamped to the
// last byte, and an open end reads to the end.
func parseByteRange(header string, size int64) (int64, int64, bool) {
	spec, ok := strings.CutPrefix(header, "bytes=")
	if !ok {
		return 0, 0, false
	}
	startText, endText, _ := strings.Cut(spec, "-")
	start, err := strconv.ParseInt(startText, 10, 64)
	if err != nil || start < 0 {
		return 0, 0, false
	}
	if start >= size {
		return 0, 0, false
	}
	if endText == "" {
		return start, size - 1, true
	}
	end, err := strconv.ParseInt(endText, 10, 64)
	if err != nil || end < start {
		return 0, 0, false
	}
	if end >= size {
		end = size - 1
	}
	return start, end, true
}

// newTestDriver builds one driver over a fresh fake endpoint that reports
// versioning enabled, with the fixed test credentials and the fixed clock.
func newTestDriver(t *testing.T) (*Driver, *fakeS3) {
	t.Helper()
	fake := newFakeS3()
	server := fake.start(t)
	driver, err := New(Config{
		Endpoint:          server.URL,
		Region:            testRegion,
		Bucket:            testBucket,
		ForcePathStyle:    true,
		RequireVersioning: true,
	}, testSecret(), fixedClock())
	if err != nil {
		t.Fatalf("constructing the S3-compatible provider failed: %v", err)
	}
	return driver, fake
}

// TestProviderContract runs the full shared contract suite against the
// S3-compatible driver over a fresh fake endpoint per section: every section
// gets its own bucket state, and the fake's signing-accepting surface means
// the driver's real SigV4 requests run on every call.
func TestProviderContract(t *testing.T) {
	providertest.RunContract(t, func(t providertest.TB) objectmodel.Provider {
		fake := newFakeS3()
		server := fake.start(t)
		driver, err := New(Config{
			Endpoint:          server.URL,
			Region:            testRegion,
			Bucket:            testBucket,
			ForcePathStyle:    true,
			RequireVersioning: true,
		}, testSecret(), fixedClock())
		if err != nil {
			t.Fatalf("constructing the S3-compatible provider failed: %v", err)
		}
		return driver
	})
}

// TestNewRejectsBadConfiguration proves the construction gates: an endpoint
// that is not a base address, a missing region, a missing bucket and a
// missing clock are all the configuration fault, and no driver is returned.
func TestNewRejectsBadConfiguration(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
	}{
		{"empty endpoint", Config{Region: testRegion, Bucket: testBucket}},
		{"endpoint without scheme", Config{Endpoint: "127.0.0.1:9000", Region: testRegion, Bucket: testBucket}},
		{"endpoint with wrong scheme", Config{Endpoint: "ftp://127.0.0.1:9000", Region: testRegion, Bucket: testBucket}},
		{"endpoint without host", Config{Endpoint: "http://", Region: testRegion, Bucket: testBucket}},
		{"endpoint with path", Config{Endpoint: "http://127.0.0.1:9000/prefix", Region: testRegion, Bucket: testBucket}},
		{"endpoint with query", Config{Endpoint: "http://127.0.0.1:9000?x=1", Region: testRegion, Bucket: testBucket}},
		{"endpoint with fragment", Config{Endpoint: "http://127.0.0.1:9000#frag", Region: testRegion, Bucket: testBucket}},
		{"endpoint with userinfo", Config{Endpoint: "http://user:pass@127.0.0.1:9000", Region: testRegion, Bucket: testBucket}},
		{"missing region", Config{Endpoint: "http://127.0.0.1:9000", Bucket: testBucket}},
		{"blank region", Config{Endpoint: "http://127.0.0.1:9000", Region: "  ", Bucket: testBucket}},
		{"missing bucket", Config{Endpoint: "http://127.0.0.1:9000", Region: testRegion}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			driver, err := New(tc.cfg, testSecret(), fixedClock())
			if err == nil {
				t.Fatalf("a bad configuration must be refused at construction")
			}
			if driver != nil {
				t.Fatalf("a refused construction must return no driver")
			}
			code, ok := faults.CodeOf(err)
			if !ok || code != codeConfigInvalid {
				t.Fatalf("a bad configuration must be the configuration fault, got %v", err)
			}
			if category, _, classified := faults.Classify(err); !classified || category != faults.CategoryConfiguration {
				t.Fatalf("a bad configuration must be a configuration fault, got %v", err)
			}
		})
	}
}

// TestNewRejectsBadCredentials proves the credential gate: material that is
// not exactly two non-empty, unpadded lines is a configuration fault, and
// the fault text never carries the material.
func TestNewRejectsBadCredentials(t *testing.T) {
	server := newFakeS3().start(t)
	malformed := []struct {
		name     string
		material string
	}{
		{"empty", ""},
		{"one line", "only-an-access-key"},
		{"three lines", "key\nsecret\nextra"},
		{"blank secret", "key\n"},
		{"padded access key", " key\nsecret"},
		{"padded secret key", "key\n secret"},
	}
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			driver, err := New(Config{
				Endpoint: server.URL,
				Region:   testRegion,
				Bucket:   testBucket,
			}, secrets.New("object-storage-credentials", []byte(tc.material)), fixedClock())
			if err == nil {
				t.Fatalf("malformed credential material must be refused at construction")
			}
			if driver != nil {
				t.Fatalf("a refused construction must return no driver")
			}
			code, ok := faults.CodeOf(err)
			if !ok || code != codeConfigInvalid {
				t.Fatalf("malformed credentials must be the configuration fault, got %v", err)
			}
			if tc.material != "" && strings.Contains(err.Error(), tc.material) {
				t.Fatalf("a credential fault must never carry the material")
			}
		})
	}
}

// TestNewRejectsNilClock proves the clock gate: a nil clock is never
// defaulted to the wall clock.
func TestNewRejectsNilClock(t *testing.T) {
	server := newFakeS3().start(t)
	driver, err := New(Config{
		Endpoint: server.URL,
		Region:   testRegion,
		Bucket:   testBucket,
	}, testSecret(), nil)
	if err == nil {
		_ = driver
		t.Fatalf("a nil clock must be refused at construction")
	}
	if code, ok := faults.CodeOf(err); !ok || code != codeConfigInvalid {
		t.Fatalf("a nil clock must be the configuration fault, got %v", err)
	}
}

// TestMalformedKeyRefusedBeforeAnyRequest proves the key wall: keys that do
// not prove are refused with the key fault on every Provider method, the
// capability methods and both multipart paths, and not one request reaches
// the endpoint.
func TestMalformedKeyRefusedBeforeAnyRequest(t *testing.T) {
	driver, fake := newTestDriver(t)
	ctx := context.Background()
	malformed := []string{
		"",
		"not-a-key",
		"../../escape/hatch",
		"t/" + testTenant + "/b/md5/ab/" + strings.Repeat("ab", 32),
		"t/" + testTenant + "/b/sha-256/zz/" + strings.Repeat("ab", 32),
		"t/not-a-tenant/b/sha-256/ab/" + strings.Repeat("ab", 32),
	}
	body := bytes.Repeat([]byte{3}, 8)
	for _, key := range malformed {
		if _, err := driver.Put(ctx, key, bytes.NewReader(body), int64(len(body))); !keyFault(err) {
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
		handle := objectmodel.MultipartHandle{Key: key, UploadID: "upload-1"}
		if _, err := driver.UploadPart(ctx, handle, 1, bytes.NewReader(body), int64(len(body))); !keyFault(err) {
			t.Fatalf("a malformed handle key must be the key fault, got %v", err)
		}
		if _, err := driver.CompleteMultipart(ctx, handle, []objectmodel.PartDescriptor{{Number: 1, Size: 1, ETag: "token"}}); !keyFault(err) {
			t.Fatalf("a malformed handle key must be the key fault, got %v", err)
		}
		if err := driver.AbortMultipart(ctx, handle); !keyFault(err) {
			t.Fatalf("a malformed handle key must be the key fault, got %v", err)
		}
		if err := driver.TransitionClass(ctx, key, objectmodel.StorageClassGlacier, "token"); !keyFault(err) {
			t.Fatalf("a malformed transition key must be the key fault, got %v", err)
		}
		if _, err := driver.PresignGet(ctx, key, objectmodel.RangeSpec{}, time.Minute); !keyFault(err) {
			t.Fatalf("a malformed presign-get key must be the key fault, got %v", err)
		}
		if _, err := driver.PresignPut(ctx, key, 1, time.Minute); !keyFault(err) {
			t.Fatalf("a malformed presign-put key must be the key fault, got %v", err)
		}
	}
	if got := fake.requestCount(); got != 0 {
		t.Fatalf("a refused key must leave the endpoint untouched, saw %d requests", got)
	}
}

// keyFault reports whether the error is the key-wall fault: the fixed code,
// the validation category, never a sentinel.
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

// TestClassificationAnswers proves the classification table against the
// wire: the typed absence answers, the bare status answers, the refused
// credential answer, the unavailable answer, the unsatisfiable range and
// the multipart upload's own absence.
func TestClassificationAnswers(t *testing.T) {
	t.Run("typed absence on get", func(t *testing.T) {
		driver, _ := newTestDriver(t)
		_, _, err := driver.Get(context.Background(), testKey(t, "typed-absent"), objectmodel.RangeSpec{})
		if !errors.Is(err, objectmodel.ErrBlobNotFound) {
			t.Fatalf("a get at an absent key must be the not-found sentinel, got %v", err)
		}
	})
	t.Run("typed absence on head", func(t *testing.T) {
		driver, _ := newTestDriver(t)
		_, err := driver.Head(context.Background(), testKey(t, "typed-absent-head"))
		if !errors.Is(err, objectmodel.ErrBlobNotFound) {
			t.Fatalf("a head at an absent key must be the not-found sentinel, got %v", err)
		}
	})
	t.Run("bare absence answers the status", func(t *testing.T) {
		driver, fake := newTestDriver(t)
		fake.setBareErrors()
		_, err := driver.Head(context.Background(), testKey(t, "bare-absent"))
		if !errors.Is(err, objectmodel.ErrBlobNotFound) {
			t.Fatalf("a bare 404 must classify to the not-found sentinel, got %v", err)
		}
	})
	t.Run("typed upload absence", func(t *testing.T) {
		driver, _ := newTestDriver(t)
		key := testKey(t, "typed-upload-absent")
		handle := objectmodel.MultipartHandle{Key: key, UploadID: "upload-unknown"}
		if err := driver.AbortMultipart(context.Background(), handle); !errors.Is(err, objectmodel.ErrUploadNotFound) {
			t.Fatalf("aborting an unknown upload must be the upload sentinel, got %v", err)
		}
	})
	t.Run("refused credentials are a configuration fault", func(t *testing.T) {
		driver, fake := newTestDriver(t)
		fake.setFailStatus(http.StatusForbidden)
		_, err := driver.Head(context.Background(), testKey(t, "forbidden"))
		if err == nil {
			t.Fatalf("a refused credential answer must fail")
		}
		code, ok := faults.CodeOf(err)
		if !ok || code != codeConfigInvalid {
			t.Fatalf("a refused credential answer must be the configuration fault, got %v", err)
		}
		if category, _, classified := faults.Classify(err); !classified || category != faults.CategoryConfiguration {
			t.Fatalf("a refused credential answer must be a configuration fault, got %v", err)
		}
	})
	t.Run("server errors are a dependency fault", func(t *testing.T) {
		driver, fake := newTestDriver(t)
		fake.setFailStatus(http.StatusInternalServerError)
		_, err := driver.Head(context.Background(), testKey(t, "unavailable"))
		if err == nil {
			t.Fatalf("an unavailable endpoint must fail")
		}
		code, ok := faults.CodeOf(err)
		if !ok || code != codeUnavailable {
			t.Fatalf("an unavailable endpoint must be the unavailable fault, got %v", err)
		}
		if category, _, classified := faults.Classify(err); !classified || category != faults.CategoryDependency {
			t.Fatalf("an unavailable endpoint must be a dependency fault, got %v", err)
		}
	})
	t.Run("unsatisfiable range is the range sentinel", func(t *testing.T) {
		driver, _ := newTestDriver(t)
		ctx := context.Background()
		key := testKey(t, "range-invalid")
		body := bytes.Repeat([]byte{5}, 32)
		if _, err := driver.Put(ctx, key, bytes.NewReader(body), int64(len(body))); err != nil {
			t.Fatalf("put: %v", err)
		}
		stream, _, err := driver.Get(ctx, key, objectmodel.RangeSpec{Start: int64(len(body)) + 1})
		if !errors.Is(err, objectmodel.ErrRangeInvalid) {
			t.Fatalf("a start beyond the blob must be the range sentinel, got %v", err)
		}
		if stream != nil {
			_ = stream.Close()
			t.Fatalf("a refused get must hand back no stream")
		}
	})
	t.Run("negative range is refused locally", func(t *testing.T) {
		driver, fake := newTestDriver(t)
		_, _, err := driver.Get(context.Background(), testKey(t, "range-negative"), objectmodel.RangeSpec{Start: -1})
		if !errors.Is(err, objectmodel.ErrRangeInvalid) {
			t.Fatalf("a negative range bound must be the range sentinel, got %v", err)
		}
		if got := fake.requestCount(); got != 0 {
			t.Fatalf("a negative range bound must be refused before any request, saw %d", got)
		}
	})
	t.Run("unreachable endpoint is a dependency fault", func(t *testing.T) {
		fake := newFakeS3()
		server := fake.start(t)
		driver, err := New(Config{
			Endpoint:       server.URL,
			Region:         testRegion,
			Bucket:         testBucket,
			ForcePathStyle: true,
		}, testSecret(), fixedClock())
		if err != nil {
			t.Fatalf("constructing the provider failed: %v", err)
		}
		server.Close()
		if _, err := driver.Head(context.Background(), testKey(t, "gone")); err == nil {
			t.Fatalf("a closed endpoint must fail")
		} else if code, ok := faults.CodeOf(err); !ok || code != codeUnavailable {
			t.Fatalf("a closed endpoint must be the unavailable fault, got %v", err)
		}
	})
	t.Run("deadline before the answer is a timeout fault", func(t *testing.T) {
		driver, fake := newTestDriver(t)
		fake.setDelay(200 * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		_, err := driver.Head(ctx, testKey(t, "slow"))
		if err == nil {
			t.Fatalf("an answer past the deadline must fail")
		}
		code, ok := faults.CodeOf(err)
		if !ok || code != codeDeadline {
			t.Fatalf("an answer past the deadline must be the timeout fault, got %v", err)
		}
		if category, _, classified := faults.Classify(err); !classified || category != faults.CategoryTimeout {
			t.Fatalf("an answer past the deadline must be a timeout fault, got %v", err)
		}
	})
}

// TestClassifyAnswerPrecedence proves the classifier's remaining rows
// directly: an opaque error is the unavailable fault with unknown advice, a
// cancellation keeps its category, a deadline is the timeout fault, a net
// error is unavailable, and an already-classified fault passes through
// untranslated.
func TestClassifyAnswerPrecedence(t *testing.T) {
	t.Run("opaque error is unavailable with unknown advice", func(t *testing.T) {
		err := classifyAnswer(errors.New("opaque"), siteGet)
		code, ok := faults.CodeOf(err)
		if !ok || code != codeUnavailable {
			t.Fatalf("an opaque error must be the unavailable fault, got %v", err)
		}
		var fault *faults.Fault
		if !errors.As(err, &fault) || fault.Advice() != faults.RetryUnknown {
			t.Fatalf("an opaque error must carry unknown retry advice, got %v", err)
		}
	})
	t.Run("cancellation keeps its category", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := classifyAnswer(ctx.Err(), siteGet)
		if code, ok := faults.CodeOf(err); !ok || code != codeCancelled {
			t.Fatalf("a cancellation must be the cancelled fault, got %v", err)
		}
		if category, _, classified := faults.Classify(err); !classified || category != faults.CategoryCancelled {
			t.Fatalf("a cancellation must be a cancelled fault, got %v", err)
		}
	})
	t.Run("deadline is the timeout fault", func(t *testing.T) {
		err := classifyAnswer(context.DeadlineExceeded, siteGet)
		if code, ok := faults.CodeOf(err); !ok || code != codeDeadline {
			t.Fatalf("a deadline must be the timeout fault, got %v", err)
		}
	})
	t.Run("net error is unavailable", func(t *testing.T) {
		err := classifyAnswer(fmt.Errorf("dial tcp: %w", net.ErrClosed), siteGet)
		if code, ok := faults.CodeOf(err); !ok || code != codeUnavailable {
			t.Fatalf("a net error must be the unavailable fault, got %v", err)
		}
	})
	t.Run("an existing fault passes through", func(t *testing.T) {
		existing := faults.New(faults.CategoryValidation, codeKeyInvalid, detailKeyInvalid)
		if got := classifyAnswer(existing, siteGet); got != existing {
			t.Fatalf("translation must never rewrite a fault, got %v", got)
		}
	})
}

// TestVerifyConfigVersioningGate proves the startup probe's versioning
// half: an unversioned bucket under a configuration that requires
// versioning is the provider-state configuration fault, the same bucket
// with versioning enabled passes, a missing bucket is the configuration
// fault, and a configuration that does not require versioning never asks.
func TestVerifyConfigVersioningGate(t *testing.T) {
	ctx := context.Background()
	t.Run("disabled versioning fails closed", func(t *testing.T) {
		driver, fake := newTestDriver(t)
		fake.setVersioning("")
		err := driver.VerifyConfig(ctx)
		if err == nil {
			t.Fatalf("a versioning-required configuration must refuse an unversioned bucket")
		}
		code, ok := faults.CodeOf(err)
		if !ok || code != codeProviderState {
			t.Fatalf("an unversioned bucket must be the provider-state fault, got %v", err)
		}
		if category, _, classified := faults.Classify(err); !classified || category != faults.CategoryConfiguration {
			t.Fatalf("an unversioned bucket must be a configuration fault, got %v", err)
		}
	})
	t.Run("suspended versioning fails closed", func(t *testing.T) {
		driver, fake := newTestDriver(t)
		fake.setVersioning("Suspended")
		if err := driver.VerifyConfig(ctx); err == nil {
			t.Fatalf("suspended versioning is not enabled and must fail closed")
		} else if code, ok := faults.CodeOf(err); !ok || code != codeProviderState {
			t.Fatalf("suspended versioning must be the provider-state fault, got %v", err)
		}
	})
	t.Run("enabled versioning passes", func(t *testing.T) {
		driver, _ := newTestDriver(t)
		if err := driver.VerifyConfig(ctx); err != nil {
			t.Fatalf("an enabled versioning state must pass the probe: %v", err)
		}
	})
	t.Run("missing bucket is the configuration fault", func(t *testing.T) {
		driver, fake := newTestDriver(t)
		fake.setBucketMissing()
		err := driver.VerifyConfig(ctx)
		if err == nil {
			t.Fatalf("a missing bucket must fail the probe")
		}
		if code, ok := faults.CodeOf(err); !ok || code != codeConfigInvalid {
			t.Fatalf("a missing bucket must be the configuration fault, got %v", err)
		}
	})
	t.Run("versioning not required never asks", func(t *testing.T) {
		fake := newFakeS3()
		server := fake.start(t)
		fake.setVersioning("")
		driver, err := New(Config{
			Endpoint:       server.URL,
			Region:         testRegion,
			Bucket:         testBucket,
			ForcePathStyle: true,
		}, testSecret(), fixedClock())
		if err != nil {
			t.Fatalf("constructing the provider failed: %v", err)
		}
		if err := driver.VerifyConfig(ctx); err != nil {
			t.Fatalf("a configuration that does not require versioning must not ask: %v", err)
		}
		if got := fake.requestCount(); got != 1 {
			t.Fatalf("the probe must stop after the bucket head when versioning is not required, saw %d requests", got)
		}
	})
}

// TestPresignedURLs proves the presigner: both methods sign key-scoped,
// method-scoped URLs that carry the injected clock's expiry and the signed
// headers; the URLs work end to end against the fake's HTTP surface; and
// the local gates refuse a non-positive lifetime and a negative range
// before anything is signed.
func TestPresignedURLs(t *testing.T) {
	ctx := context.Background()
	t.Run("presigned round trips", func(t *testing.T) {
		driver, _ := newTestDriver(t)
		key := testKey(t, "presign")
		body := bytes.Repeat([]byte{9}, 40)
		if _, err := driver.Put(ctx, key, bytes.NewReader(body), int64(len(body))); err != nil {
			t.Fatalf("put: %v", err)
		}
		ttl := 5 * time.Minute
		read, err := driver.PresignGet(ctx, key, objectmodel.RangeSpec{Start: 8, Length: 4}, ttl)
		if err != nil {
			t.Fatalf("presign get: %v", err)
		}
		if read.Method != http.MethodGet || read.URL == "" || len(read.Headers) == 0 {
			t.Fatalf("the presigned read must carry its method, URL and headers: %+v", read)
		}
		if !read.ExpiresAt.Equal(fixedClock()().Add(ttl)) {
			t.Fatalf("the presigned expiry must be the injected clock plus the lifetime: %v", read.ExpiresAt)
		}
		request, err := http.NewRequest(read.Method, read.URL, nil)
		if err != nil {
			t.Fatalf("building the presigned read request failed: %v", err)
		}
		for name, value := range read.Headers {
			request.Header.Set(name, value)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("sending the presigned read failed: %v", err)
		}
		got, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatalf("draining the presigned read failed: %v", err)
		}
		if response.StatusCode != http.StatusPartialContent || !bytes.Equal(got, body[8:12]) {
			t.Fatalf("the presigned ranged read must return its slice: status %d", response.StatusCode)
		}
		write, err := driver.PresignPut(ctx, key, int64(len(body)), ttl)
		if err != nil {
			t.Fatalf("presign put: %v", err)
		}
		if write.Method != http.MethodPut || write.URL == "" || len(write.Headers) == 0 {
			t.Fatalf("the presigned write must carry its method, URL and headers: %+v", write)
		}
		fresh := bytes.Repeat([]byte{11}, 24)
		putRequest, err := http.NewRequest(write.Method, write.URL, bytes.NewReader(fresh))
		if err != nil {
			t.Fatalf("building the presigned write request failed: %v", err)
		}
		for name, value := range write.Headers {
			putRequest.Header.Set(name, value)
		}
		putResponse, err := http.DefaultClient.Do(putRequest)
		if err != nil {
			t.Fatalf("sending the presigned write failed: %v", err)
		}
		_ = putResponse.Body.Close()
		if putResponse.StatusCode != http.StatusOK {
			t.Fatalf("the presigned write must land: status %d", putResponse.StatusCode)
		}
		stat, err := driver.Head(ctx, key)
		if err != nil || stat.Size != int64(len(fresh)) {
			t.Fatalf("the presigned write must be visible through the driver: %v %+v", err, stat)
		}
	})
	t.Run("local gates", func(t *testing.T) {
		driver, fake := newTestDriver(t)
		key := testKey(t, "presign-gates")
		if _, err := driver.PresignGet(ctx, key, objectmodel.RangeSpec{}, 0); err == nil {
			t.Fatalf("a zero lifetime must be refused")
		} else if code, ok := faults.CodeOf(err); !ok || code != codePresignFailed {
			t.Fatalf("a zero lifetime must be the presign fault, got %v", err)
		}
		if _, err := driver.PresignPut(ctx, key, 4, -time.Minute); err == nil {
			t.Fatalf("a negative lifetime must be refused")
		}
		if _, err := driver.PresignGet(ctx, key, objectmodel.RangeSpec{Start: -1}, time.Minute); !errors.Is(err, objectmodel.ErrRangeInvalid) {
			t.Fatalf("a negative range bound must be the range sentinel, got %v", err)
		}
		if _, err := driver.PresignPut(ctx, key, -1, time.Minute); err == nil {
			t.Fatalf("a negative declared size must be refused")
		} else if code, ok := faults.CodeOf(err); !ok || code != codeSizeRejected {
			t.Fatalf("a negative declared size must be the size fault, got %v", err)
		}
		if got := fake.requestCount(); got != 0 {
			t.Fatalf("the local gates must refuse before anything is signed, saw %d requests", got)
		}
	})
}

// TestTransitionClass proves the tiering capability: the self-copy moves
// the blob into the class while keeping its bytes and token, the pin must
// name the blob's current token, and the class must be a member of the
// transition vocabulary.
func TestTransitionClass(t *testing.T) {
	ctx := context.Background()
	t.Run("pinned self-copy moves the class", func(t *testing.T) {
		driver, _ := newTestDriver(t)
		key := testKey(t, "transition")
		body := bytes.Repeat([]byte{13}, 48)
		stat, err := driver.Put(ctx, key, bytes.NewReader(body), int64(len(body)))
		if err != nil {
			t.Fatalf("put: %v", err)
		}
		if err := driver.TransitionClass(ctx, key, objectmodel.StorageClassGlacier, stat.ETag); err != nil {
			t.Fatalf("transition: %v", err)
		}
		moved, err := driver.Head(ctx, key)
		if err != nil {
			t.Fatalf("head after transition: %v", err)
		}
		if moved.Size != int64(len(body)) || moved.ETag != stat.ETag {
			t.Fatalf("the transition must keep the blob's bytes and token: %+v", moved)
		}
		if moved.StorageClass != string(objectmodel.StorageClassGlacier) {
			t.Fatalf("the transition must move the storage class: %+v", moved)
		}
		got, _, err := driver.Get(ctx, key, objectmodel.RangeSpec{})
		if err != nil {
			t.Fatalf("get after transition: %v", err)
		}
		data, err := io.ReadAll(got)
		if err != nil {
			_ = got.Close()
			t.Fatalf("draining the get failed: %v", err)
		}
		if err := got.Close(); err != nil {
			t.Fatalf("closing the get failed: %v", err)
		}
		if !bytes.Equal(data, body) {
			t.Fatalf("the transition must not change the bytes")
		}
	})
	t.Run("stale pin is refused by the endpoint", func(t *testing.T) {
		driver, _ := newTestDriver(t)
		key := testKey(t, "transition-stale")
		body := bytes.Repeat([]byte{15}, 16)
		if _, err := driver.Put(ctx, key, bytes.NewReader(body), int64(len(body))); err != nil {
			t.Fatalf("put: %v", err)
		}
		err := driver.TransitionClass(ctx, key, objectmodel.StorageClassDeepArchive, "stale-token")
		if err == nil {
			t.Fatalf("a stale pin must fail the transition")
		}
		var fault *faults.Fault
		if !errors.As(err, &fault) || fault.Advice() != faults.RetryUnknown {
			t.Fatalf("a stale pin is unclassified evidence and must carry unknown advice, got %v", err)
		}
	})
	t.Run("local gates", func(t *testing.T) {
		driver, fake := newTestDriver(t)
		key := testKey(t, "transition-gates")
		if err := driver.TransitionClass(ctx, key, objectmodel.StorageClass("nope"), "token"); err == nil {
			t.Fatalf("an unknown storage class must be refused")
		} else if code, ok := faults.CodeOf(err); !ok || code != codeTransition {
			t.Fatalf("an unknown storage class must be the transition fault, got %v", err)
		}
		if err := driver.TransitionClass(ctx, key, objectmodel.StorageClassGlacier, ""); err == nil {
			t.Fatalf("an empty pin must be refused")
		} else if code, ok := faults.CodeOf(err); !ok || code != codeTransition {
			t.Fatalf("an empty pin must be the transition fault, got %v", err)
		}
		if got := fake.requestCount(); got != 0 {
			t.Fatalf("the local gates must refuse before any request, saw %d", got)
		}
	})
}

// TestDeleteIdempotenceWithAbsentAnswer proves the reaping rule's edge: an
// endpoint that answers absence for a delete of an absent key has already
// achieved the operation's goal, so the delete is a no-op, never an error.
func TestDeleteIdempotenceWithAbsentAnswer(t *testing.T) {
	driver, fake := newTestDriver(t)
	fake.setDeleteNotFound()
	key := testKey(t, "delete-absent")
	if err := driver.DeleteIfUnreferenced(context.Background(), key); err != nil {
		t.Fatalf("a delete an endpoint answers with absence must be a no-op, got %v", err)
	}
}

// TestRangedGetWithoutContentRange proves the whole-size fallback: a ranged
// answer that omits the content-range is described by one head, so the stat
// still reports the whole blob.
func TestRangedGetWithoutContentRange(t *testing.T) {
	driver, fake := newTestDriver(t)
	ctx := context.Background()
	key := testKey(t, "range-no-content-range")
	body := bytes.Repeat([]byte{7}, 32)
	if _, err := driver.Put(ctx, key, bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatalf("put: %v", err)
	}
	fake.setNoContentRange()
	got, stat, err := driver.Get(ctx, key, objectmodel.RangeSpec{Start: 4, Length: 8})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	data, err := io.ReadAll(got)
	if err != nil {
		_ = got.Close()
		t.Fatalf("draining the get failed: %v", err)
	}
	if err := got.Close(); err != nil {
		t.Fatalf("closing the get failed: %v", err)
	}
	if !bytes.Equal(data, body[4:12]) {
		t.Fatalf("the ranged bytes must be the requested slice")
	}
	if stat.Size != int64(len(body)) {
		t.Fatalf("the ranged stat must still describe the whole blob: %+v", stat)
	}
}

// TestMultipartHandleKeyMismatchFindsNoUpload proves a handle whose key is
// not the key its upload was begun for names an upload the provider does
// not know — on every multipart method, and without touching the real
// upload.
func TestMultipartHandleKeyMismatchFindsNoUpload(t *testing.T) {
	driver, _ := newTestDriver(t)
	ctx := context.Background()
	real := testKey(t, "handle-real")
	wrong := testKey(t, "handle-wrong")
	handle, err := driver.BeginMultipart(ctx, real)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	mismatched := objectmodel.MultipartHandle{Key: wrong, UploadID: handle.UploadID}
	body := bytes.Repeat([]byte{19}, 8)
	if _, err := driver.UploadPart(ctx, mismatched, 1, bytes.NewReader(body), int64(len(body))); !errors.Is(err, objectmodel.ErrUploadNotFound) {
		t.Fatalf("a mismatched handle must find no upload, got %v", err)
	}
	if _, err := driver.CompleteMultipart(ctx, mismatched, []objectmodel.PartDescriptor{{Number: 1, Size: int64(len(body)), ETag: "token"}}); !errors.Is(err, objectmodel.ErrUploadNotFound) {
		t.Fatalf("a mismatched handle must find no upload, got %v", err)
	}
	if err := driver.AbortMultipart(ctx, mismatched); !errors.Is(err, objectmodel.ErrUploadNotFound) {
		t.Fatalf("a mismatched handle must find no upload, got %v", err)
	}
	if err := driver.AbortMultipart(ctx, handle); err != nil {
		t.Fatalf("the real upload must still abort cleanly: %v", err)
	}
}

// TestCompleteRejectsIllegalLists proves the completion gate: an empty
// list, a non-positive part number and a duplicate number are refused
// locally — no request is sent — and a part the upload never recorded is
// the endpoint's own refusal.
func TestCompleteRejectsIllegalLists(t *testing.T) {
	ctx := context.Background()
	t.Run("locally refused shapes never reach the wire", func(t *testing.T) {
		driver, fake := newTestDriver(t)
		key := testKey(t, "illegal-complete")
		handle, err := driver.BeginMultipart(ctx, key)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		for _, tc := range []struct {
			name  string
			parts []objectmodel.PartDescriptor
		}{
			{"empty list", nil},
			{"non-positive number", []objectmodel.PartDescriptor{{Number: 0, Size: 1, ETag: "token"}}},
			{"duplicate number", []objectmodel.PartDescriptor{
				{Number: 1, Size: 1, ETag: "token"},
				{Number: 1, Size: 1, ETag: "token"},
			}},
		} {
			_, err := driver.CompleteMultipart(ctx, handle, tc.parts)
			if err == nil {
				t.Fatalf("%s must be refused", tc.name)
			}
			if code, ok := faults.CodeOf(err); !ok || code != codePartRejected {
				t.Fatalf("%s must be the part-list fault, got %v", tc.name, err)
			}
			if category, _, classified := faults.Classify(err); !classified || category != faults.CategoryValidation {
				t.Fatalf("%s must be a validation fault, got %v", tc.name, err)
			}
		}
		if got := fake.requestCount(); got != 1 {
			t.Fatalf("only the begin may reach the wire, saw %d requests", got)
		}
		if err := driver.AbortMultipart(ctx, handle); err != nil {
			t.Fatalf("the refused upload must survive to abort cleanly: %v", err)
		}
	})
	t.Run("unrecorded part is the endpoint's refusal", func(t *testing.T) {
		driver, _ := newTestDriver(t)
		key := testKey(t, "unrecorded-part")
		handle, err := driver.BeginMultipart(ctx, key)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		_, err = driver.CompleteMultipart(ctx, handle, []objectmodel.PartDescriptor{{Number: 2, Size: 1, ETag: "token"}})
		if err == nil {
			t.Fatalf("a part the upload never recorded must be refused")
		}
		if errors.Is(err, objectmodel.ErrUploadNotFound) {
			t.Fatalf("a completion with an unrecorded part is the endpoint's part refusal, not an absent upload: %v", err)
		}
	})
}

// TestCancelledContextIsAFault proves the entry gate: a cancelled caller
// context is the cancelled fault on every Provider method and both presign
// methods, classified from the context alone before anything is touched.
func TestCancelledContextIsAFault(t *testing.T) {
	driver, fake := newTestDriver(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	key := testKey(t, "cancelled")
	body := bytes.Repeat([]byte{21}, 16)
	handle := objectmodel.MultipartHandle{Key: key, UploadID: "upload-1"}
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
		{"transition", func() error {
			return driver.TransitionClass(ctx, key, objectmodel.StorageClassGlacier, "token")
		}},
		{"presign get", func() error {
			_, err := driver.PresignGet(ctx, key, objectmodel.RangeSpec{}, time.Minute)
			return err
		}},
		{"presign put", func() error {
			_, err := driver.PresignPut(ctx, key, int64(len(body)), time.Minute)
			return err
		}},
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
	if got := fake.requestCount(); got != 0 {
		t.Fatalf("a cancelled context must leave the endpoint untouched, saw %d requests", got)
	}
}

// failingReader is one stream that fails partway through, proving the
// caller-stream read is classified as its own failure shape.
type failingReader struct{}

// Read always fails.
func (failingReader) Read([]byte) (int, error) { return 0, errTestStreamFailed }

// errTestStreamFailed is the fixed marker the failing stream carries.
var errTestStreamFailed = errors.New("s3provider-test: the stream failed")

// TestUnreadableStreamIsItsOwnFault proves the stream gate: a body that
// cannot be read is the stream fault, never a request against the endpoint.
func TestUnreadableStreamIsItsOwnFault(t *testing.T) {
	driver, fake := newTestDriver(t)
	ctx := context.Background()
	key := testKey(t, "stream-failure")
	if _, err := driver.Put(ctx, key, failingReader{}, 100); err == nil {
		t.Fatal("an unreadable stream must be refused")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeStreamFailed {
		t.Fatalf("an unreadable stream must be the stream fault, got %v", err)
	}
	handle, err := driver.BeginMultipart(ctx, key)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := driver.UploadPart(ctx, handle, 1, failingReader{}, 100); err == nil {
		t.Fatal("an unreadable part stream must be refused")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeStreamFailed {
		t.Fatalf("an unreadable part stream must be the stream fault, got %v", err)
	}
	if got := fake.requestCount(); got != 1 {
		t.Fatalf("only the begin may reach the wire for an unreadable stream, saw %d requests", got)
	}
}

// TestSizeMismatchRefused proves the declared-size gate: a stream that
// delivers fewer or more bytes than it declared is refused, and no request
// carries a lying length to the endpoint.
func TestSizeMismatchRefused(t *testing.T) {
	driver, fake := newTestDriver(t)
	ctx := context.Background()
	key := testKey(t, "size-lie")
	if _, err := driver.Put(ctx, key, strings.NewReader("ten bytes "), 100); err == nil {
		t.Fatal("a short stream must be refused")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeSizeRejected {
		t.Fatalf("a short stream must be the size fault, got %v", err)
	}
	if _, err := driver.Put(ctx, key, strings.NewReader("ten bytes plus"), 10); err == nil {
		t.Fatal("an overlong stream must be refused")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeSizeRejected {
		t.Fatalf("an overlong stream must be the size fault, got %v", err)
	}
	handle, err := driver.BeginMultipart(ctx, key)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := driver.UploadPart(ctx, handle, 1, strings.NewReader("ten bytes "), 100); err == nil {
		t.Fatal("a short part stream must be refused")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeSizeRejected {
		t.Fatalf("a short part stream must be the size fault, got %v", err)
	}
	if got := fake.requestCount(); got != 1 {
		t.Fatalf("only the begin may reach the wire for lying streams, saw %d requests", got)
	}
}

// TestVersionHistory proves the version-history capability: the listing
// answers the current version first with the priors behind it, an absent
// key answers the empty list, and the versioned restore re-puts the named
// prior version's bytes at the key — the current view serving the restored
// bytes with the history growing behind it.
func TestVersionHistory(t *testing.T) {
	ctx := context.Background()
	t.Run("list answers the current and the priors newest-first", func(t *testing.T) {
		driver, _ := newTestDriver(t)
		key := testKey(t, "versions")
		first := bytes.Repeat([]byte{7}, 32)
		if _, err := driver.Put(ctx, key, bytes.NewReader(first), int64(len(first))); err != nil {
			t.Fatalf("first put: %v", err)
		}
		second := bytes.Repeat([]byte{9}, 40)
		if _, err := driver.Put(ctx, key, bytes.NewReader(second), int64(len(second))); err != nil {
			t.Fatalf("second put: %v", err)
		}
		versions, err := driver.ListVersions(ctx, key)
		if err != nil {
			t.Fatalf("list versions: %v", err)
		}
		if len(versions) != 2 {
			t.Fatalf("two versions answer, got %d: %+v", len(versions), versions)
		}
		if versions[0].Size != int64(len(second)) {
			t.Fatalf("the newest version is the current bytes: %+v", versions[0])
		}
		if versions[1].Size != int64(len(first)) {
			t.Fatalf("the prior version is the displaced bytes: %+v", versions[1])
		}
	})
	t.Run("absent key answers the empty list", func(t *testing.T) {
		driver, _ := newTestDriver(t)
		versions, err := driver.ListVersions(ctx, testKey(t, "absent"))
		if err != nil {
			t.Fatalf("listing an absent key: %v", err)
		}
		if len(versions) != 0 {
			t.Fatalf("the absent key answers the empty list: %+v", versions)
		}
	})
	t.Run("restore re-puts the prior version's bytes", func(t *testing.T) {
		driver, _ := newTestDriver(t)
		key := testKey(t, "restore")
		good := bytes.Repeat([]byte{1}, 24)
		if _, err := driver.Put(ctx, key, bytes.NewReader(good), int64(len(good))); err != nil {
			t.Fatalf("good put: %v", err)
		}
		corrupt := bytes.Repeat([]byte{2}, 28)
		if _, err := driver.Put(ctx, key, bytes.NewReader(corrupt), int64(len(corrupt))); err != nil {
			t.Fatalf("corrupt put: %v", err)
		}
		versions, err := driver.ListVersions(ctx, key)
		if err != nil {
			t.Fatalf("list versions: %v", err)
		}
		if len(versions) != 2 {
			t.Fatalf("the corrupted endpoint holds two versions: %+v", versions)
		}
		if err := driver.RestoreVersion(ctx, key, versions[1].ID); err != nil {
			t.Fatalf("restore the prior version: %v", err)
		}
		got, _, err := driver.Get(ctx, key, objectmodel.RangeSpec{})
		if err != nil {
			t.Fatalf("get after the restore: %v", err)
		}
		data, err := io.ReadAll(got)
		if err != nil {
			_ = got.Close()
			t.Fatalf("draining the get failed: %v", err)
		}
		if err := got.Close(); err != nil {
			t.Fatalf("closing the get failed: %v", err)
		}
		if !bytes.Equal(data, good) {
			t.Fatalf("the restored view serves the prior version's bytes, got %d bytes", len(data))
		}
		after, err := driver.ListVersions(ctx, key)
		if err != nil {
			t.Fatalf("list after the restore: %v", err)
		}
		if len(after) != 3 {
			t.Fatalf("the history grows behind the restore, got %d versions: %+v", len(after), after)
		}
	})
	t.Run("unknown version is the restore fault", func(t *testing.T) {
		driver, _ := newTestDriver(t)
		key := testKey(t, "unknown")
		body := bytes.Repeat([]byte{3}, 16)
		if _, err := driver.Put(ctx, key, bytes.NewReader(body), int64(len(body))); err != nil {
			t.Fatalf("put: %v", err)
		}
		if err := driver.RestoreVersion(ctx, key, "missing-version"); err == nil {
			t.Fatal("an unknown version identifier must refuse")
		}
	})
	t.Run("paginated listings round-trip through the marker pair", func(t *testing.T) {
		driver, fake := newTestDriver(t)
		// A forced small page size makes the fake truncate after every
		// page, so the driver's loop walks the markers — the >1000-version
		// class the real endpoint paginates by default.
		fake.setVersionPage(1)
		key := testKey(t, "paginated")
		var bodies [][]byte
		for i := 0; i < 5; i++ {
			body := bytes.Repeat([]byte{byte(30 + i)}, 16+i)
			bodies = append(bodies, body)
			if _, err := driver.Put(ctx, key, bytes.NewReader(body), int64(len(body))); err != nil {
				t.Fatalf("put %d: %v", i, err)
			}
		}
		versions, err := driver.ListVersions(ctx, key)
		if err != nil {
			t.Fatalf("list versions across pages: %v", err)
		}
		if len(versions) != 5 {
			t.Fatalf("five versions across five pages, got %d: %+v", len(versions), versions)
		}
		// The newest-first order survives the pagination: the newest is the
		// current bytes, the oldest the first body.
		if versions[0].Size != int64(len(bodies[4])) || versions[4].Size != int64(len(bodies[0])) {
			t.Fatalf("the paginated order is newest-first: %+v", versions)
		}
	})

	t.Run("missing version identifier refuses outright", func(t *testing.T) {
		driver, _ := newTestDriver(t)
		key := testKey(t, "empty-pin")
		if err := driver.RestoreVersion(ctx, key, ""); err == nil {
			t.Fatal("an empty version identifier must refuse")
		}
	})
}
