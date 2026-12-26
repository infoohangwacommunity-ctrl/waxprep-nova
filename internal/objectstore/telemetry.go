package objectstore

import (
	"context"

	otelattribute "go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// instruments holds the objectstore's OTel instrument handles, created once
// at construction; telemetry wiring is not optional, and a meter that
// refuses an instrument fails construction.
type instruments struct {
	uploadsCommitted otelmetric.Int64Counter
	uploadsAbandoned otelmetric.Int64Counter
	downloadsServed  otelmetric.Int64Counter
	presignsIssued   otelmetric.Int64Counter
	bytesHashed      otelmetric.Int64Counter
	auditChecks      otelmetric.Int64Counter
	quarantines      otelmetric.Int64Counter
	quotaRefusals    otelmetric.Int64Counter
	repairs          otelmetric.Int64Counter
	restores         otelmetric.Int64Counter
}

// newInstruments creates the objectstore's instruments under the injected
// meter.
func newInstruments(meter otelmetric.Meter) (*instruments, error) {
	if meter == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilMeter, detailNilMeter)
	}
	uploadsCommitted, err := meter.Int64Counter(metricUploadsCommitted,
		otelmetric.WithUnit("{upload}"), otelmetric.WithDescription("Uploads committed through the two-phase protocol."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, "the uploads-committed counter could not be created")
	}
	uploadsAbandoned, err := meter.Int64Counter(metricUploadsAbandoned,
		otelmetric.WithUnit("{upload}"), otelmetric.WithDescription("Uploads abandoned or failed before commit."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, "the uploads-abandoned counter could not be created")
	}
	downloadsServed, err := meter.Int64Counter(metricDownloadsServed,
		otelmetric.WithUnit("{download}"), otelmetric.WithDescription("Object reads served through the verified read paths."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, "the downloads-served counter could not be created")
	}
	presignsIssued, err := meter.Int64Counter(metricPresignsIssued,
		otelmetric.WithUnit("{token}"), otelmetric.WithDescription("Presign capability tokens issued behind authorization decisions."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, "the presigns-issued counter could not be created")
	}
	bytesHashed, err := meter.Int64Counter(metricBytesHashed,
		otelmetric.WithUnit("By"), otelmetric.WithDescription("Bytes hashed on the streaming ingest and verification paths."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, "the bytes-hashed counter could not be created")
	}
	auditChecks, err := meter.Int64Counter(metricAuditChecks,
		otelmetric.WithUnit("{check}"), otelmetric.WithDescription("Integrity checks recorded, by check and outcome."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, "the audit-checks counter could not be created")
	}
	quarantines, err := meter.Int64Counter(metricQuarantines,
		otelmetric.WithUnit("{blob}"), otelmetric.WithDescription("Blobs flipped to the quarantined state."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, "the quarantines counter could not be created")
	}
	quotaRefusals, err := meter.Int64Counter(metricQuotaRefusals,
		otelmetric.WithUnit("{refusal}"), otelmetric.WithDescription("Transfer sessions refused because the tenant quota is exhausted."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, "the quota-refusals counter could not be created")
	}
	repairs, err := meter.Int64Counter(metricRepairs,
		otelmetric.WithUnit("{blob}"), otelmetric.WithDescription("Blobs repaired from the provider's own version history."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, "the repairs counter could not be created")
	}
	restores, err := meter.Int64Counter(metricRestores,
		otelmetric.WithUnit("{object}"), otelmetric.WithDescription("Audited reverse state transitions performed by the restore surface."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, "the restores counter could not be created")
	}
	return &instruments{
		uploadsCommitted: uploadsCommitted,
		uploadsAbandoned: uploadsAbandoned,
		downloadsServed:  downloadsServed,
		presignsIssued:   presignsIssued,
		bytesHashed:      bytesHashed,
		auditChecks:      auditChecks,
		quarantines:      quarantines,
		quotaRefusals:    quotaRefusals,
		repairs:          repairs,
		restores:         restores,
	}, nil
}

// recordAudit records one integrity check with its check type and outcome
// from the fixed vocabularies.
func (i *instruments) recordAudit(ctx context.Context, check, outcome string) {
	if i == nil {
		return
	}
	i.auditChecks.Add(ctx, 1,
		otelmetric.WithAttributes(
			otelattribute.String(attrCheck, check),
			otelattribute.String(attrOutcome, outcome)))
}

// recordQuotaRefusal records one quota refusal.
func (i *instruments) recordQuotaRefusal(ctx context.Context) {
	if i == nil {
		return
	}
	i.quotaRefusals.Add(ctx, 1)
}
