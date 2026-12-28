// The two-phase transfer protocol's tests prove the service's byte-movement
// contract over the same per-test-database fixture the service suite builds:
// the full open-stream-commit-stat-read round trip with plaintext ranges,
// the governed student-document reveal path, hash pinning and its failure
// discipline, the multipart assembly, idempotent commits, the staging
// window's expiry, the tenant quota, the kind registry's walls, the
// isolation walls (no context, wrong tenant, another principal), the abort
// path, the presign capability's issue and redeem surfaces, keyset
// pagination, and the fenced lifecycle state projection the read path
// honors. The PostgreSQL variants repeat the protocol's key paths over the
// real store, where the fences and the constraints are the database's own.

package objectstore

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// testContent builds one deterministic, non-trivial plaintext of the wanted
// size: patterned bytes, never a repeated single character, so a range slice
// or an assembly order error cannot pass by luck.
func testContent(size int) []byte {
	content := make([]byte, size)
	for i := range content {
		content[i] = byte(i*7%251 + 1)
	}
	return content
}

// TestTransferRoundTripProtocol proves the whole small-object protocol: the
// session opens behind the owner-class write decision, the plaintext streams
// once, the commit records the object with its first version and the blob's
// content address, Stat reports the version's and the blob's facts, two full
// verified reads return the exact plaintext, a plaintext range returns
// exactly its slice, and every read asks the owner-class read question.
func TestTransferRoundTripProtocol(t *testing.T) {
	fx := newTestService(t)
	ctx := fx.serviceCtx()
	plaintext := testContent(4096)

	session, ref := fx.uploadObject(t, plaintext, nil)
	if session.Multipart {
		t.Fatal("a 4 KiB upload must not open a multipart session")
	}
	if !session.ExpiresAt.Equal(fx.clock.Now().Add(time.Hour)) {
		t.Fatalf("the session's staging window = %v, want one hour from now", session.ExpiresAt)
	}
	if ref.Version != 1 || ref.Tenant != identity.PlatformTenantID || ref.Object != session.Object {
		t.Fatalf("the committed reference drifted: %+v (session %+v)", ref, session)
	}

	stat, err := fx.service.Stat(ctx, ref)
	if err != nil {
		t.Fatalf("stat the committed object: %v", err)
	}
	if stat.Ref != ref || stat.Kind != testKindSlug || stat.Owner != fx.student || stat.State != objectmodel.ObjectActive {
		t.Fatalf("the object's facts drifted: %+v", stat)
	}
	if stat.Version.Reason != objectmodel.ReasonInitial || stat.Version.CorrectsVersion != 0 ||
		stat.Version.Size != int64(len(plaintext)) || !stat.Version.CreatedAt.Equal(fx.clock.Now()) {
		t.Fatalf("the version's facts drifted: %+v", stat)
	}
	if stat.Blob.Hash != contentHash(plaintext) || stat.Blob.Size != int64(len(plaintext)) ||
		stat.Blob.State != objectmodel.BlobAvailable || stat.Blob.KeyVersion != 1 {
		t.Fatalf("the blob's facts drifted: %+v", stat)
	}

	// Two full verified reads of the same reference return the plaintext.
	for i := 0; i < 2; i++ {
		if got := fx.readVersion(t, ref); !bytes.Equal(got, plaintext) {
			t.Fatalf("read %d must return the exact plaintext, got %d bytes", i, len(got))
		}
	}

	// A plaintext range crossing the envelope's chunk boundaries returns
	// exactly its slice of the plaintext.
	ranged := testContent(200000)
	_, rangeRef := fx.uploadObject(t, ranged, nil)
	stream, _, err := fx.service.Read(ctx, rangeRef, objectmodel.RangeSpec{Start: 100000, Length: 100000}, VerifyFull)
	if err != nil {
		t.Fatalf("open the ranged read: %v", err)
	}
	got := readAll(t, stream)
	if !bytes.Equal(got, ranged[100000:200000]) {
		t.Fatalf("the ranged read must return the exact slice, got %d bytes", len(got))
	}
	// A range reaching past the object's end is clamped to the remainder.
	stream, _, err = fx.service.Read(ctx, rangeRef, objectmodel.RangeSpec{Start: 199990, Length: 5000}, VerifyFull)
	if err != nil {
		t.Fatalf("open the clamped ranged read: %v", err)
	}
	got = readAll(t, stream)
	if !bytes.Equal(got, ranged[199990:]) {
		t.Fatalf("the clamped range must return the remainder, got %d bytes", len(got))
	}

	// The service asked the identity engine both questions with the exact
	// owner-class shapes: the write at open, the read at stat and read.
	fx.decider.requireAsked(t, identity.Request{
		Principal: fx.serviceSec.Principal(),
		Kind:      identity.KindService,
		Tenant:    identity.PlatformTenantID,
		Action:    identity.ActionObjectWrite,
		Resource: identity.Resource{
			Shape: identity.ResourceOwnerClass, Tenant: identity.PlatformTenantID,
			Owner: fx.student, Value: string(testKindSlug),
		},
	})
	fx.decider.requireAsked(t, identity.Request{
		Principal: fx.serviceSec.Principal(),
		Kind:      identity.KindService,
		Tenant:    identity.PlatformTenantID,
		Action:    identity.ActionObjectRead,
		Resource: identity.Resource{
			Shape: identity.ResourceOwnerClass, Tenant: identity.PlatformTenantID,
			Owner: fx.student, Value: string(testKindSlug),
		},
	})
}

// TestTransferStudentDocumentRevealPath proves the governed reveal: with no
// access wired the upload refuses, and with this package's governed access
// the document's content streams from its provenance carrier into the
// session — the reveal, the hash and the sealing stream in one frame — and
// the committed object serves the exact document text.
func TestTransferStudentDocumentRevealPath(t *testing.T) {
	fx := newTestService(t)
	ctx := fx.serviceCtx()
	text := "the student-authored document body, authored outside the system"

	// Without the governed access the reveal is denied and the upload
	// refuses: the wrapped deny fault, never the content.
	session := fx.openSession(t, []byte(text), nil)
	err := fx.service.Transfers().UploadDocument(ctx, session.ID, provenance.NewStudentDocument(text))
	faultCode(t, err, codeDenied)
	if err := fx.service.Transfers().AbortUpload(ctx, session.ID); err != nil {
		t.Fatalf("abort the refused session: %v", err)
	}

	// With the governed access — this package's own identity, verified from
	// the call stack — the document uploads, commits and reads back exactly.
	fx.service.SetAccess(provenance.NewAccess(provenance.PackagePath(objectstoreSelfPackage)))
	documentSession, err := fx.service.Transfers().OpenUpload(ctx, OpenUploadRequest{
		Tenant:       identity.PlatformTenantID,
		Kind:         testKindSlug,
		Owner:        fx.student,
		DeclaredSize: int64(len(text)),
	})
	if err != nil {
		t.Fatalf("open the document session: %v", err)
	}
	if err := fx.service.Transfers().UploadDocument(ctx, documentSession.ID, provenance.NewStudentDocument(text)); err != nil {
		t.Fatalf("upload the document: %v", err)
	}
	ref, err := fx.service.Transfers().CommitUpload(ctx, documentSession.ID, CommitOptions{})
	if err != nil {
		t.Fatalf("commit the document: %v", err)
	}
	if got := fx.readVersion(t, ref); string(got) != text {
		t.Fatalf("the document must read back exactly, got %q", got)
	}
}

// TestTransferHashPinning proves the declared hash is the pin: a matching
// declaration commits, a wrong declaration refuses the commit with the hash
// mismatch fault, the failed session refuses a re-commit identically, and
// its in-process abort refuses any further byte upload.
func TestTransferHashPinning(t *testing.T) {
	fx := newTestService(t)
	ctx := fx.serviceCtx()
	plaintext := testContent(2048)

	// The matching pin commits.
	_, ref := fx.uploadObject(t, plaintext, func(req *OpenUploadRequest) {
		req.DeclaredHash = contentHash(plaintext)
	})
	if got := fx.readVersion(t, ref); !bytes.Equal(got, plaintext) {
		t.Fatal("the pinned commit must serve its plaintext")
	}

	// The wrong pin refuses the commit, and the session's in-process state
	// is failed: a re-commit refuses again and a further upload refuses with
	// the session-state fault. The pin hashes a genuinely different payload
	// — testContent is deterministic, so hashing another testContent of the
	// same size would re-derive the plaintext's own address.
	wrong := fx.openSession(t, plaintext, func(req *OpenUploadRequest) {
		req.DeclaredHash = contentHash([]byte("a deliberately different pin"))
	})
	_, err := fx.service.Transfers().CommitUpload(ctx, wrong.ID, CommitOptions{})
	faultCode(t, err, codeHashMismatch)
	_, err = fx.service.Transfers().CommitUpload(ctx, wrong.ID, CommitOptions{})
	faultCode(t, err, codeHashMismatch)
	err = fx.service.Transfers().UploadBytes(ctx, wrong.ID, bytes.NewReader(plaintext))
	faultCode(t, err, codeSessionState)
}

// TestTransferMultipartAssembly proves the multipart path: an object at or
// above the threshold opens a provider-side multipart upload, one streaming
// call lands all parts (at least two), the commit assembles them, and the
// read returns the exact plaintext.
func TestTransferMultipartAssembly(t *testing.T) {
	fx := newTestService(t)
	plaintext := testContent(600000)

	before := fx.provider.uploadParts.Load()
	session, ref := fx.uploadObject(t, plaintext, nil)
	if !session.Multipart {
		t.Fatal("a 600000-byte upload must open a multipart session")
	}
	if session.PartSize != 256*1024 {
		t.Fatalf("the session's part size = %d, want %d", session.PartSize, 256*1024)
	}
	parts := fx.provider.uploadParts.Load() - before
	if parts < 2 {
		t.Fatalf("the provider received %d parts, want at least 2", parts)
	}
	if got := fx.readVersion(t, ref); !bytes.Equal(got, plaintext) {
		t.Fatalf("the assembled multipart object must serve its plaintext, got %d bytes", len(got))
	}
}

// TestTransferCommitIdempotency proves the commit is idempotent per session:
// a re-presented committed session returns the object it committed with no
// error, and the object carries exactly one version row.
func TestTransferCommitIdempotency(t *testing.T) {
	fx := newTestService(t)
	ctx := fx.serviceCtx()
	plaintext := testContent(512)
	session, first := fx.uploadObject(t, plaintext, nil)

	second, err := fx.service.Transfers().CommitUpload(ctx, session.ID, CommitOptions{})
	if err != nil {
		t.Fatalf("the re-presented commit must be idempotent: %v", err)
	}
	if second != first {
		t.Fatalf("the re-presented commit returned %+v, want %+v", second, first)
	}
	if _, err := fx.store.ObjectVersion(fx.serviceCtx(), identity.PlatformTenantID, first.Object, 2); !errors.Is(err, objectmodel.ErrVersionNotFound) {
		t.Fatalf("the object must carry exactly one version row, got %v", err)
	}
	if _, err := fx.store.ObjectVersion(fx.serviceCtx(), identity.PlatformTenantID, first.Object, 1); err != nil {
		t.Fatalf("the first version row must exist: %v", err)
	}
}

// TestTransferExpiryRefusesCommit proves the staging window: once the
// service's clock passes the session's expiry, both the byte upload and the
// commit refuse with the transfer-expired fault.
func TestTransferExpiryRefusesCommit(t *testing.T) {
	fx := newTestService(t)
	ctx := fx.serviceCtx()
	plaintext := testContent(256)
	session := fx.openSession(t, plaintext, nil)

	fx.clock.advance(2 * time.Hour)
	_, err := fx.service.Transfers().CommitUpload(ctx, session.ID, CommitOptions{})
	if code, ok := faults.CodeOf(err); !ok || code != codeTransferExpired {
		t.Fatalf("the expired session's commit must be the transfer-expired fault, got %q (%v)", code, err)
	}
	err = fx.service.Transfers().UploadBytes(ctx, session.ID, bytes.NewReader(plaintext))
	if code, ok := faults.CodeOf(err); !ok || code != codeTransferExpired {
		t.Fatalf("the expired session's byte upload must be the transfer-expired fault, got %q (%v)", code, err)
	}
}

// TestTransferQuotaRefusesSecondUpload proves the tenant byte quota: with
// headroom for one object but not two, the first upload commits and the
// second session's open refuses with the quota fault.
func TestTransferQuotaRefusesSecondUpload(t *testing.T) {
	settings := testSettings()
	settings.Quotas.MaxBytes = 150
	fx := newConfiguredService(t, settings, false)
	ctx := fx.serviceCtx()
	first := testContent(100)
	if _, ref := fx.uploadObject(t, first, nil); ref.Version != 1 {
		t.Fatal("the first upload must commit inside the quota")
	}
	_, err := fx.service.Transfers().OpenUpload(ctx, OpenUploadRequest{
		Tenant:       identity.PlatformTenantID,
		Kind:         testKindSlug,
		Owner:        fx.student,
		DeclaredSize: 100,
	})
	faultCode(t, err, codeQuotaExceeded)
}

// TestTransferKindWalls proves the registry's walls at open and commit: an
// unknown kind, a deprecated kind, a declared size above the kind's own
// ceiling and above the global ceiling all refuse at open with their stable
// codes, and content whose sniffed family is outside the kind's allowed
// families refuses at commit while an allowed family commits.
func TestTransferKindWalls(t *testing.T) {
	fx := newTestService(t)
	ctx := fx.serviceCtx()
	fx.registerKind(t, objectmodel.KindSlug("test.capped"), 1024, nil)
	fx.registerKind(t, objectmodel.KindSlug("test.deprecated"), 0, nil)
	fx.deprecateKind(t, objectmodel.KindSlug("test.deprecated"))
	fx.registerKind(t, objectmodel.KindSlug("test.imageonly"), 0, []objectmodel.MediaFamily{objectmodel.MediaImage})

	open := func(kind objectmodel.KindSlug, size int64) error {
		_, err := fx.service.Transfers().OpenUpload(ctx, OpenUploadRequest{
			Tenant: identity.PlatformTenantID, Kind: kind, Owner: fx.student, DeclaredSize: size,
		})
		return err
	}
	faultCode(t, open(objectmodel.KindSlug("test.missing"), 16), codeKindUnknown)
	faultCode(t, open(objectmodel.KindSlug("test.deprecated"), 16), codeKindDeprecated)
	faultCode(t, open(objectmodel.KindSlug("test.capped"), 2048), codeSizeExceeded)
	faultCode(t, open(testKindSlug, (1<<20)+1), codeSizeExceeded)

	// Text bytes under an image-only kind refuse at commit: the sniffer
	// classifies the first 512 bytes, and the family gate holds.
	text := []byte("a text payload the image-only kind must refuse")
	session := fx.openSession(t, text, func(req *OpenUploadRequest) { req.Kind = objectmodel.KindSlug("test.imageonly") })
	_, err := fx.service.Transfers().CommitUpload(ctx, session.ID, CommitOptions{})
	faultCode(t, err, codeMediaForbidden)

	// The positive control: image bytes under the image-only kind commit.
	png := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, testContent(64)...)
	pngSession := fx.openSession(t, png, func(req *OpenUploadRequest) { req.Kind = objectmodel.KindSlug("test.imageonly") })
	pngRef, err := fx.service.Transfers().CommitUpload(ctx, pngSession.ID, CommitOptions{})
	if err != nil {
		t.Fatalf("image bytes under the image-only kind must commit: %v", err)
	}
	if got := fx.readVersion(t, pngRef); !bytes.Equal(got, png) {
		t.Fatal("the image object must serve its bytes")
	}
}

// TestTransferIsolationWalls proves the service's own walls: a context
// without a security context is the no-context fault on the open, stat and
// read surfaces; a tenant the context does not hold is the wrong-tenant
// fault; another principal in the same tenant cannot stat or read the
// owner's object — the store's owner policy answers the same nothing a
// missing object would, and even the owning subject's own byte egress is
// refused at the version wall, because byte reads are the service surface's
// to serve; and a decider that denies answers the deny fault on every
// decision-bearing surface.
func TestTransferIsolationWalls(t *testing.T) {
	fx := newTestService(t)
	ctx := fx.serviceCtx()
	plaintext := testContent(128)
	_, ref := fx.uploadObject(t, plaintext, nil)
	foreign := identity.TenantID{0x11}
	stranger := identity.NewPrincipalID()
	strangerCtx := identity.WithContext(context.Background(), studentContext(t, stranger))
	ownerCtx := identity.WithContext(context.Background(), studentContext(t, fx.student))
	plain := context.Background()

	// No security context: the no-context fault before any state is touched.
	_, err := fx.service.Transfers().OpenUpload(plain, OpenUploadRequest{Tenant: identity.PlatformTenantID, Kind: testKindSlug, DeclaredSize: 16})
	faultCode(t, err, codeNoContext)
	_, err = fx.service.Stat(plain, ref)
	faultCode(t, err, codeNoContext)
	_, _, err = fx.service.Read(plain, ref, objectmodel.RangeSpec{}, VerifyFull)
	faultCode(t, err, codeNoContext)

	// A tenant the context does not hold: the wrong-tenant fault.
	_, err = fx.service.Transfers().OpenUpload(ctx, OpenUploadRequest{Tenant: foreign, Kind: testKindSlug, DeclaredSize: 16})
	faultCode(t, err, codeWrongTenant)
	foreignRef := ObjectRef{Tenant: foreign, Object: ref.Object, Version: 1}
	_, err = fx.service.Stat(ctx, foreignRef)
	faultCode(t, err, codeWrongTenant)
	_, _, err = fx.service.Read(ctx, foreignRef, objectmodel.RangeSpec{}, VerifyFull)
	faultCode(t, err, codeWrongTenant)

	// Another principal in the same tenant cannot stat or read the owner's
	// object: the owner policy's answer is the not-found sentinel,
	// indistinguishable from a missing object.
	if _, err := fx.service.Stat(strangerCtx, ref); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		t.Fatalf("another principal's stat must be not-found, got %v", err)
	}
	if _, _, err := fx.service.Read(strangerCtx, ref, objectmodel.RangeSpec{}, VerifyFull); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		t.Fatalf("another principal's read must be not-found, got %v", err)
	}
	// The owning subject sees its own object record through the owner
	// policy, and the byte egress still belongs to the service surface: the
	// version table answers a subject nothing.
	ownerStat := ObjectRef{Tenant: ref.Tenant, Object: ref.Object}
	if _, err := fx.service.Stat(ownerCtx, ownerStat); !errors.Is(err, objectmodel.ErrVersionNotFound) {
		t.Fatalf("a subject's own stat must stop at the version wall, got %v", err)
	}

	// A decider that denies answers the deny fault on every decision-bearing
	// surface: open, stat and read.
	fx.decider.denyAllAnswered()
	_, err = fx.service.Transfers().OpenUpload(ctx, OpenUploadRequest{Tenant: identity.PlatformTenantID, Kind: testKindSlug, DeclaredSize: 16})
	faultCode(t, err, codeDenied)
	_, err = fx.service.Stat(ctx, ref)
	faultCode(t, err, codeDenied)
	_, _, err = fx.service.Read(ctx, ref, objectmodel.RangeSpec{}, VerifyFull)
	faultCode(t, err, codeDenied)
}

// TestTransferAbortUpload proves the abort path: a staging session aborts
// cleanly, its staged bytes are reaped by the abort's own destructive call,
// the session row flips to abandoned, a commit after the abort refuses with
// the session-state fault, and a re-abort refuses identically.
func TestTransferAbortUpload(t *testing.T) {
	fx := newTestService(t)
	ctx := fx.serviceCtx()
	plaintext := testContent(3000)
	session := fx.openSession(t, plaintext, nil)
	stagingKey := stagingKeyOf(identity.PlatformTenantID, session.ID)
	if _, _, err := fx.provider.Get(ctx, stagingKey, objectmodel.RangeSpec{}); err != nil {
		t.Fatalf("the staged bytes must be present before the abort: %v", err)
	}

	if err := fx.service.Transfers().AbortUpload(ctx, session.ID); err != nil {
		t.Fatalf("abort the staging session: %v", err)
	}
	transfer, err := fx.store.Transfer(fx.serviceCtx(), identity.PlatformTenantID, session.ID)
	if err != nil {
		t.Fatalf("load the aborted session: %v", err)
	}
	if transfer.State != objectmodel.TransferAbandoned {
		t.Fatalf("the aborted session must be abandoned, got %q", transfer.State)
	}
	if _, _, err := fx.provider.Get(ctx, stagingKey, objectmodel.RangeSpec{}); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("the abort must reap the staged bytes, got %v", err)
	}
	_, err = fx.service.Transfers().CommitUpload(ctx, session.ID, CommitOptions{})
	faultCode(t, err, codeSessionState)
	err = fx.service.Transfers().AbortUpload(ctx, session.ID)
	faultCode(t, err, codeSessionState)
}

// TestTransferPresignIssueAndRedeem proves the presign capability's service
// surface: issuance behind the object-read decision returns a token and its
// expiry, the redemption of the right claim verifies the token and reaches
// the provider wall — the memory provider implements no presigning, so the
// redemption is the provider-configuration refusal — and a denied decision
// refuses issuance.
func TestTransferPresignIssueAndRedeem(t *testing.T) {
	fx := newTestService(t)
	ctx := fx.serviceCtx()
	plaintext := testContent(700)
	_, ref := fx.uploadObject(t, plaintext, nil)

	claim := PresignClaim{Operation: PresignRead, TTL: 30 * time.Second}
	token, expires, err := fx.service.Transfers().IssuePresign(ctx, claim, ref.Object, identity.PlatformTenantID)
	if err != nil {
		t.Fatalf("issue the presign capability: %v", err)
	}
	if token == "" {
		t.Fatal("the issued capability must carry material")
	}
	if !expires.Equal(fx.clock.Now().Add(30 * time.Second)) {
		t.Fatalf("the capability's expiry = %v, want thirty seconds from now", expires)
	}
	// The redemption verifies the token, runs the read decision again, and
	// stops at the provider wall: the memory driver is not a presigner.
	_, err = fx.service.Transfers().RedeemPresign(ctx, token, PresignClaim{
		Object: ref.Object, Version: 1, Operation: PresignRead,
	})
	faultCode(t, err, codeProviderConfig)
	// A denied read decision refuses issuance before any token is minted.
	fx.decider.denyAllAnswered()
	_, _, err = fx.service.Transfers().IssuePresign(ctx, claim, ref.Object, identity.PlatformTenantID)
	faultCode(t, err, codeDenied)
}

// TestTransferListByKindPagination proves the keyset pagination: three
// objects of one kind list oldest-identifier first, a limit of two returns
// the first page, the last page follows the exclusive cursor, the pages
// together cover exactly the three objects, and every summary carries the
// kind, the owner and the state.
func TestTransferListByKindPagination(t *testing.T) {
	fx := newTestService(t)
	ctx := fx.serviceCtx()
	var refs []ObjectRef
	for i := 0; i < 3; i++ {
		_, ref := fx.uploadObject(t, testContent(64+i), nil)
		refs = append(refs, ref)
	}
	seen := make(map[ObjectRef]bool)
	page, err := fx.service.ListByKind(ctx, KindQuery{Tenant: identity.PlatformTenantID, Kind: testKindSlug, Limit: 2})
	if err != nil {
		t.Fatalf("list the first page: %v", err)
	}
	if len(page) != 2 {
		t.Fatalf("the first page carries %d summaries, want 2", len(page))
	}
	for _, summary := range page {
		if summary.Kind != testKindSlug || summary.Owner != fx.student || summary.State != objectmodel.ObjectActive {
			t.Fatalf("the summary's facts drifted: %+v", summary)
		}
		if summary.Ref.Version != 1 {
			t.Fatalf("the summary's current version = %d, want 1", summary.Ref.Version)
		}
		if seen[summary.Ref] {
			t.Fatalf("the pages overlap at %+v", summary.Ref)
		}
		seen[summary.Ref] = true
	}
	rest, err := fx.service.ListByKind(ctx, KindQuery{
		Tenant: identity.PlatformTenantID, Kind: testKindSlug, Cursor: page[1].Ref.Object, Limit: 2,
	})
	if err != nil {
		t.Fatalf("list the second page: %v", err)
	}
	if len(rest) != 1 {
		t.Fatalf("the second page carries %d summaries, want 1", len(rest))
	}
	seen[rest[0].Ref] = true
	if len(seen) != 3 {
		t.Fatalf("the pages must cover exactly the three objects, got %d", len(seen))
	}
	for _, ref := range refs {
		if !seen[ref] {
			t.Fatalf("the object %+v never appeared in the pages", ref)
		}
	}
}

// TestTransferSetStateFences proves the lifecycle state projection the read
// path honors: the fenced transition active-to-dormant succeeds, a stale
// fence surfaces the store's own sentinel, dormant-to-archived makes the
// byte read the archived refusal, and a quarantined object's byte read is
// the object-unknown refusal.
func TestTransferSetStateFences(t *testing.T) {
	fx := newTestService(t)
	ctx := fx.serviceCtx()
	plaintext := testContent(400)
	_, ref := fx.uploadObject(t, plaintext, nil)

	setState := func(from, to objectmodel.ObjectState) error {
		return fx.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
			return fx.service.SetState(ctx, r, identity.PlatformTenantID, ref.Object, from, to, fx.clock.Now())
		})
	}
	// The stale fence surfaces the store sentinel: the object is no longer
	// active-to-dormant's expected source.
	if err := setState(objectmodel.ObjectDormant, objectmodel.ObjectArchived); !errors.Is(err, objectmodel.ErrStateStale) {
		t.Fatalf("a stale state fence must surface the store sentinel, got %v", err)
	}
	// active -> dormant -> archived: the archived object refuses its bytes
	// with the polite archived fault.
	if err := setState(objectmodel.ObjectActive, objectmodel.ObjectDormant); err != nil {
		t.Fatalf("the active-to-dormant transition must succeed: %v", err)
	}
	if err := setState(objectmodel.ObjectDormant, objectmodel.ObjectArchived); err != nil {
		t.Fatalf("the dormant-to-archived transition must succeed: %v", err)
	}
	_, _, err := fx.service.Read(ctx, ref, objectmodel.RangeSpec{}, VerifyFull)
	faultCode(t, err, codeArchived)
	// Stat still reports the archived object's facts: metadata serves, bytes
	// refuse.
	stat, err := fx.service.Stat(ctx, ref)
	if err != nil {
		t.Fatalf("stat must still serve the archived object's facts: %v", err)
	}
	if stat.State != objectmodel.ObjectArchived {
		t.Fatalf("the object's projected state = %q, want archived", stat.State)
	}

	// A quarantined object refuses its bytes with the object-unknown fault.
	quarantine := testContent(500)
	_, quarantined := fx.uploadObject(t, quarantine, nil)
	if err := fx.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return fx.service.SetState(ctx, r, identity.PlatformTenantID, quarantined.Object, objectmodel.ObjectActive, objectmodel.ObjectQuarantined, fx.clock.Now())
	}); err != nil {
		t.Fatalf("quarantine the second object: %v", err)
	}
	_, _, err = fx.service.Read(ctx, quarantined, objectmodel.RangeSpec{}, VerifyFull)
	faultCode(t, err, codeObjectUnknown)
}

// TestPostgresTransferProtocol is the integration variant of the protocol's
// key paths over the PostgreSQL metadata store: the round trip with a
// plaintext range, the multipart assembly, the idempotent commit, the
// student-document reveal, the abort path and the presign redemption, with
// the version chain's row count the database's own answer.
func TestPostgresTransferProtocol(t *testing.T) {
	fx := newPostgresTestService(t)
	ctx := fx.serviceCtx()

	// The small round trip with a range.
	plaintext := testContent(4096)
	_, ref := fx.uploadObject(t, plaintext, nil)
	if got := fx.readVersion(t, ref); !bytes.Equal(got, plaintext) {
		t.Fatal("the postgres round trip must serve the exact plaintext")
	}
	ranged := testContent(200000)
	_, rangeRef := fx.uploadObject(t, ranged, nil)
	stream, _, err := fx.service.Read(ctx, rangeRef, objectmodel.RangeSpec{Start: 100000, Length: 100000}, VerifyFull)
	if err != nil {
		t.Fatalf("open the postgres ranged read: %v", err)
	}
	if got := readAll(t, stream); !bytes.Equal(got, ranged[100000:200000]) {
		t.Fatal("the postgres ranged read must return the exact slice")
	}

	// The multipart assembly.
	multipart := testContent(600000)
	_, multipartRef := fx.uploadObject(t, multipart, nil)
	if got := fx.readVersion(t, multipartRef); !bytes.Equal(got, multipart) {
		t.Fatal("the postgres multipart object must serve its plaintext")
	}

	// The idempotent commit: the same reference, exactly one version row.
	session, first := fx.uploadObject(t, testContent(300), nil)
	second, err := fx.service.Transfers().CommitUpload(ctx, session.ID, CommitOptions{})
	if err != nil {
		t.Fatalf("the re-presented commit must be idempotent: %v", err)
	}
	if second != first {
		t.Fatalf("the re-presented commit returned %+v, want %+v", second, first)
	}
	var versions int
	if err := fx.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return r.QueryRow(ctx, "SELECT count(*) FROM object_versions WHERE object_id = $1", first.Object[:]).Scan(&versions)
	}); err != nil {
		t.Fatalf("count the version rows: %v", err)
	}
	if versions != 1 {
		t.Fatalf("the committed object carries %d version rows, want exactly 1", versions)
	}

	// The governed student-document reveal.
	fx.service.SetAccess(provenance.NewAccess(provenance.PackagePath(objectstoreSelfPackage)))
	text := "the postgres student-authored document body"
	documentSession, err := fx.service.Transfers().OpenUpload(ctx, OpenUploadRequest{
		Tenant: identity.PlatformTenantID, Kind: testKindSlug, Owner: fx.student, DeclaredSize: int64(len(text)),
	})
	if err != nil {
		t.Fatalf("open the document session: %v", err)
	}
	if err := fx.service.Transfers().UploadDocument(ctx, documentSession.ID, provenance.NewStudentDocument(text)); err != nil {
		t.Fatalf("upload the document: %v", err)
	}
	documentRef, err := fx.service.Transfers().CommitUpload(ctx, documentSession.ID, CommitOptions{})
	if err != nil {
		t.Fatalf("commit the document: %v", err)
	}
	if got := fx.readVersion(t, documentRef); string(got) != text {
		t.Fatalf("the postgres document must read back exactly, got %q", got)
	}

	// The abort path and the presign redemption wall.
	abortSession := fx.openSession(t, testContent(256), nil)
	if err := fx.service.Transfers().AbortUpload(ctx, abortSession.ID); err != nil {
		t.Fatalf("abort over postgres: %v", err)
	}
	_, err = fx.service.Transfers().CommitUpload(ctx, abortSession.ID, CommitOptions{})
	faultCode(t, err, codeSessionState)
	token, _, err := fx.service.Transfers().IssuePresign(ctx, PresignClaim{Operation: PresignRead, TTL: 30 * time.Second}, ref.Object, identity.PlatformTenantID)
	if err != nil {
		t.Fatalf("issue the presign capability over postgres: %v", err)
	}
	_, err = fx.service.Transfers().RedeemPresign(ctx, token, PresignClaim{Object: ref.Object, Version: 1, Operation: PresignRead})
	faultCode(t, err, codeProviderConfig)
}
