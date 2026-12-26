package datalifecycle

import (
	"context"
	"errors"
	"sync"
	"time"

	otelmetric "go.opentelemetry.io/otel/metric"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle/internal/lifecyclemodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/runtime"
)

// Settings is the validated datalifecycle configuration, mapped once by the
// composition root from the WAXPREP_LIFECYCLE_* keys.
type Settings struct {
	SweepInterval         time.Duration
	SweepBatch            int
	ArchivalThresholdDays int
	EventLogFloorDays     int
	StagingGrace          time.Duration
	DrillInterval         time.Duration
}

// Validate proves the settings internally consistent.
func (s Settings) Validate() error {
	if s.SweepInterval <= 0 || s.SweepBatch <= 0 || s.ArchivalThresholdDays < 1 ||
		s.EventLogFloorDays < 1 || s.StagingGrace <= 0 || s.DrillInterval <= 0 {
		return faults.New(faults.CategoryConfiguration, codeSettingsInvalid, detailSettingsInvalid)
	}
	// The reaping grace must cover the transient retention class's floor —
	// the reaper must not reap a session whose class floor still binds it.
	// The floors bind everyone, the reaper included.
	if s.StagingGrace < retentionClassFloors[objectstore.ClassTransient] {
		return faults.New(faults.CategoryConfiguration, codeSettingsInvalid, detailStagingGraceFloor)
	}
	return nil
}

// Decider is the authorization capability the data lifecycle consumes: one
// method, the identity engine's decision, sized to exactly the need. The
// composition root connects the identity service to it.
type Decider interface {
	Decide(ctx context.Context, req identity.Request) (identity.Decision, error)
}

// Service is the data lifecycle: the runtime component that owns what
// happens to objects over time — policies as versioned data, the state
// machine and its transition records, the append-only event log, the
// lineage recorder and the invalidation fan-out, retention and expiration
// of system records, archival, and the recovery manifests and drills.
//
// It does not own the storage mechanics (the objectstore owns those), any
// deletion mechanic (deferred by the owner's direction until after
// deployment), or any interpretation of content (the intelligence stages
// own that, and this package decides nothing about meaning).
//
// The zero value is not usable; New constructs it.
type Service struct {
	settings Settings
	logger   *logging.Logger
	pool     *persistence.Pool
	store    lifecyclemodel.Store
	decider  Decider
	objects  *objectstore.Service
	meter    *dlInstruments
	now      func() time.Time

	mu      sync.Mutex
	started bool
	stopped bool

	// The readiness report's facts, mutex-guarded: the last audit and
	// drill outcomes with their times, and the last sweep's lag.
	lastAuditOutcome string
	lastAuditAt      time.Time
	lastDrillOutcome string
	lastDrillAt      time.Time
	lastSweepLag     time.Duration
}

// New constructs the datalifecycle service over its store, the shared pool
// and the objectstore it governs.
func New(s Settings, logger *logging.Logger, pool *persistence.Pool, store lifecyclemodel.Store, decider Decider, objects *objectstore.Service, meter otelmetric.Meter, now func() time.Time) (*Service, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	if logger == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilLogger, detailNilLogger)
	}
	if pool == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilPool, detailNilPool)
	}
	if store == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilStore, detailNilStore)
	}
	if decider == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilDecider, detailNilDecider)
	}
	if objects == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilObjects, detailNilObjects)
	}
	if now == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilNow, detailNilNow)
	}
	instruments, err := newInstruments(meter)
	if err != nil {
		return nil, err
	}
	return &Service{
		settings: s,
		logger:   logger,
		pool:     pool,
		store:    store,
		decider:  decider,
		objects:  objects,
		meter:    instruments,
		now:      now,
	}, nil
}

// Name identifies the component on the runtime.
func (s *Service) Name() string { return "datalifecycle" }

// Start marks the service started. The store and the objectstore are
// already constructed; the sweeps are driven by the registered job kinds,
// which the jobs engine starts in its own order.
func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.stopped {
		return faults.New(faults.CategoryInternal, codeStartState, detailStartState)
	}
	s.started = true
	return nil
}

// Report describes the service's readiness contribution with the sweep
// facts the operator needs: the last audit and drill outcomes with their
// times, and the last sweep's lag — technical values only.
func (s *Service) Report(ctx context.Context) runtime.Report {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started || s.stopped {
		return runtime.Report{Ready: false, Detail: detailNotStarted}
	}
	audit := outcomeNone
	if !s.lastAuditAt.IsZero() {
		audit = s.lastAuditOutcome + " at " + s.lastAuditAt.UTC().Format(time.RFC3339)
	}
	drill := outcomeNone
	if !s.lastDrillAt.IsZero() {
		drill = s.lastDrillOutcome + " at " + s.lastDrillAt.UTC().Format(time.RFC3339)
	}
	lag := outcomeNone
	if s.lastSweepLag > 0 {
		lag = s.lastSweepLag.String()
	}
	return runtime.Report{Ready: true, Detail: detailStarted + "; last audit " + audit +
		"; last drill " + drill + "; last sweep lag " + lag}
}

// noteAuditOutcome records the last audit outcome and its time.
func (s *Service) noteAuditOutcome(outcome string, at time.Time) {
	s.mu.Lock()
	s.lastAuditOutcome = outcome
	s.lastAuditAt = at
	s.mu.Unlock()
}

// noteDrillOutcome records the last drill outcome and its time.
func (s *Service) noteDrillOutcome(outcome string, at time.Time) {
	s.mu.Lock()
	s.lastDrillOutcome = outcome
	s.lastDrillAt = at
	s.mu.Unlock()
}

// noteSweepLag records the last sweep's lag.
func (s *Service) noteSweepLag(lag time.Duration) {
	s.mu.Lock()
	s.lastSweepLag = lag
	s.mu.Unlock()
}

// Stop stops admitting new work.
func (s *Service) Stop(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return nil
	}
	s.stopped = true
	return nil
}

// decide asks the identity engine one typed request and refuses on a
// deny or an engine failure: "no" is an answer, a broken engine is an
// error.
func (s *Service) decide(ctx context.Context, sec identity.SecurityContext, action identity.Action, resource identity.Resource) (identity.Decision, error) {
	decision, err := s.decider.Decide(ctx, identity.Request{
		Principal: sec.Principal(),
		Kind:      sec.Kind(),
		Tenant:    sec.Tenant(),
		Action:    action,
		Resource:  resource,
	})
	if err != nil {
		return decision, err
	}
	if !decision.Allow {
		return decision, faults.New(faults.CategoryAuthorization, codeDenied, detailDenied)
	}
	return decision, nil
}

// ActivatePolicy performs the authorization-gated service write that
// versions one lifecycle policy: it decides policy-activate for the acting
// service principal, strictly decodes the document against the serialized
// contract, appends the policy's next version through the store's fenced
// activation (the fromVersion fence proves the caller saw the version it
// supersedes; a stale fence is retryable), and appends the tenant-level
// policy.activated event carrying the old and new versions — on the
// activation's own Runner, so the rows and their audit commit together.
func (s *Service) ActivatePolicy(ctx context.Context, id PolicyID, fromVersion int, document []byte) (PolicyRecord, error) {
	sec, ok := identity.FromContext(ctx)
	if !ok {
		return PolicyRecord{}, faults.New(faults.CategoryValidation, codeNoContext, detailNoContext)
	}
	if _, err := s.decide(ctx, sec, identity.ActionPolicyActivate,
		identity.Resource{Shape: identity.ResourceTenant, Tenant: sec.Tenant()}); err != nil {
		return PolicyRecord{}, err
	}
	if _, err := decodePolicyDocument(document); err != nil {
		return PolicyRecord{}, err
	}
	var next PolicyRecord
	err := s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		var err error
		next, err = s.store.ActivatePolicy(ctx, r, id, fromVersion, document, sec.Principal(), s.now())
		if err != nil {
			return err
		}
		return s.appendEvent(ctx, r, lifecyclemodel.EventRecord{
			ID: lifecyclemodel.NewEventID(), Tenant: sec.Tenant(),
			Type: lifecyclemodel.EventPolicyActivated, PayloadVersion: 1,
			Payload:    policyActivationPayload(id, fromVersion, next.Version),
			OccurredAt: s.now(), RecordedAt: s.now(),
		})
	})
	return next, err
}

// OnCommit is the objectstore's lifecycle seam: it applies the kind's
// default policy, records the lifecycle record and appends the events —
// object.committed for the fresh object, object.version.added for every
// appended version — on the commit's own Runner, so the facts and their
// records commit together or not at all. A correction append additionally
// fans one derivation.invalidated event per live lineage edge whose
// input is the corrected object: the propagation contract's correction
// leg, in the same transaction as the version it describes.
func (s *Service) OnCommit(ctx context.Context, r persistence.Runner, fact objectstore.CommitFact) error {
	policy, err := s.policyFor(ctx, fact.Tenant, fact.Kind, fact.Object, fact.Anchors)
	if err != nil {
		return err
	}
	document, err := decodePolicyDocument(policy.Document)
	if err != nil {
		return err
	}
	initial := document.States.OnCommit
	now := s.now()
	if _, err := s.store.InsertLifecycleRecord(ctx, r, lifecyclemodel.LifecycleRecord{
		ID: lifecyclemodel.NewLifecycleRecordID(), Tenant: fact.Tenant, Object: fact.Object,
		State: initial, EnteredAt: now, TriggerKind: lifecyclemodel.TriggerPolicy,
		TriggerRef: policy.PolicyID.String(), TriggerRule: systemDefaultRule,
		PolicyRef: policy.PolicyID, PolicyVersion: policy.Version,
	}); err != nil {
		return err
	}
	eventType := lifecyclemodel.EventObjectCommitted
	payload := commitPayload(fact)
	if fact.Version > 1 {
		eventType = lifecyclemodel.EventObjectVersionAdded
		payload = versionPayload(fact)
	}
	if err := s.appendEvent(ctx, r, lifecyclemodel.EventRecord{
		ID: lifecyclemodel.NewEventID(), Tenant: fact.Tenant, Object: fact.Object,
		Type: eventType, PayloadVersion: 1,
		Payload: payload, OccurredAt: now, RecordedAt: now,
		Correlation: fact.Correlation,
	}); err != nil {
		return err
	}
	for _, anchor := range fact.Anchors {
		if err := s.appendEvent(ctx, r, lifecyclemodel.EventRecord{
			ID: lifecyclemodel.NewEventID(), Tenant: fact.Tenant, Object: fact.Object,
			Type: lifecyclemodel.EventAttachmentBound, PayloadVersion: 1,
			Payload: anchorPayload(anchor), OccurredAt: now, RecordedAt: now,
			Correlation: fact.Correlation,
		}); err != nil {
			return err
		}
	}
	if initial != objectstore.ObjectActive {
		if err := s.objects.SetState(ctx, r, fact.Tenant, fact.Object, objectstore.ObjectActive, initial, now); err != nil {
			return err
		}
	}
	s.meter.uploadsCommitted.Add(ctx, 1)
	if fact.Version > 1 && fact.Reason == objectstore.ReasonCorrect {
		// The correction leg of the propagation contract: one invalidation
		// per live edge whose input is the corrected object — the same
		// Runner transaction as the version event above it.
		return s.fanOutInvalidations(ctx, r, fact.Tenant, []objectstore.ObjectID{fact.Object}, now)
	}
	return nil
}

// OnPresignIssued records one presign issuance on the audit log: every
// capability handed out is a fact on the record.
func (s *Service) OnPresignIssued(ctx context.Context, r persistence.Runner, fact objectstore.PresignFact) error {
	now := s.now()
	return s.appendEvent(ctx, r, lifecyclemodel.EventRecord{
		ID: lifecyclemodel.NewEventID(), Tenant: fact.Tenant, Object: fact.Object,
		Type: lifecyclemodel.EventObjectPresignIssued, PayloadVersion: 1,
		Payload: presignPayload(fact), OccurredAt: fact.IssuedAt, RecordedAt: now,
	})
}

// OnQuotaRefused records one quota refusal on the audit log.
func (s *Service) OnQuotaRefused(ctx context.Context, fact objectstore.QuotaFact) error {
	return s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return s.appendEvent(ctx, r, lifecyclemodel.EventRecord{
			ID: lifecyclemodel.NewEventID(), Tenant: fact.Tenant,
			Type: lifecyclemodel.EventQuotaExceeded, PayloadVersion: 1,
			Payload: quotaPayload(fact), OccurredAt: fact.RefusedAt, RecordedAt: s.now(),
		})
	})
}

// OnRestored records one audited reverse state transition the objectstore
// performed: the transition history row with its operator trigger, and the
// object.restored event — on the transition's own Runner, so the record and
// the event commit with the state change they describe. The three reverse
// recoveries (restore, re-bind, un-quarantine) all carry the restored event;
// the payload's from-state distinguishes them.
func (s *Service) OnRestored(ctx context.Context, r persistence.Runner, fact objectstore.RestoreFact) error {
	if _, err := s.store.InsertLifecycleRecord(ctx, r, lifecyclemodel.LifecycleRecord{
		ID: lifecyclemodel.NewLifecycleRecordID(), Tenant: fact.Tenant, Object: fact.Object,
		State: fact.To, EnteredAt: fact.RestoredAt,
		TriggerKind: lifecyclemodel.TriggerOperator, TriggerRef: fact.Actor.String(),
	}); err != nil {
		return err
	}
	return s.appendEvent(ctx, r, lifecyclemodel.EventRecord{
		ID: lifecyclemodel.NewEventID(), Tenant: fact.Tenant, Object: fact.Object,
		Type: lifecyclemodel.EventObjectRestored, PayloadVersion: 1,
		Payload: restorePayload(fact), OccurredAt: fact.RestoredAt, RecordedAt: s.now(),
	})
}

// OnIntegrity records one integrity outcome and — when the outcome is a
// failure — lands the quarantine on every citing object: each object's
// state flips through the objectstore's fenced projection with its
// lifecycle record and its own object.quarantined event, and the
// propagation fan-out walks the live lineage edges of the same citing
// set, so future consumers cannot silently keep serving answers computed
// from corrupted inputs (research Part 6 and Part 13's contract).
func (s *Service) OnIntegrity(ctx context.Context, r persistence.Runner, fact objectstore.IntegrityFact) error {
	if fact.CheckType == objectstore.CheckTypeAudit {
		s.noteAuditOutcome(fact.Outcome, fact.CheckedAt)
	}
	now := s.now()
	if err := s.appendEvent(ctx, r, lifecyclemodel.EventRecord{
		ID: lifecyclemodel.NewEventID(), Tenant: fact.Tenant,
		Type: integrityEventType(fact.Outcome), PayloadVersion: 1,
		Payload: integrityPayload(fact), OccurredAt: fact.CheckedAt, RecordedAt: now,
	}); err != nil {
		return err
	}
	if fact.Outcome == objectstore.OutcomePassed {
		if fact.CheckType == objectstore.CheckTypeRepair {
			return s.returnCitingObjects(ctx, r, fact)
		}
		return nil
	}
	citing, err := s.objects.ObjectsCitingBlob(ctx, fact.Blob)
	if err != nil {
		return err
	}
	return s.quarantineCitingObjects(ctx, r, fact, citing)
}

// returnCitingObjects closes the verified repair: one object.repaired event
// per object whose versions cite the repaired blob, and — where the
// quarantine had landed on the object — the audited reverse transition back
// to active with its integrity-triggered record citing the repair check. An
// object that never sat quarantined answers the fence stale and is skipped:
// nothing to reverse.
func (s *Service) returnCitingObjects(ctx context.Context, r persistence.Runner, fact objectstore.IntegrityFact) error {
	now := s.now()
	citing, err := s.objects.ObjectsCitingBlob(ctx, fact.Blob)
	if err != nil {
		return err
	}
	for _, object := range citing {
		if err := s.appendEvent(ctx, r, lifecyclemodel.EventRecord{
			ID: lifecyclemodel.NewEventID(), Tenant: fact.Tenant, Object: object,
			Type: lifecyclemodel.EventObjectRepaired, PayloadVersion: 1,
			Payload: repairPayload(object, fact.Blob), OccurredAt: fact.CheckedAt, RecordedAt: now,
		}); err != nil {
			return err
		}
		if err := s.objects.SetState(ctx, r, fact.Tenant, object, objectstore.ObjectQuarantined, objectstore.ObjectActive, fact.CheckedAt); err != nil {
			if errors.Is(err, objectstore.ErrStateStale) {
				continue // the object never sat quarantined, or a concurrent restore won
			}
			return err
		}
		if _, err := s.store.InsertLifecycleRecord(ctx, r, lifecyclemodel.LifecycleRecord{
			ID: lifecyclemodel.NewLifecycleRecordID(), Tenant: fact.Tenant, Object: object,
			State: objectstore.ObjectActive, EnteredAt: fact.CheckedAt,
			TriggerKind: lifecyclemodel.TriggerIntegrity, TriggerRef: fact.Check.String(),
		}); err != nil {
			return err
		}
	}
	return nil
}

// quarantineCitingObjects walks the failed blob's citing objects: each
// object not already quarantined flips through the objectstore's fenced
// state projection (a concurrent transition wins, the fence absorbs the
// loser — the sweep's own tolerance), carries one lifecycle record with
// the integrity trigger naming the check, and one object.quarantined event
// naming the object; then the propagation fan-out walks the live lineage
// edges of the same citing set. All of it on the fact's own Runner: the
// blob's quarantine, the objects' quarantine and the invalidations are
// one transaction.
func (s *Service) quarantineCitingObjects(ctx context.Context, r persistence.Runner, fact objectstore.IntegrityFact, citing []objectstore.ObjectID) error {
	now := s.now()
	for _, object := range citing {
		stat, err := s.objects.Stat(ctx, objectstore.ObjectRef{Tenant: fact.Tenant, Object: object})
		if err != nil {
			// The skip is logged loudly: the object's own quarantine and
			// its event are not landed, and only a later integrity fact
			// repeats the walk — the blob-level read gate and the
			// invalidation fan-out below are the protections that hold
			// meanwhile.
			s.logger.Warn(ctx, eventQuarantineSkip)
			continue
		}
		if stat.State == objectstore.ObjectQuarantined {
			continue // already landed; the record and the event exist
		}
		if err := s.objects.SetState(ctx, r, fact.Tenant, object, stat.State, objectstore.ObjectQuarantined, fact.CheckedAt); err != nil {
			if errors.Is(err, objectstore.ErrStateStale) {
				continue
			}
			return err
		}
		triggerRef := fact.CheckType
		if !fact.Check.IsZero() {
			// The check row's identifier is the trigger's source when the
			// fact carries it — the audit failure's own row.
			triggerRef = fact.Check.String()
		}
		if _, err := s.store.InsertLifecycleRecord(ctx, r, lifecyclemodel.LifecycleRecord{
			ID: lifecyclemodel.NewLifecycleRecordID(), Tenant: fact.Tenant, Object: object,
			State: objectstore.ObjectQuarantined, EnteredAt: fact.CheckedAt,
			TriggerKind: lifecyclemodel.TriggerIntegrity, TriggerRef: triggerRef,
		}); err != nil {
			return err
		}
		if err := s.appendEvent(ctx, r, lifecyclemodel.EventRecord{
			ID: lifecyclemodel.NewEventID(), Tenant: fact.Tenant, Object: object,
			Type: lifecyclemodel.EventObjectQuarantined, PayloadVersion: 1,
			Payload: quarantinePayload(fact, object), OccurredAt: fact.CheckedAt, RecordedAt: now,
		}); err != nil {
			return err
		}
	}
	return s.fanOutInvalidations(ctx, r, fact.Tenant, citing, fact.CheckedAt)
}

// fanOutInvalidations is the fan-out's loop, seeded with the citing
// objects: one query per citing object walks that object's live input
// edges, and every edge carries one invalidation event for the derivation
// it names. The split keeps the loop's mechanics provable on their own:
// the citing set is the objectstore's answer, contract-proved in its own
// suite; this loop is this package's.
func (s *Service) fanOutInvalidations(ctx context.Context, r persistence.Runner, tenant identity.TenantID, citing []objectstore.ObjectID, at time.Time) error {
	for _, object := range citing {
		edges, err := s.store.LiveEdgesByInput(ctx, tenant, object)
		if err != nil {
			return err
		}
		for _, edge := range edges {
			if err := s.appendEvent(ctx, r, lifecyclemodel.EventRecord{
				ID: lifecyclemodel.NewEventID(), Tenant: tenant, Object: edge.DerivedObject,
				Type: lifecyclemodel.EventDerivationInvalidated, PayloadVersion: 1,
				Payload: invalidationPayload(edge), OccurredAt: at, RecordedAt: at,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// policyFor resolves the governing policy by the research's order: object,
// then anchor role, then kind, then tenant, then the system default. The
// resolution is data; this function is the only code that walks it.
func (s *Service) policyFor(ctx context.Context, tenant identity.TenantID, kind objectstore.KindSlug, object objectstore.ObjectID, anchors []objectstore.Attachment) (lifecyclemodel.PolicyRecord, error) {
	s.meter.policyEvaluations.Add(ctx, 1)
	active, err := s.store.ActivePolicies(ctx, s.now())
	if err != nil {
		return lifecyclemodel.PolicyRecord{}, err
	}
	roles := make([]string, 0, len(anchors))
	for _, anchor := range anchors {
		// Only live bindings govern: a detached anchor is history, and
		// the resolution order consults the anchors that bind now.
		if anchor.IsDetached {
			continue
		}
		roles = append(roles, string(anchor.Role))
	}
	// The consultation order is the construction order: object, then
	// one stage per live anchor role, then kind, tenant, system — the
	// research's resolution ladder walked exactly once, in order, with
	// no reordering step to get right.
	resolution := policyResolution{
		{shape: lifecyclemodel.AppliesObject, value: object.String()},
	}
	// The anchor-role stage matches when any live anchor carries the
	// policy's role; an anchorless object has no anchor-role stage to
	// consult, exactly as the resolution order requires.
	for _, role := range roles {
		resolution = append(resolution, policyResolutionStage{
			shape: lifecyclemodel.AppliesAnchorRole, value: role,
		})
	}
	resolution = append(resolution,
		policyResolutionStage{shape: lifecyclemodel.AppliesKind, value: string(kind)},
		policyResolutionStage{shape: lifecyclemodel.AppliesTenant, value: tenant.String()},
		policyResolutionStage{shape: lifecyclemodel.AppliesSystem, value: ""},
	)
	for _, stage := range resolution {
		for _, policy := range active {
			if policy.AppliesShape != stage.shape {
				continue
			}
			if stage.shape == lifecyclemodel.AppliesTenant {
				if policy.AppliesTenant != tenant {
					continue
				}
			} else if stage.shape == lifecyclemodel.AppliesSystem {
				// The system default matches everything.
			} else if policy.AppliesValue != stage.value {
				continue
			}
			return policy, nil
		}
	}
	return lifecyclemodel.PolicyRecord{}, faults.New(faults.CategoryValidation, codePolicyInactive, detailPolicyInactive)
}

// appendEvent appends one event through the store presenting the zero
// sequence: the store assigns the per-object number inside the append's
// own transaction — the one place the log's latest sequence and the
// insert share a transaction, so a same-transaction second event for the
// object continues the count and two racing writers collide on the
// unique fence as the retryable sequence conflict. The sequence is the
// log's assigned, concurrency-controlled concern — no caller presents
// it, and a stale read from outside the transaction never shapes it.
func (s *Service) appendEvent(ctx context.Context, r persistence.Runner, rec lifecyclemodel.EventRecord) error {
	rec.Seq = 0
	s.meter.eventsAppended.Add(ctx, 1)
	return s.store.AppendEvent(ctx, r, rec)
}

// systemDefaultRule is the seeded system-default policy's rule name.
const systemDefaultRule = "system-default"

// policyResolutionStage is one resolution stage: the applies-to shape and
// the value that matches it.
type policyResolutionStage struct {
	shape lifecyclemodel.PolicyAppliesShape
	value string
}

// policyResolution is the resolution order as a named collection: object,
// anchor role, kind, tenant, system (research Part 7).
type policyResolution []policyResolutionStage
