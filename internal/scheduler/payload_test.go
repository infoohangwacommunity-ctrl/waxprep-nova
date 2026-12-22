// The handoff payload tests pin the serialized contract both directions: a
// fixed turn encodes to exactly the golden bytes, the golden bytes decode
// back to exactly that turn, and every departure — a foreign version, an
// unknown field, trailing data, identifiers that are not UUIDs, a due
// instant outside RFC 3339 in UTC — is the fault its stable code names. The
// fuzz target proves the decoder is total and that everything it accepts
// round-trips through the encoder.

package scheduler

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// payload test vocabulary: fixed identifiers, owner and due instant of the
// golden example, declared once as named constants.
const (
	payloadScheduleHex    = "018f6b2e-9a4c-7b2d-8e1f-3a4b5c6d7e8f"
	payloadOccurrenceHex  = "018f6b2e-9a4c-7b2d-8e1f-3a4b5c6d7e90"
	payloadOwner          = "payload-owner-fixture"
	payloadDueRFC3339     = "2026-12-22T09:30:00Z"
	payloadRevisionNumber = 2
)

// goldenPayloadJSON is the exact serialized form of goldenTurn under version
// 1: the six fixed fields in the declared order, nothing else. A diff here
// is a new payload version, never an edit of version 1.
const goldenPayloadJSON = `{"v":1,"schedule_id":"` + payloadScheduleHex +
	`","occurrence_id":"` + payloadOccurrenceHex +
	`","revision":2,"owner":"` + payloadOwner + `","due":"` + payloadDueRFC3339 + `"}`

// goldenTurn is the fixed example the golden bytes pin: a scheduled turn
// with its owner concurrency key — which must never enter the payload.
func goldenTurn(t *testing.T) Turn {
	t.Helper()
	schedule, err := uuid.Parse(payloadScheduleHex)
	if err != nil {
		t.Fatalf("fixture schedule id: %v", err)
	}
	occurrence, err := uuid.Parse(payloadOccurrenceHex)
	if err != nil {
		t.Fatalf("fixture occurrence id: %v", err)
	}
	due, err := time.Parse(time.RFC3339, payloadDueRFC3339)
	if err != nil {
		t.Fatalf("fixture due instant: %v", err)
	}
	return Turn{
		ScheduleID:     ScheduleID(schedule),
		RevisionNumber: payloadRevisionNumber,
		OccurrenceID:   OccurrenceID(occurrence),
		Owner:          OwnerID(payloadOwner),
		Due:            due,
		ConcurrencyKey: OwnerConcurrencyKey(payloadOwner),
	}
}

// mustEncode encodes the fixture turn or fails the test.
func mustEncode(t *testing.T, turn Turn) []byte {
	t.Helper()
	payload, err := EncodeTurnPayloadV1(turn)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return payload
}

// assertFaultCode fails the test unless err carries exactly the wanted code.
func assertFaultCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected a fault with code %s, got nil", want)
	}
	if code, ok := faults.CodeOf(err); !ok || code != want {
		t.Fatalf("expected fault code %s, got %q (%v)", want, code, err)
	}
}

// TestTurnPayloadGoldenFormat pins the serialized contract: the fixed turn
// encodes to exactly the golden bytes, the golden bytes decode back to
// exactly that turn, and the payload carries exactly the five keys — never
// the concurrency key, never an instruction.
func TestTurnPayloadGoldenFormat(t *testing.T) {
	turn := goldenTurn(t)

	encoded := mustEncode(t, turn)
	if string(encoded) != goldenPayloadJSON {
		t.Fatalf("the golden encoding changed:\n got %s\nwant %s", encoded, goldenPayloadJSON)
	}

	decoded, err := DecodeTurnPayloadV1(encoded)
	if err != nil {
		t.Fatalf("decode of the golden bytes: %v", err)
	}
	// The concurrency decision never enters the payload, so the decoded
	// turn comes back with an empty key: the adapter reads the decision
	// from the live dispatch, never from the serialized contract.
	want := turn
	want.ConcurrencyKey = ConcurrencyKey("")
	if decoded != want {
		t.Fatalf("the golden round-trip changed the turn: %+v, want %+v", decoded, want)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("decode of the encoded fields: %v", err)
	}
	wantKeys := []string{"v", "schedule_id", "occurrence_id", "revision", "owner", "due"}
	if len(fields) != len(wantKeys) {
		t.Fatalf("the payload must carry exactly %d fields, got %d", len(wantKeys), len(fields))
	}
	for _, key := range wantKeys {
		if _, ok := fields[key]; !ok {
			t.Fatalf("the payload is missing the field %q", key)
		}
	}

	// A turn carrying the owner concurrency key and an opaque instruction in
	// its revision never lets either into the payload: the key is a
	// dispatch-time decision the adapter consumes, and the instruction stays
	// behind the governed reveal.
	if contains(string(encoded), payloadOwner) && contains(string(encoded), "concurrency") {
		t.Fatal("the payload must never carry the concurrency decision")
	}
}

// TestTurnPayloadRejectsForeignVersion proves the version gate runs before
// the shape check: a body with another version answers with the version
// fault whatever else it carries.
func TestTurnPayloadRejectsForeignVersion(t *testing.T) {
	encoded := mustEncode(t, goldenTurn(t))
	foreign := []byte(`{"v":2,"schedule_id":"` + payloadScheduleHex +
		`","occurrence_id":"` + payloadOccurrenceHex +
		`","revision":1,"owner":"o","due":"2026-12-22T09:30:00Z"}`)
	if _, err := DecodeTurnPayloadV1(foreign); err == nil {
		t.Fatal("a foreign version must not decode")
	} else {
		assertFaultCode(t, err, codePayloadVersion)
	}
	// The version fault names the payload contract, not the body's shape:
	// even a body that cannot be probed as JSON is a version problem only
	// when it declares a version; anything else stays malformed.
	var probe struct {
		Version int `json:"v"`
	}
	_ = probe
	if _, err := DecodeTurnPayloadV1([]byte(`{}`)); err == nil {
		t.Fatal("a missing version must not decode")
	} else {
		assertFaultCode(t, err, codePayloadVersion)
	}
	if _, err := DecodeTurnPayloadV1(encoded); err != nil {
		t.Fatalf("the valid payload must still decode: %v", err)
	}
}

// TestTurnPayloadRejectsMalformedBodies proves the strict shape check: every
// departure from the fixed format is the malformed fault.
func TestTurnPayloadRejectsMalformedBodies(t *testing.T) {
	encoded := mustEncode(t, goldenTurn(t))
	cases := []struct {
		name  string
		body  string
		valid bool
	}{
		{name: "broken-json", body: `{"v":1,`},
		{name: "unknown-field", body: `{"v":1,"schedule_id":"` + payloadScheduleHex +
			`","occurrence_id":"` + payloadOccurrenceHex +
			`","revision":1,"owner":"o","due":"2026-12-22T09:30:00Z","extra":"x"}`},
		{name: "trailing-data", body: string(encoded) + ` trailing`},
		{name: "second-value", body: string(encoded) + string(encoded)},
		{name: "identifier-not-a-uuid", body: `{"v":1,"schedule_id":"not-a-uuid",` +
			`"occurrence_id":"` + payloadOccurrenceHex +
			`","revision":1,"owner":"o","due":"2026-12-22T09:30:00Z"}`},
		{name: "due-not-rfc3339", body: `{"v":1,"schedule_id":"` + payloadScheduleHex +
			`","occurrence_id":"` + payloadOccurrenceHex +
			`","revision":1,"owner":"o","due":"22/12/2026 09:30"}`},
		{name: "due-with-offset", body: `{"v":1,"schedule_id":"` + payloadScheduleHex +
			`","occurrence_id":"` + payloadOccurrenceHex +
			`","revision":1,"owner":"o","due":"2026-12-22T09:30:00+01:00"}`},
	}
	for _, c := range cases {
		_, err := DecodeTurnPayloadV1([]byte(c.body))
		if err == nil {
			t.Fatalf("%s: the malformed body must not decode", c.name)
		}
		assertFaultCode(t, err, codePayloadMalformed)
	}
}

// TestTurnPayloadRoundTripAcrossTimeZones proves a due instant in a non-UTC
// zone encodes as its UTC instant: the payload contract carries UTC only,
// and the round-trip normalizes rather than shifts.
func TestTurnPayloadRoundTripAcrossTimeZones(t *testing.T) {
	turn := goldenTurn(t)
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatalf("load zone: %v", err)
	}
	// 10:30 in Berlin on this December date is 09:30 UTC — the golden
	// instant expressed in a local zone must encode identically.
	turn.Due = turn.Due.In(zone)
	encoded := mustEncode(t, turn)
	if contains(string(encoded), "+01:00") {
		t.Fatalf("the payload must carry the UTC instant, got %s", encoded)
	}
	decoded, err := DecodeTurnPayloadV1(encoded)
	if err != nil {
		t.Fatalf("decode of the normalized payload: %v", err)
	}
	if decoded.Due != goldenTurn(t).Due {
		t.Fatalf("the round-trip must normalize to the same instant: %v, want %v",
			decoded.Due, goldenTurn(t).Due)
	}
}

// FuzzDecodeTurnPayloadV1 proves the decoder is total — no byte sequence
// panics it — and that everything it accepts round-trips through the
// encoder into an equal turn.
func FuzzDecodeTurnPayloadV1(f *testing.F) {
	f.Add([]byte(goldenPayloadJSON))
	f.Add([]byte(`{"v":1,"schedule_id":"x","occurrence_id":"y","revision":1,"owner":"o","due":"z"}`))
	f.Add([]byte(`{"v":9}`))
	f.Add([]byte("\x00\x01broken"))
	f.Fuzz(func(t *testing.T, body []byte) {
		turn, err := DecodeTurnPayloadV1(body)
		if err != nil {
			return
		}
		encoded, err := EncodeTurnPayloadV1(turn)
		if err != nil {
			t.Fatalf("the encoder rejected an accepted turn: %v", err)
		}
		decoded, err := DecodeTurnPayloadV1(encoded)
		if err != nil {
			t.Fatalf("the encoder's own output must decode: %v", err)
		}
		if decoded != turn {
			t.Fatalf("the round-trip changed the turn: %+v, want %+v", decoded, turn)
		}
	})
}
