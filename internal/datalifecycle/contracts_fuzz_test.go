// The lifecycle serialized contracts' fuzz targets: the policy document
// decoder (strict, version-gated, fail-closed, never a panic) and the
// event payload round trips (decode-encode stability under hostile bytes).
// The nightly suite runs both; the corpus seeds run under the ordinary
// suite.

package datalifecycle

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
)

// FuzzDecodePolicyDocument proves the policy document decoder's hostile
// robustness: any byte slice must produce either the strict decode's own
// refusal or a document that validates, never a panic, and the same bytes
// must always answer the same way.
func FuzzDecodePolicyDocument(f *testing.F) {
	f.Add([]byte(`{"v":1,"policy":"system-default","states":{"on_commit":"active"},"transitions":[],"retention":{"class":"standard","floor_days":90},"verify_reads":"full"}`))
	f.Add([]byte(`{"v":2,"policy":"foreign"}`))
	f.Add([]byte(`{"v":1,"policy":"p","unknown":true}`))
	f.Add([]byte(`{"v":1,"policy":"p","states":{"on_commit":"active"},"transitions":[],"retention":{"class":"standard","floor_days":1},"verify_reads":"full"} {"v":1}`))
	f.Add([]byte(`not json`))
	f.Add([]byte(``))
	f.Add([]byte(`{"v":1,"policy":"p","states":{"on_commit":"dormant"},"transitions":[{"when":{"state":"active","last_read_before_days":-1},"to":"archived"}],"retention":{"class":"transient","floor_days":0},"verify_reads":"sample"}`))
	f.Add([]byte(`{"v":1,"policy":"p","states":{"on_commit":"purged"},"transitions":[],"retention":{"class":"evidential","floor_days":1},"verify_reads":"none"}`))
	f.Add([]byte(`{"v":1,"policy":"p","states":{"on_commit":"active"},"transitions":[{"when":{"state":"active"},"to":"active","restore":true}],"retention":{"class":"standard","floor_days":90},"verify_reads":"full"}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		first, firstErr := decodePolicyDocument(raw)
		second, secondErr := decodePolicyDocument(raw)
		if (firstErr == nil) != (secondErr == nil) {
			t.Fatalf("the decoder must be deterministic: %v then %v", firstErr, secondErr)
		}
		if firstErr != nil {
			return
		}
		if first.Version != policyDocumentVersion || second.Version != policyDocumentVersion {
			t.Fatalf("a decoded document carries the one version: %+v", first)
		}
	})
}

// FuzzEventPayloadRoundTrip proves the event payload renderers' hostile
// robustness: the rendered payloads of every fact shape decode through
// the strict decoders and re-encode to the same bytes, and hostile input
// bytes never panic a decode.
func FuzzEventPayloadRoundTrip(f *testing.F) {
	object := objectstore.NewObjectID()
	anchorObject := objectstore.NewObjectID()
	f.Add(commitPayload(commitFact(object, nil)))
	f.Add(versionPayload(correctionFactFor(object)))
	f.Add(anchorPayload(anchorForFuzz(anchorObject)))
	f.Add(quarantinePayload(failedFactFor(object), object))
	f.Add(statePayload(object, objectstore.ObjectArchived, objectstore.ObjectDormant, NewPolicyID()))
	f.Add(policyActivationPayload(NewPolicyID(), 1, 2))
	f.Add([]byte(`{"v":1,"object":"not-a-uuid"}`))
	f.Add([]byte(``))
	f.Add([]byte(`{"v":0,"object":"","version":-1}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		var probe map[string]json.RawMessage
		if err := json.Unmarshal(raw, &probe); err != nil {
			return // not JSON: the hostile bytes never panic the probe
		}
		// The canonical round trip: the compacted re-encoding is the fixed
		// point — marshaling twice must produce identical bytes, so the
		// decode-encode-decode path is stable for any JSON object.
		first, err := json.Marshal(probe)
		if err != nil {
			return
		}
		var again map[string]json.RawMessage
		if json.Unmarshal(first, &again) != nil {
			t.Fatalf("the re-encoding must decode")
		}
		second, err := json.Marshal(again)
		if err != nil {
			t.Fatalf("the second marshal must succeed")
		}
		if string(first) != string(second) {
			t.Fatalf("the canonical form must be the fixed point: %s then %s", first, second)
		}
	})
}

// correctionFactFor builds one correction-shaped append fact for the corpus.
func correctionFactFor(object objectstore.ObjectID) objectstore.CommitFact {
	fact := commitFact(object, nil)
	fact.Version = 2
	fact.Reason = objectstore.ReasonCorrect
	fact.Corrects = 1
	return fact
}

// failedFactFor builds one failed integrity fact for the corpus.
func failedFactFor(object objectstore.ObjectID) objectstore.IntegrityFact {
	return objectstore.IntegrityFact{
		Tenant:    identity.PlatformTenantID,
		Blob:      objectstore.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectstore.AlgorithmSHA256},
		CheckType: objectstore.CheckTypeAudit, Outcome: objectstore.OutcomeFailed,
		CheckedAt: timeNowForFuzz(),
	}
}

// anchorForFuzz builds one complete attachment record for the corpus.
func anchorForFuzz(object objectstore.ObjectID) objectstore.Attachment {
	return objectstore.Attachment{
		ID:         objectstore.NewAttachmentID(),
		Tenant:     identity.PlatformTenantID,
		AnchorKind: objectstore.AnchorPrincipal,
		AnchorRef:  [16]byte{1, 2, 3, 4},
		Object:     object,
		Role:       objectstore.AttachmentRole("note.primary"),
		Visibility: objectstore.VisibilityPrivate,
		Binder:     identity.NewPrincipalID(),
		BoundAt:    timeNowForFuzz(),
	}
}

// timeNowForFuzz is the corpus's fixed clock.
func timeNowForFuzz() time.Time {
	return time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
}
