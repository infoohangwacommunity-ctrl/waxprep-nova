package datalifecycle

// Datalifecycle fault codes, fixed technical identifiers (the LIFECYCLE-*
// domain, decision D-list of the Stage 08 research Part 16). Details are
// fixed technical sentences that never carry content, credentials or
// policy document text.
const (
	codePolicyInvalid   = "LIFECYCLE-POLICY-INVALID"
	codePolicyInactive  = "LIFECYCLE-POLICY-INACTIVE"
	codeTransitionBad   = "LIFECYCLE-TRANSITION-INVALID"
	codeStateConflict   = "LIFECYCLE-STATE-CONFLICT"
	codeRetentionFloor  = "LIFECYCLE-RETENTION-FLOOR"
	codeKindUnknown     = "LIFECYCLE-KIND-UNKNOWN"
	codeKindDeprecated  = "LIFECYCLE-KIND-DEPRECATED"
	codeLineageMissing  = "LIFECYCLE-LINEAGE-UNRESOLVED"
	codeSequenceGap     = "LIFECYCLE-SEQUENCE-GAP"
	codeEventReserved   = "LIFECYCLE-EVENT-RESERVED"
	codeRecordUnknown   = "LIFECYCLE-RECORD-UNKNOWN"
	codeNilSettings     = "LIFECYCLE-NIL-SETTINGS"
	codeNilScope        = "LIFECYCLE-NIL-SCOPE"
	codeNilLogger       = "LIFECYCLE-NIL-LOGGER"
	codeNilPool         = "LIFECYCLE-NIL-POOL"
	codeNilMeter        = "LIFECYCLE-NIL-METER"
	codeNilStore        = "LIFECYCLE-NIL-STORE"
	codeNilDecider      = "LIFECYCLE-NIL-DECIDER"
	codeDenied          = "LIFECYCLE-DENIED"
	codeNilNow          = "LIFECYCLE-NIL-NOW"
	codeStartState      = "LIFECYCLE-START-STATE"
	codeDocumentMalform = "LIFECYCLE-DOCUMENT-MALFORMED"
)

// Fixed detail sentences. A policy document's contents, a payload's bytes,
// an object's kind — none of it ever reaches a detail.
const (
	detailPolicyInvalid     = "the policy document does not carry the declared contract's shape"
	detailPolicyInactive    = "the policy is not in force for the decision"
	detailTransitionBad     = "the state machine refuses the transition"
	detailStateConflict     = "a concurrent transition won; re-evaluate and retry"
	detailRetentionFloor    = "the policy expires below the retention class floor; floors bind everyone"
	detailKindUnknown       = "no kind is registered with the slug"
	detailKindDeprecated    = "the kind is deprecated and refuses new writes"
	detailLineageMissing    = "a declared lineage input does not resolve"
	detailSequenceGap       = "the per-object event sequence broke; the gap is repaired before the log grows"
	detailEventReserved     = "the event type belongs to a vocabulary member no shipped code path may emit"
	detailRecordUnknown     = "no lifecycle record is visible with the identity"
	detailNilSettings       = "the datalifecycle settings are missing"
	detailNilScope          = "the datalifecycle secrets scope is missing"
	detailNilLogger         = "the datalifecycle logger is missing"
	detailNilPool           = "the datalifecycle persistence pool is missing"
	detailNilMeter          = "the datalifecycle meter is missing"
	detailNilStore          = "the datalifecycle store is missing"
	detailNilDecider        = "the datalifecycle authorization capability is missing"
	detailDenied            = "the security context is not permitted this operation"
	detailNilNow            = "the datalifecycle clock is missing"
	detailStartState        = "the datalifecycle service is in the wrong start state"
	detailDocumentMalform   = "the serialized document is not the well-formed shape the contract declares"
	detailStagingGraceFloor = "the staging grace is below the transient retention class floor; floors bind everyone"
)

// Log event names for the sweep's gauge-read failures: loud, never fatal.
// outcomeNone is the report's no-fact-yet token, a technical value.
const (
	eventDepthReadFailed = "datalifecycle_event_log_depth_read_failed"
	eventStaleReadFailed = "datalifecycle_stale_derived_read_failed"
	eventQuarantineSkip  = "datalifecycle_object_quarantine_skipped"
	eventTierFailed      = "datalifecycle_blob_tier_failed"
	outcomeNone          = "none"
)

// Telemetry: meter scope and instrument names, snake_case, all constants.
// The instruments arrive with the service batches' telemetry wiring; the
// names are fixed here so the stages that report them and the dashboards
// that read them cannot drift apart.
const (
	// MeterScope is the datalifecycle's meter scope.
	MeterScope = "waxprep/datalifecycle"

	metricTransitionsApplied  = "waxprep_datalifecycle_transitions_applied"
	metricSweepLagSeconds     = "waxprep_datalifecycle_sweep_lag_seconds"
	metricPolicyEvaluations   = "waxprep_datalifecycle_policy_evaluations"
	metricStaleDerivedObjects = "waxprep_datalifecycle_stale_derived_objects"
	metricEventsAppended      = "waxprep_datalifecycle_events_appended"
	metricEventLogDepth       = "waxprep_datalifecycle_event_log_depth"

	attrFrom = "from"
	attrTo   = "to"

	eventSweepApplied = "datalifecycle_transition_applied"
	eventDrillRecord  = "datalifecycle_drill_recorded"
)

// Service fault codes and details (the behavior layer's additions).
const (
	codeNoContext       = "LIFECYCLE-NO-CONTEXT"
	codeWrongTenant     = "LIFECYCLE-WRONG-TENANT"
	codeSettingsInvalid = "LIFECYCLE-INVALID-SETTINGS"
	codeNilObjects      = "LIFECYCLE-NIL-OBJECTSTORE"
	codeInstrumentInit  = "LIFECYCLE-INSTRUMENT-INIT"
)

// Service fault details, fixed technical sentences.
const (
	detailNoContext       = "the operation requires a security context"
	detailWrongTenant     = "the requested tenant does not match the security context"
	detailSettingsInvalid = "the data lifecycle settings are incomplete or invalid"
	detailNilObjects      = "the data lifecycle objectstore is missing"
	detailInstrumentInit  = "the data lifecycle instruments could not be created"
	detailNotStarted      = "data lifecycle service not started"
	detailStarted         = "the lifecycle store is constructed and the sweeps are armed"
)
