package objectstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"

	otelmetric "go.opentelemetry.io/otel/metric"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/crypt"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/fsprovider"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/memprovider"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/pgstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/s3provider"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/runtime"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// Decider is the authorization capability the objectstore consumes: one
// method, the identity engine's decision, sized to exactly the need. The
// composition root connects the identity service to it.
type Decider interface {
	Decide(ctx context.Context, req identity.Request) (identity.Decision, error)
}

// EventSink is the lifecycle participation seam: the objectstore service
// invokes it inside the same Runner transaction as its own rows, so the
// data lifecycle's policy application and event appends commit together
// with the facts they describe — the transactional-outbox discipline. The
// data lifecycle owner implements it; the composition root wires it; a nil
// sink commits objects without lifecycle records.
type EventSink interface {
	// OnCommit applies the kind's default policy and appends the first
	// lifecycle events for one committed object version, on the commit's
	// own Runner.
	OnCommit(ctx context.Context, r persistence.Runner, fact CommitFact) error

	// OnPresignIssued records one presign issuance audit event; a failed
	// append fails the issuance — a capability is never handed out
	// unaudited.
	OnPresignIssued(ctx context.Context, r persistence.Runner, fact PresignFact) error

	// OnQuotaRefused records one quota refusal audit event.
	OnQuotaRefused(ctx context.Context, fact QuotaFact) error

	// OnIntegrity records one integrity outcome — the quarantine or the
	// verified repair — on the transaction that changed the blob's state,
	// appending the integrity rollups, the object events and the
	// invalidation fan-out through the lineage edges.
	OnIntegrity(ctx context.Context, r persistence.Runner, fact IntegrityFact) error

	// OnRestored records one audited reverse state transition the
	// objectstore performed — restore, re-bind or un-quarantine — so the
	// transition history row and the object.restored event commit with the
	// state change they describe.
	OnRestored(ctx context.Context, r persistence.Runner, fact RestoreFact) error
}

// CommitFact carries the identifiers and technical values of one committed
// object version to the lifecycle seam — object, version, kind, owner,
// anchors, content address and size, and the acting context's decision
// basis. Nothing here is content.
type CommitFact struct {
	Tenant      identity.TenantID
	Object      objectmodel.ObjectID
	Version     int
	Kind        objectmodel.KindSlug
	Owner       identity.PrincipalID
	Reason      objectmodel.VersionReason
	Corrects    int
	Blob        objectmodel.BlobRef
	Size        int64
	Anchors     []objectmodel.Attachment
	Actor       identity.PrincipalID
	Basis       identity.ReasonCode
	Correlation string
	CommittedAt time.Time
}

// PresignFact carries the audit facts of one presign issuance.
type PresignFact struct {
	Tenant    identity.TenantID
	Object    objectmodel.ObjectID
	Version   int
	Operation PresignOperation
	ExpiresAt time.Time
	Actor     identity.PrincipalID
	IssuedAt  time.Time
}

// QuotaFact carries the audit facts of one quota refusal.
type QuotaFact struct {
	Tenant       identity.TenantID
	Owner        identity.PrincipalID
	DeclaredSize int64
	RefusedAt    time.Time
}

// RestoreFact carries the audit facts of one audited reverse state
// transition: which object, which state it left and entered, the operator
// that acted, and when. Nothing here is content.
type RestoreFact struct {
	Tenant     identity.TenantID
	Object     objectmodel.ObjectID
	From       objectmodel.ObjectState
	To         objectmodel.ObjectState
	Actor      identity.PrincipalID
	RestoredAt time.Time
}

// Report detail sentences for the component surface.
const (
	detailNotStarted     = "objectstore service not started"
	detailStarted        = "storage provider verified and the store is constructed"
	detailProviderUnwell = "storage provider unreachable: readiness withdrawn, liveness untouched"
)

// Service is the objectstore: the runtime component that owns how bytes are
// stored — the provider abstraction, the two-phase transfer protocol, the
// per-tenant envelope encryption, the verified read paths and the byte
// integrity checks — for the objects each stage stores. It does not own
// what objects mean, how long they live, or what happens to them over time
// (the data lifecycle owns that).
//
// The zero value is not usable; New constructs it. Start resolves the key
// material and the provider, verifies the provider's configuration and
// withdraws readiness — never liveness — when the provider is unreachable.
type Service struct {
	settings      Settings
	scope         *secrets.Scope
	logger        *logging.Logger
	pool          *persistence.Pool
	decider       Decider
	meter         *instruments
	now           func() time.Time
	buildStore    func(*persistence.Pool) (objectmodel.Store, error)
	buildProvider func() (objectmodel.Provider, error)

	mu        sync.Mutex
	started   bool
	stopped   bool
	keys      *crypt.KeySet
	provider  objectmodel.Provider
	store     objectmodel.Store
	authority *PresignAuthority
	sink      EventSink
	access    *provenance.Access

	// sessions holds the in-process transfer state: the running whole-object
	// hash, the landed part descriptors and the multipart handle. A process
	// crash loses it, the session expires, and the reconciliation sweeper
	// reaps the never-committed bytes — the resumable seam is the session
	// row, and the in-process state is the current reality.
	sessions sync.Map // TransferID -> *uploadState
}

// uploadState is one in-flight upload session's process-local state.
type uploadState struct {
	mu        sync.Mutex
	handle    objectmodel.MultipartHandle
	multipart bool
	parts     []objectmodel.PartDescriptor
	hasher    *hashAccumulator
	bytes     int64
	bindings  []AnchorBinding
	family    objectmodel.MediaFamily
	sniffed   bool
	aborted   bool
}

// New constructs the objectstore service. The scope carries this consumer's
// secrets; the decider is the identity engine; both key material and
// provider credentials resolve at Start, never at construction.
func New(s Settings, scope *secrets.Scope, logger *logging.Logger, pool *persistence.Pool, decider Decider, meter otelmetric.Meter, now func() time.Time) (*Service, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	if scope == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilScope, detailNilScope)
	}
	if logger == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilLogger, detailNilLogger)
	}
	if pool == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilPool, detailNilPool)
	}
	if decider == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilDecider, detailNilDecider)
	}
	if now == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilNow, detailNilNow)
	}
	instruments, err := newInstruments(meter)
	if err != nil {
		return nil, err
	}
	nowFn := now
	return &Service{
		settings: s,
		scope:    scope,
		logger:   logger,
		pool:     pool,
		decider:  decider,
		meter:    instruments,
		now:      now,
		buildStore: func(p *persistence.Pool) (objectmodel.Store, error) {
			return pgstore.New(p)
		},
		buildProvider: func() (objectmodel.Provider, error) {
			return buildProvider(s, scope, nowFn)
		},
	}, nil
}

// Name identifies the component on the runtime.
func (s *Service) Name() string { return "objectstore" }

// Start resolves the key material and the storage credential inside the
// vault's Use callbacks, constructs the provider and verifies its
// configuration, and builds the metadata store and the presign authority.
func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return faults.New(faults.CategoryInternal, codeStartState, detailStartState)
	}
	if s.started {
		return faults.New(faults.CategoryInternal, codeStartState, detailStartState)
	}
	keys, err := s.resolveKeys()
	if err != nil {
		return err
	}
	provider, err := s.buildProvider()
	if err != nil {
		return err
	}
	if err := provider.VerifyConfig(ctx); err != nil {
		return err
	}
	store, err := s.buildStore(s.pool)
	if err != nil {
		return err
	}
	authority, err := NewPresignAuthority(keys, s.settings.PresignTTL, s.now)
	if err != nil {
		return err
	}
	s.keys = keys
	s.provider = provider
	s.store = store
	s.authority = authority
	s.started = true
	s.logger.Info(ctx, eventProviderVerified, slog.String(attrProvider, string(s.settings.Provider)))
	return nil
}

// Report describes the service's readiness contribution. The provider's
// health is probed lazily: a provider that was verified at start reports
// ready, and a failed operation between reports withdraws readiness until
// a later probe passes — liveness is never touched (the Stage 03 rule).
func (s *Service) Report(ctx context.Context) runtime.Report {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started || s.stopped {
		return runtime.Report{Ready: false, Detail: detailNotStarted}
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeBudget)
	defer cancel()
	if err := s.provider.VerifyConfig(probeCtx); err != nil {
		return runtime.Report{Ready: false, Detail: detailProviderUnwell}
	}
	return runtime.Report{Ready: true, Detail: detailStarted}
}

// Stop releases the service's claim on the session state. Key material
// lives in the vault, whose Close wipes it; the provider owns nothing to
// release.
func (s *Service) Stop(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return nil
	}
	s.stopped = true
	return nil
}

// SetSink wires the lifecycle participation seam. The composition root
// connects the data lifecycle's implementation once it exists; a nil sink
// is the unwired state and commits carry no lifecycle records.
func (s *Service) SetSink(sink EventSink) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sink = sink
}

// SetAccess wires the governed reveal access instance. The composition root
// hands the one GovernedAccess instance it loaded; this package is the
// second production entry on the reveal list, and the streaming upload is
// the only reveal site.
func (s *Service) SetAccess(access *provenance.Access) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.access = access
}

// probeBudget bounds the readiness probe's provider call.
const probeBudget = 3 * time.Second

// resolveKeys resolves the objectstore KEK inside the vault's Use callback.
func (s *Service) resolveKeys() (*crypt.KeySet, error) {
	secret, err := s.scope.Secret(KERequirementName)
	if err != nil {
		return nil, faults.Wrap(err, faults.CategoryConfiguration, codeKeyResolution, detailKeyResolution)
	}
	var keys *crypt.KeySet
	if err := secret.Use(func(material []byte) error {
		resolved, err := crypt.NewKeySet(material)
		if err != nil {
			return err
		}
		keys = resolved
		return nil
	}); err != nil {
		return nil, faults.Wrap(err, faults.CategoryConfiguration, codeKeyResolution, detailKeyResolution)
	}
	return keys, nil
}

// newS3Provider constructs the S3-compatible driver from the settings and
// the vault-held credential.
func newS3Provider(s Settings, secret secrets.Secret, now func() time.Time) (objectmodel.Provider, error) {
	return s3provider.New(s3provider.Config{
		Endpoint:          s.S3.Endpoint,
		Region:            s.S3.Region,
		Bucket:            s.S3.Bucket,
		ForcePathStyle:    s.S3.ForcePathStyle,
		RequireVersioning: s.RequireVersioning,
	}, secret, now)
}

// buildProvider constructs the selected driver. The selection is explicit:
// an unknown value fails construction, never a silent default.
func buildProvider(s Settings, scope *secrets.Scope, now func() time.Time) (objectmodel.Provider, error) {
	switch s.Provider {
	case ProviderFilesystem:
		return fsprovider.New(s.FilesystemRoot)
	case ProviderMemory:
		return memprovider.New(), nil
	case ProviderS3:
		secret, err := scope.Secret(CredentialsRequirementName)
		if err != nil {
			return nil, faults.Wrap(err, faults.CategoryConfiguration, codeProviderConfig, detailProviderConfig)
		}
		return newS3Provider(s, secret, now)
	default:
		return nil, faults.New(faults.CategoryConfiguration, codeProviderConfig, detailProviderConfig)
	}
}

// live returns the started service's parts, refusing before Start.
func (s *Service) live() (*crypt.KeySet, objectmodel.Provider, objectmodel.Store, *PresignAuthority, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started || s.stopped {
		return nil, nil, nil, nil, faults.New(faults.CategoryInternal, codeStartState, detailStartState)
	}
	return s.keys, s.provider, s.store, s.authority, nil
}

// sinkOf returns the wired lifecycle sink (nil until the composition root
// wires it).
func (s *Service) sinkOf() EventSink {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sink
}

// secured requires a security context and returns it; unauthenticated is
// denied before any storage is touched.
func secured(ctx context.Context) (identity.SecurityContext, error) {
	sec, ok := identity.FromContext(ctx)
	if !ok {
		return identity.SecurityContext{}, faults.New(faults.CategoryValidation, codeNoContext, detailNoContext)
	}
	return sec, nil
}

// decide asks the identity engine one typed request and refuses on a deny
// or an engine failure: "no" is an answer, a broken engine is an error.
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

// requireTenant proves a caller-named tenant matches the context's tenant:
// the stamp is transport a caller cannot choose.
func requireTenant(sec identity.SecurityContext, tenant identity.TenantID) error {
	if sec.Tenant() != tenant {
		return faults.New(faults.CategoryAuthorization, codeWrongTenant, detailWrongTenant)
	}
	return nil
}

// Stat reports one object version's meaning and byte facts without
// transferring bytes. The authorization decision runs first; a foreign
// tenant's object is indistinguishable from a missing one.
func (s *Service) Stat(ctx context.Context, ref ObjectRef) (ObjectStat, error) {
	sec, err := secured(ctx)
	if err != nil {
		return ObjectStat{}, err
	}
	if err := requireTenant(sec, ref.Tenant); err != nil {
		return ObjectStat{}, err
	}
	_, _, store, _, err := s.live()
	if err != nil {
		return ObjectStat{}, err
	}
	object, version, err := resolveVersion(ctx, store, sec, ref)
	if err != nil {
		return ObjectStat{}, err
	}
	// The authorization decision runs first: the object's own owner and kind
	// name the owner-class resource, exactly as the presign issuance asks it,
	// and a denied context receives no facts. The store walls underneath
	// still answer a foreign principal the same nothing a missing object
	// would.
	if _, err := s.decide(ctx, sec, identity.ActionObjectRead, identity.Resource{
		Shape: identity.ResourceOwnerClass, Tenant: sec.Tenant(), Owner: object.Owner, Value: string(object.Kind),
	}); err != nil {
		return ObjectStat{}, err
	}
	stat := ObjectStat{
		Ref:     ObjectRef{Tenant: object.Tenant, Object: object.ID, Version: version.Version},
		Kind:    object.Kind,
		Owner:   object.Owner,
		State:   object.State,
		Version: ObjectVersionStat{Reason: version.Reason, CorrectsVersion: version.CorrectsVersion, Size: sizeOf(version), CreatedAt: version.CreatedAt},
	}
	if !version.BlobHash.IsZero() {
		blobRef := objectmodel.BlobRef{Tenant: object.Tenant, Algorithm: objectmodel.AlgorithmSHA256, Hash: version.BlobHash}
		if blob, err := readBlob(ctx, store, sec, blobRef); err == nil {
			stat.Blob = BlobStat{Hash: blob.Hash, Size: blob.Size, State: blob.State, KeyVersion: blob.KeyVersion, VerifiedAt: blob.LastVerified}
		}
	}
	return stat, nil
}

// Attachments lists one object's bindings, the live ones ahead of the
// detached history — the anchor roles the lifecycle seam resolves
// policies from, and the surface its sweep consults when no commit fact
// carries the set. The authorization decision runs first; a foreign
// tenant's object is indistinguishable from a missing one.
func (s *Service) Attachments(ctx context.Context, ref ObjectRef) ([]Attachment, error) {
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireTenant(sec, ref.Tenant); err != nil {
		return nil, err
	}
	_, _, store, _, err := s.live()
	if err != nil {
		return nil, err
	}
	object, err := store.Object(ctx, sec.Tenant(), ref.Object)
	if err != nil {
		return nil, err
	}
	if _, err := s.decide(ctx, sec, identity.ActionObjectRead, identity.Resource{
		Shape: identity.ResourceOwnerClass, Tenant: sec.Tenant(), Owner: object.Owner, Value: string(object.Kind),
	}); err != nil {
		return nil, err
	}
	return store.AttachmentsByObject(ctx, sec.Tenant(), ref.Object)
}

// ObjectsCitingBlob lists the distinct objects whose versions cite one
// blob — the integrity fan-out's seed set the lifecycle seam walks the
// downstream derivations from. The list walls answer exactly what the
// store's policies answer: the tenant's own citing objects, nothing
// cross-tenant.
func (s *Service) ObjectsCitingBlob(ctx context.Context, ref BlobRef) ([]ObjectID, error) {
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireTenant(sec, ref.Tenant); err != nil {
		return nil, err
	}
	_, _, store, _, err := s.live()
	if err != nil {
		return nil, err
	}
	return store.ObjectsCitingBlob(ctx, sec.Tenant(), ref)
}

// ListByKind returns one kind's objects for the caller's tenant, oldest
// first, keyset-paginated by the time-ordered object identifier.
func (s *Service) ListByKind(ctx context.Context, query KindQuery) ([]ObjectSummary, error) {
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireTenant(sec, query.Tenant); err != nil {
		return nil, err
	}
	_, _, store, _, err := s.live()
	if err != nil {
		return nil, err
	}
	records, err := store.ListObjectsByKind(ctx, sec.Tenant(), query.Kind, query.Cursor, query.Limit)
	if err != nil {
		return nil, err
	}
	out := make([]ObjectSummary, 0, len(records))
	for _, record := range records {
		out = append(out, ObjectSummary{
			Ref:   ObjectRef{Tenant: record.Tenant, Object: record.ID, Version: record.CurrentVersion},
			Kind:  record.Kind,
			Owner: record.Owner,
			State: record.State,
		})
	}
	return out, nil
}

// Sample returns one bounded sample of the caller's tenant's objects
// across every kind, oldest-identifier first — the restore drill's
// sampling read. The summary carries identifiers and technical facts only,
// never content.
func (s *Service) Sample(ctx context.Context, tenant identity.TenantID, limit int) ([]ObjectSummary, error) {
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireTenant(sec, tenant); err != nil {
		return nil, err
	}
	_, _, store, _, err := s.live()
	if err != nil {
		return nil, err
	}
	records, err := store.ListObjectSample(ctx, sec.Tenant(), limit)
	if err != nil {
		return nil, err
	}
	out := make([]ObjectSummary, 0, len(records))
	for _, record := range records {
		out = append(out, ObjectSummary{
			Ref:   ObjectRef{Tenant: record.Tenant, Object: record.ID, Version: record.CurrentVersion},
			Kind:  record.Kind,
			Owner: record.Owner,
			State: record.State,
		})
	}
	return out, nil
}

// SetState records one lifecycle state transition on the objectstore's
// projection, fenced on the expected current state; the lifecycle engine
// calls this to project the state machine's verdicts, and a concurrent
// transition wins.
func (s *Service) SetState(ctx context.Context, r persistence.Runner, tenant identity.TenantID, id objectmodel.ObjectID, from, to objectmodel.ObjectState, at time.Time) error {
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	if err := requireTenant(sec, tenant); err != nil {
		return err
	}
	_, _, store, _, err := s.live()
	if err != nil {
		return err
	}
	return store.SetObjectState(ctx, r, tenant, id, from, to, at)
}

// TransitionBlobClass moves one archived object's bytes into the
// infrequent-access storage class through the provider's own
// ETag-pinned class transition, executing the policy's tier action
// (research Part 11: the sweeper instructs the provider). A provider
// without the class-transition capability answers the configuration
// fault — archival stays a state, exactly as the research records for
// providers without deep classes. A metadata-only object (no blob on
// its current version) has no bytes to tier and answers success.
func (s *Service) TransitionBlobClass(ctx context.Context, tenant identity.TenantID, id objectmodel.ObjectID) error {
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	if err := requireTenant(sec, tenant); err != nil {
		return err
	}
	keys, provider, store, _, err := s.live()
	if err != nil {
		return err
	}
	_ = keys
	if _, err := s.decide(ctx, sec, identity.ActionObjectManage,
		identity.Resource{Shape: identity.ResourceTenant, Tenant: sec.Tenant()}); err != nil {
		return err
	}
	version, err := store.CurrentVersion(ctx, sec.Tenant(), id)
	if err != nil {
		return err
	}
	if version.BlobHash.IsZero() {
		// A metadata-only version has no bytes to tier.
		return nil
	}
	ref := objectmodel.BlobRef{Tenant: sec.Tenant(), Algorithm: objectmodel.AlgorithmSHA256, Hash: version.BlobHash}
	blob, err := store.Blob(ctx, ref)
	if err != nil {
		if errors.Is(err, objectmodel.ErrBlobNotFound) {
			// The blob row is the content-address truth; its absence is
			// the dangling case the reconcile pass quarantines. Nothing
			// to tier.
			return nil
		}
		return err
	}
	transitioner, ok := provider.(objectmodel.ClassTransitioner)
	if !ok {
		return faults.New(faults.CategoryConfiguration, codeProviderConfig, detailProviderConfig)
	}
	stat, err := provider.Head(ctx, blob.ProviderKey)
	if err != nil {
		return err
	}
	return transitioner.TransitionClass(ctx, blob.ProviderKey, objectmodel.StorageClassInfrequentAccess, stat.ETag)
}

// RestoreObject performs one audited reverse state transition on the
// objectstore's projection: archived to active is the restore, detached to
// active is the re-bind, quarantined to active is the un-quarantine. The
// operation is authorization-gated (object-manage, the audit pass's own
// question), refuses every other shape with the lifecycle domain's
// transition-refusal code, and lands through the fenced state write with
// the lifecycle seam notified on the same Runner — the fence's stale answer
// means a concurrent transition won.
func (s *Service) RestoreObject(ctx context.Context, tenant identity.TenantID, id objectmodel.ObjectID) (objectmodel.ObjectState, error) {
	sec, err := secured(ctx)
	if err != nil {
		return objectmodel.ObjectState(""), err
	}
	if err := requireTenant(sec, tenant); err != nil {
		return objectmodel.ObjectState(""), err
	}
	_, _, store, _, err := s.live()
	if err != nil {
		return objectmodel.ObjectState(""), err
	}
	if _, err := s.decide(ctx, sec, identity.ActionObjectManage,
		identity.Resource{Shape: identity.ResourceTenant, Tenant: sec.Tenant()}); err != nil {
		return objectmodel.ObjectState(""), err
	}
	object, err := store.Object(ctx, sec.Tenant(), id)
	if err != nil {
		return objectmodel.ObjectState(""), err
	}
	switch object.State {
	case objectmodel.ObjectArchived, objectmodel.ObjectDetached, objectmodel.ObjectQuarantined:
		// The three reverse recoveries the monotonic machine allows through
		// explicit, audited service operations.
	default:
		return objectmodel.ObjectState(""), faults.New(faults.CategoryValidation, codeTransitionInvalid, detailTransitionInvalid)
	}
	from := object.State
	now := s.now()
	if err := s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		if err := store.SetObjectState(ctx, r, tenant, id, from, objectmodel.ObjectActive, now); err != nil {
			return err
		}
		if sink := s.sinkOf(); sink != nil {
			return sink.OnRestored(ctx, r, RestoreFact{
				Tenant: tenant, Object: id, From: from, To: objectmodel.ObjectActive,
				Actor: sec.Principal(), RestoredAt: now,
			})
		}
		return nil
	}); err != nil {
		return objectmodel.ObjectState(""), err
	}
	s.meter.restores.Add(ctx, 1)
	return from, nil
}

// AppendVersion adds one immutable version to an existing object through
// the caller's transaction: a revision, a correction (naming the version it
// corrects), an import, or a metadata-only change. The blob reference count
// moves inside the same transaction, and the lifecycle seam records the
// fact. Authorization runs first; a foreign object is indistinguishable
// from a missing one.
func (s *Service) AppendVersion(ctx context.Context, r persistence.Runner, req VersionRequest) (ObjectRef, error) {
	sec, err := secured(ctx)
	if err != nil {
		return ObjectRef{}, err
	}
	if err := requireTenant(sec, req.Tenant); err != nil {
		return ObjectRef{}, err
	}
	keys, _, store, _, err := s.live()
	if err != nil {
		return ObjectRef{}, err
	}
	if _, err := s.decide(ctx, sec, identity.ActionObjectWrite, identity.Resource{
		Shape: identity.ResourceOwnerClass, Tenant: sec.Tenant(), Owner: ownerFor(sec, req.Owner), Value: string(req.Kind),
	}); err != nil {
		return ObjectRef{}, err
	}
	object, err := store.Object(ctx, sec.Tenant(), req.Object)
	if err != nil {
		return ObjectRef{}, err
	}
	if object.Kind != req.Kind {
		return ObjectRef{}, faults.New(faults.CategoryValidation, codeKindUnknown, detailKindUnknown)
	}
	kind, err := store.Kind(ctx, req.Kind)
	if err != nil {
		return ObjectRef{}, err
	}
	if kind.State != objectmodel.KindActive {
		return ObjectRef{}, faults.New(faults.CategoryValidation, codeKindDeprecated, detailKindDeprecated)
	}
	if err := s.validateKindMetadata(kind, req.Metadata); err != nil {
		return ObjectRef{}, err
	}
	if req.Size > ceilingFor(kind, s.settings.MaxObjectBytes) {
		return ObjectRef{}, faults.New(faults.CategoryValidation, codeSizeExceeded, detailSizeExceeded)
	}
	if s.settings.Quotas.MaxVersionsPerObject > 0 && object.CurrentVersion >= int(s.settings.Quotas.MaxVersionsPerObject) {
		return ObjectRef{}, faults.New(faults.CategoryResource, codeQuotaExceeded, detailQuotaExceeded)
	}
	if !req.Blob.IsZero() {
		if _, err := referenceBlob(ctx, store, r, sec, req.Blob, req.Size, keys.Version()); err != nil {
			return ObjectRef{}, err
		}
	}
	version := objectmodel.ObjectVersion{
		Object: req.Object, Version: object.CurrentVersion + 1, Tenant: req.Tenant,
		BlobHash: req.Blob.Hash, Metadata: req.Metadata, Reason: req.Reason,
		CorrectsVersion: req.CorrectsVersion, Actor: sec.Principal(), Basis: req.Basis,
		Correlation: req.Correlation, CreatedAt: s.now(),
	}
	if err := version.Validate(); err != nil {
		return ObjectRef{}, faults.Wrap(err, faults.CategoryValidation, codeTransferDecode, err.Error())
	}
	updated, err := store.AppendObjectVersion(ctx, r, version, object.CurrentVersion)
	if err != nil {
		return ObjectRef{}, err
	}
	if sink := s.sinkOf(); sink != nil {
		// The fact's anchor set is the object's live bindings — the
		// decision-input read the lifecycle seam resolves its anchor-role
		// policy stage from, with detached history filtered out because
		// the fact is the anchors that bind now. AppendVersion binds
		// nothing, so the store's live answer is the complete set.
		stored, err := store.AttachmentsByObject(ctx, sec.Tenant(), updated.ID)
		if err != nil {
			return ObjectRef{}, err
		}
		live := make([]objectmodel.Attachment, 0, len(stored))
		for _, anchor := range stored {
			if !anchor.IsDetached {
				live = append(live, anchor)
			}
		}
		fact := CommitFact{
			Tenant: req.Tenant, Object: updated.ID, Version: version.Version, Kind: req.Kind,
			Owner: updated.Owner, Reason: req.Reason, Corrects: req.CorrectsVersion,
			Blob: req.Blob, Size: req.Size, Actor: sec.Principal(), Basis: req.Basis,
			Correlation: req.Correlation, CommittedAt: version.CreatedAt,
			Anchors: live,
		}
		if err := sink.OnCommit(ctx, r, fact); err != nil {
			return ObjectRef{}, err
		}
	}
	return ObjectRef{Tenant: req.Tenant, Object: updated.ID, Version: version.Version}, nil
}

// Read streams one object version's bytes under the caller's verification
// mode. Quarantined and detached objects refuse; archived objects refuse
// with the polite archived fault until a policy restores them. Verified
// reads stamp the blob's last-verified time and record an integrity check
// row: reads are integrity checks that pay rent.
func (s *Service) Read(ctx context.Context, ref ObjectRef, spec objectmodel.RangeSpec, verify VerifyMode) (io.ReadCloser, ObjectStat, error) {
	return s.openRead(ctx, ref, spec, verify)
}

// openRead is the one verified read path every byte egress shares.
func (s *Service) openRead(ctx context.Context, ref ObjectRef, spec objectmodel.RangeSpec, verify VerifyMode) (io.ReadCloser, ObjectStat, error) {
	sec, err := secured(ctx)
	if err != nil {
		return nil, ObjectStat{}, err
	}
	if err := requireTenant(sec, ref.Tenant); err != nil {
		return nil, ObjectStat{}, err
	}
	keys, provider, store, _, err := s.live()
	if err != nil {
		return nil, ObjectStat{}, err
	}
	object, version, err := resolveVersion(ctx, store, sec, ref)
	if err != nil {
		return nil, ObjectStat{}, err
	}
	if verify == VerifyDefault {
		kind, err := store.Kind(ctx, object.Kind)
		if err != nil {
			return nil, ObjectStat{}, err
		}
		verify = verifyModeForClass(kind.RetentionClass)
	}
	// The authorization decision runs first, on the object's own owner and
	// kind — the same owner-class resource the presign issuance asks about —
	// and a denied context receives no bytes. The store walls underneath
	// still answer a foreign principal the same nothing a missing object
	// would.
	if _, err := s.decide(ctx, sec, identity.ActionObjectRead, identity.Resource{
		Shape: identity.ResourceOwnerClass, Tenant: sec.Tenant(), Owner: object.Owner, Value: string(object.Kind),
	}); err != nil {
		return nil, ObjectStat{}, err
	}
	// Archived objects refuse with the polite archived fault until a policy
	// restores them; quarantined and detached objects refuse as unknown.
	if object.State == objectmodel.ObjectArchived {
		return nil, ObjectStat{}, faults.New(faults.CategoryValidation, codeArchived, detailArchived)
	}
	if !object.State.ServesByteReads() {
		return nil, ObjectStat{}, faults.New(faults.CategoryValidation, codeObjectUnknown, detailObjectUnknown)
	}
	if version.BlobHash.IsZero() {
		return nil, ObjectStat{}, faults.New(faults.CategoryValidation, codeKeyNotFound, detailKeyNotFound)
	}
	blobRef := objectmodel.BlobRef{Tenant: object.Tenant, Algorithm: objectmodel.AlgorithmSHA256, Hash: version.BlobHash}
	blob, err := readBlob(ctx, store, sec, blobRef)
	if err != nil {
		return nil, ObjectStat{}, err
	}
	if blob.State == objectmodel.BlobQuarantined {
		return nil, ObjectStat{}, faults.New(faults.CategoryValidation, codeObjectUnknown, detailObjectUnknown)
	}
	closer, plain, mode, err := s.openPlainStream(ctx, keys, provider, blobRef, blob, spec, sizeOf(version), verify)
	if err != nil {
		return nil, ObjectStat{}, err
	}
	stat := ObjectStat{
		Ref:  ObjectRef{Tenant: object.Tenant, Object: object.ID, Version: version.Version},
		Kind: object.Kind, Owner: object.Owner, State: object.State,
		Version: ObjectVersionStat{Reason: version.Reason, CorrectsVersion: version.CorrectsVersion, Size: sizeOf(version), CreatedAt: version.CreatedAt},
		Blob:    BlobStat{Hash: blob.Hash, Size: blob.Size, State: blob.State, KeyVersion: blob.KeyVersion, VerifiedAt: blob.LastVerified},
	}
	reader := &verifiedReader{
		ctx:     ctx,
		service: s,
		store:   store,
		sec:     sec,
		blob:    blobRef,
		mode:    mode,
		inner:   plain,
		closer:  closer,
		hasher:  newHashAccumulator(),
	}
	s.meter.downloadsServed.Add(ctx, 1)
	return reader, stat, nil
}

// openPlainStream opens the plaintext stream for one verified read: the
// whole object when the range names the whole object, or the sealed chunk
// window covering the requested plaintext range otherwise. The whole read
// keeps the caller's verification mode; a range cannot match the
// whole-object content address, so the range mode's discipline is the
// sample contract — the per-chunk AEAD authentication plus the verified
// stamp — exactly as the sample mode documents it. The returned closer is
// the provider stream the caller must close underneath the plaintext.
func (s *Service) openPlainStream(ctx context.Context, keys *crypt.KeySet, provider objectmodel.Provider, blobRef objectmodel.BlobRef, blob objectmodel.BlobRecord, spec objectmodel.RangeSpec, size int64, mode VerifyMode) (io.Closer, io.Reader, VerifyMode, error) {
	// The whole object: the header-validated stream, the caller's mode.
	if spec.Start == 0 && (spec.Length == 0 || spec.Length >= size) {
		stream, _, err := provider.Get(ctx, blob.ProviderKey, objectmodel.RangeSpec{})
		if err != nil {
			return nil, nil, mode, err
		}
		return stream, keys.OpenStream(blobRef.Tenant, stream, blob.KeyVersion), mode, nil
	}
	// One plaintext range: map it onto the sealed chunk window that covers
	// it, decode that window from its first chunk boundary, and deliver the
	// requested slice of the plaintext.
	offset, count, chunks, ok := crypt.PlainRangeLayout(size, spec.Start, spec.Length)
	if !ok {
		return nil, nil, mode, objectmodel.ErrRangeInvalid
	}
	if chunks == 0 {
		// An empty window — the range starts at the object's end — delivers
		// zero bytes and stamps nothing.
		empty := io.NopCloser(bytes.NewReader(nil))
		return empty, bytes.NewReader(nil), VerifyNone, nil
	}
	sealed, _, err := provider.Get(ctx, blob.ProviderKey, objectmodel.RangeSpec{Start: offset, Length: count})
	if err != nil {
		return nil, nil, VerifySample, err
	}
	aligned := keys.OpenStreamRange(blobRef.Tenant, sealed, blob.KeyVersion, chunks)
	skip := spec.Start - (spec.Start/crypt.ChunkPlainMax)*crypt.ChunkPlainMax
	remain := int64(-1)
	if spec.Length > 0 {
		remain = spec.Length
	}
	return sealed, &windowReader{inner: aligned, skip: skip, remain: remain}, VerifySample, nil
}

// windowReader delivers one aligned plaintext window's requested slice: it
// skips to the range's start inside the first covering chunk and stops after
// the requested length, leaving the window's remainder unread.
type windowReader struct {
	inner  io.Reader
	skip   int64
	remain int64 // bytes left to deliver; negative means to the window's end
}

// Read implements io.Reader over the window's requested slice.
func (w *windowReader) Read(p []byte) (int, error) {
	if w.skip > 0 {
		if _, err := io.CopyN(io.Discard, w.inner, w.skip); err != nil {
			return 0, io.EOF
		}
		w.skip = 0
	}
	if w.remain == 0 {
		return 0, io.EOF
	}
	n, err := w.inner.Read(p)
	if w.remain > 0 {
		if int64(n) > w.remain {
			n = int(w.remain)
		}
		w.remain -= int64(n)
		if w.remain == 0 {
			return n, io.EOF
		}
	}
	return n, err
}

// verifiedReader wraps one read: it hashes the plaintext as it flows
// (full mode), stamps the blob verified and records the integrity row when
// the stream completes within the read's context, and closes the provider
// stream underneath.
type verifiedReader struct {
	ctx     context.Context
	service *Service
	store   objectmodel.Store
	sec     identity.SecurityContext
	blob    objectmodel.BlobRef
	mode    VerifyMode
	inner   io.Reader
	closer  io.Closer
	hasher  *hashAccumulator
	done    bool
}

// Read flows the plaintext through the verification hasher.
func (v *verifiedReader) Read(p []byte) (int, error) {
	n, err := v.inner.Read(p)
	if n > 0 {
		v.hasher.write(p[:n])
		v.service.meter.bytesHashed.Add(v.ctx, int64(n))
	}
	if err == io.EOF && !v.done {
		v.done = true
		v.finish()
	}
	return n, err
}

// Close closes the provider stream and finishes verification if the caller
// abandoned the stream early.
func (v *verifiedReader) Close() error {
	if !v.done {
		v.done = true
		v.finish()
	}
	return v.closer.Close()
}

// finish stamps the verified time and records the integrity row for the
// completed read.
func (v *verifiedReader) finish() {
	switch v.mode {
	case VerifyFull:
		if !v.hasher.matches(v.blob.Hash) {
			v.service.meter.recordAudit(v.ctx, objectmodel.CheckTypeRead, outcomeFailed)
			v.recordRead(objectmodel.OutcomeFailed)
			return
		}
		v.service.meter.recordAudit(v.ctx, objectmodel.CheckTypeRead, outcomePassed)
		v.recordRead(objectmodel.OutcomePassed)
	case VerifySample:
		v.service.meter.recordAudit(v.ctx, objectmodel.CheckTypeRead, outcomePassed)
		v.recordRead(objectmodel.OutcomePassed)
	case VerifyNone:
		// AEAD authentication covers everything read; no stamp, no row.
	}
}

// recordRead stamps the blob and appends the integrity row in one
// transaction; a failure here is logged, never surfaced as a read failure —
// the bytes already flowed correctly.
func (v *verifiedReader) recordRead(outcome string) {
	ctx := v.ctx
	err := v.service.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		if outcome == objectmodel.OutcomePassed {
			if err := v.store.TouchBlobVerified(ctx, r, v.blob, v.service.now()); err != nil {
				return err
			}
		}
		return v.store.InsertIntegrityCheck(ctx, r, objectmodel.IntegrityCheck{
			ID: objectmodel.NewCheckID(), Tenant: v.blob.Tenant, Blob: v.blob,
			CheckType: objectmodel.CheckTypeRead, Outcome: outcome,
			Checker: v.sec.Principal(), CheckedAt: v.service.now(),
		})
	})
	if err != nil {
		v.service.logger.Warn(ctx, "objectstore_read_check_failed", slog.Any("fault", err))
	}
}

// sizeOf returns one version's plaintext size.
func sizeOf(version objectmodel.ObjectVersion) int64 {
	return version.Size
}

// resolveVersion loads the object and the named version (or the current one
// when the reference carries version zero).
func resolveVersion(ctx context.Context, store objectmodel.Store, sec identity.SecurityContext, ref ObjectRef) (objectmodel.ObjectRecord, objectmodel.ObjectVersion, error) {
	object, err := store.Object(ctx, sec.Tenant(), ref.Object)
	if err != nil {
		return objectmodel.ObjectRecord{}, objectmodel.ObjectVersion{}, err
	}
	if ref.Version == 0 {
		version, err := store.CurrentVersion(ctx, sec.Tenant(), ref.Object)
		if err != nil {
			return objectmodel.ObjectRecord{}, objectmodel.ObjectVersion{}, err
		}
		return object, version, nil
	}
	version, err := store.ObjectVersion(ctx, sec.Tenant(), ref.Object, ref.Version)
	if err != nil {
		return objectmodel.ObjectRecord{}, objectmodel.ObjectVersion{}, err
	}
	return object, version, nil
}

// readBlob loads one blob row.
func readBlob(ctx context.Context, store objectmodel.Store, sec identity.SecurityContext, ref objectmodel.BlobRef) (objectmodel.BlobRecord, error) {
	_ = sec
	return store.Blob(ctx, ref)
}

// referenceBlob inserts or references one blob inside the caller's
// transaction.
func referenceBlob(ctx context.Context, store objectmodel.Store, r persistence.Runner, sec identity.SecurityContext, ref objectmodel.BlobRef, size int64, keyVersion int) (objectmodel.BlobRecord, error) {
	record, _, err := store.ReferenceBlob(ctx, r, objectmodel.BlobRecord{
		ID: objectmodel.NewBlobID(), Tenant: ref.Tenant, Algorithm: ref.Algorithm, Hash: ref.Hash,
		Size: size, ProviderKey: ref.Key(), KeyVersion: keyVersion, RefCount: 1,
		State: objectmodel.BlobAvailable, FirstSeenAt: time.Time{}, LastVerified: time.Time{}, UpdatedAt: time.Time{},
	})
	return record, err
}

// ceilingFor picks the kind's ceiling when one exists, never above the
// global maximum.
func ceilingFor(kind objectmodel.KindRecord, globalMax int64) int64 {
	ceiling := globalMax
	if kind.MaxSizeBytes > 0 && kind.MaxSizeBytes < ceiling {
		ceiling = kind.MaxSizeBytes
	}
	return ceiling
}

// ownerFor maps the requested owner to the decision resource's owner field.
func ownerFor(sec identity.SecurityContext, requested identity.PrincipalID) identity.PrincipalID {
	if requested.IsZero() {
		return sec.Principal()
	}
	return requested
}

// validateKindMetadata proves one metadata document satisfies the kind's
// declared schema: a kind with no schema accepts any JSON object (the
// free-form arm still demands the object floor), a kind with a schema
// accepts exactly the declared fields with their declared types.
func (s *Service) validateKindMetadata(kind objectmodel.KindRecord, metadata []byte) error {
	if len(kind.MetadataSchema) == 0 {
		if len(metadata) == 0 {
			return nil
		}
		// The object floor: null answers the any-probe with a nil value
		// and scalars with their own types, where the map probe would
		// silently accept null.
		var floor any
		if err := json.Unmarshal(metadata, &floor); err != nil {
			return faults.New(faults.CategoryValidation, codeMetadataInvalid, detailMetadataInvalid)
		}
		if _, isObject := floor.(map[string]any); !isObject {
			return faults.New(faults.CategoryValidation, codeMetadataInvalid, detailMetadataInvalid)
		}
		return nil
	}
	schema, err := objectmodel.DecodeMetadataSchema(kind.MetadataSchema)
	if err != nil {
		return faults.New(faults.CategoryValidation, codeMetadataInvalid, detailMetadataInvalid)
	}
	if err := schema.ValidateMetadataDocument(metadata); err != nil {
		return faults.New(faults.CategoryValidation, codeMetadataInvalid, detailMetadataInvalid)
	}
	return nil
}

// verifyModeForClass resolves the default read verification from the
// object's kind retention class: the durable and standard classes read
// with full fidelity, the transient and brief classes sample, and every
// other value defaults to full — the conservative arm.
func verifyModeForClass(class objectmodel.RetentionClass) VerifyMode {
	switch class {
	case objectmodel.ClassTransient, objectmodel.ClassBrief:
		return VerifySample
	default:
		return VerifyFull
	}
}
