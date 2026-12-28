package objectstore

import (
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
)

// ObjectRef identifies one object version: the tenant, the object's
// identifier and the version number, zero meaning the current version. It
// is an identifier, not content — it carries no bytes and no meaning beyond
// which version is named.
type ObjectRef struct {
	Tenant  identity.TenantID
	Object  objectmodel.ObjectID
	Version int
}

// ObjectVersionStat reports one version's technical facts.
type ObjectVersionStat struct {
	Reason          objectmodel.VersionReason
	CorrectsVersion int
	Size            int64
	CreatedAt       time.Time
}

// BlobStat reports one blob's technical facts as the metadata layer sees
// them: the content address, the plaintext size, the state, the envelope
// key version and the last verified time.
type BlobStat struct {
	Hash       objectmodel.ContentHash
	Size       int64
	State      objectmodel.BlobState
	KeyVersion int
	VerifiedAt time.Time
}

// ObjectStat is Stat's answer: identity, meaning and byte facts of one
// version.
type ObjectStat struct {
	Ref     ObjectRef
	Kind    objectmodel.KindSlug
	Owner   identity.PrincipalID
	State   objectmodel.ObjectState
	Version ObjectVersionStat
	Blob    BlobStat
}

// KindQuery bounds one list-by-kind call: the kind, a page size and the
// exclusive cursor (the last object identifier seen; the zero value starts
// from the oldest).
type KindQuery struct {
	Tenant identity.TenantID
	Kind   objectmodel.KindSlug
	Cursor objectmodel.ObjectID
	Limit  int
}

// ObjectSummary is one list entry: identifiers and technical facts, no
// content.
type ObjectSummary struct {
	Ref   ObjectRef
	Kind  objectmodel.KindSlug
	Owner identity.PrincipalID
	State objectmodel.ObjectState
}

// VersionRequest is one appended version: a revision, a correction (naming
// the version it corrects), an import, or a metadata-only change. A zero
// blob reference appends a metadata-only version.
type VersionRequest struct {
	Tenant          identity.TenantID
	Object          objectmodel.ObjectID
	Kind            objectmodel.KindSlug
	Owner           identity.PrincipalID
	Blob            objectmodel.BlobRef
	Size            int64
	Metadata        []byte
	Reason          objectmodel.VersionReason
	CorrectsVersion int
	Basis           identity.ReasonCode
	Correlation     string
}
