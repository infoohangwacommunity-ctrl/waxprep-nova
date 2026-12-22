package jobs

import "time"

// Fault codes the engine emits, part of the repository's stable technical
// vocabulary inside the JOBS-* taxonomy. A code names the exact problem; the
// category carries the operational classification.
const (
	codeUnknownKind      = "JOBS-UNKNOWN-KIND"
	codeEnqueueInvalid   = "JOBS-ENQUEUE-INVALID"
	codeInvalidOption    = "JOBS-INVALID-OPTION"
	codeNilStore         = "JOBS-NIL-STORE"
	codeNilRegistry      = "JOBS-NIL-REGISTRY"
	codeNilLogger        = "JOBS-NIL-LOGGER"
	codeNilMeter         = "JOBS-NIL-METER"
	codeInstrumentInit   = "JOBS-INSTRUMENT-INIT"
	codeStartState       = "JOBS-START-STATE"
	codePayloadDecode    = "JOBS-PAYLOAD-DECODE"
	codeExpired          = "JOBS-EXPIRED"
	codeSnoozeLimit      = "JOBS-SNOOZE-LIMIT"
	codeSnoozeInvalid    = "JOBS-SNOOZE-INVALID"
	codeUnclassified     = "JOBS-UNCLASSIFIED"
	codeInvalidResult    = "JOBS-INVALID-RESULT"
	codeRunTimeout       = "JOBS-TIMEOUT"
	codeStoreInteraction = "JOBS-STORE-INTERACTION"
)

// Fault details, fixed technical strings that never carry values, payload
// bytes or error text.
const (
	detailUnknownKind      = "a job was addressed by a kind the engine does not have registered"
	detailEnqueueInvalid   = "an enqueue request must name when the job runs; a zero run time cannot be scheduled"
	detailInvalidOption    = "an engine option injected a missing value"
	detailNilStore         = "the engine requires a job store; it consumes the store contract and owns no persistence"
	detailNilRegistry      = "the engine requires the job-kind registry; the kinds are frozen at construction"
	detailNilLogger        = "an engine logger is required; the engine logs through the shared constructed logger"
	detailNilMeter         = "an engine telemetry meter is required; telemetry wiring is not optional"
	detailInstrumentInit   = "the job engine's telemetry instruments could not be created"
	detailStartState       = "start was called on an engine that already started or was stopped"
	detailPayloadDecode    = "the stored payload could not be decoded; a payload no version can read is a permanent fault"
	detailExpired          = "the job passed its deadline before a run could still be useful"
	detailSnoozeLimit      = "the job snoozed more times in a row than the limit allows"
	detailSnoozeInvalid    = "a snooze must name a positive delay; a zero delay cannot be scheduled"
	detailUnclassified     = "the fault carried no stable classification; unclassified failures are not retried"
	detailInvalidResult    = "a handler returned a result with no verdict and no fault; the run cannot be judged"
	detailRunTimeout       = "the kind's run timeout expired"
	detailStoreInteraction = "a job store interaction failed"
)

// Report details, fixed technical strings for the readiness verdicts.
const (
	detailReportNotStarted   = "engine not started"
	detailReportStopping     = "engine stopping"
	detailReportLoopsStopped = "engine loops are not running"
	detailReportStoreFailed  = "a job store interaction failed"
	detailReportReady        = "engine running and the job store is healthy"
)

// Operational event names, carried in the logger's event slot. They are
// fixed technical identifiers, declared once so the engine's tests assert on
// the same constants.
const (
	eventEngineStarted        = "jobs engine started"
	eventEngineStopped        = "jobs engine stopped"
	eventClaimFailed          = "jobs claim failed"
	eventDepthRefreshFailed   = "jobs depth refresh failed"
	eventRecoveryFailed       = "jobs recovery pass failed"
	eventMaintenanceFailed    = "jobs maintenance enqueue failed"
	eventRunCompleted         = "jobs run completed"
	eventRunFaulted           = "jobs run faulted"
	eventCompletionFailed     = "jobs completion failed"
	eventCompletionConflicted = "jobs completion fenced out"
	eventLostLease            = "jobs run lost its lease"
	eventClaimReleased        = "jobs claim released for shutdown"
	eventStopAbandoned        = "jobs stop abandoned running handlers"
)

// Log-attribute keys of the engine's events, snake_case.
const (
	attrKind   = "kind"
	attrQueue  = "queue"
	attrCode   = "code"
	attrFault  = "fault"
	attrCount  = "count"
	attrSlots  = "slots"
	attrQueues = "queues"
	attrWorker = "worker"
)

// The engine's telemetry vocabulary: instrument names, units, descriptions,
// attribute keys and the one fixed attribute value class. Names are the
// stable contract the dashboards read; the attribute values are the fixed
// attempt-outcome tokens, never payload or student data.
const (
	metricNameQueueDepth    = "waxprep_jobs_queue_depth"
	metricNameOldestWait    = "waxprep_jobs_oldest_wait_duration"
	metricNameRunDuration   = "waxprep_jobs_run_duration"
	metricNameAttemptsTotal = "waxprep_jobs_attempts_total"
	metricNameLostLeases    = "waxprep_jobs_lost_leases_total"
	metricNameUncertain     = "waxprep_jobs_uncertain_total"

	metricUnitOne    = "1"
	metricUnitSecond = "s"

	metricAttrQueue   = "queue"
	metricAttrOutcome = "outcome"

	descQueueDepth    = "number of pending jobs in the queue"
	descOldestWait    = "seconds the oldest pending job in the queue has waited"
	descRunDuration   = "seconds one handler run took"
	descAttemptsTotal = "job attempts recorded per outcome"
	descLostLeases    = "job runs abandoned because their lease was lost"
	descUncertain     = "jobs moved to uncertain by lease recovery"
)

// The maintenance job's fixed technical envelope: the idempotency key under
// which the engine's own housekeeping job is absorbed between intervals, the
// payload version and the empty JSON payload every registered maintenance
// decoder must accept.
const (
	maintenanceIdempotencyKey = "maintenance"
	maintenancePayloadVersion = 1
	maintenancePayloadJSON    = "{}"
)

// traceParentHeader is the W3C trace-context header name, the fixed technical
// token the propagator carries the parent span in. It is a named constant so
// the capture and the extraction read the same declaration.
const traceParentHeader = "traceparent"

// backoffShiftCeiling bounds the retry-backoff exponent: beyond this shift the
// base has certainly outgrown the cap, so the cap wins without risking an
// integer overflow in the growth.
const backoffShiftCeiling = 62

// stopWaitFloor is the minimum final wait Stop gives its loops when the caller
// provided no deadline: the loops only need a heartbeat tick to notice the
// cancelled root, and workers still stuck after it are abandoned by design.
const stopWaitFloor = 1 * time.Second
