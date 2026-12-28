// Package memstore implements the objectstore's in-memory metadata store:
// the objectmodel.Store contract over mutex-guarded maps, enforcing the
// same walls the PostgreSQL store's row-level security policies enforce —
// a request without a security context is a fault before any state is
// touched, a foreign tenant's rows are indistinguishable from missing
// ones, a non-service actor may read only the object records it owns and
// the attachments anchored on it and may write nothing at all, and the
// kind, blob, version, transfer and integrity surfaces answer service
// actors only. The shared contract suite runs against both stores, so the
// memory model and the database are held to one contract on the one
// property where silent divergence would be a breach instead of a bug —
// the Stage 07 review's first correction was a memory store whose walls
// diverged from its database.
//
// It does not own: the service orchestration (the parent package owns
// commit, read, transfer and housekeeping policy), the vocabularies'
// meanings (internal/objectstore/internal/objectmodel owns them), or any
// persistence mechanics — the Runner parameters are the contract's
// transaction surface and the memory store's transaction is its mutex, so
// the runner is accepted and unused. Record shapes are proved by the
// model's own Validate, the same proof the service owes its inputs; the
// database's column constraints are the PostgreSQL store's own second
// wall. Development and tests construct this store; production constructs
// the PostgreSQL store.
package memstore

import (
	"bytes"
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// Store fault codes, fixed technical identifiers declared locally with the
// same names and values the PostgreSQL store carries, so the shared
// contract suite holds both stores to the same strings — the crypt package
// precedent: each package declares its own codes.
const (
	codeNoContext       = "STORE-NO-CONTEXT"
	codeWrongTenant     = "STORE-WRONG-TENANT"
	codeDenied          = "STORE-DENIED"
	codeRecordShape     = "STORE-RECORD-SHAPE"
	codeDuplicateRecord = "STORE-DUPLICATE-RECORD"
	codeStoreFault      = "STORE-STORE-FAULT"
)

// Fault details, fixed technical strings that never carry record content.
const (
	detailNoContext       = "the request carries no security context; unauthenticated is denied, never defaulted"
	detailWrongTenant     = "the request's tenant does not match the record's tenant; the tenant is resolved by the system, never claimed by the caller"
	detailDenied          = "the access decision denied the request"
	detailRecordShape     = "the record does not carry the shape the model declares"
	detailDuplicateRecord = "a record with the same identifier already exists in the store"
	detailStoreFault      = "the object store operation failed"
)

// The store's own integrity couplings, refused with the record-shape fault
// and phrased as fixed technical sentences, never content: each names the
// rule the database's constraints enforce for the same row.
var (
	errShapeKindState     = errors.New("objectstore memstore: the kind state is not a registry vocabulary value")
	errShapeBlobState     = errors.New("objectstore memstore: the blob state is not one the shipped code paths may set")
	errShapeObjectState   = errors.New("objectstore memstore: the object state is not one the shipped code paths may set")
	errShapeTransferState = errors.New("objectstore memstore: the transfer state is not a session vocabulary value")
	errShapeDetachReason  = errors.New("objectstore memstore: a detach must carry a technical reason")
	errShapeFirstVersion  = errors.New("objectstore memstore: the first version's number and the record's projection must both be one")
	errShapeVersionRow    = errors.New("objectstore memstore: the version does not follow the fence it is offered with")
	errShapeBelonging     = errors.New("objectstore memstore: the version or a binding does not name the object it arrives with")
	errShapeBindingObject = errors.New("objectstore memstore: the binding names no object visible to the caller")
	errShapeKindUnknown   = errors.New("objectstore memstore: the record names a kind the registry does not carry")
)

// Store is the objectstore's in-memory metadata store: the
// objectmodel.Store contract over maps. The zero value is not usable; New
// constructs it. It is safe for concurrent use — one mutex is the whole
// transaction, so the multi-row operations the PostgreSQL store wraps in
// one Runner transaction are one critical section here — and records are
// stored by value with byte slices copied in and out, so no caller can
// alias stored state.
type Store struct {
	mu        sync.Mutex
	now       func() time.Time
	kinds     map[objectmodel.KindSlug]objectmodel.KindRecord
	blobs     map[objectmodel.BlobID]objectmodel.BlobRecord
	blobByRef map[objectmodel.BlobRef]objectmodel.BlobID
	objects   map[objectmodel.ObjectID]objectmodel.ObjectRecord
	versions  map[versionKey]objectmodel.ObjectVersion
	attaches  map[objectmodel.AttachmentID]objectmodel.Attachment
	transfers map[objectmodel.TransferID]objectmodel.TransferRecord
	checks    map[objectmodel.CheckID]objectmodel.IntegrityCheck
}

// versionKey is one immutable row's identity in a version chain: the
// (object, number) pair the database carries as its primary key.
type versionKey struct {
	object objectmodel.ObjectID
	number int
}

// bindingKey is the pair a live binding holds uniquely: the anchor and the
// object, the unique partial index's shape.
type bindingKey struct {
	anchor objectmodel.AnchorKind
	ref    [16]byte
	object objectmodel.ObjectID
}

// New constructs the in-memory store around an injected clock. The clock
// stamps a blob's first-seen, last-verified and re-reference times, so a
// missing clock is a construction defect the constructor refuses loudly
// rather than degrading to ambient time — the model's own precedent for a
// construction that cannot proceed safely.
func New(now func() time.Time) *Store {
	if now == nil {
		panic("objectstore memstore: an injected clock is required; blob stamps are judged by the store's clock, never ambient time")
	}
	return &Store{
		now:       now,
		kinds:     make(map[objectmodel.KindSlug]objectmodel.KindRecord),
		blobs:     make(map[objectmodel.BlobID]objectmodel.BlobRecord),
		blobByRef: make(map[objectmodel.BlobRef]objectmodel.BlobID),
		objects:   make(map[objectmodel.ObjectID]objectmodel.ObjectRecord),
		versions:  make(map[versionKey]objectmodel.ObjectVersion),
		attaches:  make(map[objectmodel.AttachmentID]objectmodel.Attachment),
		transfers: make(map[objectmodel.TransferID]objectmodel.TransferRecord),
		checks:    make(map[objectmodel.CheckID]objectmodel.IntegrityCheck),
	}
}

// secured requires the security context, exactly as the PostgreSQL store
// does: a request without one is unauthenticated, and unauthenticated is
// denied before any map is touched.
func secured(ctx context.Context) (identity.SecurityContext, error) {
	sec, ok := identity.FromContext(ctx)
	if !ok {
		return identity.SecurityContext{}, faults.New(faults.CategoryValidation, codeNoContext, detailNoContext)
	}
	return sec, nil
}

// guardService refuses a context whose principal is not a service: the
// row-level security policies grant every write surface — and every read
// surface except the two owner policies — to service actors only, and the
// memory model mirrors the same clean denial so a green memory-based test
// can never mask a production refusal.
func guardService(sec identity.SecurityContext) error {
	if sec.Kind() != identity.KindService {
		return faults.New(faults.CategoryAuthorization, codeDenied, detailDenied)
	}
	return nil
}

// guardTenant refuses a record whose tenant differs from the context's: the
// memory mirror of the policies' WITH CHECK, which refuses a row claiming a
// tenant the caller's stamp does not carry.
func guardTenant(sec identity.SecurityContext, tenant identity.TenantID) error {
	if tenant != sec.Tenant() {
		return faults.New(faults.CategoryAuthorization, codeWrongTenant, detailWrongTenant)
	}
	return nil
}

// refusesShape classifies one record-shape refusal: the model's Validate
// proof or one of the store's own integrity couplings failed, and the same
// row would be refused by the database's constraints.
func refusesShape(err error) error {
	return faults.Wrap(err, faults.CategoryValidation, codeRecordShape, detailRecordShape)
}

// seesObject reports whether the context may see one object record: a
// service actor inside the record's tenant, or the record's owner — the
// object_records owner policy's SELECT shape, under which a system object
// with no owner is service-only.
func seesObject(sec identity.SecurityContext, rec objectmodel.ObjectRecord) bool {
	if rec.Tenant != sec.Tenant() {
		return false
	}
	return sec.Kind() == identity.KindService || rec.Owner == sec.Principal()
}

// seesAttachment reports whether the context may see one attachment row: a
// service actor inside the row's tenant, or the principal the row is
// anchored on — the object_attachments owner policy's SELECT shape, under
// which system anchors are service-only.
func seesAttachment(sec identity.SecurityContext, rec objectmodel.Attachment) bool {
	if rec.Tenant != sec.Tenant() {
		return false
	}
	if sec.Kind() == identity.KindService {
		return true
	}
	return rec.AnchorKind == objectmodel.AnchorPrincipal && rec.AnchorRef == anchorRefOf(sec)
}

// anchorRefOf renders the caller's principal as an anchor reference: the
// principal-anchor policy's comparison shape.
func anchorRefOf(sec identity.SecurityContext) [16]byte {
	return [16]byte(sec.Principal())
}

// copyBytes returns a detached copy of one byte slice; nil stays nil.
func copyBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	return append([]byte(nil), b...)
}

// copyKindIn copies one kind record's byte slices so the caller's record
// cannot alias stored state.
func copyKindIn(rec objectmodel.KindRecord) objectmodel.KindRecord {
	stored := rec
	stored.MetadataSchema = copyBytes(rec.MetadataSchema)
	stored.DeclaredIndexes = copyBytes(rec.DeclaredIndexes)
	return stored
}

// copyKindOut copies one kind record's byte slices out of stored state.
func copyKindOut(rec objectmodel.KindRecord) objectmodel.KindRecord {
	out := rec
	out.MetadataSchema = copyBytes(rec.MetadataSchema)
	out.DeclaredIndexes = copyBytes(rec.DeclaredIndexes)
	return out
}

// copyVersionIn copies one version's metadata bytes so the caller's record
// cannot alias stored state.
func copyVersionIn(rec objectmodel.ObjectVersion) objectmodel.ObjectVersion {
	stored := rec
	stored.Metadata = copyBytes(rec.Metadata)
	return stored
}

// copyVersionOut copies one version's metadata bytes out of stored state.
func copyVersionOut(rec objectmodel.ObjectVersion) objectmodel.ObjectVersion {
	out := rec
	out.Metadata = copyBytes(rec.Metadata)
	return out
}

// idAfter reports whether one object identifier sorts strictly after the
// cursor: the byte order the time-ordered identifiers and the keyset
// pagination share.
func idAfter(id, cursor objectmodel.ObjectID) bool {
	return bytes.Compare(id[:], cursor[:]) > 0
}

// resolveBlob finds one blob row by its dedup identity inside the caller's
// tenant. A missing row and a foreign tenant's row are the same not-found
// answer; an index that names no row is a defect the store reports loudly
// instead of presenting as absence. The caller holds the lock.
func (s *Store) resolveBlob(ref objectmodel.BlobRef, tenant identity.TenantID) (objectmodel.BlobRecord, error) {
	id, exists := s.blobByRef[ref]
	if !exists {
		return objectmodel.BlobRecord{}, objectmodel.ErrBlobNotFound
	}
	rec, ok := s.blobs[id]
	if !ok {
		return objectmodel.BlobRecord{}, faults.New(faults.CategoryInternal, codeStoreFault, detailStoreFault)
	}
	if rec.Tenant != tenant {
		return objectmodel.BlobRecord{}, objectmodel.ErrBlobNotFound
	}
	return rec, nil
}

// hasLiveBinding reports whether a live binding already holds the pair: the
// unique live-attachment index's shape, which the database enforces across
// every tenant — an anchor is a globally unique principal or system
// identifier — and the memory mirror therefore scans the whole table. The
// caller holds the lock.
func (s *Store) hasLiveBinding(key bindingKey) bool {
	for _, existing := range s.attaches {
		if existing.IsDetached {
			continue
		}
		if existing.AnchorKind == key.anchor && existing.AnchorRef == key.ref && existing.Object == key.object {
			return true
		}
	}
	return false
}

// RegisterKind inserts one kind row; the slug already existing is
// ErrKindExists. The kind registry is global — it carries no tenant column
// and its policy grants every row to service actors only — so the memory
// mirror scopes nothing by tenant and answers nothing to anyone else.
func (s *Store) RegisterKind(ctx context.Context, r persistence.Runner, rec objectmodel.KindRecord) (objectmodel.KindRecord, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.KindRecord{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.KindRecord{}, err
	}
	if err := guardService(sec); err != nil {
		return objectmodel.KindRecord{}, err
	}
	if err := rec.Validate(); err != nil {
		return objectmodel.KindRecord{}, refusesShape(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.kinds[rec.Kind]; exists {
		return objectmodel.KindRecord{}, objectmodel.ErrKindExists
	}
	for _, existing := range s.kinds {
		if existing.ID == rec.ID {
			return objectmodel.KindRecord{}, faults.New(faults.CategoryInternal, codeDuplicateRecord, detailDuplicateRecord)
		}
	}
	s.kinds[rec.Kind] = copyKindIn(rec)
	return copyKindOut(rec), nil
}

// Kind loads one kind row by slug; an unknown slug — and every slug, for a
// non-service actor, whose policy the registry answers with nothing — is
// ErrKindNotFound.
func (s *Store) Kind(ctx context.Context, slug objectmodel.KindSlug) (objectmodel.KindRecord, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.KindRecord{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.KindRecord{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.kinds[slug]
	if !exists || sec.Kind() != identity.KindService {
		return objectmodel.KindRecord{}, objectmodel.ErrKindNotFound
	}
	return copyKindOut(rec), nil
}

// SetKindState records a kind's governance state: deprecation refuses new
// writes and leaves existing objects untouched. The registry carries no
// from-state fence — a governance verdict is recorded, not raced for — and
// an unknown slug is ErrKindNotFound before any state is judged.
func (s *Store) SetKindState(ctx context.Context, r persistence.Runner, slug objectmodel.KindSlug, state objectmodel.KindState, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	if err := guardService(sec); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.kinds[slug]
	if !exists {
		return objectmodel.ErrKindNotFound
	}
	if !state.Valid() {
		return refusesShape(errShapeKindState)
	}
	rec.State = state
	rec.UpdatedAt = at
	s.kinds[slug] = rec
	return nil
}

// ReferenceBlob inserts one blob row or raises the existing row's reference
// count, per-tenant dedup by content address, and reports whether the row
// was created. The memory mirror of the upsert: a second reference to the
// same content address raises the count and stamps the row's update time,
// and the record's own fields — size, provider key, key version, count —
// are written only on insert, exactly as the upsert's INSERT arm does. A
// crash can leak an orphan, never a dangling reference, because the count
// moves inside the same critical section as the caller's transaction.
func (s *Store) ReferenceBlob(ctx context.Context, r persistence.Runner, rec objectmodel.BlobRecord) (objectmodel.BlobRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.BlobRecord{}, false, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.BlobRecord{}, false, err
	}
	if err := guardService(sec); err != nil {
		return objectmodel.BlobRecord{}, false, err
	}
	if err := guardTenant(sec, rec.Tenant); err != nil {
		return objectmodel.BlobRecord{}, false, err
	}
	if err := rec.Validate(); err != nil {
		return objectmodel.BlobRecord{}, false, refusesShape(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ref := objectmodel.BlobRef{Tenant: rec.Tenant, Algorithm: rec.Algorithm, Hash: rec.Hash}
	if id, exists := s.blobByRef[ref]; exists {
		existing, ok := s.blobs[id]
		if !ok {
			return objectmodel.BlobRecord{}, false, faults.New(faults.CategoryInternal, codeStoreFault, detailStoreFault)
		}
		existing.RefCount++
		existing.UpdatedAt = s.now()
		s.blobs[id] = existing
		return existing, false, nil
	}
	if _, clash := s.blobs[rec.ID]; clash {
		return objectmodel.BlobRecord{}, false, faults.New(faults.CategoryInternal, codeDuplicateRecord, detailDuplicateRecord)
	}
	stored := rec
	stored.FirstSeenAt = s.now()
	stored.LastVerified = s.now()
	stored.UpdatedAt = s.now()
	s.blobs[stored.ID] = stored
	s.blobByRef[ref] = stored.ID
	return stored, true, nil
}

// Blob loads one blob row by its dedup identity; absence — and every row,
// for a non-service actor, whose policy grants the blob table to service
// actors only — is ErrBlobNotFound, indistinguishable between a foreign
// tenant's blob and one that never was.
func (s *Store) Blob(ctx context.Context, ref objectmodel.BlobRef) (objectmodel.BlobRecord, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.BlobRecord{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.BlobRecord{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sec.Kind() != identity.KindService {
		return objectmodel.BlobRecord{}, objectmodel.ErrBlobNotFound
	}
	rec, err := s.resolveBlob(ref, sec.Tenant())
	if err != nil {
		return objectmodel.BlobRecord{}, err
	}
	return rec, nil
}

// ReleaseBlob lowers one blob row's reference count, floored at zero. The
// count reaching zero is the orphan class — a classification the
// reconciliation sweeper records as a state — and this store never changes
// the row's state here: a zero count is the orphan class, never a state
// change. A release naming no row of the caller's tenant is the count's own
// no-op, the conditional update's zero-row answer, so the drift check's
// recount stays the ground truth.
func (s *Store) ReleaseBlob(ctx context.Context, r persistence.Runner, ref objectmodel.BlobRef, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	if err := guardService(sec); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.resolveBlob(ref, sec.Tenant())
	if err != nil {
		if errors.Is(err, objectmodel.ErrBlobNotFound) {
			return nil
		}
		return err
	}
	if rec.RefCount > 0 {
		rec.RefCount--
		rec.UpdatedAt = at
		s.blobs[rec.ID] = rec
	}
	return nil
}

// SetBlobState records one blob state change — quarantine on doubt,
// availability after verified repair, the orphan classification — and
// refuses a state no shipped code path may set with the same shape fault
// the database's CHECK produces for the same row.
func (s *Store) SetBlobState(ctx context.Context, r persistence.Runner, ref objectmodel.BlobRef, state objectmodel.BlobState, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	if err := guardService(sec); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.resolveBlob(ref, sec.Tenant())
	if err != nil {
		return err
	}
	if !state.Shipped() {
		return refusesShape(errShapeBlobState)
	}
	rec.State = state
	rec.UpdatedAt = at
	s.blobs[rec.ID] = rec
	return nil
}

// TouchBlobVerified stamps one blob's last-verified time: verified reads
// are integrity checks that pay rent.
func (s *Store) TouchBlobVerified(ctx context.Context, r persistence.Runner, ref objectmodel.BlobRef, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	if err := guardService(sec); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.resolveBlob(ref, sec.Tenant())
	if err != nil {
		return err
	}
	rec.LastVerified = at
	rec.UpdatedAt = at
	s.blobs[rec.ID] = rec
	return nil
}

// BlobsForAudit returns the tenant's audit sample candidates: available
// blobs oldest-verified first, bounded by the limit, with a non-positive
// limit returning every candidate. The blob table answers service actors
// only, and a foreign tenant's question sees the same nothing a missing
// row would show.
func (s *Store) BlobsForAudit(ctx context.Context, tenant identity.TenantID, limit int) ([]objectmodel.BlobRef, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sec.Kind() != identity.KindService || tenant != sec.Tenant() {
		return nil, nil
	}
	var candidates []objectmodel.BlobRecord
	for _, rec := range s.blobs {
		if rec.Tenant != tenant || rec.State != objectmodel.BlobAvailable {
			continue
		}
		candidates = append(candidates, rec)
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].LastVerified.Equal(candidates[j].LastVerified) {
			return candidates[i].LastVerified.Before(candidates[j].LastVerified)
		}
		return bytes.Compare(candidates[i].ID[:], candidates[j].ID[:]) < 0
	})
	if limit > 0 && len(candidates) > limit {
		candidates = candidates[:limit]
	}
	refs := make([]objectmodel.BlobRef, 0, len(candidates))
	for _, rec := range candidates {
		refs = append(refs, objectmodel.BlobRef{Tenant: rec.Tenant, Algorithm: rec.Algorithm, Hash: rec.Hash})
	}
	return refs, nil
}

// CountBlobs counts one tenant's blob rows — the dedup footprint. The
// table answers service actors only, and a foreign tenant's question sees
// the same nothing a missing row would show.
func (s *Store) CountBlobs(ctx context.Context, tenant identity.TenantID) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return 0, err
	}
	if err := guardTenant(sec, tenant); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var count int64
	for _, rec := range s.blobs {
		if sec.Kind() == identity.KindService && rec.Tenant == tenant {
			count++
		}
	}
	return count, nil
}

// CountBlobReferences recomputes one blob's reference count from the
// version rows that cite it — the drift check's ground truth. The version
// table answers service actors only, and a foreign tenant's question
// counts nothing.
func (s *Store) CountBlobReferences(ctx context.Context, tenant identity.TenantID, ref objectmodel.BlobRef) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sec.Kind() != identity.KindService || tenant != sec.Tenant() {
		return 0, nil
	}
	count := 0
	for _, rec := range s.versions {
		if rec.Tenant == tenant && rec.BlobHash == ref.Hash {
			count++
		}
	}
	return count, nil
}

// ObjectsCitingBlob lists the distinct objects whose versions cite one
// blob — the integrity fan-out's seed set, in identifier order for a
// deterministic walk. The walls answer exactly what the PostgreSQL
// policies answer: a service actor of the tenant sees its citing objects,
// and any other actor sees nothing.
func (s *Store) ObjectsCitingBlob(ctx context.Context, tenant identity.TenantID, ref objectmodel.BlobRef) ([]objectmodel.ObjectID, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sec.Kind() != identity.KindService || tenant != sec.Tenant() || ref.Tenant != tenant {
		return nil, nil
	}
	seen := make(map[objectmodel.ObjectID]bool)
	var out []objectmodel.ObjectID
	for _, rec := range s.versions {
		if rec.Tenant == tenant && rec.BlobHash == ref.Hash && !seen[rec.Object] {
			seen[rec.Object] = true
			out = append(out, rec.Object)
		}
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i][:], out[j][:]) < 0 })
	return out, nil
}

// TenantUsage counts one tenant's footprint from the blob and record tables
// for the quota checks: every byte the tenant's blob rows declare — the
// committed footprint, with orphans as transient housekeeping and never a
// discount — plus its objects and versions. Each table contributes what its
// own policy grants the caller: a service actor sees its tenant's whole
// footprint, and any other actor sees only the object records it owns,
// with no bytes and no versions — the exact shape the three tables'
// policies produce under a non-service stamp.
func (s *Store) TenantUsage(ctx context.Context, tenant identity.TenantID) (objectmodel.TenantUsage, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.TenantUsage{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.TenantUsage{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var usage objectmodel.TenantUsage
	if tenant != sec.Tenant() {
		return usage, nil
	}
	for _, rec := range s.blobs {
		if sec.Kind() == identity.KindService && rec.Tenant == tenant {
			usage.Bytes += rec.Size
		}
	}
	for _, rec := range s.objects {
		if rec.Tenant == tenant && seesObject(sec, rec) {
			usage.Objects++
		}
	}
	if sec.Kind() == identity.KindService {
		for _, rec := range s.versions {
			if rec.Tenant == tenant {
				usage.Versions++
			}
		}
	}
	return usage, nil
}

// InsertObject creates one object record with its first version and
// bindings in one transaction: the trio exists together or not at all. The
// first version's number and the record's projection are one by the chain's
// grammar, every piece names the same object and the caller's tenant, the
// kind must already be registered and no live binding may already hold a
// pair — the memory mirrors of the foreign keys and the unique
// live-attachment index.
func (s *Store) InsertObject(ctx context.Context, r persistence.Runner, object objectmodel.ObjectRecord, version objectmodel.ObjectVersion, bindings []objectmodel.Attachment) (objectmodel.ObjectRecord, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	if err := guardService(sec); err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	if err := guardTenant(sec, object.Tenant); err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	if err := guardTenant(sec, version.Tenant); err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	for _, binding := range bindings {
		if err := guardTenant(sec, binding.Tenant); err != nil {
			return objectmodel.ObjectRecord{}, err
		}
	}
	if err := object.Validate(); err != nil {
		return objectmodel.ObjectRecord{}, refusesShape(err)
	}
	if err := version.Validate(); err != nil {
		return objectmodel.ObjectRecord{}, refusesShape(err)
	}
	for _, binding := range bindings {
		if err := binding.Validate(); err != nil {
			return objectmodel.ObjectRecord{}, refusesShape(err)
		}
	}
	if version.Version != 1 || object.CurrentVersion != 1 {
		return objectmodel.ObjectRecord{}, refusesShape(errShapeFirstVersion)
	}
	if version.Object != object.ID {
		return objectmodel.ObjectRecord{}, refusesShape(errShapeBelonging)
	}
	for _, binding := range bindings {
		if binding.Object != object.ID {
			return objectmodel.ObjectRecord{}, refusesShape(errShapeBelonging)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.kinds[object.Kind]; !exists {
		return objectmodel.ObjectRecord{}, refusesShape(errShapeKindUnknown)
	}
	if _, exists := s.objects[object.ID]; exists {
		return objectmodel.ObjectRecord{}, faults.New(faults.CategoryInternal, codeDuplicateRecord, detailDuplicateRecord)
	}
	held := make(map[bindingKey]bool, len(bindings))
	seen := make(map[objectmodel.AttachmentID]bool, len(bindings))
	for _, binding := range bindings {
		key := bindingKey{anchor: binding.AnchorKind, ref: binding.AnchorRef, object: binding.Object}
		if held[key] {
			return objectmodel.ObjectRecord{}, objectmodel.ErrAttachmentExists
		}
		held[key] = true
		if seen[binding.ID] {
			return objectmodel.ObjectRecord{}, faults.New(faults.CategoryInternal, codeDuplicateRecord, detailDuplicateRecord)
		}
		seen[binding.ID] = true
		if _, exists := s.attaches[binding.ID]; exists {
			return objectmodel.ObjectRecord{}, faults.New(faults.CategoryInternal, codeDuplicateRecord, detailDuplicateRecord)
		}
		if s.hasLiveBinding(key) {
			return objectmodel.ObjectRecord{}, objectmodel.ErrAttachmentExists
		}
	}
	s.objects[object.ID] = object
	s.versions[versionKey{object: object.ID, number: version.Version}] = copyVersionIn(version)
	for _, binding := range bindings {
		s.attaches[binding.ID] = binding
	}
	return object, nil
}

// Object loads one object record; a foreign tenant's object, another
// principal's object and a missing one are the same ErrObjectNotFound —
// the owner policy grants a non-service actor exactly its own rows.
func (s *Store) Object(ctx context.Context, tenant identity.TenantID, id objectmodel.ObjectID) (objectmodel.ObjectRecord, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.objects[id]
	if !exists || rec.Tenant != tenant || !seesObject(sec, rec) {
		return objectmodel.ObjectRecord{}, objectmodel.ErrObjectNotFound
	}
	return rec, nil
}

// AppendObjectVersion appends one immutable version, fenced on the object's
// current version number: the fence is judged first — a stale fence, and an
// object invisible to the caller, which can present no fence at all, is
// ErrVersionStale, the conditional update's zero-row answer — and a fence
// that holds carries the number that follows it, so the row and the
// projection stay one truth.
func (s *Store) AppendObjectVersion(ctx context.Context, r persistence.Runner, version objectmodel.ObjectVersion, expectedCurrent int) (objectmodel.ObjectRecord, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	if err := guardService(sec); err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	if err := guardTenant(sec, version.Tenant); err != nil {
		return objectmodel.ObjectRecord{}, err
	}
	if err := version.Validate(); err != nil {
		return objectmodel.ObjectRecord{}, refusesShape(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	object, exists := s.objects[version.Object]
	if !exists || object.Tenant != sec.Tenant() || object.CurrentVersion != expectedCurrent {
		return objectmodel.ObjectRecord{}, objectmodel.ErrVersionStale
	}
	if version.Version != expectedCurrent+1 {
		return objectmodel.ObjectRecord{}, refusesShape(errShapeVersionRow)
	}
	s.versions[versionKey{object: object.ID, number: version.Version}] = copyVersionIn(version)
	object.CurrentVersion = version.Version
	object.UpdatedAt = version.CreatedAt
	s.objects[object.ID] = object
	return object, nil
}

// ObjectVersion loads one version row; absence — and every version row, for
// a non-service actor, whose policy grants the version table to service
// actors only — is ErrVersionNotFound.
func (s *Store) ObjectVersion(ctx context.Context, tenant identity.TenantID, id objectmodel.ObjectID, number int) (objectmodel.ObjectVersion, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.ObjectVersion{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.ObjectVersion{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.versions[versionKey{object: id, number: number}]
	if !exists || sec.Kind() != identity.KindService || rec.Tenant != tenant || rec.Tenant != sec.Tenant() {
		return objectmodel.ObjectVersion{}, objectmodel.ErrVersionNotFound
	}
	return copyVersionOut(rec), nil
}

// CurrentVersion loads the object's current version row; an object with no
// version visible to the caller — missing, foreign, or outside the version
// policy's service-only grant — is ErrVersionNotFound.
func (s *Store) CurrentVersion(ctx context.Context, tenant identity.TenantID, id objectmodel.ObjectID) (objectmodel.ObjectVersion, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.ObjectVersion{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.ObjectVersion{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	object, exists := s.objects[id]
	if !exists || sec.Kind() != identity.KindService || object.Tenant != tenant || object.Tenant != sec.Tenant() {
		return objectmodel.ObjectVersion{}, objectmodel.ErrVersionNotFound
	}
	rec, exists := s.versions[versionKey{object: id, number: object.CurrentVersion}]
	if !exists {
		return objectmodel.ObjectVersion{}, objectmodel.ErrVersionNotFound
	}
	return copyVersionOut(rec), nil
}

// ListObjectSample returns one bounded sample of the tenant's objects
// across every kind, oldest-identifier first — the restore drill's
// sampling read. A non-service actor sees only the objects it owns, and a
// foreign tenant's question sees the same nothing an empty tenant would
// show.
func (s *Store) ListObjectSample(ctx context.Context, tenant identity.TenantID, limit int) ([]objectmodel.ObjectRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if err := guardTenant(sec, tenant); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		return nil, nil
	}
	var matched []objectmodel.ObjectRecord
	for _, rec := range s.objects {
		if rec.Tenant != tenant || !seesObject(sec, rec) {
			continue
		}
		matched = append(matched, rec)
	}
	sort.Slice(matched, func(i, j int) bool {
		return bytes.Compare(matched[i].ID[:], matched[j].ID[:]) < 0
	})
	if len(matched) > limit {
		matched = matched[:limit]
	}
	return matched, nil
}

// ListObjectsByKind returns one kind's objects for the tenant, oldest
// first, keyset-paginated by the time-ordered object identifier; the
// exclusive cursor zero starts from the oldest, and a non-positive limit
// returns every object. A non-service actor sees only the objects it owns —
// the owner policy's SELECT shape — and a foreign tenant's question sees
// the same nothing a missing kind would show.
func (s *Store) ListObjectsByKind(ctx context.Context, tenant identity.TenantID, slug objectmodel.KindSlug, cursor objectmodel.ObjectID, limit int) ([]objectmodel.ObjectRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var matched []objectmodel.ObjectRecord
	for _, rec := range s.objects {
		if rec.Tenant != tenant || rec.Kind != slug || !seesObject(sec, rec) {
			continue
		}
		if !idAfter(rec.ID, cursor) {
			continue
		}
		matched = append(matched, rec)
	}
	sort.Slice(matched, func(i, j int) bool {
		return bytes.Compare(matched[i].ID[:], matched[j].ID[:]) < 0
	})
	if limit > 0 && len(matched) > limit {
		matched = matched[:limit]
	}
	return matched, nil
}

// SetObjectState records the object's lifecycle state, fenced on the
// expected current state; a concurrent transition wins and the loser — and
// an object invisible to the caller, which can present no fence at all —
// sees ErrStateStale, the conditional update's zero-row answer.
func (s *Store) SetObjectState(ctx context.Context, r persistence.Runner, tenant identity.TenantID, id objectmodel.ObjectID, from, to objectmodel.ObjectState, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	if err := guardService(sec); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.objects[id]
	if !exists || rec.Tenant != tenant || rec.Tenant != sec.Tenant() || rec.State != from {
		return objectmodel.ErrStateStale
	}
	if !to.Shipped() {
		return refusesShape(errShapeObjectState)
	}
	rec.State = to
	rec.UpdatedAt = at
	s.objects[id] = rec
	return nil
}

// BindAttachment binds one object to one anchor with a role; a live
// duplicate is ErrAttachmentExists. The binding must name an object the
// caller can see in its own tenant — the memory mirror of the foreign key,
// scoped to the caller's tenant because that is the only world the store
// may consult.
func (s *Store) BindAttachment(ctx context.Context, r persistence.Runner, rec objectmodel.Attachment) (objectmodel.Attachment, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.Attachment{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.Attachment{}, err
	}
	if err := guardService(sec); err != nil {
		return objectmodel.Attachment{}, err
	}
	if err := guardTenant(sec, rec.Tenant); err != nil {
		return objectmodel.Attachment{}, err
	}
	if err := rec.Validate(); err != nil {
		return objectmodel.Attachment{}, refusesShape(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.attaches[rec.ID]; exists {
		return objectmodel.Attachment{}, faults.New(faults.CategoryInternal, codeDuplicateRecord, detailDuplicateRecord)
	}
	if s.hasLiveBinding(bindingKey{anchor: rec.AnchorKind, ref: rec.AnchorRef, object: rec.Object}) {
		return objectmodel.Attachment{}, objectmodel.ErrAttachmentExists
	}
	object, exists := s.objects[rec.Object]
	if !exists || object.Tenant != sec.Tenant() {
		return objectmodel.Attachment{}, refusesShape(errShapeBindingObject)
	}
	s.attaches[rec.ID] = rec
	return rec, nil
}

// DetachAttachment closes one live binding with a technical reason; absence
// — missing, foreign or already detached — is ErrAttachmentNotFound, and a
// detach without a reason is refused, because the row's own coupling
// requires the reason to travel with the timestamp.
func (s *Store) DetachAttachment(ctx context.Context, r persistence.Runner, tenant identity.TenantID, id objectmodel.AttachmentID, reason string, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	if err := guardService(sec); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.attaches[id]
	if !exists || rec.Tenant != tenant || rec.Tenant != sec.Tenant() || rec.IsDetached {
		return objectmodel.ErrAttachmentNotFound
	}
	if reason == "" {
		return refusesShape(errShapeDetachReason)
	}
	rec.IsDetached = true
	rec.DetachedAt = at
	rec.DetachReason = reason
	s.attaches[id] = rec
	return nil
}

// DetachAllForObject closes every live binding of one object and returns
// how many: the supersession path. An object with no live binding is a
// zero, not a fault — the conditional update's zero-row answer — and the
// reason travels with every timestamp the same way.
func (s *Store) DetachAllForObject(ctx context.Context, r persistence.Runner, tenant identity.TenantID, id objectmodel.ObjectID, reason string, at time.Time) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return 0, err
	}
	if err := guardService(sec); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var live []objectmodel.AttachmentID
	for attachmentID, rec := range s.attaches {
		if rec.Tenant == tenant && rec.Tenant == sec.Tenant() && rec.Object == id && !rec.IsDetached {
			live = append(live, attachmentID)
		}
	}
	if len(live) == 0 {
		return 0, nil
	}
	if reason == "" {
		return 0, refusesShape(errShapeDetachReason)
	}
	for _, attachmentID := range live {
		rec := s.attaches[attachmentID]
		rec.IsDetached = true
		rec.DetachedAt = at
		rec.DetachReason = reason
		s.attaches[attachmentID] = rec
	}
	return int64(len(live)), nil
}

// AttachmentsByObject lists one object's bindings, detached ones last,
// ordered by bound time and then identifier within each class. The list
// carries what the caller's own policy grants: a service actor sees the
// tenant's every binding on the object, and any other actor sees only the
// bindings anchored on itself.
func (s *Store) AttachmentsByObject(ctx context.Context, tenant identity.TenantID, id objectmodel.ObjectID) ([]objectmodel.Attachment, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var matched []objectmodel.Attachment
	for _, rec := range s.attaches {
		if rec.Tenant != tenant || rec.Object != id || !seesAttachment(sec, rec) {
			continue
		}
		matched = append(matched, rec)
	}
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].IsDetached != matched[j].IsDetached {
			return !matched[i].IsDetached
		}
		first, second := matched[i].BoundAt, matched[j].BoundAt
		if matched[i].IsDetached {
			first, second = matched[i].DetachedAt, matched[j].DetachedAt
		}
		if !first.Equal(second) {
			return first.Before(second)
		}
		return bytes.Compare(matched[i].ID[:], matched[j].ID[:]) < 0
	})
	return matched, nil
}

// AttachmentsByAnchor lists one anchor's live bindings, oldest bound first.
// A service actor sees the tenant's every live binding on the anchor, and
// any other actor sees only the bindings anchored on itself — so a foreign
// anchor is simply empty.
func (s *Store) AttachmentsByAnchor(ctx context.Context, tenant identity.TenantID, anchor objectmodel.AnchorKind, ref [16]byte) ([]objectmodel.Attachment, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var matched []objectmodel.Attachment
	for _, rec := range s.attaches {
		if rec.Tenant != tenant || rec.AnchorKind != anchor || rec.AnchorRef != ref || rec.IsDetached {
			continue
		}
		if !seesAttachment(sec, rec) {
			continue
		}
		matched = append(matched, rec)
	}
	sort.Slice(matched, func(i, j int) bool {
		if !matched[i].BoundAt.Equal(matched[j].BoundAt) {
			return matched[i].BoundAt.Before(matched[j].BoundAt)
		}
		return bytes.Compare(matched[i].ID[:], matched[j].ID[:]) < 0
	})
	return matched, nil
}

// InsertTransfer opens one transfer session row; the session's kind must
// already be registered — the foreign key's memory mirror.
func (s *Store) InsertTransfer(ctx context.Context, r persistence.Runner, rec objectmodel.TransferRecord) (objectmodel.TransferRecord, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.TransferRecord{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.TransferRecord{}, err
	}
	if err := guardService(sec); err != nil {
		return objectmodel.TransferRecord{}, err
	}
	if err := guardTenant(sec, rec.Tenant); err != nil {
		return objectmodel.TransferRecord{}, err
	}
	if err := rec.Validate(); err != nil {
		return objectmodel.TransferRecord{}, refusesShape(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.kinds[rec.Kind]; !exists {
		return objectmodel.TransferRecord{}, refusesShape(errShapeKindUnknown)
	}
	if _, exists := s.transfers[rec.ID]; exists {
		return objectmodel.TransferRecord{}, faults.New(faults.CategoryInternal, codeDuplicateRecord, detailDuplicateRecord)
	}
	s.transfers[rec.ID] = rec
	return rec, nil
}

// Transfer loads one session; a foreign tenant's session, a non-service
// actor's question and a missing one are the same ErrTransferNotFound.
func (s *Store) Transfer(ctx context.Context, tenant identity.TenantID, id objectmodel.TransferID) (objectmodel.TransferRecord, error) {
	if err := ctx.Err(); err != nil {
		return objectmodel.TransferRecord{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.TransferRecord{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.transfers[id]
	if !exists || sec.Kind() != identity.KindService || rec.Tenant != tenant || rec.Tenant != sec.Tenant() {
		return objectmodel.TransferRecord{}, objectmodel.ErrTransferNotFound
	}
	return rec, nil
}

// SetTransferState records the session's state, fenced on the expected
// current state: a stale transition — including a committed session
// re-presented with contradicting facts, and a session invisible to the
// caller, which can present no fence at all — is ErrTransferState, the
// conditional update's zero-row answer.
func (s *Store) SetTransferState(ctx context.Context, r persistence.Runner, tenant identity.TenantID, id objectmodel.TransferID, from, to objectmodel.TransferState, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	if err := guardService(sec); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.transfers[id]
	if !exists || rec.Tenant != tenant || rec.Tenant != sec.Tenant() || rec.State != from {
		return objectmodel.ErrTransferState
	}
	if !to.Valid() {
		return refusesShape(errShapeTransferState)
	}
	rec.State = to
	rec.UpdatedAt = at
	s.transfers[id] = rec
	return nil
}

// ExpiredStagingTransfers returns the tenant's staging sessions strictly
// past the cutoff, oldest expiry first: the reconciliation sweeper's
// candidates. A non-positive limit returns every candidate, and the
// transfer table answers service actors only.
func (s *Store) ExpiredStagingTransfers(ctx context.Context, tenant identity.TenantID, before time.Time, limit int) ([]objectmodel.TransferRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sec.Kind() != identity.KindService || tenant != sec.Tenant() {
		return nil, nil
	}
	var matched []objectmodel.TransferRecord
	for _, rec := range s.transfers {
		if rec.Tenant != tenant || rec.State != objectmodel.TransferStaging || !rec.StagingExpiresAt.Before(before) {
			continue
		}
		matched = append(matched, rec)
	}
	sort.Slice(matched, func(i, j int) bool {
		if !matched[i].StagingExpiresAt.Equal(matched[j].StagingExpiresAt) {
			return matched[i].StagingExpiresAt.Before(matched[j].StagingExpiresAt)
		}
		return bytes.Compare(matched[i].ID[:], matched[j].ID[:]) < 0
	})
	if limit > 0 && len(matched) > limit {
		matched = matched[:limit]
	}
	return matched, nil
}

// InsertIntegrityCheck appends one integrity-check row; the integrity table
// answers service actors only, on the write surface as everywhere else.
// LockTenant is the quota-serialization no-op: the memory store's own mutex
// already serializes every writer, so the advisory lock the PostgreSQL store
// takes has nothing left to order here.
func (s *Store) LockTenant(ctx context.Context, r persistence.Runner, tenant identity.TenantID) error {
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	return guardTenant(sec, tenant)
}

func (s *Store) InsertIntegrityCheck(ctx context.Context, r persistence.Runner, rec objectmodel.IntegrityCheck) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	if err := guardService(sec); err != nil {
		return err
	}
	if err := guardTenant(sec, rec.Tenant); err != nil {
		return err
	}
	if err := rec.Validate(); err != nil {
		return refusesShape(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.checks[rec.ID]; exists {
		return faults.New(faults.CategoryInternal, codeDuplicateRecord, detailDuplicateRecord)
	}
	s.checks[rec.ID] = rec
	return nil
}
