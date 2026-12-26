package datalifecycle

import (
	"encoding/json"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle/internal/lifecyclemodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
)

// The event payload formats are serialized message contracts: additive
// only, versioned, technical identifiers and values only — never content.
// Each payload is a named struct with json tags so the wire format is the
// struct's own declaration, pinned by the golden tests.

// commitEventPayload is the object.committed payload (version 1).
type commitEventPayload struct {
	Version int    `json:"v"`
	Object  string `json:"object"`
	Number  int    `json:"version"`
	Kind    string `json:"kind"`
	Hash    string `json:"hash"`
	Size    int64  `json:"size"`
	Reason  string `json:"reason"`
	Rule    string `json:"policy"`
}

// versionEventPayload is the object.version.added payload (version 1):
// the appended version's own facts, with the correction pointer present
// exactly when the append is a correction naming the version it corrects.
type versionEventPayload struct {
	Version  int    `json:"v"`
	Object   string `json:"object"`
	Number   int    `json:"version"`
	Kind     string `json:"kind"`
	Hash     string `json:"hash"`
	Size     int64  `json:"size"`
	Reason   string `json:"reason"`
	Corrects int    `json:"corrects_version,omitempty"`
	Rule     string `json:"policy"`
}

// anchorEventPayload is the attachment.bound payload (version 1).
type anchorEventPayload struct {
	Version    string `json:"v"`
	Attachment string `json:"attachment"`
	Anchor     string `json:"anchor"`
	Role       string `json:"role"`
}

// presignEventPayload is the object.presign.issued payload (version 1).
type presignEventPayload struct {
	Version   int    `json:"v"`
	Object    string `json:"object"`
	Number    int    `json:"version"`
	Operation int    `json:"operation"`
	Expires   string `json:"expires"`
}

// quotaEventPayload is the quota.exceeded payload (version 1).
type quotaEventPayload struct {
	Version  int   `json:"v"`
	Declared int64 `json:"declared"`
}

// integrityEventPayload is the integrity rollup payload (version 1).
type integrityEventPayload struct {
	Version int    `json:"v"`
	Hash    string `json:"hash"`
	Check   string `json:"check"`
}

// quarantineEventPayload is the object.quarantined payload (version 1):
// the quarantined object and the failed blob's content address.
type quarantineEventPayload struct {
	Version int    `json:"v"`
	Object  string `json:"object"`
	Hash    string `json:"hash"`
}

// invalidationEventPayload is the derivation.invalidated payload
// (version 1).
type invalidationEventPayload struct {
	Version   int    `json:"v"`
	Derived   string `json:"derived"`
	Input     string `json:"input"`
	Binding   string `json:"binding"`
	Transform string `json:"transform"`
}

// stateEventPayload is the object.state.changed family's payload
// (version 1).
type stateEventPayload struct {
	Version int    `json:"v"`
	Object  string `json:"object"`
	From    string `json:"from"`
	To      string `json:"to"`
	Policy  string `json:"policy"`
}

// policyActivationEventPayload is the policy.activated payload (version 1):
// the policy family and the old and new versions it moved between.
type policyActivationEventPayload struct {
	Version     int    `json:"v"`
	Policy      string `json:"policy"`
	FromVersion int    `json:"from"`
	ToVersion   int    `json:"to"`
}

// restoreEventPayload is the object.restored payload (version 1): the
// object and the states its audited reverse transition moved between.
type restoreEventPayload struct {
	Version int    `json:"v"`
	Object  string `json:"object"`
	From    string `json:"from"`
	To      string `json:"to"`
}

// repairEventPayload is the object.repaired payload (version 1): the
// object whose bytes the provider's own version history repaired, and the
// blob's content address.
type repairEventPayload struct {
	Version int    `json:"v"`
	Object  string `json:"object"`
	Hash    string `json:"hash"`
}

// commitPayload renders the object.committed payload.
func commitPayload(fact objectstore.CommitFact) []byte {
	raw, _ := json.Marshal(commitEventPayload{
		Version: 1, Object: fact.Object.String(), Number: fact.Version,
		Kind: string(fact.Kind), Hash: fact.Blob.Hash.String(), Size: fact.Size,
		Reason: string(fact.Reason), Rule: systemDefaultRule,
	})
	return raw
}

// versionPayload renders the object.version.added payload.
func versionPayload(fact objectstore.CommitFact) []byte {
	raw, _ := json.Marshal(versionEventPayload{
		Version: 1, Object: fact.Object.String(), Number: fact.Version,
		Kind: string(fact.Kind), Hash: fact.Blob.Hash.String(), Size: fact.Size,
		Reason: string(fact.Reason), Corrects: fact.Corrects, Rule: systemDefaultRule,
	})
	return raw
}

// anchorPayload renders one attachment.bound payload.
func anchorPayload(anchor objectstore.Attachment) []byte {
	raw, _ := json.Marshal(anchorEventPayload{
		Version: "1", Attachment: anchor.ID.String(),
		Anchor: string(anchor.AnchorKind), Role: string(anchor.Role),
	})
	return raw
}

// presignPayload renders the object.presign.issued payload.
func presignPayload(fact objectstore.PresignFact) []byte {
	raw, _ := json.Marshal(presignEventPayload{
		Version: 1, Object: fact.Object.String(), Number: fact.Version,
		Operation: int(fact.Operation), Expires: fact.ExpiresAt.UTC().Format(timeFormat),
	})
	return raw
}

// quotaPayload renders the quota.exceeded payload.
func quotaPayload(fact objectstore.QuotaFact) []byte {
	raw, _ := json.Marshal(quotaEventPayload{Version: 1, Declared: fact.DeclaredSize})
	return raw
}

// integrityPayload renders the integrity rollup payload.
func integrityPayload(fact objectstore.IntegrityFact) []byte {
	raw, _ := json.Marshal(integrityEventPayload{
		Version: 1, Hash: fact.Blob.Hash.String(), Check: fact.CheckType,
	})
	return raw
}

// quarantinePayload renders the object.quarantined payload for one citing
// object of the failed blob.
func quarantinePayload(fact objectstore.IntegrityFact, object objectstore.ObjectID) []byte {
	raw, _ := json.Marshal(quarantineEventPayload{
		Version: 1, Object: object.String(), Hash: fact.Blob.Hash.String(),
	})
	return raw
}

// invalidationPayload renders the derivation.invalidated payload.
func invalidationPayload(edge lifecyclemodel.LineageRecord) []byte {
	raw, _ := json.Marshal(invalidationEventPayload{
		Version: 1, Derived: edge.DerivedObject.String(), Input: edge.InputObject.String(),
		Binding: string(edge.BindingMode), Transform: edge.TransformKind,
	})
	return raw
}

// statePayload renders the transition event's payload.
func statePayload(object objectstore.ObjectID, from, to objectstore.ObjectState, policy lifecyclemodel.PolicyID) []byte {
	raw, _ := json.Marshal(stateEventPayload{
		Version: 1, Object: object.String(), From: string(from), To: string(to),
		Policy: policy.String(),
	})
	return raw
}

// policyActivationPayload renders the policy.activated payload.
func policyActivationPayload(id PolicyID, from, to int) []byte {
	raw, _ := json.Marshal(policyActivationEventPayload{
		Version: 1, Policy: id.String(), FromVersion: from, ToVersion: to,
	})
	return raw
}

// restorePayload renders the object.restored payload.
func restorePayload(fact objectstore.RestoreFact) []byte {
	raw, _ := json.Marshal(restoreEventPayload{
		Version: 1, Object: fact.Object.String(), From: string(fact.From), To: string(fact.To),
	})
	return raw
}

// repairPayload renders the object.repaired payload for one citing object
// of the repaired blob.
func repairPayload(object objectstore.ObjectID, blob objectstore.BlobRef) []byte {
	raw, _ := json.Marshal(repairEventPayload{
		Version: 1, Object: object.String(), Hash: blob.Hash.String(),
	})
	return raw
}

// integrityEventType maps an integrity outcome to its rollup event type.
func integrityEventType(outcome string) lifecyclemodel.EventType {
	if outcome == objectstore.OutcomePassed {
		return lifecyclemodel.EventIntegrityVerified
	}
	return lifecyclemodel.EventIntegrityFailed
}

// timeFormat is the one timestamp rendering every payload uses: RFC 3339
// in UTC.
const timeFormat = time.RFC3339
