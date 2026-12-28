package objectmodel

import "regexp"

// The vocabularies below follow the house pattern: closed named types with
// a fixed constant set and a Valid() switch. Values are added by owner
// decision with a migration and a review, never assembled from strings, and
// reserved values exist with reserved-marker doc comments so the deferred
// stages compose the contract instead of inventing a synonym. The review
// round proves that no shipped code path emits a reserved value.

// HashAlgorithm names one content-hash algorithm. SHA-256 is the only
// shipped value; a future migration is a new value, not a schema change,
// because the algorithm is recorded per blob.
type HashAlgorithm string

// AlgorithmSHA256 is the SHA-256 content-address algorithm (decision D6:
// standard library, cryptographically sound, universally tooled).
const AlgorithmSHA256 HashAlgorithm = "sha-256"

// Valid reports whether the value belongs to the vocabulary.
func (a HashAlgorithm) Valid() bool {
	switch a {
	case AlgorithmSHA256:
		return true
	}
	return false
}

// BlobState names one blob row's state in the substrate.
type BlobState string

// The shipped blob states: available bytes, quarantined bytes (integrity
// doubt), and the orphan class (a reference count of zero — housekeeping's
// classification, never data, and never deleted in this stage).
const (
	BlobAvailable   BlobState = "available"
	BlobQuarantined BlobState = "quarantined"
	BlobOrphaned    BlobState = "orphaned"
)

// The reserved blob states. Reserved: the deferred deletion stage's
// vocabulary; set by no shipped code path — the database CHECK does not
// accept them, and the review round proves it.
const (
	// BlobPurgePending is reserved: a blob selected for purging by the
	// deferred deletion stage.
	BlobPurgePending BlobState = "purge_pending"
	// BlobPurged is reserved: a blob whose bytes the deferred deletion
	// stage reclaimed.
	BlobPurged BlobState = "purged"
)

// Valid reports whether the value belongs to the vocabulary.
func (s BlobState) Valid() bool {
	switch s {
	case BlobAvailable, BlobQuarantined, BlobOrphaned, BlobPurgePending, BlobPurged:
		return true
	}
	return false
}

// Shipped reports whether the value is one the shipped code paths may set.
// Reserved values are vocabulary members but never emitted: a store write
// carrying one is a defect, and the database CHECK refuses it.
func (s BlobState) Shipped() bool {
	switch s {
	case BlobAvailable, BlobQuarantined, BlobOrphaned:
		return true
	}
	return false
}

// ObjectState names one object's lifecycle state in the objectstore's
// projection. The lifecycle engine (internal/datalifecycle) owns the state
// machine, its policies and its transition records; this vocabulary is the
// shared word set both packages — and the database CHECK — agree on.
type ObjectState string

// The shipped object states.
const (
	// ObjectActive is live and immediately servable.
	ObjectActive ObjectState = "active"
	// ObjectDormant is cold but instantly available.
	ObjectDormant ObjectState = "dormant"
	// ObjectArchived is tiered or packed; restore latency is accepted.
	ObjectArchived ObjectState = "archived"
	// ObjectQuarantined refuses byte reads while integrity is in doubt.
	ObjectQuarantined ObjectState = "quarantined"
	// ObjectDetached has all attachments unbound; its retention clock runs.
	ObjectDetached ObjectState = "detached"
)

// The reserved object states. Reserved: the deferred deletion stage and the
// legal-hold decision's vocabulary; set by no shipped code path.
const (
	// ObjectPurgePending is reserved: the deferred deletion stage's
	// selected-for-purge state.
	ObjectPurgePending ObjectState = "purge_pending"
	// ObjectPurged is reserved: the deferred deletion stage's terminal
	// state.
	ObjectPurged ObjectState = "purged"
	// ObjectHeld is reserved: the legal-hold state.
	ObjectHeld ObjectState = "held"
)

// Valid reports whether the value belongs to the vocabulary.
func (s ObjectState) Valid() bool {
	switch s {
	case ObjectActive, ObjectDormant, ObjectArchived, ObjectQuarantined, ObjectDetached,
		ObjectPurgePending, ObjectPurged, ObjectHeld:
		return true
	}
	return false
}

// Shipped reports whether the value is one the shipped code paths may set.
func (s ObjectState) Shipped() bool {
	switch s {
	case ObjectActive, ObjectDormant, ObjectArchived, ObjectQuarantined, ObjectDetached:
		return true
	}
	return false
}

// ServesByteReads reports whether an object in this state may serve its
// bytes. Quarantined and detached refuse; archived may restore-then-serve
// per policy; the reserved states refuse by construction.
func (s ObjectState) ServesByteReads() bool {
	switch s {
	case ObjectActive, ObjectDormant, ObjectArchived:
		return true
	}
	return false
}

// VersionReason names why one object version exists. Bytes are immutable
// and meaning is versioned: an original is never changed, a correction
// appends.
type VersionReason string

// The shipped version reasons.
const (
	ReasonInitial  VersionReason = "initial"
	ReasonRevision VersionReason = "revision"
	ReasonCorrect  VersionReason = "correction"
	ReasonImport   VersionReason = "import"
)

// ReasonRecompute is reserved: Stage 11's re-embedding pipeline appends
// recomputed versions. Reserved: emitted by no shipped code path.
const ReasonRecompute VersionReason = "recompute"

// Valid reports whether the value belongs to the vocabulary.
func (r VersionReason) Valid() bool {
	switch r {
	case ReasonInitial, ReasonRevision, ReasonCorrect, ReasonImport, ReasonRecompute:
		return true
	}
	return false
}

// Shipped reports whether the value is one the shipped code paths may set.
func (r VersionReason) Shipped() bool {
	switch r {
	case ReasonInitial, ReasonRevision, ReasonCorrect, ReasonImport:
		return true
	}
	return false
}

// TransferDirection names which way a transfer session moves bytes.
type TransferDirection string

// The transfer directions.
const (
	TransferUpload   TransferDirection = "upload"
	TransferDownload TransferDirection = "download"
)

// Valid reports whether the value belongs to the vocabulary.
func (d TransferDirection) Valid() bool {
	switch d {
	case TransferUpload, TransferDownload:
		return true
	}
	return false
}

// TransferState names one transfer session's state. Abandoned staging
// sessions are housekeeping, not data: their bytes never became an object.
type TransferState string

// The transfer states.
const (
	TransferStaging   TransferState = "staging"
	TransferCommitted TransferState = "committed"
	TransferAbandoned TransferState = "abandoned"
	TransferFailed    TransferState = "failed"
)

// Valid reports whether the value belongs to the vocabulary.
func (s TransferState) Valid() bool {
	switch s {
	case TransferStaging, TransferCommitted, TransferAbandoned, TransferFailed:
		return true
	}
	return false
}

// KindState names one registered kind's governance state. Deprecation
// refuses new writes and leaves existing objects untouched.
type KindState string

// The kind states.
const (
	KindDraft      KindState = "draft"
	KindActive     KindState = "active"
	KindDeprecated KindState = "deprecated"
)

// Valid reports whether the value belongs to the vocabulary.
func (s KindState) Valid() bool {
	switch s {
	case KindDraft, KindActive, KindDeprecated:
		return true
	}
	return false
}

// AnchorKind names what an attachment's anchor ref identifies. Today the
// vocabulary ships exactly one subject-entity value — principal, the only
// entity that exists — plus the system anchor for platform objects; each
// later stage registers more by owner-approved migration, never by code.
type AnchorKind string

// The anchor kinds.
const (
	AnchorPrincipal AnchorKind = "principal"
	AnchorSystem    AnchorKind = "system"
)

// Valid reports whether the value belongs to the vocabulary.
func (k AnchorKind) Valid() bool {
	switch k {
	case AnchorPrincipal, AnchorSystem:
		return true
	}
	return false
}

// RetentionClass names the retention floor class a kind belongs to. A
// class's floor is the minimum the lifecycle engine refuses to expire
// below; floors bind everyone. Reserved: the evidential class is WORM-grade
// immutability for the knowledge system's evidence chain, a post-deployment
// owner decision.
type RetentionClass string

// The retention classes.
const (
	ClassTransient RetentionClass = "transient"
	ClassBrief     RetentionClass = "brief"
	ClassStandard  RetentionClass = "standard"
	ClassDurable   RetentionClass = "durable"
)

// ClassEvidential is reserved: the WORM-grade retention class; carried by
// no shipped kind, accepted by no shipped code path.
const ClassEvidential RetentionClass = "evidential"

// Valid reports whether the value belongs to the vocabulary.
func (c RetentionClass) Valid() bool {
	switch c {
	case ClassTransient, ClassBrief, ClassStandard, ClassDurable, ClassEvidential:
		return true
	}
	return false
}

// Shipped reports whether the value is one the shipped code paths may set.
func (c RetentionClass) Shipped() bool {
	switch c {
	case ClassTransient, ClassBrief, ClassStandard, ClassDurable:
		return true
	}
	return false
}

// MediaFamily names one sniffed technical content family. The sniffer
// classifies byte prefixes only — magic numbers and byte shape — never
// meaning, and never consults a filename; the family is a constraint
// surface for kind registration, not a content classifier.
type MediaFamily string

// The media families.
const (
	MediaOctetStream MediaFamily = "octet-stream"
	MediaText        MediaFamily = "text"
	MediaImage       MediaFamily = "image"
	MediaAudio       MediaFamily = "audio"
	MediaPDF         MediaFamily = "pdf"
)

// Valid reports whether the value belongs to the vocabulary.
func (f MediaFamily) Valid() bool {
	switch f {
	case MediaOctetStream, MediaText, MediaImage, MediaAudio, MediaPDF:
		return true
	}
	return false
}

// AttachmentVisibility names an attachment's visibility rule. The shipped
// vocabulary is exactly one closed value; later stages widen it by
// owner-approved migration.
type AttachmentVisibility string

// VisibilityPrivate is the one shipped visibility: only the anchor's
// owner and the service surface may resolve the binding.
const VisibilityPrivate AttachmentVisibility = "private"

// Valid reports whether the value belongs to the vocabulary.
func (v AttachmentVisibility) Valid() bool {
	switch v {
	case VisibilityPrivate:
		return true
	}
	return false
}

// StorageClass names one provider-side storage class for tier transitions.
// The economics are the deployment's; the abstraction is the S3 API.
type StorageClass string

// The storage classes the archival step may target.
const (
	StorageClassStandard         StorageClass = "STANDARD"
	StorageClassInfrequentAccess StorageClass = "STANDARD_IA"
	StorageClassGlacier          StorageClass = "GLACIER"
	StorageClassDeepArchive      StorageClass = "DEEP_ARCHIVE"
)

// Valid reports whether the value belongs to the vocabulary.
func (c StorageClass) Valid() bool {
	switch c {
	case StorageClassStandard, StorageClassInfrequentAccess, StorageClassGlacier, StorageClassDeepArchive:
		return true
	}
	return false
}

// kindSlugShape is the kind-slug grammar: lowercase letters, digits and
// dot separators, at least two segments, each one to twenty-four
// characters, starting and ending with a letter or digit. The registry
// validates shape, never meaning — a slug that smuggles a domain word in
// passes the shape rule and remains data, which is exactly the blank check:
// the substrate does not know what the slug means.
var kindSlugShape = regexp.MustCompile(`^[a-z0-9]{1,24}(\.[a-z0-9]{1,24})+$`)

// KindSlug names one registered kind of object. Registered at runtime as
// data by the stages that own the domain (kind-register is
// authorization-gated), never compiled in as tables: the substrate refuses
// to decide what students are.
type KindSlug string

// ValidKindSlug reports whether the slug has the registry's grammar.
func ValidKindSlug(slug KindSlug) bool {
	return kindSlugShape.MatchString(string(slug))
}

// attachmentRoleShape is the attachment-role grammar: the same lowercase
// dot-separated shape as kind slugs. Roles are registered data added by the
// stages that need them; the substrate invents no day-one roles.
var attachmentRoleShape = regexp.MustCompile(`^[a-z0-9]{1,24}(\.[a-z0-9]{1,24})+$`)

// AttachmentRole names an attachment's technical role: what the bound
// object is for the anchor (a future source-document or evidence). Roles
// are data added by owning stages, never a closed substrate vocabulary.
type AttachmentRole string

// ValidAttachmentRole reports whether the role has the registry's grammar.
func ValidAttachmentRole(role AttachmentRole) bool {
	return attachmentRoleShape.MatchString(string(role))
}
