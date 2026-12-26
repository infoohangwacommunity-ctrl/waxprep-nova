package objectmodel

import (
	"context"
	"errors"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// Store is the objectstore's internal data contract: the table operations
// the service orchestrates, implemented identically by the PostgreSQL store
// and the in-memory store and proven by the shared contract suite. Every
// method requires a security context on the caller's context and receives
// the transaction to run on: the business operation owns the transaction
// (persistence.Runner — the one agreed way a save spans owners), the store
// owns only its own statements.
//
// The contract deliberately contains no deletion operation for object
// content: reference counts reaching zero produce the orphan class, and
// reaping never-committed bytes belongs to exactly the two sanctioned
// destructive call sites. Revocation-shaped changes — attachments detach,
// kinds deprecate, blobs quarantine — are recorded state changes.
type Store interface {
	// RegisterKind inserts one kind row; the slug already existing is
	// ErrKindExists.
	RegisterKind(ctx context.Context, r persistence.Runner, rec KindRecord) (KindRecord, error)

	// Kind loads one kind row by slug; an unknown or slug-shaped-but-absent
	// kind is ErrKindNotFound.
	Kind(ctx context.Context, slug KindSlug) (KindRecord, error)

	// SetKindState records a kind's governance state (deprecation refuses
	// new writes and leaves existing objects untouched).
	SetKindState(ctx context.Context, r persistence.Runner, slug KindSlug, state KindState, at time.Time) error

	// ReferenceBlob inserts one blob row or raises the existing row's
	// reference count, per-tenant dedup by content address, and reports
	// whether the row was created. The increment happens inside the same
	// metadata transaction as the referencing version's commit — a crash
	// can leak an orphan, never a dangling reference.
	ReferenceBlob(ctx context.Context, r persistence.Runner, rec BlobRecord) (BlobRecord, bool, error)

	// Blob loads one blob row by its dedup identity; absence is
	// ErrBlobNotFound.
	Blob(ctx context.Context, ref BlobRef) (BlobRecord, error)

	// ReleaseBlob lowers one blob row's reference count; the count reaching
	// zero is the orphan class — a classification, never a deletion.
	ReleaseBlob(ctx context.Context, r persistence.Runner, ref BlobRef, at time.Time) error

	// SetBlobState records one blob state change (quarantine on doubt,
	// availability after verified repair, the orphan classification).
	SetBlobState(ctx context.Context, r persistence.Runner, ref BlobRef, state BlobState, at time.Time) error

	// TouchBlobVerified stamps one blob's last-verified time: verified
	// reads are integrity checks that pay rent.
	TouchBlobVerified(ctx context.Context, r persistence.Runner, ref BlobRef, at time.Time) error

	// BlobsForAudit returns the tenant's audit sample candidates: available
	// blobs oldest-verified first, bounded by the limit. Age-weighted
	// sampling plus the retention class are the audit's weighting inputs.
	BlobsForAudit(ctx context.Context, tenant identity.TenantID, limit int) ([]BlobRef, error)

	// CountBlobReferences recomputes one blob's reference count from the
	// version rows that cite it — the drift check's ground truth.
	CountBlobReferences(ctx context.Context, tenant identity.TenantID, ref BlobRef) (int, error)

	// TenantUsage counts one tenant's footprint from the blob and record
	// tables for the quota checks.
	TenantUsage(ctx context.Context, tenant identity.TenantID) (TenantUsage, error)

	// CountBlobs counts one tenant's blob rows — the dedup footprint —
	// the footprint gauges' count input.
	CountBlobs(ctx context.Context, tenant identity.TenantID) (int64, error)

	// InsertObject creates one object record with its first version and
	// bindings in one transaction.
	InsertObject(ctx context.Context, r persistence.Runner, object ObjectRecord, version ObjectVersion, bindings []Attachment) (ObjectRecord, error)

	// Object loads one object record; a foreign tenant's object is
	// indistinguishable from a missing one (ErrObjectNotFound).
	Object(ctx context.Context, tenant identity.TenantID, id ObjectID) (ObjectRecord, error)

	// AppendObjectVersion appends one immutable version, fenced on the
	// object's current version number; a stale fence is ErrVersionStale.
	AppendObjectVersion(ctx context.Context, r persistence.Runner, version ObjectVersion, expectedCurrent int) (ObjectRecord, error)

	// ObjectVersion loads one version row; absence is ErrVersionNotFound.
	ObjectVersion(ctx context.Context, tenant identity.TenantID, id ObjectID, number int) (ObjectVersion, error)

	// CurrentVersion loads the object's current version row.
	CurrentVersion(ctx context.Context, tenant identity.TenantID, id ObjectID) (ObjectVersion, error)

	// ListObjectSample returns one bounded sample of the tenant's objects
	// across every kind, oldest-identifier first — the restore drill's
	// sampling read. The table answers service actors only, and a foreign
	// tenant's question sees the same nothing a missing row would show.
	ListObjectSample(ctx context.Context, tenant identity.TenantID, limit int) ([]ObjectRecord, error)

	// ListObjectsByKind returns one kind's objects for the tenant, oldest
	// first, keyset-paginated by the time-ordered object identifier; the
	// exclusive cursor zero starts from the oldest.
	ListObjectsByKind(ctx context.Context, tenant identity.TenantID, slug KindSlug, cursor ObjectID, limit int) ([]ObjectRecord, error)

	// SetObjectState records the object's lifecycle state, fenced on the
	// expected current state; a concurrent transition wins and the loser
	// sees ErrStateStale. The lifecycle engine calls this to project the
	// state machine's verdicts.
	SetObjectState(ctx context.Context, r persistence.Runner, tenant identity.TenantID, id ObjectID, from, to ObjectState, at time.Time) error

	// BindAttachment binds one object to one anchor with a role; a live
	// duplicate is ErrAttachmentExists.
	BindAttachment(ctx context.Context, r persistence.Runner, rec Attachment) (Attachment, error)

	// DetachAttachment closes one live binding with a technical reason;
	// absence is ErrAttachmentNotFound.
	DetachAttachment(ctx context.Context, r persistence.Runner, tenant identity.TenantID, id AttachmentID, reason string, at time.Time) error

	// DetachAllForObject closes every live binding of one object and
	// returns how many: the supersession path.
	DetachAllForObject(ctx context.Context, r persistence.Runner, tenant identity.TenantID, id ObjectID, reason string, at time.Time) (int64, error)

	// AttachmentsByObject lists one object's bindings, detached ones last.
	AttachmentsByObject(ctx context.Context, tenant identity.TenantID, id ObjectID) ([]Attachment, error)

	// AttachmentsByAnchor lists one anchor's live bindings.
	AttachmentsByAnchor(ctx context.Context, tenant identity.TenantID, anchor AnchorKind, ref [16]byte) ([]Attachment, error)

	// ObjectsCitingBlob lists the objects whose versions cite one blob —
	// the integrity fan-out's seed set: the derivations downstream of a
	// quarantined blob are found through the citing objects' live edges,
	// and the distinct object identities are all the fan-out needs.
	ObjectsCitingBlob(ctx context.Context, tenant identity.TenantID, ref BlobRef) ([]ObjectID, error)

	// InsertTransfer opens one transfer session row.
	InsertTransfer(ctx context.Context, r persistence.Runner, rec TransferRecord) (TransferRecord, error)

	// Transfer loads one session; a foreign tenant's session is
	// indistinguishable from a missing one (ErrTransferNotFound).
	Transfer(ctx context.Context, tenant identity.TenantID, id TransferID) (TransferRecord, error)

	// SetTransferState records the session's state; a committed session is
	// immutable and a stale transition is ErrTransferState.
	SetTransferState(ctx context.Context, r persistence.Runner, tenant identity.TenantID, id TransferID, from, to TransferState, at time.Time) error

	// ExpiredStagingTransfers returns the tenant's staging sessions past
	// their expiry, oldest first: the reconciliation sweeper's candidates.
	ExpiredStagingTransfers(ctx context.Context, tenant identity.TenantID, before time.Time, limit int) ([]TransferRecord, error)

	// InsertIntegrityCheck appends one integrity-check row.
	InsertIntegrityCheck(ctx context.Context, r persistence.Runner, rec IntegrityCheck) error

	// LockTenant takes the tenant's quota-serialization lock for the
	// caller's transaction, so concurrent commits count headroom and insert
	// under one order. The PostgreSQL store uses a transaction-scoped
	// advisory lock; the memory store is a no-op because its own mutex
	// already serializes every writer.
	LockTenant(ctx context.Context, r persistence.Runner, tenant identity.TenantID) error
}

// The store sentinels. Absence and refusal are the same answer wherever a
// caller must not learn whether a thing exists: a foreign tenant's object
// is as missing as one that never was.
var (
	// ErrKindNotFound means no kind row carries the slug.
	ErrKindNotFound = errors.New("objectmodel: no kind carries the slug")
	// ErrKindExists means the slug is already registered.
	ErrKindExists = errors.New("objectmodel: the kind is already registered")
	// ErrObjectNotFound means no object row is visible to the caller.
	ErrObjectNotFound = errors.New("objectmodel: no object is visible with the identity")
	// ErrVersionNotFound means no version row exists for the pair.
	ErrVersionNotFound = errors.New("objectmodel: no object version is visible with the identity")
	// ErrVersionStale means the object's current version moved first.
	ErrVersionStale = errors.New("objectmodel: the object's current version moved first")
	// ErrStateStale means the object's state moved first.
	ErrStateStale = errors.New("objectmodel: the object's state moved first")
	// ErrTransferNotFound means no session row is visible to the caller.
	ErrTransferNotFound = errors.New("objectmodel: no transfer session is visible with the identity")
	// ErrTransferState means the session is in the wrong state for the
	// transition, including a committed session re-presented with
	// contradicting facts.
	ErrTransferState = errors.New("objectmodel: the transfer session is in the wrong state")
	// ErrAttachmentExists means a live binding already holds the pair.
	ErrAttachmentExists = errors.New("objectmodel: the live attachment already exists")
	// ErrAttachmentNotFound means no live binding is visible.
	ErrAttachmentNotFound = errors.New("objectmodel: no attachment is visible with the identity")
)
