package scheduler

import (
	"bytes"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// payloadVersion is the only supported handoff payload version.
const payloadVersion = 1

// TurnPayload is the serialized handoff contract between the scheduler and
// background execution: the identifiers a scheduled tutoring turn needs,
// and nothing else.
type TurnPayload struct {
	// Version selects the payload's encoding; only version 1 exists.
	Version int `json:"v"`
	// ScheduleID and OccurrenceID are the schedule and occurrence the turn
	// belongs to, in the canonical UUID string form.
	ScheduleID   string `json:"schedule_id"`
	OccurrenceID string `json:"occurrence_id"`
	// RevisionNumber is the revision whose instruction the turn carries.
	RevisionNumber int `json:"revision"`
	// Owner names whose turn it is; a technical identifier, not content.
	Owner string `json:"owner"`
	// Due is the planned run instant, RFC 3339 in UTC.
	Due string `json:"due"`
}

// EncodeTurnPayloadV1 renders one turn as the fixed version 1 handoff
// payload. The identifiers travel in the canonical UUID string form and the
// due instant as RFC 3339 in UTC; the turn's concurrency key and the
// revision's instruction never enter the payload — the key is a dispatch-time
// decision the adapter consumes, and the instruction stays behind the
// governed reveal.
func EncodeTurnPayloadV1(t Turn) ([]byte, error) {
	payload := TurnPayload{
		Version:        payloadVersion,
		ScheduleID:     uuid.UUID(t.ScheduleID).String(),
		OccurrenceID:   uuid.UUID(t.OccurrenceID).String(),
		RevisionNumber: t.RevisionNumber,
		Owner:          string(t.Owner),
		Due:            t.Due.UTC().Format(time.RFC3339),
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		// The struct holds only strings and an integer, so a marshal failure
		// is unreachable; failing closed as an internal fault still beats
		// returning a raw serializer error the taxonomy cannot name.
		return nil, faults.Wrap(err, faults.CategoryInternal, codePayloadEncode, detailPayloadEncode)
	}
	return encoded, nil
}

// payloadVersionProbe reads only the version field of a handoff payload, so
// the version gate runs before the strict shape check: a foreign version
// answers with the version fault whatever else its body carries.
type payloadVersionProbe struct {
	Version int `json:"v"`
}

// DecodeTurnPayloadV1 parses a version 1 handoff payload back into a turn.
// Any other version is a version fault; a malformed body — unknown fields,
// trailing data, identifiers that are not UUIDs, or a due instant outside
// RFC 3339 in UTC — is a validation fault.
func DecodeTurnPayloadV1(payload []byte) (Turn, error) {
	var probe payloadVersionProbe
	if err := json.Unmarshal(payload, &probe); err != nil {
		return Turn{}, malformedPayload()
	}
	if probe.Version != payloadVersion {
		return Turn{}, faults.New(faults.CategoryValidation, codePayloadVersion, detailPayloadVersion)
	}
	decoded, err := decodeStrict(payload)
	if err != nil {
		return Turn{}, malformedPayload()
	}
	scheduleID, err := uuid.Parse(decoded.ScheduleID)
	if err != nil {
		return Turn{}, malformedPayload()
	}
	occurrenceID, err := uuid.Parse(decoded.OccurrenceID)
	if err != nil {
		return Turn{}, malformedPayload()
	}
	due, err := time.Parse(time.RFC3339, decoded.Due)
	if err != nil {
		return Turn{}, malformedPayload()
	}
	if _, offset := due.Zone(); offset != 0 {
		// The contract carries UTC instants only; an offset that is not zero
		// is a payload this format never produces.
		return Turn{}, malformedPayload()
	}
	return Turn{
		ScheduleID:     ScheduleID(scheduleID),
		RevisionNumber: decoded.RevisionNumber,
		OccurrenceID:   OccurrenceID(occurrenceID),
		Owner:          OwnerID(decoded.Owner),
		Due:            due.UTC(),
	}, nil
}

// decodeStrict decodes the full payload shape, rejecting unknown fields and
// any bytes after the JSON value: the handoff format is a fixed contract, so
// anything beyond it is malformed rather than data to carry forward.
func decodeStrict(payload []byte) (TurnPayload, error) {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	var decoded TurnPayload
	if err := decoder.Decode(&decoded); err != nil {
		return TurnPayload{}, err
	}
	if decoder.More() {
		return TurnPayload{}, faults.New(faults.CategoryValidation, codePayloadMalformed, detailPayloadMalformed)
	}
	return decoded, nil
}

// malformedPayload builds the malformed-payload validation fault.
func malformedPayload() error {
	return faults.New(faults.CategoryValidation, codePayloadMalformed, detailPayloadMalformed)
}
