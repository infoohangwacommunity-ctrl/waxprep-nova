package objectmodel

import (
	"fmt"

	"github.com/google/uuid"
)

// ObjectID identifies one stored object: the logical thing the rest of the
// system sees. It is a time-ordered UUID (version 7) so identifier order
// matches creation order, and so keyset pagination by object identifier is
// stable.
type ObjectID [16]byte

// TransferID identifies one transfer session: the staging record of an
// in-flight upload or download.
type TransferID [16]byte

// AttachmentID identifies one attachment binding between an object and an
// anchor.
type AttachmentID [16]byte

// CheckID identifies one integrity-check pass row.
type CheckID [16]byte

// BlobID identifies one blob row: one tenant's immutable copy of content
// with a particular content address.
type BlobID [16]byte

// KindID identifies one registered object kind row.
type KindID [16]byte

// PolicyID identifies one lifecycle policy row. The policy itself belongs
// to the data lifecycle owner; the kind registry carries the identifier as
// an opaque reference so the default-policy link needs no cross-owner
// foreign key and no cross-owner import.
type PolicyID [16]byte

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id ObjectID) IsZero() bool { return id == ObjectID{} }

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id TransferID) IsZero() bool { return id == TransferID{} }

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id AttachmentID) IsZero() bool { return id == AttachmentID{} }

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id CheckID) IsZero() bool { return id == CheckID{} }

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id BlobID) IsZero() bool { return id == BlobID{} }

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id KindID) IsZero() bool { return id == KindID{} }

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id PolicyID) IsZero() bool { return id == PolicyID{} }

// String renders the object identifier in its canonical UUID form.
func (id ObjectID) String() string { return uuid.UUID(id).String() }

// String renders the transfer identifier in its canonical UUID form.
func (id TransferID) String() string { return uuid.UUID(id).String() }

// String renders the attachment identifier in its canonical UUID form.
func (id AttachmentID) String() string { return uuid.UUID(id).String() }

// String renders the check identifier in its canonical UUID form.
func (id CheckID) String() string { return uuid.UUID(id).String() }

// String renders the blob identifier in its canonical UUID form.
func (id BlobID) String() string { return uuid.UUID(id).String() }

// String renders the kind identifier in its canonical UUID form.
func (id KindID) String() string { return uuid.UUID(id).String() }

// String renders the policy reference in its canonical UUID form.
func (id PolicyID) String() string { return uuid.UUID(id).String() }

// NewObjectID mints a new object identifier. Callers that need a stable
// identity for an existing object must load it from the store instead.
func NewObjectID() ObjectID { return ObjectID(mintUUIDV7("object")) }

// NewTransferID mints a new transfer-session identifier.
func NewTransferID() TransferID { return TransferID(mintUUIDV7("transfer")) }

// NewAttachmentID mints a new attachment identifier.
func NewAttachmentID() AttachmentID { return AttachmentID(mintUUIDV7("attachment")) }

// NewCheckID mints a new integrity-check identifier.
func NewCheckID() CheckID { return CheckID(mintUUIDV7("integrity check")) }

// NewBlobID mints a new blob identifier.
func NewBlobID() BlobID { return BlobID(mintUUIDV7("blob")) }

// NewKindID mints a new kind identifier.
func NewKindID() KindID { return KindID(mintUUIDV7("kind")) }

// ParseObjectID parses an object identifier's canonical string form,
// refusing anything that is not that form rather than guessing.
func ParseObjectID(s string) (ObjectID, error) {
	parsed, err := parseUUID16(s)
	if err != nil {
		return ObjectID{}, fmt.Errorf("objectmodel: not an object identifier: %w", err)
	}
	return ObjectID(parsed), nil
}

// ParseTransferID parses a transfer identifier's canonical string form.
func ParseTransferID(s string) (TransferID, error) {
	parsed, err := parseUUID16(s)
	if err != nil {
		return TransferID{}, fmt.Errorf("objectmodel: not a transfer identifier: %w", err)
	}
	return TransferID(parsed), nil
}

// ParsePolicyID parses a policy reference's canonical string form.
func ParsePolicyID(s string) (PolicyID, error) {
	parsed, err := parseUUID16(s)
	if err != nil {
		return PolicyID{}, fmt.Errorf("objectmodel: not a policy identifier: %w", err)
	}
	return PolicyID(parsed), nil
}

// mintUUIDV7 mints one time-ordered UUID for the identifier kind named by
// what, refusing instead of degrading when the platform's randomness source
// fails: an identifier minted without randomness would be guessable.
func mintUUIDV7(what string) uuid.UUID {
	id, err := uuid.NewV7()
	if err != nil {
		panic(fmt.Sprintf("objectmodel: minting a %s identifier failed: %v", what, err))
	}
	return id
}

// parseUUID16 parses a canonical UUID string into raw bytes.
func parseUUID16(s string) ([16]byte, error) {
	var raw [16]byte
	parsed, err := uuid.Parse(s)
	if err != nil {
		return raw, err
	}
	return parsed, nil
}
