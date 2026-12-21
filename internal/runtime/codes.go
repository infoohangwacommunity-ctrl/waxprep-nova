package runtime

import "time"

// Fault codes emitted by this package, part of the repository's stable
// technical vocabulary. A code names the exact problem; the category carries
// the operational classification.
const (
	codeInvalidLifecycle   = "RUNTIME-INVALID-LIFECYCLE"
	codeNilLogger          = "RUNTIME-NIL-LOGGER"
	codeNilMeter           = "RUNTIME-NIL-METER"
	codeNilComponent       = "RUNTIME-NIL-COMPONENT"
	codeEmptyName          = "RUNTIME-EMPTY-COMPONENT-NAME"
	codeDuplicateComponent = "RUNTIME-DUPLICATE-COMPONENT"
	codeUnknownComponent   = "RUNTIME-UNKNOWN-COMPONENT"
	codeInstrumentInit     = "RUNTIME-INSTRUMENT-INIT"
	codeLateAttach         = "RUNTIME-LATE-ATTACH"
	codeAlreadyRun         = "RUNTIME-ALREADY-RUN"
	codeComponentStart     = "RUNTIME-COMPONENT-START"
	codeComponentNotReady  = "RUNTIME-COMPONENT-NOT-READY"
	codeComponentStop      = "RUNTIME-COMPONENT-STOP"
	codeStopDeadline       = "RUNTIME-STOP-DEADLINE"
	codeProberMissing      = "RUNTIME-PROBER-MISSING"
	codeInvalidAddress     = "RUNTIME-INVALID-HEALTH-ADDRESS"
	codeAlreadyStarted     = "RUNTIME-ALREADY-STARTED"
	codePortBindFailed     = "PORT-BIND-FAILED"
	codeHealthDrain        = "RUNTIME-HEALTH-DRAIN"
)

// Fault details and detail templates. Templates are named constants whose
// operands are filled by the detail helpers in runtime.go, so each sentence
// pattern exists in exactly one place.
const (
	detailBudgetPositive = "lifecycle budgets must be positive; the "
	detailNilLogger      = "runtime options carry no logger"
	detailNilMeter       = "runtime options carry no telemetry meter"
	detailNilComponent   = "runtime was given a nil component"
	detailEmptyName      = "runtime was given a component with an empty name"
	detailInstrumentInit = "runtime telemetry instruments could not be created"
	detailLateAttach     = "component attached after Run started; attach only before Run"
	detailAlreadyRun     = "Run was called more than once on one runtime"

	detailDuplicateComponentTemplate   = "component %s is registered more than once"
	detailUnknownComponentTemplate     = "readiness update for component %s, which is not registered"
	detailStopDeadlineTemplate         = "stop sequence did not return within the stop timeout of %s"
	detailComponentStartFailedTemplate = "component %s failed to start"
	detailComponentNotReadyTemplate    = "component %s started but is not ready"
	detailComponentStopFailedTemplate  = "component %s did not stop cleanly"
	detailSeparator                    = "; "

	detailInvalidAddress = "health address must be a host:port listener address"
	detailProberMissing  = "health service has no prober; Bind must be called before the runtime starts it"
	detailPortBindFailed = "health service cannot bind its listener address"
	detailAlreadyStarted = "health service was started more than once"
	detailHealthNotBound = "health listener is not bound"
	detailHealthBound    = "listener bound on %s"
	detailHealthDrain    = "health service did not drain within its stop budget and its active connections were force-closed"
)

// Operational event names, carried in the logger's event slot. They are
// fixed technical identifiers, declared here once so the runtime and the
// executable's tests assert on the same constants.
const (
	eventStartupComplete     = "startup complete"
	eventShutdownBeginning   = "shutdown beginning"
	eventStopDeadline        = "stop deadline exceeded"
	eventComponentStopFailed = "component stop failed"
	eventReadinessChanged    = "readiness changed"
)

// Log-attribute keys of the runtime's events.
const (
	attrStartupDuration = "startup_duration"
	attrComponentCount  = "component_count"
	attrPhase           = "phase"
	attrDrainTimeout    = "drain_timeout"
	attrStopTimeout     = "stop_timeout"
	attrComponent       = "component"
	attrFault           = "fault"
	attrReady           = "ready"
)

// The runtime's own metric names, units and label vocabulary. The label
// values are the fixed outcome and operation tokens; nothing else is ever
// written to these attributes.
const (
	metricNameStartupDuration  = "waxprep_runtime_startup_duration"
	metricNameShutdownDuration = "waxprep_runtime_shutdown_duration"
	metricNameOperations       = "waxprep_runtime_operations"

	metricUnitSeconds = "s"

	metricAttrOperation = "operation"
	metricAttrOutcome   = "outcome"

	metricOpStartup      = "startup"
	metricOpShutdown     = "shutdown"
	metricOutcomeSuccess = "success"
	metricOutcomeFailure = "failure"

	descStartupDuration  = "seconds the runtime startup phase took"
	descShutdownDuration = "seconds the runtime shutdown phase took"
	descOperations       = "runtime lifecycle operations completed"
)

// healthHeaderTimeout bounds how long the health server waits for one
// request's headers. It is a fixed code-level fact, not a setting: the
// endpoints answer without a request payload, so a client that connects and
// then stalls must not hold a drain hostage.
const healthHeaderTimeout = 5 * time.Second
