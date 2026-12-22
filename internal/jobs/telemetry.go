package jobs

import (
	"context"

	otelattribute "go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
)

// instruments holds the engine's telemetry instruments, created once in New
// from the injected meter. Every instrument name, unit, description and
// attribute key is a named constant, so the engine's telemetry contract is
// declared in exactly one place. Attribute values are fixed technical tokens
// (queue names and attempt outcomes); no payload byte or student datum ever
// becomes an attribute value.
type instruments struct {
	queueDepth   otelmetric.Int64Gauge
	oldestWait   otelmetric.Int64Gauge
	runDuration  otelmetric.Float64Histogram
	attempts     otelmetric.Int64Counter
	lostLeases   otelmetric.Int64Counter
	uncertain    otelmetric.Int64Counter
	attrOutcomes map[jobmodel.AttemptOutcome]otelmetric.MeasurementOption
}

// newInstruments creates the engine's instruments from the injected meter.
// A meter that cannot create one of them fails construction: telemetry wiring
// is not optional, and an engine that silently lost a counter would
// under-report exactly the failures it exists to make visible.
func newInstruments(meter otelmetric.Meter) (*instruments, error) {
	queueDepth, err := meter.Int64Gauge(metricNameQueueDepth,
		otelmetric.WithUnit(metricUnitOne), otelmetric.WithDescription(descQueueDepth))
	if err != nil {
		return nil, faults.New(faults.CategoryInternal, codeInstrumentInit, detailInstrumentInit)
	}
	oldestWait, err := meter.Int64Gauge(metricNameOldestWait,
		otelmetric.WithUnit(metricUnitSecond), otelmetric.WithDescription(descOldestWait))
	if err != nil {
		return nil, faults.New(faults.CategoryInternal, codeInstrumentInit, detailInstrumentInit)
	}
	runDuration, err := meter.Float64Histogram(metricNameRunDuration,
		otelmetric.WithUnit(metricUnitSecond), otelmetric.WithDescription(descRunDuration))
	if err != nil {
		return nil, faults.New(faults.CategoryInternal, codeInstrumentInit, detailInstrumentInit)
	}
	attempts, err := meter.Int64Counter(metricNameAttemptsTotal,
		otelmetric.WithDescription(descAttemptsTotal))
	if err != nil {
		return nil, faults.New(faults.CategoryInternal, codeInstrumentInit, detailInstrumentInit)
	}
	lostLeases, err := meter.Int64Counter(metricNameLostLeases,
		otelmetric.WithDescription(descLostLeases))
	if err != nil {
		return nil, faults.New(faults.CategoryInternal, codeInstrumentInit, detailInstrumentInit)
	}
	uncertain, err := meter.Int64Counter(metricNameUncertain,
		otelmetric.WithDescription(descUncertain))
	if err != nil {
		return nil, faults.New(faults.CategoryInternal, codeInstrumentInit, detailInstrumentInit)
	}
	attrOutcomes := make(map[jobmodel.AttemptOutcome]otelmetric.MeasurementOption)
	for _, outcome := range attemptOutcomeVocabulary() {
		attrOutcomes[outcome] = otelmetric.WithAttributes(
			otelattribute.String(metricAttrOutcome, string(outcome)))
	}
	return &instruments{
		queueDepth:   queueDepth,
		oldestWait:   oldestWait,
		runDuration:  runDuration,
		attempts:     attempts,
		lostLeases:   lostLeases,
		uncertain:    uncertain,
		attrOutcomes: attrOutcomes,
	}, nil
}

// recordQueueDepth reports one queue's pending depth. Every served queue is
// reported every refresh, including an explicit zero, so the gauge never
// silently retains a stale positive reading for an emptied queue.
func (i *instruments) recordQueueDepth(ctx context.Context, queue jobmodel.Queue, depth int64) {
	i.queueDepth.Record(ctx, depth, otelmetric.WithAttributes(
		otelattribute.String(metricAttrQueue, string(queue))))
}

// recordOldestWait reports one queue's oldest pending wait in seconds.
func (i *instruments) recordOldestWait(ctx context.Context, queue jobmodel.Queue, seconds int64) {
	i.oldestWait.Record(ctx, seconds, otelmetric.WithAttributes(
		otelattribute.String(metricAttrQueue, string(queue))))
}

// recordRunDuration reports one handler run's duration in seconds.
func (i *instruments) recordRunDuration(ctx context.Context, seconds float64) {
	i.runDuration.Record(ctx, seconds)
}

// recordAttempt reports one attempt outcome. The outcome attribute values
// are the fixed attempt-outcome tokens, so the counter stays a technical
// record no payload can influence.
func (i *instruments) recordAttempt(ctx context.Context, outcome jobmodel.AttemptOutcome) {
	i.attempts.Add(ctx, 1, i.attrOutcomes[outcome])
}

// recordLostLeases reports leases the engine observed as lost: runs cancelled
// after a failed renewal, plus leases the reaper recovered from lapses.
func (i *instruments) recordLostLeases(ctx context.Context, count int64) {
	i.lostLeases.Add(ctx, count)
}

// recordUncertain reports jobs the reaper moved to uncertain.
func (i *instruments) recordUncertain(ctx context.Context, count int64) {
	i.uncertain.Add(ctx, count)
}

// attemptOutcomeCount is the size of the fixed attempt-outcome vocabulary.
const attemptOutcomeCount = 8

// outcomeVocabulary is the declared technical type of the fixed attempt
// outcomes the attempts counter is labelled with: a distinct named array
// type, so the vocabulary reads as one declared technical registry rather
// than an inline list.
type outcomeVocabulary [attemptOutcomeCount]jobmodel.AttemptOutcome

// attemptOutcomeVocabulary returns the fixed attempt outcomes the attempts
// counter is labelled with, so every instrumented outcome has its attribute
// option created up front.
func attemptOutcomeVocabulary() outcomeVocabulary {
	return outcomeVocabulary{
		jobmodel.AttemptSucceeded,
		jobmodel.AttemptRetried,
		jobmodel.AttemptFailed,
		jobmodel.AttemptSnoozed,
		jobmodel.AttemptCancelled,
		jobmodel.AttemptTimedOut,
		jobmodel.AttemptLostLease,
		jobmodel.AttemptShutdown,
	}
}
