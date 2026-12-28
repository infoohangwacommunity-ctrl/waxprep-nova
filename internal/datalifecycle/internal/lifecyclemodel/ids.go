package lifecyclemodel

import (
	"fmt"

	"github.com/google/uuid"
)

// EventID identifies one lifecycle event row: the append-only log's primary
// key, a time-ordered UUID (version 7) so identifier order matches time
// order and the consumption cursors page by it stably.
type EventID [16]byte

// PolicyID identifies one lifecycle policy. A policy is a family of version
// rows sharing one identifier; the (id, version) pair is the row's identity.
// The objectstore's kind registry carries an opaque policy reference of the
// same UUID shape; this type is the lifecycle's own.
type PolicyID [16]byte

// LineageEdgeID identifies one lineage edge: the recorded parentage of one
// derived object, closed by supersession and never deleted.
type LineageEdgeID [16]byte

// RecoveryID identifies one recovery record: a backup, restore or drill run.
type RecoveryID [16]byte

// LifecycleRecordID identifies one lifecycle record row: the append-only
// history's one row per state entry — a new state is a new row.
type LifecycleRecordID [16]byte

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id EventID) IsZero() bool { return id == EventID{} }

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id PolicyID) IsZero() bool { return id == PolicyID{} }

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id LineageEdgeID) IsZero() bool { return id == LineageEdgeID{} }

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id RecoveryID) IsZero() bool { return id == RecoveryID{} }

// IsZero reports whether the identifier is the zero value, which is invalid.
func (id LifecycleRecordID) IsZero() bool { return id == LifecycleRecordID{} }

// String renders the event identifier in its canonical UUID form.
func (id EventID) String() string { return uuid.UUID(id).String() }

// String renders the policy identifier in its canonical UUID form.
func (id PolicyID) String() string { return uuid.UUID(id).String() }

// String renders the lineage edge identifier in its canonical UUID form.
func (id LineageEdgeID) String() string { return uuid.UUID(id).String() }

// String renders the recovery identifier in its canonical UUID form.
func (id RecoveryID) String() string { return uuid.UUID(id).String() }

// String renders the lifecycle record identifier in its canonical UUID form.
func (id LifecycleRecordID) String() string { return uuid.UUID(id).String() }

// NewEventID mints a new event identifier.
func NewEventID() EventID { return EventID(mintUUIDV7("event")) }

// NewPolicyID mints a new policy identifier.
func NewPolicyID() PolicyID { return PolicyID(mintUUIDV7("policy")) }

// NewLineageEdgeID mints a new lineage edge identifier.
func NewLineageEdgeID() LineageEdgeID { return LineageEdgeID(mintUUIDV7("lineage edge")) }

// NewRecoveryID mints a new recovery identifier.
func NewRecoveryID() RecoveryID { return RecoveryID(mintUUIDV7("recovery")) }

// NewLifecycleRecordID mints a new lifecycle record identifier.
func NewLifecycleRecordID() LifecycleRecordID {
	return LifecycleRecordID(mintUUIDV7("lifecycle record"))
}

// ParseEventID parses an event identifier's canonical string form, refusing
// anything that is not that form rather than guessing.
func ParseEventID(s string) (EventID, error) {
	parsed, err := parseUUID16(s)
	if err != nil {
		return EventID{}, fmt.Errorf("lifecyclemodel: not an event identifier: %w", err)
	}
	return EventID(parsed), nil
}

// ParsePolicyID parses a policy identifier's canonical string form.
func ParsePolicyID(s string) (PolicyID, error) {
	parsed, err := parseUUID16(s)
	if err != nil {
		return PolicyID{}, fmt.Errorf("lifecyclemodel: not a policy identifier: %w", err)
	}
	return PolicyID(parsed), nil
}

// ParseLineageEdgeID parses a lineage edge identifier's canonical string
// form.
func ParseLineageEdgeID(s string) (LineageEdgeID, error) {
	parsed, err := parseUUID16(s)
	if err != nil {
		return LineageEdgeID{}, fmt.Errorf("lifecyclemodel: not a lineage edge identifier: %w", err)
	}
	return LineageEdgeID(parsed), nil
}

// ParseRecoveryID parses a recovery identifier's canonical string form.
func ParseRecoveryID(s string) (RecoveryID, error) {
	parsed, err := parseUUID16(s)
	if err != nil {
		return RecoveryID{}, fmt.Errorf("lifecyclemodel: not a recovery identifier: %w", err)
	}
	return RecoveryID(parsed), nil
}

// ParseLifecycleRecordID parses a lifecycle record identifier's canonical
// string form.
func ParseLifecycleRecordID(s string) (LifecycleRecordID, error) {
	parsed, err := parseUUID16(s)
	if err != nil {
		return LifecycleRecordID{}, fmt.Errorf("lifecyclemodel: not a lifecycle record identifier: %w", err)
	}
	return LifecycleRecordID(parsed), nil
}

// mintUUIDV7 mints one time-ordered UUID for the identifier kind named by
// what, refusing instead of degrading when the platform's randomness source
// fails: an identifier minted without randomness would be guessable.
func mintUUIDV7(what string) uuid.UUID {
	id, err := uuid.NewV7()
	if err != nil {
		panic(fmt.Sprintf("lifecyclemodel: minting a %s identifier failed: %v", what, err))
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
