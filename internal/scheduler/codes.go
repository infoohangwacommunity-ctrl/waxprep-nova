package scheduler

import "time"

// Fault codes of the scheduler service and its serialized contracts, part of
// the repository's stable technical vocabulary inside the SCHED-* taxonomy. A
// code names the exact problem; the category carries the operational
// classification, and the paired details are fixed technical strings that name
// the defect, never values.
const (
	codeInvalidSettings = "SCHED-INVALID-SETTINGS"

	codeNilStore      = "SCHED-NIL-STORE"
	codeNilDispatcher = "SCHED-NIL-DISPATCHER"
	codeNilLogger     = "SCHED-NIL-LOGGER"
	codeNilMeter      = "SCHED-NIL-METER"

	codeInstrumentInit = "SCHED-INSTRUMENT-INIT"

	codeLimitGap            = "SCHED-LIMIT-GAP"
	codeLimitOwnerSchedules = "SCHED-LIMIT-OWNER-SCHEDULES"
	codeLimitRules          = "SCHED-LIMIT-RULES"
	codeLimitOwnerChanges   = "SCHED-LIMIT-OWNER-CHANGES"
	codeNoFutureRuns        = "SCHED-NO-FUTURE-RUNS"
	codeInstructionEmpty    = "SCHED-INSTRUCTION-EMPTY"

	codePayloadVersion   = "SCHED-PAYLOAD-VERSION"
	codePayloadMalformed = "SCHED-PAYLOAD-MALFORMED"
	codePayloadEncode    = "SCHED-PAYLOAD-ENCODE"

	codeStartState = "SCHED-START-STATE"
	codeIdentifier = "SCHED-IDENTIFIER"
)

// Fault details, fixed technical strings that never carry values, rule-set
// bytes, instructions or error text.
const (
	detailNilStore      = "the scheduler needs a schedule store; it consumes the store contract and owns no persistence"
	detailNilDispatcher = "the scheduler needs a dispatch target; the handoff is the only connection to background execution"
	detailNilLogger     = "a scheduler logger is required; the scheduler logs through the shared constructed logger"
	detailNilMeter      = "a scheduler telemetry meter is required; telemetry wiring is not optional"

	detailInstrumentInit = "the scheduler's telemetry instruments could not be created"

	detailLimitGap            = "the schedule would fire twice within the configured minimum gap"
	detailLimitOwnerSchedules = "the owner already holds the configured maximum of active schedules"
	detailLimitRules          = "the revision carries more rules than the configured maximum"
	detailLimitOwnerChanges   = "the owner already changed schedules the configured maximum of times in the rolling day"
	detailNoFutureRuns        = "the rules produce no future occurrence; a schedule that never fires is refused"
	detailInstructionEmpty    = "the revision carries no instruction; a missing instruction is a model defect, not a schedule"

	detailPayloadVersion   = "the handoff payload's version is not supported"
	detailPayloadMalformed = "the handoff payload is not a valid version 1 payload"
	detailPayloadEncode    = "the handoff payload could not be serialized"

	detailStartState = "start or stop was called on a scheduler service in a state that forbids it"
	detailIdentifier = "a time-ordered record identifier could not be minted"

	detailInvalidOption = "an injected option supplied a missing value"
)

// Report details, fixed technical strings for the readiness verdicts.
const (
	detailReportNotStarted  = "scheduler not started"
	detailReportStopping    = "scheduler stopping"
	detailReportLoopStopped = "scheduler loops are not running"
	detailReportStoreFailed = "a schedule store interaction failed"
	detailReportReady       = "scheduler running and the schedule store is healthy"
)

// Operational event names, carried in the logger's event slot. They are fixed
// technical identifiers, declared once so the service's tests assert on the
// same constants.
const (
	eventServiceStarted        = "scheduler service started"
	eventServiceStopped        = "scheduler service stopped"
	eventStopAbandoned         = "scheduler stop abandoned its loop"
	eventFireFailed            = "scheduler firing pass failed"
	eventRevisionFetchFailed   = "scheduler revision fetch failed"
	eventRulesFailed           = "scheduler rule calculation failed"
	eventFireTransactionFailed = "scheduler firing transaction failed"
	eventOccurrenceMarkFailed  = "scheduler occurrence mark failed"
	eventDispatchFailed        = "scheduler dispatch failed"
	eventActiveTurnFailed      = "scheduler active-turn probe failed"
	eventRecoveryFailed        = "scheduler recovery pass failed"
	eventRecoveryMissing       = "scheduler recovery found no schedule"
)

// Log-attribute keys of the service's events, snake_case. The values carried
// are counts and fixed fault renderings only; no owner, no instruction and no
// rule-set byte ever becomes a log attribute.
const (
	attrCount = "count"
	attrFault = "fault"
)

// The scheduler's telemetry vocabulary: instrument names, units, descriptions
// and attribute keys. The names are the stable contract the dashboards read;
// every attribute value is a fixed technical token from a named constant,
// never payload or student data.
const (
	metricNameLag            = "waxprep_scheduler_lag_duration"
	metricNameOccurrences    = "waxprep_scheduler_occurrences_total"
	metricNameRecoveryPasses = "waxprep_scheduler_recovery_passes_total"

	metricUnitSecond = "s"

	metricAttrOutcome = "outcome"
	metricAttrReason  = "reason"

	descLag            = "seconds between an occurrence's due time and its dispatch"
	descOccurrences    = "schedule occurrences recorded per outcome, with the skip reason on skipped ones"
	descRecoveryPasses = "recovery passes the scheduler completed"
)

// Fixed operational windows and floors. The change cap counts a rolling day.
// The stop wait floor bounds Stop's patience when the caller set no deadline:
// the loop notices the cancelled root immediately, so only a dispatcher that
// ignores its context can outlast it.
const (
	ownerChangeWindow = 24 * time.Hour
	stopWaitFloor     = 1 * time.Second
)
