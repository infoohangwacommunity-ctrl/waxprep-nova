package lifecyclemodel

import (
	"context"
	"errors"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// Store is the datalifecycle's internal data contract: the table operations
// the lifecycle engine orchestrates, implemented identically by the
// PostgreSQL store and the in-memory store and proven by the shared
// contract suite. Reads open their own short transaction and take no
// Runner; writes receive the caller's persistence.Runner and run only their
// own statements through it — the business operation owns the transaction,
// so a transition that spans the record, the objectstore's state
// projection, the event and the invalidations is one transaction the engine
// owns. ClaimDueTransitions takes the Runner although it writes nothing:
// it locks its candidates inside the caller's sweep transaction, and the
// lock is the claim.
//
// The contract deliberately contains no deletion operation for any row: the
// history tables are append-only, edges close instead of disappearing, and
// the deferred deletion stage inherits the records it will walk. The
// event sequence is fenced: the caller presents the sequence number it
// observed, the store proves it is the last plus one inside the
// transaction, and a collision is the retryable ErrSeqConflict.
type Store interface {
	// InsertPolicy inserts one policy version row; the (id, version) pair
	// already existing is ErrPolicyExists.
	InsertPolicy(ctx context.Context, r persistence.Runner, rec PolicyRecord) (PolicyRecord, error)

	// Policy loads one policy version; an unknown pair is ErrPolicyNotFound.
	// The policy registry is global system data: its wall is the service
	// actor kind, never a tenant.
	Policy(ctx context.Context, id PolicyID, version int) (PolicyRecord, error)

	// ActivePolicies returns every policy version in force at the given
	// time: state active, effective window containing the time. The
	// resolution ladder — object, anchor role, kind, tenant, system default
	// — is the engine's judgment over the rows, never the store's.
	ActivePolicies(ctx context.Context, at time.Time) ([]PolicyRecord, error)

	// ActivatePolicy appends the policy's next version with the new
	// document and closes the predecessor's effective window, inside the
	// caller's transaction: a policy is versioned like everything else, and
	// a version is never edited. The fromVersion fence proves the caller
	// saw the version it supersedes; a policy that moved first is
	// ErrPolicyStale, and an unknown one is ErrPolicyNotFound.
	ActivatePolicy(ctx context.Context, r persistence.Runner, id PolicyID, fromVersion int, document []byte, by identity.PrincipalID, at time.Time) (PolicyRecord, error)

	// InsertLifecycleRecord appends one transition history row — one row per
	// state entry; a new state is a new row, and history is never edited.
	InsertLifecycleRecord(ctx context.Context, r persistence.Runner, rec LifecycleRecord) (LifecycleRecord, error)

	// RecordsByObject returns one object's transition history, newest state
	// entry first: the newest row is the object's current state.
	RecordsByObject(ctx context.Context, tenant identity.TenantID, object objectstore.ObjectID) ([]LifecycleRecord, error)

	// ClaimDueTransitions locks and returns the tenant's sweeper
	// candidates: rows in the active or dormant states, oldest entry first,
	// bounded by the limit, locked FOR UPDATE SKIP LOCKED inside the
	// caller's sweep transaction so two sweeps never process the same
	// candidates. The floor arithmetic is policy data — the claim returns
	// candidates and the engine applies the policy math.
	ClaimDueTransitions(ctx context.Context, r persistence.Runner, tenant identity.TenantID, limit int) ([]LifecycleRecord, error)

	// AppendEvent appends one event row, enforcing the per-object sequence:
	// the presented sequence must be the last plus one, computed inside the
	// transaction, and a collision is the retryable ErrSeqConflict. An
	// event carrying a reserved type never reaches the row: validation
	// refuses it above, and the database CHECK refuses it again below.
	AppendEvent(ctx context.Context, r persistence.Runner, rec EventRecord) error

	// EventsByObject replays one object's history in sequence order, after
	// the exclusive sequence cursor (zero starts from the first), bounded
	// by the limit — the replay read consumers obey.
	EventsByObject(ctx context.Context, tenant identity.TenantID, object objectstore.ObjectID, after int, limit int) ([]EventRecord, error)

	// EventsByType returns the tenant's events of one type in identifier
	// order — the time-ordered identifiers are the time order — after the
	// exclusive event-identifier cursor (the zero value starts from the
	// oldest), bounded by the limit: the consumption polling read.
	EventsByType(ctx context.Context, tenant identity.TenantID, eventType EventType, after EventID, limit int) ([]EventRecord, error)

	// LatestSeq returns the object's last appended sequence number; zero
	// for an object the log has never recorded.
	LatestSeq(ctx context.Context, tenant identity.TenantID, object objectstore.ObjectID) (int, error)

	// InsertLineage records one declared derivation edge at write time.
	InsertLineage(ctx context.Context, r persistence.Runner, rec LineageRecord) (LineageRecord, error)

	// LiveEdgesByInput returns the live edges whose input is the given
	// object: the invalidation fan-out's walk, valid_to still open.
	LiveEdgesByInput(ctx context.Context, tenant identity.TenantID, input objectstore.ObjectID) ([]LineageRecord, error)

	// CountEvents counts one tenant's event rows — the log's depth, the
	// depth gauge's input.
	CountEvents(ctx context.Context, tenant identity.TenantID) (int64, error)

	// CountStaleDerivations counts the tenant's derived objects carrying an
	// invalidation event whose lineage edge is still live: the staleness
	// gauge's input. Zero before consumers exist means no consumers, not no
	// staleness.
	CountStaleDerivations(ctx context.Context, tenant identity.TenantID) (int64, error)

	// EdgesByDerived returns one derived object's edges, live and closed:
	// the recorded parentage with its history.
	EdgesByDerived(ctx context.Context, tenant identity.TenantID, derived objectstore.ObjectID) ([]LineageRecord, error)

	// CloseEdge closes one live edge with its supersession time; an absent
	// or already-closed edge is ErrLineageNotFound. The history stays.
	CloseEdge(ctx context.Context, r persistence.Runner, tenant identity.TenantID, id LineageEdgeID, at time.Time) error

	// InsertRecoveryRecord records one recovery run's start — or its whole
	// finished shape when the caller presents a terminal outcome.
	InsertRecoveryRecord(ctx context.Context, r persistence.Runner, rec RecoveryRecord) (RecoveryRecord, error)

	// RecoveryRecord loads one recovery run's record; an unknown one is
	// ErrRecoveryNotFound. The recovery registry is global system data: its
	// wall is the service actor kind, never a tenant.
	RecoveryRecord(ctx context.Context, id RecoveryID) (RecoveryRecord, error)

	// FinishRecoveryRecord finishes one running record with a terminal
	// outcome, its finish time and its evidence reference; an unknown or
	// already-finished record is ErrRecoveryNotFound.
	FinishRecoveryRecord(ctx context.Context, r persistence.Runner, id RecoveryID, outcome RecoveryOutcome, finishedAt time.Time, evidence string) error
}

// The store sentinels. Absence and refusal are the same answer wherever a
// caller must not learn whether a thing exists: a foreign tenant's row is
// as missing as one that never was.
var (
	// ErrPolicyNotFound means no policy version is visible with the pair.
	ErrPolicyNotFound = errors.New("lifecyclemodel: no policy version is visible with the identity")
	// ErrPolicyExists means the (id, version) pair already holds a row.
	ErrPolicyExists = errors.New("lifecyclemodel: the policy version already exists")
	// ErrPolicyStale means the policy moved first: the predecessor's window
	// is already closed, or the version the caller would create already
	// exists. The activation is retryable against the current version.
	ErrPolicyStale = errors.New("lifecyclemodel: the policy version moved first")
	// ErrSeqConflict means the event's per-object sequence moved first; the
	// append is retryable with the new last-plus-one.
	ErrSeqConflict = errors.New("lifecyclemodel: the event sequence moved first")
	// ErrLineageNotFound means no live edge is visible with the identity.
	ErrLineageNotFound = errors.New("lifecyclemodel: no lineage edge is visible with the identity")
	// ErrRecoveryNotFound means no recovery record is visible with the
	// identity, or the record is already finished.
	ErrRecoveryNotFound = errors.New("lifecyclemodel: no recovery record is visible with the identity")
)
