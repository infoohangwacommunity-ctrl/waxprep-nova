package objectstore

import (
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// The re-export wall: consumers code against the objectstore package, never
// the internal tree (the identity re-export discipline).

// Identifier re-exports.
type (
	// ObjectID identifies one stored object (UUIDv7, time-ordered).
	ObjectID = objectmodel.ObjectID
	// TransferID identifies one transfer session.
	TransferID = objectmodel.TransferID
	// AttachmentID identifies one attachment binding.
	AttachmentID = objectmodel.AttachmentID
	// CheckID identifies one integrity-check row.
	CheckID = objectmodel.CheckID
	// BlobID identifies one blob row.
	BlobID = objectmodel.BlobID
	// KindID identifies one registered kind.
	KindID = objectmodel.KindID
	// PolicyID identifies one lifecycle policy; opaque to the objectstore.
	PolicyID = objectmodel.PolicyID
)

// Vocabulary re-exports.
type (
	// HashAlgorithm names one content-hash algorithm.
	HashAlgorithm = objectmodel.HashAlgorithm
	// BlobState names one blob row's state.
	BlobState = objectmodel.BlobState
	// ObjectState names one object's lifecycle state in the projection.
	ObjectState = objectmodel.ObjectState
	// VersionReason names why one version exists.
	VersionReason = objectmodel.VersionReason
	// TransferDirection names which way a session moves bytes.
	TransferDirection = objectmodel.TransferDirection
	// TransferState names one session's state.
	TransferState = objectmodel.TransferState
	// KindState names one registered kind's governance state.
	KindState = objectmodel.KindState
	// AnchorKind names what an anchor reference identifies.
	AnchorKind = objectmodel.AnchorKind
	// RetentionClass names the retention floor class.
	RetentionClass = objectmodel.RetentionClass
	// MediaFamily names one sniffed technical content family.
	MediaFamily = objectmodel.MediaFamily
	// AttachmentVisibility names an attachment's visibility rule.
	AttachmentVisibility = objectmodel.AttachmentVisibility
	// StorageClass names one provider-side storage class.
	StorageClass = objectmodel.StorageClass
	// KindSlug names one registered kind of object.
	KindSlug = objectmodel.KindSlug
	// AttachmentRole names an attachment's technical role.
	AttachmentRole = objectmodel.AttachmentRole
)

// Content-hash and key re-exports.
type (
	// ContentHash is one blob's SHA-256 content address.
	ContentHash = objectmodel.ContentHash
	// BlobRef identifies one blob by its per-tenant dedup identity.
	BlobRef = objectmodel.BlobRef
	// BlobRecord is one blob row.
	BlobRecord = objectmodel.BlobRecord
	// RangeSpec selects one byte range.
	RangeSpec = objectmodel.RangeSpec
	// PresignedURL is one provider-signed transport fact.
	PresignedURL = objectmodel.PresignedURL
)

// Record re-exports.
type (
	// KindRecord is one registered kind.
	KindRecord = objectmodel.KindRecord
	// ObjectRecord is the logical stored thing.
	ObjectRecord = objectmodel.ObjectRecord
	// ObjectVersion is one immutable row in the version chain.
	ObjectVersion = objectmodel.ObjectVersion
	// Attachment is one object-to-anchor binding.
	Attachment = objectmodel.Attachment
	// TransferRecord is one transfer session row.
	TransferRecord = objectmodel.TransferRecord
	// IntegrityCheck is one integrity-check pass row.
	IntegrityCheck = objectmodel.IntegrityCheck
	// TenantUsage is one tenant's storage footprint.
	TenantUsage = objectmodel.TenantUsage
)

// Vocabulary value re-exports.
const (
	AlgorithmSHA256 = objectmodel.AlgorithmSHA256

	BlobAvailable   = objectmodel.BlobAvailable
	BlobQuarantined = objectmodel.BlobQuarantined
	BlobOrphaned    = objectmodel.BlobOrphaned

	ObjectActive      = objectmodel.ObjectActive
	ObjectDormant     = objectmodel.ObjectDormant
	ObjectArchived    = objectmodel.ObjectArchived
	ObjectQuarantined = objectmodel.ObjectQuarantined
	ObjectDetached    = objectmodel.ObjectDetached

	ReasonInitial  = objectmodel.ReasonInitial
	ReasonRevision = objectmodel.ReasonRevision
	ReasonCorrect  = objectmodel.ReasonCorrect
	ReasonImport   = objectmodel.ReasonImport

	TransferUpload    = objectmodel.TransferUpload
	TransferDownload  = objectmodel.TransferDownload
	TransferStaging   = objectmodel.TransferStaging
	TransferCommitted = objectmodel.TransferCommitted
	TransferAbandoned = objectmodel.TransferAbandoned
	TransferFailed    = objectmodel.TransferFailed

	KindDraft      = objectmodel.KindDraft
	KindActive     = objectmodel.KindActive
	KindDeprecated = objectmodel.KindDeprecated

	AnchorPrincipal = objectmodel.AnchorPrincipal
	AnchorSystem    = objectmodel.AnchorSystem

	ClassTransient = objectmodel.ClassTransient
	ClassBrief     = objectmodel.ClassBrief
	ClassStandard  = objectmodel.ClassStandard
	ClassDurable   = objectmodel.ClassDurable

	// ClassEvidential is reserved: the WORM-grade retention class; set by
	// no shipped code path.
	ClassEvidential = objectmodel.ClassEvidential

	MediaOctetStream = objectmodel.MediaOctetStream
	MediaText        = objectmodel.MediaText
	MediaImage       = objectmodel.MediaImage
	MediaAudio       = objectmodel.MediaAudio
	MediaPDF         = objectmodel.MediaPDF

	VisibilityPrivate = objectmodel.VisibilityPrivate

	StorageClassStandard         = objectmodel.StorageClassStandard
	StorageClassInfrequentAccess = objectmodel.StorageClassInfrequentAccess

	CheckTypeIngest = objectmodel.CheckTypeIngest
	CheckTypeRead   = objectmodel.CheckTypeRead
	CheckTypeAudit  = objectmodel.CheckTypeAudit
	CheckTypeRepair = objectmodel.CheckTypeRepair

	OutcomePassed = objectmodel.OutcomePassed
	OutcomeFailed = objectmodel.OutcomeFailed
)

// Sentinel re-exports.
var (
	ErrKindNotFound       = objectmodel.ErrKindNotFound
	ErrKindExists         = objectmodel.ErrKindExists
	ErrObjectNotFound     = objectmodel.ErrObjectNotFound
	ErrVersionNotFound    = objectmodel.ErrVersionNotFound
	ErrVersionStale       = objectmodel.ErrVersionStale
	ErrStateStale         = objectmodel.ErrStateStale
	ErrTransferNotFound   = objectmodel.ErrTransferNotFound
	ErrTransferState      = objectmodel.ErrTransferState
	ErrAttachmentExists   = objectmodel.ErrAttachmentExists
	ErrAttachmentNotFound = objectmodel.ErrAttachmentNotFound
	ErrBlobNotFound       = objectmodel.ErrBlobNotFound
)

// Constructor and helper re-exports.
var (
	NewObjectID      = objectmodel.NewObjectID
	NewTransferID    = objectmodel.NewTransferID
	NewAttachmentID  = objectmodel.NewAttachmentID
	NewCheckID       = objectmodel.NewCheckID
	NewBlobID        = objectmodel.NewBlobID
	NewKindID        = objectmodel.NewKindID
	ParseObjectID    = objectmodel.ParseObjectID
	ParseTransferID  = objectmodel.ParseTransferID
	ParseContentHash = objectmodel.ParseContentHash
)

// ValidKindSlug re-exports the registry's slug grammar.
var ValidKindSlug = objectmodel.ValidKindSlug

// NewPostgresStore re-exports the metadata store constructor the composition
// root connects to the service.
func NewPostgresStore(pool *persistence.Pool) (objectmodel.Store, error) {
	return postgresStore(pool)
}
