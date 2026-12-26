package objectmodel

import (
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
)

// ContentHash is one blob's SHA-256 content address: the value the storage
// key carries and the integrity checks recompute. It is the address of the
// plaintext content (the bytes the system hashes), never of the stored
// envelope bytes, so content-addressed dedup and integrity both refer to
// what was uploaded, not to how it is wrapped at rest.
type ContentHash [32]byte

// String renders the hash in lowercase hex, the one canonical form used in
// storage keys, database rows and audit records.
func (h ContentHash) String() string { return hex.EncodeToString(h[:]) }

// IsZero reports whether the hash is the zero value, which is invalid.
func (h ContentHash) IsZero() bool { return h == ContentHash{} }

// ParseContentHash parses a lowercase-hex SHA-256 value, refusing any other
// length or shape rather than guessing.
func ParseContentHash(s string) (ContentHash, error) {
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw) != 32 {
		return ContentHash{}, fmt.Errorf("objectmodel: not a sha-256 content hash")
	}
	var out ContentHash
	copy(out[:], raw)
	return out, nil
}

// BlobRef identifies one blob by its dedup identity: the tenant, the
// algorithm and the content hash. Dedup is per tenant by law — the same
// bytes committed in two tenants are two blobs with two reference counts,
// so no tenant's bytes are ever shared across the wall.
type BlobRef struct {
	Tenant    identity.TenantID
	Algorithm HashAlgorithm
	Hash      ContentHash
}

// IsZero reports whether the reference is the zero value.
func (r BlobRef) IsZero() bool { return r.Hash.IsZero() }

// Key renders the tenant-prefixed, content-addressed storage key:
// t/<tenant>/b/<algorithm>/<first two hash hex>/<hash hex>. The tenant
// prefix keeps provider-side listing tenant-scoped; the hash is the
// address; the shard prevents million-entry prefixes; keys never carry
// object identifiers, kinds or meaning.
func (r BlobRef) Key() string {
	hexHash := r.Hash.String()
	return fmt.Sprintf("t/%s/b/%s/%s/%s", r.Tenant.String(), string(r.Algorithm), hexHash[:2], hexHash)
}

// ParseBlobKey proves a key's shape and returns its blob reference. A key
// that is not the layout's exact form is refused; this is the read side of
// the provider wall — every provider key the system uses is derived, never
// accepted, from the outside.
func ParseBlobKey(key string) (BlobRef, error) {
	parts := strings.Split(key, "/")
	if len(parts) != 6 || parts[0] != "t" || parts[2] != "b" {
		return BlobRef{}, fmt.Errorf("objectmodel: not a blob storage key")
	}
	tenant, err := uuid.Parse(parts[1])
	if err != nil {
		return BlobRef{}, fmt.Errorf("objectmodel: not a blob storage key")
	}
	algorithmValue := HashAlgorithm(parts[3])
	if !algorithmValue.Valid() {
		return BlobRef{}, fmt.Errorf("objectmodel: not a blob storage key")
	}
	hash, err := ParseContentHash(parts[5])
	if err != nil || parts[4] != parts[5][:2] {
		return BlobRef{}, fmt.Errorf("objectmodel: not a blob storage key")
	}
	return BlobRef{Tenant: identity.TenantID(tenant), Algorithm: algorithmValue, Hash: hash}, nil
}

// BlobRecord is one blob row: one tenant's immutable copy of content with a
// particular content address, its envelope key version, its reference
// count and its verification trail.
type BlobRecord struct {
	ID           BlobID
	Tenant       identity.TenantID
	Algorithm    HashAlgorithm
	Hash         ContentHash
	Size         int64
	ProviderKey  string
	KeyVersion   int
	RefCount     int
	State        BlobState
	FirstSeenAt  time.Time
	LastVerified time.Time
	UpdatedAt    time.Time
}

// Validate proves the record's technical shape: the dedup identity is
// complete, the state is a shipped member, sizes and counts are honest, and
// the key is the reference's own derivation.
func (r BlobRecord) Validate() error {
	if r.ID.IsZero() || r.Tenant.IsZero() || r.Hash.IsZero() {
		return fmt.Errorf("objectmodel: blob record is missing its identity")
	}
	if !r.Algorithm.Valid() {
		return fmt.Errorf("objectmodel: blob record carries an unknown hash algorithm")
	}
	if !r.State.Shipped() {
		return fmt.Errorf("objectmodel: blob record carries a state no shipped code path may set")
	}
	if r.Size < 0 || r.RefCount < 0 || r.KeyVersion < 1 {
		return fmt.Errorf("objectmodel: blob record carries impossible counts")
	}
	if r.ProviderKey != (BlobRef{Tenant: r.Tenant, Algorithm: r.Algorithm, Hash: r.Hash}).Key() {
		return fmt.Errorf("objectmodel: blob record key is not its own content address")
	}
	return nil
}

// KindRecord is one registered kind: the blank check's mechanism. A future
// stage says "this is a conversation transcript" by registering a kind row
// — schema, constraints, default policy, retention class — through the
// authorization-gated interface, and the substrate learns nothing about
// conversations.
type KindRecord struct {
	ID                 KindID
	Kind               KindSlug
	MetadataSchema     []byte
	DeclaredIndexes    []byte
	MaxSizeBytes       int64
	MediaFamilies      []MediaFamily
	MultipartHintBytes int64
	DefaultPolicyID    PolicyID
	RetentionClass     RetentionClass
	State              KindState
	CreatedBy          identity.PrincipalID
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// Validate proves the record's technical shape: the slug has the registry's
// grammar (shape, never meaning), the state and class are shipped members,
// sizes are honest, and the media families belong to the sniffed
// vocabulary.
func (r KindRecord) Validate() error {
	if r.ID.IsZero() {
		return fmt.Errorf("objectmodel: kind record is missing its identifier")
	}
	if !ValidKindSlug(r.Kind) {
		return fmt.Errorf("objectmodel: kind slug does not have the registry grammar")
	}
	if !r.State.Valid() || !r.RetentionClass.Shipped() {
		return fmt.Errorf("objectmodel: kind record carries an unknown state or class")
	}
	if r.MaxSizeBytes < 0 || r.MultipartHintBytes < 0 {
		return fmt.Errorf("objectmodel: kind record carries impossible size ceilings")
	}
	if len(r.MetadataSchema) > 0 {
		if _, err := DecodeMetadataSchema(r.MetadataSchema); err != nil {
			return fmt.Errorf("objectmodel: kind record metadata schema is not the declared shape")
		}
	}
	for _, family := range r.MediaFamilies {
		if !family.Valid() {
			return fmt.Errorf("objectmodel: kind record carries an unknown media family")
		}
	}
	return nil
}

// ObjectRecord is the logical stored thing the rest of the system sees:
// a kind, a tenant, an owner principal (zero for system objects), the
// current lifecycle state in the substrate's projection, and the current
// version number — a projection of the immutable version chain, never a
// separate truth.
type ObjectRecord struct {
	ID             ObjectID
	Tenant         identity.TenantID
	Kind           KindSlug
	Owner          identity.PrincipalID
	State          ObjectState
	CurrentVersion int
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Validate proves the record's technical shape.
func (r ObjectRecord) Validate() error {
	if r.ID.IsZero() || r.Tenant.IsZero() || !ValidKindSlug(r.Kind) {
		return fmt.Errorf("objectmodel: object record is missing its identity or kind")
	}
	if !r.State.Shipped() {
		return fmt.Errorf("objectmodel: object record carries a state no shipped code path may set")
	}
	if r.CurrentVersion < 1 {
		return fmt.Errorf("objectmodel: object record has no current version")
	}
	return nil
}

// ObjectVersion is one immutable row in an object's version chain: the
// (object, number) pair from the scheduler's revisions pattern, binding an
// optional blob (zero hash means a metadata-only version), one metadata
// document, the reason it exists and its provenance. A correction names
// the version it corrects; originals are never changed.
type ObjectVersion struct {
	Object          ObjectID
	Version         int
	Tenant          identity.TenantID
	BlobHash        ContentHash
	Size            int64
	Metadata        []byte
	Reason          VersionReason
	CorrectsVersion int
	Actor           identity.PrincipalID
	Basis           identity.ReasonCode
	Correlation     string
	CreatedAt       time.Time
}

// Validate proves the record's technical shape, including the correction
// coupling: a correction names an earlier version and nothing else does.
func (r ObjectVersion) Validate() error {
	if r.Object.IsZero() || r.Tenant.IsZero() || r.Version < 1 {
		return fmt.Errorf("objectmodel: object version is missing its identity")
	}
	if r.Size < 0 {
		return fmt.Errorf("objectmodel: object version carries an impossible size")
	}
	if !r.Reason.Shipped() {
		return fmt.Errorf("objectmodel: object version carries a reason no shipped code path may set")
	}
	if r.Reason == ReasonCorrect && (r.CorrectsVersion < 1 || r.CorrectsVersion >= r.Version) {
		return fmt.Errorf("objectmodel: a correction must name an earlier version")
	}
	if r.Reason != ReasonCorrect && r.CorrectsVersion != 0 {
		return fmt.Errorf("objectmodel: only a correction names the version it corrects")
	}
	if !r.Basis.Valid() {
		return fmt.Errorf("objectmodel: object version carries an unknown decision basis")
	}
	if r.Actor.IsZero() {
		return fmt.Errorf("objectmodel: object version is missing its actor")
	}
	return nil
}

// Attachment is one binding between an object and an anchor identified by
// (anchor kind, anchor ref): the polymorphic ownership glue, foreign-key
// free against every other owner by design. Detaching closes the binding
// and keeps the history.
type Attachment struct {
	ID           AttachmentID
	Tenant       identity.TenantID
	AnchorKind   AnchorKind
	AnchorRef    [16]byte
	Object       ObjectID
	Role         AttachmentRole
	Visibility   AttachmentVisibility
	Binder       identity.PrincipalID
	BoundAt      time.Time
	DetachedAt   time.Time
	IsDetached   bool
	DetachReason string
}

// Validate proves the record's technical shape.
func (r Attachment) Validate() error {
	if r.ID.IsZero() || r.Tenant.IsZero() || r.Object.IsZero() {
		return fmt.Errorf("objectmodel: attachment is missing its identity")
	}
	if !r.AnchorKind.Valid() || !r.Visibility.Valid() || !ValidAttachmentRole(r.Role) {
		return fmt.Errorf("objectmodel: attachment carries an unknown anchor, role or visibility")
	}
	if r.Binder.IsZero() {
		return fmt.Errorf("objectmodel: attachment is missing its binder")
	}
	return nil
}

// TransferRecord is one transfer session: the staging record of an in-flight
// upload or download, carrying the pre-minted object identifier, the
// provider multipart handle once opened, and the bounded staging expiry the
// reconciliation sweeper honors. This table is the resumability seam: a
// resumable upload is a longer-lived staging session.
type TransferRecord struct {
	ID               TransferID
	Tenant           identity.TenantID
	Kind             KindSlug
	Owner            identity.PrincipalID
	Object           ObjectID
	Direction        TransferDirection
	DeclaredSize     int64
	DeclaredHash     ContentHash
	ProviderUploadID string
	State            TransferState
	StagingExpiresAt time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// Validate proves the record's technical shape.
func (r TransferRecord) Validate() error {
	if r.ID.IsZero() || r.Tenant.IsZero() || r.Object.IsZero() {
		return fmt.Errorf("objectmodel: transfer record is missing its identity")
	}
	if !ValidKindSlug(r.Kind) || !r.Direction.Valid() || !r.State.Valid() {
		return fmt.Errorf("objectmodel: transfer record carries an unknown kind, direction or state")
	}
	if r.DeclaredSize < 0 {
		return fmt.Errorf("objectmodel: transfer record carries an impossible size")
	}
	return nil
}

// IntegrityCheck is one integrity-check pass row: ingest, read, audit or
// repair, its outcome and its checker. Every check is a row — the table's
// own audit trail accumulates for free as traffic flows, because verified
// reads are integrity checks that pay rent.
type IntegrityCheck struct {
	ID        CheckID
	Tenant    identity.TenantID
	Blob      BlobRef
	CheckType string
	Outcome   string
	Checker   identity.PrincipalID
	CheckedAt time.Time
	Detail    string
}

// The check-type vocabulary: fixed technical states, not content.
const (
	CheckTypeIngest = "ingest"
	CheckTypeRead   = "read"
	CheckTypeAudit  = "audit"
	CheckTypeRepair = "repair"
)

// The outcome vocabulary.
const (
	OutcomePassed = "passed"
	OutcomeFailed = "failed"
)

// Validate proves the record's technical shape.
func (r IntegrityCheck) Validate() error {
	if r.ID.IsZero() || r.Tenant.IsZero() || r.Blob.Hash.IsZero() {
		return fmt.Errorf("objectmodel: integrity check is missing its identity")
	}
	switch r.CheckType {
	case CheckTypeIngest, CheckTypeRead, CheckTypeAudit, CheckTypeRepair:
	default:
		return fmt.Errorf("objectmodel: integrity check carries an unknown type")
	}
	switch r.Outcome {
	case OutcomePassed, OutcomeFailed:
	default:
		return fmt.Errorf("objectmodel: integrity check carries an unknown outcome")
	}
	return nil
}

// TenantUsage is one tenant's storage footprint, counted from the blob and
// record tables at quota-check time — never cached, never shared across
// tenants.
type TenantUsage struct {
	Bytes    int64
	Objects  int64
	Versions int64
}
