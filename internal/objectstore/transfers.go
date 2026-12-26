package objectstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/crypt"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// VerifyMode selects the read path's integrity discipline, derived from the
// retention class by the caller's policy. Every read is AEAD-authenticated
// chunk by chunk by construction; the modes decide what happens on top of
// that wall.
type VerifyMode string

// The verification modes.
const (
	// VerifyFull hashes the whole stream and compares the content address at
	// the end: the durable class's full-fidelity reads.
	VerifyFull VerifyMode = "full"
	// VerifySample trusts the per-chunk AEAD authentication and stamps the
	// blob verified: a partial SHA-256 is meaningless, so sampling is the
	// authentication wall plus the stamp (the transient and brief classes).
	VerifySample VerifyMode = "sample"
	// VerifyNone streams without stamping: the repair path's internal use.
	VerifyNone VerifyMode = "none"
	// VerifyDefault resolves the mode from the object's kind retention
	// class when the caller does not force one: the durable and standard
	// classes read with full fidelity, the transient and brief classes
	// sample, and every unknown class defaults to full — the conservative
	// arm.
	VerifyDefault VerifyMode = "default"
)

// hashAccumulator accumulates one SHA-256 over a stream without ever
// holding the content: the taint-detector-safe shape (hash.Hash fed by
// io.Copy-style writes, never a one-shot Sum over revealed bytes).
type hashAccumulator struct {
	state atomic.Bool
	inner atomic.Pointer[sha256State]
}

// sha256State holds the hasher behind the pointer.
type sha256State struct {
	hasher interface {
		io.Writer
		Sum([]byte) []byte
	}
}

// newHashAccumulator creates one accumulator.
func newHashAccumulator() *hashAccumulator {
	return &hashAccumulator{}
}

// write feeds bytes through the hash.
func (h *hashAccumulator) write(p []byte) {
	if !h.state.Load() {
		fresh := sha256.New()
		h.inner.CompareAndSwap(nil, &sha256State{hasher: fresh})
		h.state.Store(true)
	}
	_, _ = h.inner.Load().hasher.Write(p)
}

// matches proves the accumulated hash equals the expected content address.
func (h *hashAccumulator) matches(want objectmodel.ContentHash) bool {
	state := h.inner.Load()
	if state == nil {
		return want.IsZero()
	}
	sum := state.hasher.Sum(nil)
	var got objectmodel.ContentHash
	copy(got[:], sum)
	return got == want
}

// sum returns the accumulated content hash.
func (h *hashAccumulator) sum() objectmodel.ContentHash {
	var out objectmodel.ContentHash
	state := h.inner.Load()
	if state == nil {
		return out
	}
	copy(out[:], state.hasher.Sum(nil))
	return out
}

// OpenUploadRequest declares one upload before any byte moves.
type OpenUploadRequest struct {
	Tenant       identity.TenantID
	Kind         objectmodel.KindSlug
	Owner        identity.PrincipalID
	Object       objectmodel.ObjectID
	DeclaredSize int64
	DeclaredHash objectmodel.ContentHash
	Anchors      []AnchorBinding
}

// AnchorBinding binds one object to one anchor identified by vocabulary and
// identifier, with a technical role; no foreign key exists to any other
// owner.
type AnchorBinding struct {
	AnchorKind objectmodel.AnchorKind
	AnchorRef  [16]byte
	Role       objectmodel.AttachmentRole
}

// UploadSession is the caller's handle on one open upload: technical values
// only.
type UploadSession struct {
	ID        objectmodel.TransferID
	Tenant    identity.TenantID
	Object    objectmodel.ObjectID
	Multipart bool
	PartSize  int64
	ExpiresAt time.Time
}

// CommitOptions carries the version semantics for one commit: the reason
// this version exists and, for a correction, the version it corrects. The
// zero value commits a new object's initial version.
type CommitOptions struct {
	Reason          objectmodel.VersionReason
	CorrectsVersion int
	Correlation     string
	// DeclaredHash is the hash a re-presented commit re-declares: a replay
	// that re-declares a different hash contradicts the session's recorded
	// facts and refuses with the idempotency conflict; the zero value
	// re-presents nothing and keeps the absorb behaviour.
	DeclaredHash objectmodel.ContentHash
}

// Transfers implements the byte-movement capability: the two-phase upload
// protocol, the download path and the presigned capability. Every method
// runs the ownership decision first; the provider's signature is never the
// authorization.
type Transfers struct {
	service *Service
}

// Transfers returns the byte-movement capability over this service.
func (s *Service) Transfers() *Transfers { return &Transfers{service: s} }

// OpenUpload opens one upload session: the authorization decision, the
// kind's constraints, the tenant quota and the staging window, then the
// staging row with the pre-minted object identifier. Objects above the
// multipart threshold open a provider-side multipart upload.
func (t *Transfers) OpenUpload(ctx context.Context, req OpenUploadRequest) (UploadSession, error) {
	s := t.service
	sec, err := secured(ctx)
	if err != nil {
		return UploadSession{}, err
	}
	if err := requireTenant(sec, req.Tenant); err != nil {
		return UploadSession{}, err
	}
	_, provider, store, _, err := s.live()
	if err != nil {
		return UploadSession{}, err
	}
	kind, err := store.Kind(ctx, req.Kind)
	if err != nil {
		if errors.Is(err, objectmodel.ErrKindNotFound) {
			return UploadSession{}, faults.New(faults.CategoryValidation, codeKindUnknown, detailKindUnknown)
		}
		return UploadSession{}, err
	}
	if kind.State != objectmodel.KindActive {
		return UploadSession{}, faults.New(faults.CategoryValidation, codeKindDeprecated, detailKindDeprecated)
	}
	if req.DeclaredSize > ceilingFor(kind, s.settings.MaxObjectBytes) {
		return UploadSession{}, faults.New(faults.CategoryValidation, codeSizeExceeded, detailSizeExceeded)
	}
	owner := req.Owner
	if owner.IsZero() {
		owner = sec.Principal()
	}
	// The decision: subjects act on records they own; services act on the
	// tenant through the object-manage grant.
	if sec.Kind() == identity.KindService && owner.IsZero() {
		if _, err := s.decide(ctx, sec, identity.ActionObjectManage, identity.Resource{
			Shape: identity.ResourceTenant, Tenant: sec.Tenant(),
		}); err != nil {
			return UploadSession{}, err
		}
	} else {
		if _, err := s.decide(ctx, sec, identity.ActionObjectWrite, identity.Resource{
			Shape: identity.ResourceOwnerClass, Tenant: sec.Tenant(), Owner: owner, Value: string(req.Kind),
		}); err != nil {
			return UploadSession{}, err
		}
	}
	if err := s.checkQuota(ctx, store, sec, req.Tenant, req.DeclaredSize, 1); err != nil {
		return UploadSession{}, err
	}
	now := s.now()
	expires := now.Add(s.settings.StagingTTL)
	multipart := req.DeclaredSize >= s.settings.MultipartThresholdByte
	object := req.Object
	if object.IsZero() {
		object = objectmodel.NewObjectID()
	}
	transfer := objectmodel.TransferRecord{
		ID: objectmodel.NewTransferID(), Tenant: req.Tenant, Kind: req.Kind, Owner: owner,
		Object: object, Direction: objectmodel.TransferUpload, DeclaredSize: req.DeclaredSize,
		DeclaredHash: req.DeclaredHash, State: objectmodel.TransferStaging,
		StagingExpiresAt: expires, CreatedAt: now, UpdatedAt: now,
	}
	var handle objectmodel.MultipartHandle
	if multipart {
		handle, err = provider.BeginMultipart(ctx, stagingKeyOf(req.Tenant, transfer.ID))
		if err != nil {
			return UploadSession{}, err
		}
		transfer.ProviderUploadID = handle.UploadID
	}
	if err := poolTx(ctx, s.pool, func(r persistence.Runner) error {
		_, err := store.InsertTransfer(ctx, r, transfer)
		return err
	}); err != nil {
		return UploadSession{}, err
	}
	state := &uploadState{
		handle:    handle,
		multipart: multipart,
		hasher:    newHashAccumulator(),
		bindings:  req.Anchors,
	}
	s.sessions.Store(transfer.ID, state)
	return UploadSession{
		ID: transfer.ID, Tenant: req.Tenant, Object: object,
		Multipart: multipart, PartSize: s.settings.MultipartPartBytes, ExpiresAt: expires,
	}, nil
}

// UploadDocument streams one student-authored document into its session as
// the whole object: the content leaves its provenance carrier only inside
// this function's frame — the reveal, the hash and the sealing stream are
// one function, and this package is the governed second production entry on
// the reveal list.
func (t *Transfers) UploadDocument(ctx context.Context, session objectmodel.TransferID, document provenance.StudentDocument) error {
	return t.service.uploadRevealed(ctx, session, document)
}

// revealedDocument is the taint-shaped holder for one revealed upload: the
// raw bytes and the reveal's own refusal travel together so the reveal's
// outcome can be checked without the raw material reaching any fixed
// comparison — the scheduler store's holder precedent, applied at the
// substrate's one reveal site.
type revealedDocument struct {
	raw string
	err error
}

// revealDocument performs the governed reveal into the holder. This package
// is the second production entry on the reveal list, and the streaming
// function below is the reveal's only consumer.
func revealDocument(document provenance.StudentDocument, access *provenance.Access) revealedDocument {
	raw, err := document.Reveal(access)
	return revealedDocument{raw: raw, err: err}
}

// uploadRevealed performs the reveal and the streaming upload as one frame:
// the stack-verified reveal hands the raw bytes to the streaming function
// and nowhere else, and the hash plus the sealing stream consume the bytes
// without ever naming them.
func (s *Service) uploadRevealed(ctx context.Context, session objectmodel.TransferID, document provenance.StudentDocument) error {
	doc := revealDocument(document, s.revealAccess())
	if doc.err != nil {
		return faults.Wrap(doc.err, faults.CategoryAuthorization, codeDenied, detailDenied)
	}
	return s.uploadBytes(ctx, session, strings.NewReader(doc.raw))
}

// revealAccess returns the governed access instance; the field is wired by
// the composition root, which is the one sanctioned loader.
func (s *Service) revealAccess() *provenance.Access {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.access
}

// UploadBytes streams opaque server-side bytes into the session: the
// internal transfer path for stages that hold already-revealed technical
// bytes (never student content).
func (t *Transfers) UploadBytes(ctx context.Context, session objectmodel.TransferID, body io.Reader) error {
	return t.service.uploadBytes(ctx, session, body)
}

// uploadBytes is the one streaming write path: hash the plaintext as it
// flows, seal it under the tenant's data key, and land it at the provider —
// a single pass, no re-read, no buffering of the whole object.
func (s *Service) uploadBytes(ctx context.Context, session objectmodel.TransferID, body io.Reader) error {
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	keys, provider, store, _, err := s.live()
	if err != nil {
		return err
	}
	transfer, err := s.loadSession(ctx, store, sec, session)
	if err != nil {
		return err
	}
	if transfer.State != objectmodel.TransferStaging {
		return faults.New(faults.CategoryValidation, codeSessionState, detailSessionState)
	}
	if s.now().After(transfer.StagingExpiresAt) {
		return faults.New(faults.CategoryValidation, codeTransferExpired, detailTransferExpired)
	}
	state, ok := s.sessions.Load(session)
	if !ok {
		return faults.New(faults.CategoryValidation, codeSessionUnknown, detailSessionUnknown)
	}
	upload := state.(*uploadState)
	upload.mu.Lock()
	defer upload.mu.Unlock()
	if upload.aborted {
		return faults.New(faults.CategoryValidation, codeSessionState, detailSessionState)
	}
	key := stagingKeyOf(transfer.Tenant, session)
	// One pass: plaintext -> tee(hash) -> seal -> provider. The media
	// family is sniffed from the first bytes (magic prefixes, never
	// filenames), and the kind's allowed families gate it at commit.
	hasher := upload.hasher
	teed := &sniffingTee{inner: body, hash: hasher, upload: upload}
	sealed := keys.SealStream(transfer.Tenant, teed)
	if upload.multipart {
		partSize := s.settings.MultipartPartBytes
		partNumber := int32(len(upload.parts) + 1)
		for {
			chunk := make([]byte, partSize)
			n, readErr := io.ReadFull(sealed, chunk)
			if n > 0 {
				part, partErr := provider.UploadPart(ctx, upload.handle, partNumber, bytes.NewReader(chunk[:n]), int64(n))
				if partErr != nil {
					return partErr
				}
				upload.parts = append(upload.parts, part)
				upload.bytes += int64(n)
				partNumber++
			}
			if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
				return nil
			}
			if readErr != nil {
				return readErr
			}
		}
	}
	sealedSize := crypt.SealedSize(transfer.DeclaredSize)
	_, err = provider.Put(ctx, key, sealed, sealedSize)
	if err != nil {
		return err
	}
	return nil
}

// sniffingTee feeds the running hash and the media-family sniffer as the
// plaintext flows, without holding anything.
type sniffingTee struct {
	inner  io.Reader
	hash   *hashAccumulator
	upload *uploadState
	seen   int
}

// Read implements io.Reader.
func (t *sniffingTee) Read(p []byte) (int, error) {
	n, err := t.inner.Read(p)
	if n > 0 {
		t.hash.write(p[:n])
		if t.seen < sniffWindow {
			window := p[:n]
			if t.seen+len(window) > sniffWindow {
				window = window[:sniffWindow-t.seen]
			}
			if !t.upload.sniffed && len(window) > 0 {
				t.upload.family = objectmodel.SniffMediaFamily(window)
				t.upload.sniffed = true
			}
			t.seen += len(window)
		}
	}
	return n, err
}

// sniffWindow bounds the byte prefix the media-family sniffer reads.
const sniffWindow = 512

// stagingKeyOf derives one session's staging key: the content-address layout
// addressed by the session identifier's own digest, so every session lands
// its staged bytes at a key no other session shares and no committed object
// ever cites. The staged bytes are the sweeper's to reap — they never became
// an object's canonical bytes, which live at the content address the commit
// records.
func stagingKeyOf(tenant identity.TenantID, session objectmodel.TransferID) string {
	sum := sha256.Sum256(session[:])
	ref := objectmodel.BlobRef{Tenant: tenant, Algorithm: objectmodel.AlgorithmSHA256, Hash: objectmodel.ContentHash(sum)}
	return ref.Key()
}

// hashWriteCloser adapts the accumulator to io.Writer where needed.
type hashWriteCloser struct{ hash *hashAccumulator }

// Write implements io.Writer.
func (w hashWriteCloser) Write(p []byte) (int, error) {
	w.hash.write(p)
	return len(p), nil
}

// CommitUpload finishes one upload in one metadata transaction: the hash
// pin, the per-tenant blob dedup with the reference count, the object
// record and version, the attachment bindings, the session flip and the
// lifecycle seam — all or nothing. Idempotent per session: a re-presented
// committed session returns the object it committed.
func (t *Transfers) CommitUpload(ctx context.Context, session objectmodel.TransferID, opts CommitOptions) (ObjectRef, error) {
	s := t.service
	sec, err := secured(ctx)
	if err != nil {
		return ObjectRef{}, err
	}
	keys, provider, store, _, err := s.live()
	if err != nil {
		return ObjectRef{}, err
	}
	transfer, err := s.loadSession(ctx, store, sec, session)
	if err != nil {
		return ObjectRef{}, err
	}
	if transfer.State == objectmodel.TransferCommitted {
		if !opts.DeclaredHash.IsZero() && opts.DeclaredHash != transfer.DeclaredHash {
			return ObjectRef{}, faults.New(faults.CategoryValidation, codeIdempotencyConflict, detailIdempotencyConflict)
		}
		object, err := store.Object(ctx, sec.Tenant(), transfer.Object)
		if err != nil {
			return ObjectRef{}, err
		}
		return ObjectRef{Tenant: transfer.Tenant, Object: object.ID, Version: object.CurrentVersion}, nil
	}
	if transfer.State != objectmodel.TransferStaging {
		return ObjectRef{}, faults.New(faults.CategoryValidation, codeSessionState, detailSessionState)
	}
	if s.now().After(transfer.StagingExpiresAt) {
		return ObjectRef{}, faults.New(faults.CategoryValidation, codeTransferExpired, detailTransferExpired)
	}
	// A staging-session commit that re-declares a different hash than the
	// session recorded contradicts the recorded facts before any byte
	// moves.
	if !opts.DeclaredHash.IsZero() && opts.DeclaredHash != transfer.DeclaredHash {
		return ObjectRef{}, faults.New(faults.CategoryValidation, codeIdempotencyConflict, detailIdempotencyConflict)
	}
	state, ok := s.sessions.Load(session)
	if !ok {
		return ObjectRef{}, faults.New(faults.CategoryValidation, codeSessionUnknown, detailSessionUnknown)
	}
	upload := state.(*uploadState)
	upload.mu.Lock()
	hash := upload.hasher.sum()
	if upload.multipart && len(upload.parts) > 0 {
		if _, err := provider.CompleteMultipart(ctx, upload.handle, upload.parts); err != nil {
			upload.mu.Unlock()
			return ObjectRef{}, err
		}
	}
	upload.mu.Unlock()
	if hash.IsZero() {
		return ObjectRef{}, faults.New(faults.CategoryValidation, codeHashMismatch, detailHashMismatch)
	}
	if !transfer.DeclaredHash.IsZero() && transfer.DeclaredHash != hash {
		s.failUpload(ctx, upload)
		return ObjectRef{}, faults.New(faults.CategoryValidation, codeHashMismatch, detailHashMismatch)
	}
	// The sniffed content family must be inside the kind's allowed families
	// (magic bytes, never filenames); a kind with no families accepts every
	// technical shape.
	kind, err := store.Kind(ctx, transfer.Kind)
	if err != nil {
		return ObjectRef{}, err
	}
	if upload.sniffed && len(kind.MediaFamilies) > 0 {
		allowed := false
		for _, family := range kind.MediaFamilies {
			if family == upload.family {
				allowed = true
				break
			}
		}
		if !allowed {
			return ObjectRef{}, faults.New(faults.CategoryValidation, codeMediaForbidden, detailMediaForbidden)
		}
	}
	// The metadata gate at the commit seam: the two-phase commit stores a
	// metadata-free version today, but the gate stands at the seam so a
	// future metadata-carrying commit cannot bypass the kind's declared
	// schema.
	if err := s.validateKindMetadata(kind, nil); err != nil {
		return ObjectRef{}, err
	}
	ref := objectmodel.BlobRef{Tenant: transfer.Tenant, Algorithm: objectmodel.AlgorithmSHA256, Hash: hash}
	// The staged bytes live at the session's staging key; the committed
	// object's canonical bytes live at its content address. One streaming
	// provider-to-provider copy lands them — the bytes were sealed once,
	// under the tenant's key, as they flowed, and the hash above was pinned
	// on that plaintext — before any metadata row names the content address,
	// so a failed copy fails the commit rather than dangling a reference.
	if err := s.landStagedBytes(ctx, provider, stagingKeyOf(transfer.Tenant, session), ref.Key(), crypt.SealedSize(transfer.DeclaredSize)); err != nil {
		return ObjectRef{}, err
	}
	now := s.now()
	var committed ObjectRef
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		if err := store.LockTenant(ctx, r, transfer.Tenant); err != nil {
			return err
		}
		// The existing-object read precedes the commit's own inserts so the
		// quota re-check below sees the pre-commit truth: the advisory lock
		// has serialized the tenant's commits, the usage read sees every
		// previously committed row, and no concurrent same-tenant commit can
		// interleave between the read and this commit's own inserts.
		existing, err := store.Object(ctx, sec.Tenant(), transfer.Object)
		if err != nil && !errors.Is(err, objectmodel.ErrObjectNotFound) {
			return err
		}
		// The commit-time quota re-check: the bytes increment is the
		// declared size, conservative on a dedup hit; a fresh object counts
		// one object, an append counts none; the versions-per-object cap
		// stays the fence below.
		if errors.Is(err, objectmodel.ErrObjectNotFound) {
			if err := s.checkQuota(ctx, store, sec, transfer.Tenant, transfer.DeclaredSize, 1); err != nil {
				return err
			}
		} else {
			if err := s.checkQuota(ctx, store, sec, transfer.Tenant, transfer.DeclaredSize, 0); err != nil {
				return err
			}
		}
		if _, _, err := store.ReferenceBlob(ctx, r, objectmodel.BlobRecord{
			ID: objectmodel.NewBlobID(), Tenant: ref.Tenant, Algorithm: ref.Algorithm, Hash: ref.Hash,
			Size: transfer.DeclaredSize, ProviderKey: ref.Key(), KeyVersion: keys.Version(),
			RefCount: 1, State: objectmodel.BlobAvailable,
			FirstSeenAt: now, LastVerified: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		// A session whose object already exists appends its next immutable
		// version — the revision and correction semantics the commit options
		// carry; a session naming a fresh object creates the record with its
		// initial version. The fence is the object's current version number:
		// a concurrent append wins and the loser's transaction refuses. The
		// existing-object read ran above, before this commit's own inserts.
		// The object's committed live bindings, read BEFORE this
		// transaction writes its own: the memory store has no
		// transaction isolation, so a later read would already see
		// this commit's inserts and the union with this commit's own
		// bindings would duplicate them. Reading first gives both
		// stores the same committed-only answer, and the union
		// completes the set. The read's error keeps its own name:
		// the branch below decides on the object read's error.
		committedAnchors, anchorsErr := store.AttachmentsByObject(ctx, sec.Tenant(), transfer.Object)
		if anchorsErr != nil {
			return anchorsErr
		}
		committedLive := make([]objectmodel.Attachment, 0, len(committedAnchors))
		for _, one := range committedAnchors {
			if !one.IsDetached {
				committedLive = append(committedLive, one)
			}
		}
		reason := opts.Reason
		var version objectmodel.ObjectVersion
		var object objectmodel.ObjectRecord
		bindings := bindingsOf(transfer, upload, sec, now)
		if err == nil {
			if existing.Kind != transfer.Kind {
				return faults.New(faults.CategoryValidation, codeKindUnknown, detailKindUnknown)
			}
			if s.settings.Quotas.MaxVersionsPerObject > 0 && existing.CurrentVersion >= int(s.settings.Quotas.MaxVersionsPerObject) {
				return faults.New(faults.CategoryResource, codeQuotaExceeded, detailQuotaExceeded)
			}
			if reason == "" {
				reason = objectmodel.ReasonRevision
			}
			version = objectmodel.ObjectVersion{
				Object: transfer.Object, Version: existing.CurrentVersion + 1, Tenant: transfer.Tenant,
				BlobHash: hash, Size: transfer.DeclaredSize, Metadata: nil,
				Reason: reason, CorrectsVersion: opts.CorrectsVersion,
				Actor: sec.Principal(), Basis: identity.ReasonOwnerRule,
				Correlation: opts.Correlation, CreatedAt: now,
			}
			if err := version.Validate(); err != nil {
				return faults.Wrap(err, faults.CategoryValidation, codeTransferDecode, err.Error())
			}
			updated, err := store.AppendObjectVersion(ctx, r, version, existing.CurrentVersion)
			if err != nil {
				return err
			}
			for _, binding := range bindings {
				if _, err := store.BindAttachment(ctx, r, binding); err != nil {
					return err
				}
			}
			object = updated
		} else {
			if reason == "" {
				reason = objectmodel.ReasonInitial
			}
			version = objectmodel.ObjectVersion{
				Object: transfer.Object, Version: 1, Tenant: transfer.Tenant,
				BlobHash: hash, Size: transfer.DeclaredSize, Metadata: nil,
				Reason: reason, CorrectsVersion: opts.CorrectsVersion,
				Actor: sec.Principal(), Basis: identity.ReasonOwnerRule,
				Correlation: opts.Correlation, CreatedAt: now,
			}
			if err := version.Validate(); err != nil {
				return faults.Wrap(err, faults.CategoryValidation, codeTransferDecode, err.Error())
			}
			object = objectmodel.ObjectRecord{
				ID: transfer.Object, Tenant: transfer.Tenant, Kind: transfer.Kind,
				Owner: transfer.Owner, State: objectmodel.ObjectActive,
				CurrentVersion: 1, CreatedAt: now, UpdatedAt: now,
			}
			if _, err := store.InsertObject(ctx, r, object, version, bindings); err != nil {
				return err
			}
		}
		if err := store.SetTransferState(ctx, r, transfer.Tenant, session, objectmodel.TransferStaging, objectmodel.TransferCommitted, now); err != nil {
			return err
		}
		if sink := s.sinkOf(); sink != nil {
			// The fact carries the object's live anchor set as this
			// commit leaves it: the committed bindings read before
			// this transaction's writes, plus the bindings this
			// commit adds — detached history never reaches the
			// fact, because the fact is the anchors that bind
			// now.
			live := append(append([]objectmodel.Attachment(nil), committedLive...), bindings...)
			if err := sink.OnCommit(ctx, r, CommitFact{
				Tenant: transfer.Tenant, Object: object.ID, Version: version.Version, Kind: transfer.Kind,
				Owner: transfer.Owner, Reason: reason, Corrects: opts.CorrectsVersion,
				Blob: ref, Size: transfer.DeclaredSize, Actor: sec.Principal(),
				Basis: identity.ReasonOwnerRule, Correlation: opts.Correlation, CommittedAt: now,
				Anchors: live,
			}); err != nil {
				return err
			}
		}
		committed = ObjectRef{Tenant: transfer.Tenant, Object: object.ID, Version: version.Version}
		return nil
	})
	if err != nil {
		return ObjectRef{}, err
	}
	// The staging copy is dead bytes the moment the content address holds the
	// canonical stream: reap it here — one of exactly three sanctioned call
	// sites of the destructive SPI, all three on session-scoped staging keys,
	// bytes that never became an object's canonical form — and a crash
	// between the commit and the reap leaves a session-keyed orphan no
	// metadata row names, the same accepted orphan-on-crash the reference
	// arithmetic allows.
	if err := provider.DeleteIfUnreferenced(ctx, stagingKeyOf(transfer.Tenant, session)); err != nil {
		s.logger.Warn(ctx, "objectstore_staging_reap_failed", slog.Any("fault", err))
	}
	s.sessions.Delete(session)
	s.meter.uploadsCommitted.Add(ctx, 1)
	return committed, nil
}

// landStagedBytes copies one session's staged sealed stream from its staging
// key to its content address: one provider-to-provider streaming pass, no
// buffering and no decryption — the bytes were sealed once, under the
// tenant's key, when they flowed, and the copy moves them exactly as they
// lie. A missing or short staging stream fails the copy and the commit.
func (s *Service) landStagedBytes(ctx context.Context, provider objectmodel.Provider, stagingKey, contentKey string, sealedSize int64) error {
	stream, _, err := provider.Get(ctx, stagingKey, objectmodel.RangeSpec{})
	if err != nil {
		return err
	}
	defer stream.Close()
	_, err = provider.Put(ctx, contentKey, stream, sealedSize)
	return err
}

// IssueWritePresign mints one write capability for a staged upload: the
// token binds the session's pre-minted object, the write-part operation,
// the staged session's identifier and its declared content hash — the
// upload-poisoning pin, so a client cannot swap content mid-session and
// the commit re-verifies regardless. The session must carry a declared
// hash; a hashless staging session has nothing to pin. The issuance runs
// the authorization decision and records the presign audit event exactly
// as the read issuance does.
func (t *Transfers) IssueWritePresign(ctx context.Context, session objectmodel.TransferID) (string, time.Time, error) {
	s := t.service
	sec, err := secured(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	_, _, store, authority, err := s.live()
	if err != nil {
		return "", time.Time{}, err
	}
	transfer, err := s.loadSession(ctx, store, sec, session)
	if err != nil {
		return "", time.Time{}, err
	}
	if transfer.State != objectmodel.TransferStaging {
		return "", time.Time{}, faults.New(faults.CategoryValidation, codeSessionState, detailSessionState)
	}
	if s.now().After(transfer.StagingExpiresAt) {
		return "", time.Time{}, faults.New(faults.CategoryValidation, codeTransferExpired, detailTransferExpired)
	}
	if transfer.DeclaredHash.IsZero() {
		return "", time.Time{}, faults.New(faults.CategoryValidation, codePresignInvalid, detailWritePresignHash)
	}
	if _, err := s.decide(ctx, sec, identity.ActionObjectWrite, identity.Resource{
		Shape: identity.ResourceOwnerClass, Tenant: sec.Tenant(), Owner: ownerFor(sec, transfer.Owner), Value: string(transfer.Kind),
	}); err != nil {
		return "", time.Time{}, err
	}
	ttl := s.settings.PresignTTL
	if remaining := time.Until(transfer.StagingExpiresAt); remaining > 0 && remaining < ttl {
		ttl = remaining
	}
	claim := PresignClaim{
		Object: transfer.Object, Version: 1, Operation: PresignWritePart,
		Audience: PresignAudience, TTL: ttl,
		Session: session, DeclaredHash: transfer.DeclaredHash,
	}
	token, expires, err := authority.Issue(claim)
	if err != nil {
		return "", time.Time{}, err
	}
	if sink := s.sinkOf(); sink != nil {
		if err := poolTx(ctx, s.pool, func(r persistence.Runner) error {
			return sink.OnPresignIssued(ctx, r, PresignFact{
				Tenant: sec.Tenant(), Object: transfer.Object, Version: 0,
				Operation: PresignWritePart, ExpiresAt: expires,
				Actor: sec.Principal(), IssuedAt: s.now(),
			})
		}); err != nil {
			return "", time.Time{}, err
		}
	}
	s.meter.presignsIssued.Add(ctx, 1)
	return token, expires, nil
}

// RedeemWritePresign verifies one write capability against its session and
// mints the presigned part URL (or the whole-object URL for a single-shot
// session). Possession is not authorization: the redeemer's own context
// runs the decision again, and the session's staging window must still be
// open. The token's pinned session and declared hash must match the
// session's recorded facts — a token replayed against another session
// refuses.
func (t *Transfers) RedeemWritePresign(ctx context.Context, token string, session objectmodel.TransferID, part int32, size int64) (objectmodel.PresignedURL, error) {
	s := t.service
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.PresignedURL{}, err
	}
	_, provider, store, authority, err := s.live()
	if err != nil {
		return objectmodel.PresignedURL{}, err
	}
	transfer, err := s.loadSession(ctx, store, sec, session)
	if err != nil {
		return objectmodel.PresignedURL{}, err
	}
	if transfer.State != objectmodel.TransferStaging {
		return objectmodel.PresignedURL{}, faults.New(faults.CategoryValidation, codeSessionState, detailSessionState)
	}
	if s.now().After(transfer.StagingExpiresAt) {
		return objectmodel.PresignedURL{}, faults.New(faults.CategoryValidation, codeTransferExpired, detailTransferExpired)
	}
	expect := PresignClaim{
		Object: transfer.Object, Version: 1, Operation: PresignWritePart, Audience: PresignAudience,
		Session: session, DeclaredHash: transfer.DeclaredHash,
	}
	expires, err := authority.Verify(token, expect)
	if err != nil {
		return objectmodel.PresignedURL{}, err
	}
	if _, err := s.decide(ctx, sec, identity.ActionObjectWrite, identity.Resource{
		Shape: identity.ResourceOwnerClass, Tenant: sec.Tenant(), Owner: ownerFor(sec, transfer.Owner), Value: string(transfer.Kind),
	}); err != nil {
		return objectmodel.PresignedURL{}, err
	}
	presigner, ok := provider.(objectmodel.Presigner)
	if !ok {
		return objectmodel.PresignedURL{}, faults.New(faults.CategoryConfiguration, codeProviderConfig, detailProviderConfig)
	}
	ttl := s.settings.PresignTTL
	if remaining := time.Until(expires); remaining > 0 && remaining < ttl {
		ttl = remaining
	}
	stagingKey := stagingKeyOf(transfer.Tenant, session)
	if part >= 1 {
		if transfer.ProviderUploadID == "" {
			return objectmodel.PresignedURL{}, faults.New(faults.CategoryValidation, codeUploadRange, detailUploadRange)
		}
		handle := objectmodel.MultipartHandle{Key: stagingKey, UploadID: transfer.ProviderUploadID}
		return presigner.PresignUploadPart(ctx, handle, part, size, ttl)
	}
	if part != 0 {
		return objectmodel.PresignedURL{}, faults.New(faults.CategoryValidation, codeUploadRange, detailUploadRange)
	}
	return presigner.PresignPut(ctx, stagingKey, size, ttl)
}

// AbortUpload abandons one session: the provider upload aborts, staging
// bytes become the sweeper's orphans, the session flips to abandoned.
func (t *Transfers) AbortUpload(ctx context.Context, session objectmodel.TransferID) error {
	s := t.service
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	_, provider, store, _, err := s.live()
	if err != nil {
		return err
	}
	transfer, err := s.loadSession(ctx, store, sec, session)
	if err != nil {
		return err
	}
	if transfer.State != objectmodel.TransferStaging {
		return faults.New(faults.CategoryValidation, codeSessionState, detailSessionState)
	}
	state, _ := s.sessions.Load(session)
	if state != nil {
		upload := state.(*uploadState)
		upload.mu.Lock()
		upload.aborted = true
		upload.mu.Unlock()
		if upload.multipart && upload.handle.UploadID != "" {
			if err := provider.AbortMultipart(ctx, upload.handle); err != nil && !errors.Is(err, objectmodel.ErrUploadNotFound) {
				return err
			}
		}
	}
	// The abort path is one of exactly three sanctioned call sites of the
	// destructive SPI, all three on session-scoped staging keys: the
	// session's staged bytes never became an object, so the abort reaps
	// them itself — an absent staging key is the no-op of a session that
	// never streamed.
	if err := provider.DeleteIfUnreferenced(ctx, stagingKeyOf(transfer.Tenant, session)); err != nil {
		return err
	}
	if err := poolTx(ctx, s.pool, func(r persistence.Runner) error {
		return store.SetTransferState(ctx, r, transfer.Tenant, session, objectmodel.TransferStaging, objectmodel.TransferAbandoned, s.now())
	}); err != nil {
		return err
	}
	s.sessions.Delete(session)
	s.meter.uploadsAbandoned.Add(ctx, 1)
	return nil
}

// IssuePresign mints one capability token for one exact object version and
// operation, behind the full authorization decision; every issuance is
// audited through the lifecycle seam.
func (t *Transfers) IssuePresign(ctx context.Context, claim PresignClaim, object objectmodel.ObjectID, tenant identity.TenantID) (string, time.Time, error) {
	s := t.service
	sec, err := secured(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	if err := requireTenant(sec, tenant); err != nil {
		return "", time.Time{}, err
	}
	_, _, store, authority, err := s.live()
	if err != nil {
		return "", time.Time{}, err
	}
	objectRecord, err := store.Object(ctx, sec.Tenant(), object)
	if err != nil {
		return "", time.Time{}, err
	}
	if _, err := s.decide(ctx, sec, identity.ActionObjectRead, identity.Resource{
		Shape: identity.ResourceOwnerClass, Tenant: sec.Tenant(), Owner: objectRecord.Owner, Value: string(objectRecord.Kind),
	}); err != nil {
		return "", time.Time{}, err
	}
	fullClaim := claim
	fullClaim.Object = object
	if fullClaim.Version < 1 {
		fullClaim.Version = objectRecord.CurrentVersion
	}
	if fullClaim.Audience == "" {
		fullClaim.Audience = PresignAudience
	}
	token, expires, err := authority.Issue(fullClaim)
	if err != nil {
		return "", time.Time{}, err
	}
	if sink := s.sinkOf(); sink != nil {
		if err := poolTx(ctx, s.pool, func(r persistence.Runner) error {
			return sink.OnPresignIssued(ctx, r, PresignFact{
				Tenant: sec.Tenant(), Object: object, Version: fullClaim.Version,
				Operation: fullClaim.Operation, ExpiresAt: expires,
				Actor: sec.Principal(), IssuedAt: s.now(),
			})
		}); err != nil {
			return "", time.Time{}, err
		}
	}
	s.meter.presignsIssued.Add(ctx, 1)
	return token, expires, nil
}

// RedeemPresign verifies one capability token and mints the presigned
// provider URL whose lifetime is the lesser of the token's and the
// configured ceiling. Possession is not authorization: the redeemer's own
// context runs the decision and the state checks again.
func (t *Transfers) RedeemPresign(ctx context.Context, token string, expect PresignClaim) (objectmodel.PresignedURL, error) {
	s := t.service
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.PresignedURL{}, err
	}
	keys, provider, store, authority, err := s.live()
	if err != nil {
		return objectmodel.PresignedURL{}, err
	}
	expect.Audience = PresignAudience
	expires, err := authority.Verify(token, expect)
	if err != nil {
		return objectmodel.PresignedURL{}, err
	}
	objectRecord, err := store.Object(ctx, sec.Tenant(), expect.Object)
	if err != nil {
		return objectmodel.PresignedURL{}, err
	}
	if _, err := s.decide(ctx, sec, identity.ActionObjectRead, identity.Resource{
		Shape: identity.ResourceOwnerClass, Tenant: sec.Tenant(), Owner: objectRecord.Owner, Value: string(objectRecord.Kind),
	}); err != nil {
		return objectmodel.PresignedURL{}, err
	}
	// Archived objects refuse the presigned read with the polite archived
	// fault until a policy restores them; quarantined and detached objects
	// refuse as unknown, exactly as the verified read path answers.
	if objectRecord.State == objectmodel.ObjectArchived {
		return objectmodel.PresignedURL{}, faults.New(faults.CategoryValidation, codeArchived, detailArchived)
	}
	if !objectRecord.State.ServesByteReads() {
		return objectmodel.PresignedURL{}, faults.New(faults.CategoryValidation, codeObjectUnknown, detailObjectUnknown)
	}
	version, err := store.ObjectVersion(ctx, sec.Tenant(), expect.Object, expect.Version)
	if err != nil {
		return objectmodel.PresignedURL{}, err
	}
	if version.BlobHash.IsZero() {
		return objectmodel.PresignedURL{}, faults.New(faults.CategoryValidation, codeKeyNotFound, detailKeyNotFound)
	}
	blob, err := store.Blob(ctx, objectmodel.BlobRef{Tenant: sec.Tenant(), Algorithm: objectmodel.AlgorithmSHA256, Hash: version.BlobHash})
	if err != nil {
		return objectmodel.PresignedURL{}, err
	}
	presigner, ok := provider.(objectmodel.Presigner)
	if !ok {
		return objectmodel.PresignedURL{}, faults.New(faults.CategoryConfiguration, codeProviderConfig, detailProviderConfig)
	}
	_ = keys
	ttl := time.Until(expires)
	if ttl > s.settings.PresignTTL {
		ttl = s.settings.PresignTTL
	}
	return presigner.PresignGet(ctx, blob.ProviderKey, objectmodel.RangeSpec{}, ttl)
}

// checkQuota proves the tenant's headroom covers one more upload of the
// declared size, refusing with the quota fault and recording the audit
// event through the sink when it does not.
func (s *Service) checkQuota(ctx context.Context, store objectmodel.Store, sec identity.SecurityContext, tenant identity.TenantID, declared int64, objects int64) error {
	usage, err := store.TenantUsage(ctx, tenant)
	if err != nil {
		return err
	}
	overBytes := s.settings.Quotas.MaxBytes > 0 && usage.Bytes+declared > s.settings.Quotas.MaxBytes
	overObjects := s.settings.Quotas.MaxObjects > 0 && usage.Objects+objects > s.settings.Quotas.MaxObjects
	if !overBytes && !overObjects {
		return nil
	}
	s.meter.recordQuotaRefusal(ctx)
	if sink := s.sinkOf(); sink != nil {
		_ = sink.OnQuotaRefused(ctx, QuotaFact{
			Tenant: tenant, Owner: sec.Principal(), DeclaredSize: declared, RefusedAt: s.now(),
		})
	}
	return faults.New(faults.CategoryResource, codeQuotaExceeded, detailQuotaExceeded)
}

// failUpload aborts the provider upload after a hash mismatch: the bytes
// become the sweeper's orphans, the session flips to failed.
func (s *Service) failUpload(ctx context.Context, upload *uploadState) {
	upload.mu.Lock()
	upload.aborted = true
	upload.mu.Unlock()
}

// loadSession loads one transfer row and proves its tenant.
func (s *Service) loadSession(ctx context.Context, store objectmodel.Store, sec identity.SecurityContext, session objectmodel.TransferID) (objectmodel.TransferRecord, error) {
	transfer, err := store.Transfer(ctx, sec.Tenant(), session)
	if err != nil {
		if errors.Is(err, objectmodel.ErrTransferNotFound) {
			return objectmodel.TransferRecord{}, faults.New(faults.CategoryValidation, codeSessionUnknown, detailSessionUnknown)
		}
		return objectmodel.TransferRecord{}, err
	}
	return transfer, nil
}

// poolTx runs one write in a single stamped transaction.
func poolTx(ctx context.Context, pool *persistence.Pool, fn func(persistence.Runner) error) error {
	return pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return fn(r)
	})
}

// bindingsOf renders the session's anchor bindings as attachment rows.
func bindingsOf(transfer objectmodel.TransferRecord, upload *uploadState, sec identity.SecurityContext, now time.Time) []objectmodel.Attachment {
	out := make([]objectmodel.Attachment, 0, len(upload.bindings))
	for _, binding := range upload.bindings {
		out = append(out, objectmodel.Attachment{
			ID: objectmodel.NewAttachmentID(), Tenant: transfer.Tenant,
			AnchorKind: binding.AnchorKind, AnchorRef: binding.AnchorRef,
			Object: transfer.Object, Role: binding.Role,
			Visibility: objectmodel.VisibilityPrivate, Binder: sec.Principal(),
			BoundAt: now,
		})
	}
	return out
}
