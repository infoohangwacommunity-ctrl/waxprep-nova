// Package memstore implements the datalifecycle's in-memory store: the
// lifecyclemodel.Store contract over mutex-guarded maps, enforcing the
// same walls the PostgreSQL store's row-level security policies enforce —
// a request without a security context is a fault before any state is
// touched, a foreign tenant's rows are indistinguishable from missing
// ones, a non-service actor reads nothing and writes nothing at all, and
// the two global system registries answer service actors of every tenant.
// The shared contract suite runs against both stores, so the memory model
// and the database are held to one contract on the one property where
// silent divergence would be a breach instead of a bug — the Stage 07
// review's first correction was a memory store whose walls diverged from
// its database.
//
// It does not own: the lifecycle engine's policy math and sweep
// orchestration (the parent package's service batches), the vocabularies'
// meanings (internal/datalifecycle/internal/lifecyclemodel owns them), or
// any persistence mechanics — the Runner parameters are the contract's
// transaction surface and the memory store's transaction is its mutex, so
// the runner is accepted and unused. Record shapes are proved by the
// model's own Validate before any map is touched, the same proof the
// PostgreSQL store runs above its database CHECKs, so the emit guard and
// the couplings refuse identically in both stores. Development and tests
// construct this store; production constructs the PostgreSQL store.
package memstore

import (
	"bytes"
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle/internal/lifecyclemodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// Store fault codes, fixed technical identifiers declared locally with the
// same names and values the PostgreSQL store carries, so the shared
// contract suite holds both stores to the same strings — the crypt package
// precedent: each package declares its own codes.
const (
	codeNoContext       = "LIFECYCLE-NO-CONTEXT"
	codeWrongTenant     = "LIFECYCLE-WRONG-TENANT"
	codeDenied          = "LIFECYCLE-DENIED"
	codeRecordShape     = "LIFECYCLE-RECORD-SHAPE"
	codeDuplicateRecord = "LIFECYCLE-DUPLICATE-RECORD"
	codeStoreFault      = "LIFECYCLE-STORE-FAULT"
)

// Fault details, fixed technical strings that never carry record content.
const (
	detailNoContext       = "the request carries no security context; unauthenticated is denied, never defaulted"
	detailWrongTenant     = "the request's tenant does not match the record's tenant; the tenant is resolved by the system, never claimed by the caller"
	detailDenied          = "the write surface is granted to service principals only"
	detailRecordShape     = "the record does not carry the shape the model declares"
	detailDuplicateRecord = "a record with the same identifier already exists in the store"
	detailStoreFault      = "the lifecycle store operation failed"
)

// The store's own integrity couplings, refused with the record-shape fault
// and phrased as fixed technical sentences, never content: each names the
// rule the database's constraints enforce for the same row.
var (
	errShapeRecoveryOutcome = errors.New("lifecycle memstore: only a terminal outcome finishes a recovery record")
	errShapeRecoveryFinish  = errors.New("lifecycle memstore: a finished recovery record carries its finish time and its evidence")
)

// Store is the datalifecycle's in-memory store: the lifecyclemodel.Store
// contract over maps. The zero value is not usable; New constructs it. It
// is safe for concurrent use — one mutex is the whole transaction, so the
// multi-statement operations the PostgreSQL store wraps in one Runner
// transaction are one critical section here, and the sweeper's claim is
// the mutex's own hold — and records are stored by value with byte slices
// copied in and out, so no caller can alias stored state.
type Store struct {
	mu       sync.Mutex
	policies map[policyKey]lifecyclemodel.PolicyRecord
	records  map[lifecyclemodel.LifecycleRecordID]lifecyclemodel.LifecycleRecord
	events   map[lifecyclemodel.EventID]lifecyclemodel.EventRecord
	lastSeq  map[seqKey]int
	edges    map[lifecyclemodel.LineageEdgeID]lifecyclemodel.LineageRecord
	recovery map[lifecyclemodel.RecoveryID]lifecyclemodel.RecoveryRecord
}

// policyKey is one policy version row's identity: the (policy, version)
// pair the database carries as its primary key.
type policyKey struct {
	policy  lifecyclemodel.PolicyID
	version int
}

// seqKey is one object's sequence slot in the event log: the (tenant,
// object) pair the database's unique constraint carries with the sequence.
type seqKey struct {
	tenant identity.TenantID
	object objectstore.ObjectID
}

// New constructs the in-memory store. Every record carries its own
// timestamps from its caller, so the store judges no time of its own and
// takes no clock.
func New() *Store {
	return &Store{
		policies: make(map[policyKey]lifecyclemodel.PolicyRecord),
		records:  make(map[lifecyclemodel.LifecycleRecordID]lifecyclemodel.LifecycleRecord),
		events:   make(map[lifecyclemodel.EventID]lifecyclemodel.EventRecord),
		lastSeq:  make(map[seqKey]int),
		edges:    make(map[lifecyclemodel.LineageEdgeID]lifecyclemodel.LineageRecord),
		recovery: make(map[lifecyclemodel.RecoveryID]lifecyclemodel.RecoveryRecord),
	}
}

// secured requires the security context, exactly as the PostgreSQL store
// does: a request without one is unauthenticated, and unauthenticated is
// denied before any map is touched.
func secured(ctx context.Context) (identity.SecurityContext, error) {
	sec, ok := identity.FromContext(ctx)
	if !ok {
		return identity.SecurityContext{}, faults.New(faults.CategoryValidation, codeNoContext, detailNoContext)
	}
	return sec, nil
}

// guardService refuses a context whose principal is not a service: the
// row-level security policies grant every write surface — and every read
// surface of the two global registries — to service actors only, and the
// memory model mirrors the same clean denial so a green memory-based test
// can never mask a production refusal.
func guardService(sec identity.SecurityContext) error {
	if sec.Kind() != identity.KindService {
		return faults.New(faults.CategoryAuthorization, codeDenied, detailDenied)
	}
	return nil
}

// guardTenant refuses a tenant parameter that differs from the context's:
// the memory mirror of the policies' WITH CHECK and the statements' tenant
// predicates, which refuse a row claiming a tenant the caller's stamp does
// not carry.
func guardTenant(sec identity.SecurityContext, tenant identity.TenantID) error {
	if tenant != sec.Tenant() {
		return faults.New(faults.CategoryAuthorization, codeWrongTenant, detailWrongTenant)
	}
	return nil
}

// seesStudentRows reports whether the context may see the student tables'
// rows: the service actor kind only. The three student tables carry no
// subject-facing read surface at all — the row-level security policies
// grant them to service actors, and the memory mirror answers the same
// clean empty, never a fault, so a subject context's question is
// indistinguishable from an empty tenant's.
func seesStudentRows(sec identity.SecurityContext) bool {
	return sec.Kind() == identity.KindService
}

// refusesShape classifies one record-shape refusal: the model's Validate
// proof or one of the store's own integrity couplings failed, and the same
// row would be refused by the database's constraints.
func refusesShape(err error) error {
	return faults.Wrap(err, faults.CategoryValidation, codeRecordShape, detailRecordShape)
}

// copyBytes returns a detached copy of one byte slice; nil stays nil.
func copyBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	return append([]byte(nil), b...)
}

// copyPolicyIn copies one policy record's document bytes so the caller's
// record cannot alias stored state.
func copyPolicyIn(rec lifecyclemodel.PolicyRecord) lifecyclemodel.PolicyRecord {
	stored := rec
	stored.Document = copyBytes(rec.Document)
	return stored
}

// copyPolicyOut copies one policy record's document bytes out of stored
// state.
func copyPolicyOut(rec lifecyclemodel.PolicyRecord) lifecyclemodel.PolicyRecord {
	out := rec
	out.Document = copyBytes(rec.Document)
	return out
}

// copyEventIn copies one event record's payload bytes so the caller's
// record cannot alias stored state.
func copyEventIn(rec lifecyclemodel.EventRecord) lifecyclemodel.EventRecord {
	stored := rec
	stored.Payload = copyBytes(rec.Payload)
	return stored
}

// copyEventOut copies one event record's payload bytes out of stored
// state.
func copyEventOut(rec lifecyclemodel.EventRecord) lifecyclemodel.EventRecord {
	out := rec
	out.Payload = copyBytes(rec.Payload)
	return out
}

// copyRecoveryIn copies one recovery record's manifest bytes so the
// caller's record cannot alias stored state.
func copyRecoveryIn(rec lifecyclemodel.RecoveryRecord) lifecyclemodel.RecoveryRecord {
	stored := rec
	stored.Manifest = copyBytes(rec.Manifest)
	return stored
}

// copyRecoveryOut copies one recovery record's manifest bytes out of
// stored state.
func copyRecoveryOut(rec lifecyclemodel.RecoveryRecord) lifecyclemodel.RecoveryRecord {
	out := rec
	out.Manifest = copyBytes(rec.Manifest)
	return out
}

// idAfter reports whether one identifier sorts strictly after the cursor:
// the byte order the time-ordered identifiers and the consumption cursors
// share.
func idAfter(id, cursor [16]byte) bool {
	return bytes.Compare(id[:], cursor[:]) > 0
}

// InsertPolicy inserts one policy version row; the (id, version) pair
// already existing is ErrPolicyExists. The registry is global — it carries
// no tenant and its wall grants every row to service actors only — so the
// memory mirror scopes nothing by tenant and answers nothing to anyone
// else.
func (s *Store) InsertPolicy(ctx context.Context, r persistence.Runner, rec lifecyclemodel.PolicyRecord) (lifecyclemodel.PolicyRecord, error) {
	if err := ctx.Err(); err != nil {
		return lifecyclemodel.PolicyRecord{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return lifecyclemodel.PolicyRecord{}, err
	}
	if err := guardService(sec); err != nil {
		return lifecyclemodel.PolicyRecord{}, err
	}
	if err := rec.Validate(); err != nil {
		return lifecyclemodel.PolicyRecord{}, refusesShape(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := policyKey{policy: rec.PolicyID, version: rec.Version}
	if _, exists := s.policies[key]; exists {
		return lifecyclemodel.PolicyRecord{}, lifecyclemodel.ErrPolicyExists
	}
	s.policies[key] = copyPolicyIn(rec)
	return copyPolicyOut(rec), nil
}

// Policy loads one policy version; an unknown pair — and every pair, for a
// non-service actor, whose policy the registry answers with nothing — is
// ErrPolicyNotFound.
func (s *Store) Policy(ctx context.Context, id lifecyclemodel.PolicyID, version int) (lifecyclemodel.PolicyRecord, error) {
	if err := ctx.Err(); err != nil {
		return lifecyclemodel.PolicyRecord{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return lifecyclemodel.PolicyRecord{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.policies[policyKey{policy: id, version: version}]
	if !exists || sec.Kind() != identity.KindService {
		return lifecyclemodel.PolicyRecord{}, lifecyclemodel.ErrPolicyNotFound
	}
	return copyPolicyOut(rec), nil
}

// ActivePolicies returns every policy version in force at the given time.
// The registry is global for service actors of every tenant; a non-service
// context sees no rows, and no rows is the empty list.
func (s *Store) ActivePolicies(ctx context.Context, at time.Time) ([]lifecyclemodel.PolicyRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sec.Kind() != identity.KindService {
		return nil, nil
	}
	var out []lifecyclemodel.PolicyRecord
	for _, rec := range s.policies {
		if rec.State != lifecyclemodel.PolicyActive {
			continue
		}
		if rec.EffectiveFrom.After(at) {
			continue
		}
		if !rec.EffectiveTo.IsZero() && !rec.EffectiveTo.After(at) {
			continue
		}
		out = append(out, copyPolicyOut(rec))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PolicyID != out[j].PolicyID {
			return bytes.Compare(out[i].PolicyID[:], out[j].PolicyID[:]) < 0
		}
		return out[i].Version < out[j].Version
	})
	return out, nil
}

// ActivatePolicy appends the policy's next version with the new document
// and closes the predecessor's effective window. The fromVersion fence
// proves the caller saw the version it supersedes: a predecessor whose
// window already closed, or a next version that already exists, is
// ErrPolicyStale; an unknown policy is ErrPolicyNotFound. The new version
// inherits the policy's scope — the scope is the policy's identity; the
// document is what versions.
func (s *Store) ActivatePolicy(ctx context.Context, r persistence.Runner, id lifecyclemodel.PolicyID, fromVersion int, document []byte, by identity.PrincipalID, at time.Time) (lifecyclemodel.PolicyRecord, error) {
	if err := ctx.Err(); err != nil {
		return lifecyclemodel.PolicyRecord{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return lifecyclemodel.PolicyRecord{}, err
	}
	if err := guardService(sec); err != nil {
		return lifecyclemodel.PolicyRecord{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	predecessor, exists := s.policies[policyKey{policy: id, version: fromVersion}]
	if !exists {
		return lifecyclemodel.PolicyRecord{}, lifecyclemodel.ErrPolicyNotFound
	}
	if !predecessor.EffectiveTo.IsZero() {
		return lifecyclemodel.PolicyRecord{}, lifecyclemodel.ErrPolicyStale
	}
	next := lifecyclemodel.PolicyRecord{
		PolicyID:      id,
		Version:       fromVersion + 1,
		AppliesShape:  predecessor.AppliesShape,
		AppliesTenant: predecessor.AppliesTenant,
		AppliesValue:  predecessor.AppliesValue,
		Document:      document,
		EffectiveFrom: at,
		State:         lifecyclemodel.PolicyActive,
		CreatedBy:     by,
		CreatedAt:     at,
	}
	if err := next.Validate(); err != nil {
		return lifecyclemodel.PolicyRecord{}, refusesShape(err)
	}
	nextKey := policyKey{policy: id, version: next.Version}
	if _, exists := s.policies[nextKey]; exists {
		return lifecyclemodel.PolicyRecord{}, lifecyclemodel.ErrPolicyStale
	}
	predecessor.EffectiveTo = at
	s.policies[policyKey{policy: id, version: fromVersion}] = predecessor
	s.policies[nextKey] = copyPolicyIn(next)
	return copyPolicyOut(next), nil
}

// InsertLifecycleRecord appends one transition history row — one row per
// state entry; a new state is a new row, and history is never edited. The
// trigger coupling is proved above the maps, exactly as the database
// proves it above its rows.
func (s *Store) InsertLifecycleRecord(ctx context.Context, r persistence.Runner, rec lifecyclemodel.LifecycleRecord) (lifecyclemodel.LifecycleRecord, error) {
	if err := ctx.Err(); err != nil {
		return lifecyclemodel.LifecycleRecord{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return lifecyclemodel.LifecycleRecord{}, err
	}
	if err := guardService(sec); err != nil {
		return lifecyclemodel.LifecycleRecord{}, err
	}
	if err := guardTenant(sec, rec.Tenant); err != nil {
		return lifecyclemodel.LifecycleRecord{}, err
	}
	if err := rec.Validate(); err != nil {
		return lifecyclemodel.LifecycleRecord{}, refusesShape(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.records[rec.ID]; exists {
		return lifecyclemodel.LifecycleRecord{}, faults.New(faults.CategoryInternal, codeDuplicateRecord, detailDuplicateRecord)
	}
	s.records[rec.ID] = rec
	return rec, nil
}

// RecordsByObject returns one object's transition history, newest state
// entry first. A foreign tenant's question answers the empty list.
func (s *Store) RecordsByObject(ctx context.Context, tenant identity.TenantID, object objectstore.ObjectID) ([]lifecyclemodel.LifecycleRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if err := guardTenant(sec, tenant); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !seesStudentRows(sec) {
		return nil, nil
	}
	var out []lifecyclemodel.LifecycleRecord
	for _, rec := range s.records {
		if rec.Tenant != tenant || rec.Object != object {
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].EnteredAt.Equal(out[j].EnteredAt) {
			return out[i].EnteredAt.After(out[j].EnteredAt)
		}
		return bytes.Compare(out[i].ID[:], out[j].ID[:]) < 0
	})
	return out, nil
}

// ClaimDueTransitions returns the tenant's sweeper candidates: rows in the
// active or dormant states, oldest entry first, bounded by the limit. The
// mutex is the claim's lock — the memory store's whole transaction is one
// critical section, so a concurrent claim waits by construction — and the
// claim writes nothing: the engine applies the policy math to the
// candidates in the same critical section its caller holds.
func (s *Store) ClaimDueTransitions(ctx context.Context, r persistence.Runner, tenant identity.TenantID, limit int) ([]lifecyclemodel.LifecycleRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if err := guardService(sec); err != nil {
		return nil, err
	}
	if err := guardTenant(sec, tenant); err != nil {
		return nil, err
	}
	if limit <= 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var candidates []lifecyclemodel.LifecycleRecord
	for _, rec := range s.records {
		if rec.Tenant != tenant {
			continue
		}
		if rec.State != objectstore.ObjectActive && rec.State != objectstore.ObjectDormant {
			continue
		}
		candidates = append(candidates, rec)
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].EnteredAt.Equal(candidates[j].EnteredAt) {
			return candidates[i].EnteredAt.Before(candidates[j].EnteredAt)
		}
		return bytes.Compare(candidates[i].ID[:], candidates[j].ID[:]) < 0
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	return candidates, nil
}

// AppendEvent appends one event row, enforcing the per-object sequence
// under the mutex: the presented sequence must be the last plus one, and a
// collision is the retryable ErrSeqConflict. An event carrying a reserved
// type never reaches the map: validation refuses it, the emit guard
// identical to the database CHECK's.
func (s *Store) AppendEvent(ctx context.Context, r persistence.Runner, rec lifecyclemodel.EventRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	if err := guardService(sec); err != nil {
		return err
	}
	if err := guardTenant(sec, rec.Tenant); err != nil {
		return err
	}
	if err := rec.Validate(); err != nil {
		return refusesShape(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.events[rec.ID]; exists {
		return faults.New(faults.CategoryInternal, codeDuplicateRecord, detailDuplicateRecord)
	}
	// The per-object sequence fence. A tenant-level event rides the single
	// sequence value and advances no object's sequence — the mirror of the
	// unique pair's NULL-object semantics.
	key := seqKey{tenant: rec.Tenant, object: rec.Object}
	// The store assigns the sequence, mirroring the PostgreSQL store: a
	// caller presenting zero asks for the next number.
	if rec.Seq == 0 {
		if rec.Object.IsZero() {
			rec.Seq = 1
		} else {
			rec.Seq = s.lastSeq[key] + 1
		}
	}
	if rec.Object.IsZero() {
		if rec.Seq != 1 {
			return lifecyclemodel.ErrSeqConflict
		}
	} else if rec.Seq != s.lastSeq[key]+1 {
		return lifecyclemodel.ErrSeqConflict
	}
	s.events[rec.ID] = copyEventIn(rec)
	if !rec.Object.IsZero() {
		s.lastSeq[key] = rec.Seq
	}
	return nil
}

// EventsByObject replays one object's history in sequence order after the
// exclusive cursor, bounded by the limit — a non-positive limit is the empty
// page, exactly as the database store answers it. A foreign tenant's
// question answers the empty list.
func (s *Store) EventsByObject(ctx context.Context, tenant identity.TenantID, object objectstore.ObjectID, after int, limit int) ([]lifecyclemodel.EventRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if err := guardTenant(sec, tenant); err != nil {
		return nil, err
	}
	if limit <= 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !seesStudentRows(sec) {
		return nil, nil
	}
	var out []lifecyclemodel.EventRecord
	for _, rec := range s.events {
		if rec.Tenant != tenant || rec.Object != object || rec.Seq <= after {
			continue
		}
		out = append(out, copyEventOut(rec))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// EventsByType returns the tenant's events of one type in identifier order
// after the exclusive cursor — the time-ordered identifiers are the time
// order — bounded by the limit, a non-positive limit answering the empty
// page exactly as the database store does. A foreign tenant's question
// answers the empty list.
func (s *Store) EventsByType(ctx context.Context, tenant identity.TenantID, eventType lifecyclemodel.EventType, after lifecyclemodel.EventID, limit int) ([]lifecyclemodel.EventRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if err := guardTenant(sec, tenant); err != nil {
		return nil, err
	}
	if limit <= 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !seesStudentRows(sec) {
		return nil, nil
	}
	var out []lifecyclemodel.EventRecord
	for _, rec := range s.events {
		if rec.Tenant != tenant || rec.Type != eventType || !idAfter(rec.ID, after) {
			continue
		}
		out = append(out, copyEventOut(rec))
	}
	sort.Slice(out, func(i, j int) bool {
		return bytes.Compare(out[i].ID[:], out[j].ID[:]) < 0
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// CountEvents counts one tenant's event rows — the log's depth, mirroring
// the PostgreSQL wall service-actor shape.
func (s *Store) CountEvents(ctx context.Context, tenant identity.TenantID) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return 0, err
	}
	if err := guardTenant(sec, tenant); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !seesStudentRows(sec) {
		return 0, nil
	}
	var count int64
	for _, rec := range s.events {
		if rec.Tenant == tenant {
			count++
		}
	}
	return count, nil
}

// CountStaleDerivations counts the tenant's derived objects carrying an
// invalidation event whose lineage edge is still live — the staleness
// gauge's input, mirroring the PostgreSQL join's semantics.
func (s *Store) CountStaleDerivations(ctx context.Context, tenant identity.TenantID) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return 0, err
	}
	if err := guardTenant(sec, tenant); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !seesStudentRows(sec) {
		return 0, nil
	}
	// A derived object is stale when it carries an invalidation event and
	// still holds a live edge as the derivation of that event.
	stale := make(map[[16]byte]bool)
	for _, rec := range s.events {
		if rec.Tenant != tenant || rec.Type != lifecyclemodel.EventDerivationInvalidated {
			continue
		}
		for _, edge := range s.edges {
			if edge.Tenant == tenant && edge.DerivedObject == rec.Object && edge.ValidTo.IsZero() {
				stale[rec.Object] = true
			}
		}
	}
	return int64(len(stale)), nil
}

// LatestSeq returns the object's last appended sequence number; zero for an
// object the log has never recorded.
func (s *Store) LatestSeq(ctx context.Context, tenant identity.TenantID, object objectstore.ObjectID) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return 0, err
	}
	if err := guardTenant(sec, tenant); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !seesStudentRows(sec) {
		return 0, nil
	}
	return s.lastSeq[seqKey{tenant: tenant, object: object}], nil
}

// InsertLineage records one declared derivation edge at write time. The
// binding coupling is proved above the maps.
func (s *Store) InsertLineage(ctx context.Context, r persistence.Runner, rec lifecyclemodel.LineageRecord) (lifecyclemodel.LineageRecord, error) {
	if err := ctx.Err(); err != nil {
		return lifecyclemodel.LineageRecord{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return lifecyclemodel.LineageRecord{}, err
	}
	if err := guardService(sec); err != nil {
		return lifecyclemodel.LineageRecord{}, err
	}
	if err := guardTenant(sec, rec.Tenant); err != nil {
		return lifecyclemodel.LineageRecord{}, err
	}
	if err := rec.Validate(); err != nil {
		return lifecyclemodel.LineageRecord{}, refusesShape(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.edges[rec.ID]; exists {
		return lifecyclemodel.LineageRecord{}, faults.New(faults.CategoryInternal, codeDuplicateRecord, detailDuplicateRecord)
	}
	s.edges[rec.ID] = rec
	return rec, nil
}

// LiveEdgesByInput returns the live edges whose input is the given object:
// the invalidation fan-out's walk. A foreign tenant's question answers the
// empty list.
func (s *Store) LiveEdgesByInput(ctx context.Context, tenant identity.TenantID, input objectstore.ObjectID) ([]lifecyclemodel.LineageRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if err := guardTenant(sec, tenant); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !seesStudentRows(sec) {
		return nil, nil
	}
	var out []lifecyclemodel.LineageRecord
	for _, rec := range s.edges {
		if rec.Tenant != tenant || rec.InputObject != input || !rec.ValidTo.IsZero() {
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ValidFrom.Equal(out[j].ValidFrom) {
			return out[i].ValidFrom.Before(out[j].ValidFrom)
		}
		return bytes.Compare(out[i].ID[:], out[j].ID[:]) < 0
	})
	return out, nil
}

// EdgesByDerived returns one derived object's edges, live and closed. A
// foreign tenant's question answers the empty list.
func (s *Store) EdgesByDerived(ctx context.Context, tenant identity.TenantID, derived objectstore.ObjectID) ([]lifecyclemodel.LineageRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return nil, err
	}
	if err := guardTenant(sec, tenant); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !seesStudentRows(sec) {
		return nil, nil
	}
	var out []lifecyclemodel.LineageRecord
	for _, rec := range s.edges {
		if rec.Tenant != tenant || rec.DerivedObject != derived {
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ValidFrom.Equal(out[j].ValidFrom) {
			return out[i].ValidFrom.Before(out[j].ValidFrom)
		}
		return bytes.Compare(out[i].ID[:], out[j].ID[:]) < 0
	})
	return out, nil
}

// CloseEdge closes one live edge with its supersession time; an absent or
// already-closed edge is ErrLineageNotFound, and the history stays.
func (s *Store) CloseEdge(ctx context.Context, r persistence.Runner, tenant identity.TenantID, id lifecyclemodel.LineageEdgeID, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	if err := guardService(sec); err != nil {
		return err
	}
	if err := guardTenant(sec, tenant); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.edges[id]
	if !exists || rec.Tenant != tenant || !rec.ValidTo.IsZero() {
		return lifecyclemodel.ErrLineageNotFound
	}
	rec.ValidTo = at
	s.edges[id] = rec
	return nil
}

// InsertRecoveryRecord records one recovery run. The outcome coupling is
// proved above the maps.
func (s *Store) InsertRecoveryRecord(ctx context.Context, r persistence.Runner, rec lifecyclemodel.RecoveryRecord) (lifecyclemodel.RecoveryRecord, error) {
	if err := ctx.Err(); err != nil {
		return lifecyclemodel.RecoveryRecord{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return lifecyclemodel.RecoveryRecord{}, err
	}
	if err := guardService(sec); err != nil {
		return lifecyclemodel.RecoveryRecord{}, err
	}
	if err := rec.Validate(); err != nil {
		return lifecyclemodel.RecoveryRecord{}, refusesShape(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.recovery[rec.ID]; exists {
		return lifecyclemodel.RecoveryRecord{}, faults.New(faults.CategoryInternal, codeDuplicateRecord, detailDuplicateRecord)
	}
	s.recovery[rec.ID] = copyRecoveryIn(rec)
	return copyRecoveryOut(rec), nil
}

// RecoveryRecord loads one recovery run's record; an unknown one — and
// every record, for a non-service actor, whose policy the registry answers
// with nothing — is ErrRecoveryNotFound.
func (s *Store) RecoveryRecord(ctx context.Context, id lifecyclemodel.RecoveryID) (lifecyclemodel.RecoveryRecord, error) {
	if err := ctx.Err(); err != nil {
		return lifecyclemodel.RecoveryRecord{}, err
	}
	sec, err := secured(ctx)
	if err != nil {
		return lifecyclemodel.RecoveryRecord{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.recovery[id]
	if !exists || sec.Kind() != identity.KindService {
		return lifecyclemodel.RecoveryRecord{}, lifecyclemodel.ErrRecoveryNotFound
	}
	return copyRecoveryOut(rec), nil
}

// FinishRecoveryRecord finishes one running record with a terminal
// outcome, its finish time and its evidence reference; an unknown or
// already-finished record is ErrRecoveryNotFound.
func (s *Store) FinishRecoveryRecord(ctx context.Context, r persistence.Runner, id lifecyclemodel.RecoveryID, outcome lifecyclemodel.RecoveryOutcome, finishedAt time.Time, evidence string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sec, err := secured(ctx)
	if err != nil {
		return err
	}
	if err := guardService(sec); err != nil {
		return err
	}
	if !outcome.Terminal() {
		return refusesShape(errShapeRecoveryOutcome)
	}
	if finishedAt.IsZero() || evidence == "" {
		return refusesShape(errShapeRecoveryFinish)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists := s.recovery[id]
	if !exists || rec.Outcome != lifecyclemodel.OutcomeRunning {
		return lifecyclemodel.ErrRecoveryNotFound
	}
	rec.Outcome = outcome
	rec.FinishedAt = finishedAt
	rec.EvidenceRef = evidence
	s.recovery[id] = copyRecoveryIn(rec)
	return nil
}
