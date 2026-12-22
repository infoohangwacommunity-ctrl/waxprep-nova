package scheduler

import "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"

// Fault codes of the handoff payload, the scheduler's serialized message
// contract. The payload carries identifiers and technical values only,
// never student content.
const (
	codePayloadVersion   = "SCHED-PAYLOAD-VERSION"
	detailPayloadVersion = "the handoff payload's version is not supported"

	codePayloadMalformed   = "SCHED-PAYLOAD-MALFORMED"
	detailPayloadMalformed = "the handoff payload is not a valid version 1 payload"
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
// payload.
func EncodeTurnPayloadV1(t Turn) ([]byte, error) {
	return nil, faults.New(faults.CategoryValidation, codePayloadVersion, detailPayloadVersion)
}

// DecodeTurnPayloadV1 parses a version 1 handoff payload back into a turn.
// Any other version or a malformed body is a validation fault.
func DecodeTurnPayloadV1(payload []byte) (Turn, error) {
	return Turn{}, faults.New(faults.CategoryValidation, codePayloadMalformed, detailPayloadMalformed)
}
