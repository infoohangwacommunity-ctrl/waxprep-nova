package scheduler

import (
	"context"

	otelattribute "go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// occurrenceOutcome is the fixed technical vocabulary the occurrences counter
// is labelled with: dispatched at fire time, skipped with a technical reason,
// or recovered by the recovery pass.
type occurrenceOutcome string

// Occurrence outcomes.
const (
	outcomeDispatched occurrenceOutcome = "dispatched"
	outcomeSkipped    occurrenceOutcome = "skipped"
	outcomeRecovered  occurrenceOutcome = "recovered"
)

// outcomeCount is the size of the fixed occurrence-outcome vocabulary.
const outcomeCount = 3

// outcomeVocabulary is the declared technical type of the fixed occurrence
// outcomes: a distinct named array type, so the vocabulary reads as one
// declared registry rather than an inline list.
type outcomeVocabulary [outcomeCount]occurrenceOutcome

// occurrenceOutcomes returns the fixed outcomes the occurrences counter is
// labelled with.
func occurrenceOutcomes() outcomeVocabulary {
	return outcomeVocabulary{outcomeDispatched, outcomeSkipped, outcomeRecovered}
}

// skipReasonCount is the size of the fixed skip-reason vocabulary.
const skipReasonCount = 3

// skipReasonVocabulary is the declared technical type of the skip reasons the
// occurrences counter labels skipped occurrences with, the same named-constant
// pattern as the outcomes.
type skipReasonVocabulary [skipReasonCount]SkipReason

// occurrenceSkipReasons returns the fixed skip reasons the occurrences
// counter labels skipped occurrences with: the three the firing loop marks.
// The schedule-ended reason is applied inside the stores' completing sweep,
// so it never passes through the service's instruments.
func occurrenceSkipReasons() skipReasonVocabulary {
	return skipReasonVocabulary{SkipUsefulness, SkipDowntime, SkipOverlap}
}

// instruments holds the service's telemetry instruments, created once in
// NewService from the injected meter. Every instrument name, unit,
// description and attribute key is a named constant, and every attribute
// value is a fixed technical token from a named constant; no owner, payload
// byte or instruction ever becomes an attribute value.
type instruments struct {
	lag            otelmetric.Int64Gauge
	occurrences    otelmetric.Int64Counter
	recoveryPasses otelmetric.Int64Counter
	outcomes       map[occurrenceOutcome]otelmetric.MeasurementOption
	skips          map[SkipReason]otelmetric.MeasurementOption
}

// newInstruments creates the service's instruments from the injected meter.
// A meter that cannot create one of them fails construction: telemetry wiring
// is not optional, and a scheduler that silently lost a counter would
// under-report exactly the failures it exists to make visible.
func newInstruments(meter otelmetric.Meter) (*instruments, error) {
	lag, err := meter.Int64Gauge(metricNameLag,
		otelmetric.WithUnit(metricUnitSecond), otelmetric.WithDescription(descLag))
	if err != nil {
		return nil, instrumentFault()
	}
	occurrences, err := meter.Int64Counter(metricNameOccurrences,
		otelmetric.WithDescription(descOccurrences))
	if err != nil {
		return nil, instrumentFault()
	}
	recoveryPasses, err := meter.Int64Counter(metricNameRecoveryPasses,
		otelmetric.WithDescription(descRecoveryPasses))
	if err != nil {
		return nil, instrumentFault()
	}
	outcomes := make(map[occurrenceOutcome]otelmetric.MeasurementOption, outcomeCount)
	for _, outcome := range occurrenceOutcomes() {
		outcomes[outcome] = otelmetric.WithAttributes(
			otelattribute.String(metricAttrOutcome, string(outcome)))
	}
	skips := make(map[SkipReason]otelmetric.MeasurementOption, skipReasonCount)
	for _, reason := range occurrenceSkipReasons() {
		skips[reason] = otelmetric.WithAttributes(
			otelattribute.String(metricAttrOutcome, string(outcomeSkipped)),
			otelattribute.String(metricAttrReason, string(reason)))
	}
	return &instruments{
		lag:            lag,
		occurrences:    occurrences,
		recoveryPasses: recoveryPasses,
		outcomes:       outcomes,
		skips:          skips,
	}, nil
}

// recordLag reports how many seconds passed between an occurrence's due time
// and its dispatch, whether the firing loop or the recovery pass dispatched
// it.
func (i *instruments) recordLag(ctx context.Context, seconds int64) {
	i.lag.Record(ctx, seconds)
}

// recordOutcome reports one occurrence outcome the loops decided. The outcome
// attribute values are the fixed tokens, so the counter stays a technical
// record no payload can influence.
func (i *instruments) recordOutcome(ctx context.Context, outcome occurrenceOutcome) {
	i.occurrences.Add(ctx, 1, i.outcomes[outcome])
}

// recordSkipped reports one occurrence the firing loop skipped, labelled with
// the fixed technical skip reason.
func (i *instruments) recordSkipped(ctx context.Context, reason SkipReason) {
	i.occurrences.Add(ctx, 1, i.skips[reason])
}

// recordRecoveryPass reports one completed recovery pass: the service's
// steady heartbeat that the recovery loop is alive and its store reachable.
func (i *instruments) recordRecoveryPass(ctx context.Context) {
	i.recoveryPasses.Add(ctx, 1)
}

// instrumentFault builds the instrument-init fault.
func instrumentFault() error {
	return faults.New(faults.CategoryInternal, codeInstrumentInit, detailInstrumentInit)
}
