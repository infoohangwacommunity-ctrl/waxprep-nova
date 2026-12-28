package datalifecycle

import (
	"context"
	"errors"
	"time"

	otelattribute "go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle/internal/lifecyclemodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// RunSweep is the time-triggered engine: it claims the tenant's due
// lifecycle records, evaluates the governing policy against each object's
// facts, applies the fired transitions through the objectstore's fenced
// state projection, records the new lifecycle rows and appends the
// object.state.changed events — idempotent per (object, target state)
// because the fence rejects a repeated transition. Expiration is a state
// change, never a byte removal (research Part 8's line).
func (s *Service) RunSweep(ctx context.Context, tenant identity.TenantID, limit int) (int, error) {
	sec, ok := identity.FromContext(ctx)
	if !ok {
		return 0, faults.New(faults.CategoryValidation, codeNoContext, detailNoContext)
	}
	if sec.Tenant() != tenant {
		return 0, faults.New(faults.CategoryAuthorization, codeWrongTenant, detailWrongTenant)
	}
	now := s.now()
	applied := 0
	var oldest time.Time
	var tiered []objectstore.ObjectID
	err := s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		due, err := s.store.ClaimDueTransitions(ctx, r, tenant, limit)
		if err != nil {
			return err
		}
		if len(due) > 0 {
			// The oldest due candidate's wait is the sweeper's lag: the
			// due-scan is oldest-first, so the first candidate is the
			// oldest.
			oldest = due[0].EnteredAt
		}
		for _, record := range due {
			// The sweep resolves the same policy the commit resolved:
			// the object's live anchor set feeds the anchor-role stage
			// here exactly as the commit fact carries it there — a
			// decision-input read, and a record whose read fails stays
			// due for the next pass.
			anchors, err := s.objects.Attachments(ctx, objectstore.ObjectRef{Tenant: tenant, Object: record.Object})
			if err != nil {
				continue
			}
			policy, err := s.policyFor(ctx, tenant, kindOfObject(ctx, s.objects, record), record.Object, anchors)
			if err != nil {
				continue
			}
			document, err := decodePolicyDocument(policy.Document)
			if err != nil {
				return err
			}
			target := document.evaluate(objectFacts{
				State: record.State, EnteredAt: record.EnteredAt, LastReadAt: record.EnteredAt, Now: now,
			})
			if target == record.State {
				continue
			}
			if err := s.objects.SetState(ctx, r, tenant, record.Object, record.State, target, now); err != nil {
				if errors.Is(err, objectstore.ErrStateStale) {
					continue
				}
				return err
			}
			if _, err := s.store.InsertLifecycleRecord(ctx, r, lifecyclemodel.LifecycleRecord{
				ID: lifecyclemodel.NewLifecycleRecordID(), Tenant: tenant, Object: record.Object,
				State: target, EnteredAt: now, TriggerKind: lifecyclemodel.TriggerPolicy,
				TriggerRef: policy.PolicyID.String(), TriggerRule: systemDefaultRule,
				PolicyRef: policy.PolicyID, PolicyVersion: policy.Version,
			}); err != nil {
				return err
			}
			if err := s.appendEvent(ctx, r, lifecyclemodel.EventRecord{
				ID: lifecyclemodel.NewEventID(), Tenant: tenant, Object: record.Object,
				Type: transitionEventType(record.State, target), PayloadVersion: 1,
				Payload:    statePayload(record.Object, record.State, target, policy.PolicyID),
				OccurredAt: now, RecordedAt: now,
			}); err != nil {
				return err
			}
			applied++
			s.meter.transitionsApplied.Add(ctx, 1,
				otelmetric.WithAttributes(otelattribute.String(attrFrom, string(record.State))),
				otelmetric.WithAttributes(otelattribute.String(attrTo, string(target))))
			// The tier action's candidates: the transitions whose fired
			// policy leg carries tier:true. The byte-plane instruction
			// executes after the transaction commits — the archived state
			// is the primary fact, the storage class the provider-side
			// consequence (research Part 11: providers without deep
			// classes keep archival a state only).
			if document.shouldTier(record.State, target) {
				tiered = append(tiered, record.Object)
			}
		}
		return nil
	})
	// The sweeper's honesty gauges: the oldest due candidate's wait is the
	// lag, and the log's depth and the stale-derivation count ride the same
	// pass. A read failure logs loudly without failing the sweep.
	if err == nil {
		s.recordSweepGauges(ctx, tenant, oldest)
		// The tier instructions ride the sweep's own cadence: each
		// archived-with-tier object's bytes move into the infrequent-
		// access class through the provider's ETag-pinned transition.
		// A provider without the capability keeps archival a state — the
		// instruction is skipped loudly, never failing the sweep.
		for _, object := range tiered {
			if err := s.objects.TransitionBlobClass(ctx, tenant, object); err != nil {
				s.logger.Warn(ctx, eventTierFailed)
			}
		}
	}
	return applied, err
}

// recordSweepGauges records the sweeper's honesty gauges after one pass:
// the oldest due candidate's wait is the lag, the log's depth and the
// stale-derivation count ride the same read. Read failures log loudly
// without failing the sweep.
func (s *Service) recordSweepGauges(ctx context.Context, tenant identity.TenantID, oldest time.Time) {
	if !oldest.IsZero() {
		lag := s.now().Sub(oldest)
		s.meter.sweepLag.Record(ctx, lag.Seconds())
	}
	if depth, err := s.store.CountEvents(ctx, tenant); err == nil {
		s.meter.eventLogDepth.Record(ctx, depth)
	} else {
		s.logger.Warn(ctx, eventDepthReadFailed)
	}
	if stale, err := s.store.CountStaleDerivations(ctx, tenant); err == nil {
		s.meter.staleDerived.Record(ctx, stale)
	} else {
		s.logger.Warn(ctx, eventStaleReadFailed)
	}
}

// RecordLineage is the producer's duty made mechanical: one derived
// artifact's inputs are recorded at write time, in the caller's
// transaction (research Part 13). The transform kind is the producer's
// registered technical vocabulary; the run reference correlates the edge
// to the job or model call that produced it.
func (s *Service) RecordLineage(ctx context.Context, r persistence.Runner, rec lineageInput) (lifecyclemodel.LineageRecord, error) {
	sec, ok := identity.FromContext(ctx)
	if !ok {
		return lifecyclemodel.LineageRecord{}, faults.New(faults.CategoryValidation, codeNoContext, detailNoContext)
	}
	if sec.Tenant() != rec.Tenant {
		return lifecyclemodel.LineageRecord{}, faults.New(faults.CategoryAuthorization, codeWrongTenant, detailWrongTenant)
	}
	edge := lifecyclemodel.LineageRecord{
		ID: lifecyclemodel.NewLineageEdgeID(), Tenant: rec.Tenant,
		DerivedObject: rec.DerivedObject, DerivedVersion: rec.DerivedVersion,
		InputObject: rec.InputObject, InputVersion: rec.InputVersion,
		BindingMode: rec.BindingMode, TransformKind: rec.TransformKind,
		TransformRun: rec.TransformRun, ValidFrom: s.now(),
	}
	if err := edge.Validate(); err != nil {
		return lifecyclemodel.LineageRecord{}, faults.Wrap(err, faults.CategoryValidation, codeLineageMissing, detailLineageMissing)
	}
	inserted, err := s.store.InsertLineage(ctx, r, edge)
	if err != nil {
		return lifecyclemodel.LineageRecord{}, err
	}
	if err := s.appendEvent(ctx, r, lifecyclemodel.EventRecord{
		ID: lifecyclemodel.NewEventID(), Tenant: rec.Tenant, Object: rec.DerivedObject,
		Type: lifecyclemodel.EventLineageRecorded, PayloadVersion: 1,
		Payload: invalidationPayload(inserted), OccurredAt: s.now(), RecordedAt: s.now(),
	}); err != nil {
		return lifecyclemodel.LineageRecord{}, err
	}
	return inserted, nil
}

// lineageInput is the producer-facing lineage declaration.
type lineageInput struct {
	Tenant         identity.TenantID
	DerivedObject  objectstore.ObjectID
	DerivedVersion int
	InputObject    objectstore.ObjectID
	InputVersion   int
	BindingMode    lifecyclemodel.BindingMode
	TransformKind  string
	TransformRun   string
}

// transitionEventType maps one transition to its event type: the reserved
// words are unreachable here because the shipped states are the only
// inputs.
func transitionEventType(from, to objectstore.ObjectState) lifecyclemodel.EventType {
	switch to {
	case objectstore.ObjectArchived:
		return lifecyclemodel.EventObjectArchived
	case objectstore.ObjectDetached:
		if from == objectstore.ObjectArchived {
			return lifecyclemodel.EventObjectExpired
		}
		return lifecyclemodel.EventObjectStateChanged
	case objectstore.ObjectDormant, objectstore.ObjectActive:
		if from == objectstore.ObjectArchived {
			return lifecyclemodel.EventObjectRestored
		}
		return lifecyclemodel.EventObjectStateChanged
	}
	return lifecyclemodel.EventObjectStateChanged
}

// kindOfObject loads one object's kind through the objectstore's public
// surface.
func kindOfObject(ctx context.Context, objects *objectstore.Service, record lifecyclemodel.LifecycleRecord) objectstore.KindSlug {
	stat, err := objects.Stat(ctx, objectstore.ObjectRef{Tenant: record.Tenant, Object: record.Object, Version: 0})
	if err != nil {
		return objectstore.KindSlug("")
	}
	return stat.Kind
}
