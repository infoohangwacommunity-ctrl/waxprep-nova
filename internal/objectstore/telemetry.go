package objectstore

import (
	"context"

	otelattribute "go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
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
	refcountDrifts   otelmetric.Int64Counter
	bytesStored      otelmetric.Int64Gauge
	blobCount        otelmetric.Int64Gauge
	objectCount      otelmetric.Int64Gauge
	versionsCount    otelmetric.Int64Gauge
	quotaHeadroom    otelmetric.Float64Gauge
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
	refcountDrifts, err := meter.Int64Counter(metricRefcountDrifts,
		otelmetric.WithUnit("{drift}"), otelmetric.WithDescription("Reference-count drifts the reconcile pass found, fail-loud."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, "the refcount-drifts counter could not be created")
	}
	bytesStored, err := meter.Int64Gauge(metricBytesStored,
		otelmetric.WithUnit("By"), otelmetric.WithDescription("The tenant's stored byte footprint."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, "the bytes-stored gauge could not be created")
	}
	blobCount, err := meter.Int64Gauge(metricBlobCount,
		otelmetric.WithUnit("{blob}"), otelmetric.WithDescription("The tenant's blob rows, the dedup footprint."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, "the blob-count gauge could not be created")
	}
	objectCount, err := meter.Int64Gauge(metricObjectCount,
		otelmetric.WithUnit("{object}"), otelmetric.WithDescription("The tenant's object count."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, "the object-count gauge could not be created")
	}
	versionsCount, err := meter.Int64Gauge(metricVersionsCount,
		otelmetric.WithUnit("{version}"), otelmetric.WithDescription("The tenant's version count."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, "the versions-count gauge could not be created")
	}
	quotaHeadroom, err := meter.Float64Gauge(metricQuotaHeadroom,
		otelmetric.WithUnit("1"), otelmetric.WithDescription("The tenant's remaining quota headroom ratio."))
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryInternal, codeInstrumentInit, "the quota-headroom gauge could not be created")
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
		refcountDrifts:   refcountDrifts,
		bytesStored:      bytesStored,
		blobCount:        blobCount,
		objectCount:      objectCount,
		versionsCount:    versionsCount,
		quotaHeadroom:    quotaHeadroom,
	}, nil
}

// recordDrift records one reference-count drift.
func (i *instruments) recordDrift(ctx context.Context) {
	if i == nil {
		return
	}
	i.refcountDrifts.Add(ctx, 1)
}

// recordFootprint records the tenant's footprint gauges: the byte, blob,
// object and version counts, and the quota headroom ratio.
func (i *instruments) recordFootprint(ctx context.Context, usage objectmodel.TenantUsage, blobs int64, quotas QuotaSettings) {
	if i == nil {
		return
	}
	i.bytesStored.Record(ctx, usage.Bytes)
	i.blobCount.Record(ctx, blobs)
	i.objectCount.Record(ctx, usage.Objects)
	i.versionsCount.Record(ctx, usage.Versions)
	headroom := float64(0)
	if quotas.MaxBytes > 0 {
		headroom = float64(quotas.MaxBytes-usage.Bytes) / float64(quotas.MaxBytes)
		if headroom < 0 {
			headroom = 0
		}
	}
	i.quotaHeadroom.Record(ctx, headroom)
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
