package datalifecycle

import (
	otelmetric "go.opentelemetry.io/otel/metric"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// dlInstruments holds the datalifecycle's OTel instrument handles; a meter
// that refuses an instrument fails construction.
type dlInstruments struct {
	uploadsCommitted   otelmetric.Int64Counter
	transitionsApplied otelmetric.Int64Counter
	eventsAppended     otelmetric.Int64Counter
	policyEvaluations  otelmetric.Int64Counter
	sweepLag           otelmetric.Float64Gauge
	staleDerived       otelmetric.Int64Gauge
	eventLogDepth      otelmetric.Int64Gauge
}

// newInstruments creates the datalifecycle's instruments under the
// injected meter.
func newInstruments(meter otelmetric.Meter) (*dlInstruments, error) {
	if meter == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilMeter, detailNilMeter)
	}
	uploads, err := meter.Int64Counter("waxprep_datalifecycle_uploads_committed",
		otelmetric.WithUnit("{commit}"), otelmetric.WithDescription("Object commits that entered lifecycle governance."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, detailInstrumentInit)
	}
	transitions, err := meter.Int64Counter("waxprep_datalifecycle_transitions_applied",
		otelmetric.WithUnit("{transition}"), otelmetric.WithDescription("Lifecycle state transitions applied, by from and to state."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, detailInstrumentInit)
	}
	events, err := meter.Int64Counter("waxprep_datalifecycle_events_appended",
		otelmetric.WithUnit("{event}"), otelmetric.WithDescription("Lifecycle events appended to the log."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, detailInstrumentInit)
	}
	lag, err := meter.Float64Gauge("waxprep_datalifecycle_sweep_lag_seconds",
		otelmetric.WithUnit("s"), otelmetric.WithDescription("The sweeper's honesty gauge: due transitions waiting versus applied."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, detailInstrumentInit)
	}
	stale, err := meter.Int64Gauge("waxprep_datalifecycle_stale_derived_objects",
		otelmetric.WithUnit("{object}"), otelmetric.WithDescription("Derived objects with a live invalidated edge; zero means no consumers, not no staleness."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, detailInstrumentInit)
	}
	evaluations, err := meter.Int64Counter("waxprep_datalifecycle_policy_evaluations",
		otelmetric.WithUnit("{evaluation}"), otelmetric.WithDescription("Lifecycle policy resolutions the commit seam evaluated."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, detailInstrumentInit)
	}
	depth, err := meter.Int64Gauge("waxprep_datalifecycle_event_log_depth",
		otelmetric.WithUnit("{event}"), otelmetric.WithDescription("The tenant's event log depth."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, detailInstrumentInit)
	}
	return &dlInstruments{
		uploadsCommitted:   uploads,
		transitionsApplied: transitions,
		eventsAppended:     events,
		policyEvaluations:  evaluations,
		sweepLag:           lag,
		staleDerived:       stale,
		eventLogDepth:      depth,
	}, nil
}
