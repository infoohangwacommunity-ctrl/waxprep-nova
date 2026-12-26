// Package storetest holds the objectstore's shared store contract suite: one
// suite, run against the in-memory store and the PostgreSQL store alike, so
// the two stores are held to the same contract — including the isolation
// probes, the one property that is a breach when wrong rather than a bug.
// The suite is a plain production package with no testing import, exactly
// the pattern the identity, jobs and scheduler store suites established: it
// declares its own TB interface, satisfied structurally by *testing.T.
//
// It does not own: store implementations, the byte plane (the providers), or
// the fault taxonomy. It probes the objectmodel.Store contract: no context is
// a fault before any state is touched, a foreign tenant's questions answer
// exactly as missing rows would, a non-service actor reads exactly its own
// object records and its own principal-anchored bindings and writes nothing
// at all, the write surfaces answer service actors only, the kind registry is
// global data behind the actor-kind wall, and every fence — the version
// chain's, the lifecycle state's and the transfer session's — refuses its
// stale presentations.
//
// The contract's writes receive the caller's persistence.Runner, so the pair
// carries the transaction surface the suite's writes run through: the
// PostgreSQL factory hands the pair the pool's own Runner transaction, and
// the memory factory hands it the nil-Runner shape the memory store accepts
// and ignores, its transaction being the mutex.
package storetest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// TB is the suite's view of a test driver: the structural subset of
// *testing.T the suite needs, so the suite stays a production package.
type TB interface {
	Helper()
	Fatalf(format string, args ...any)
	Errorf(format string, args ...any)
	Fatal(args ...any)
	Cleanup(f func())
}

// StorePair carries the two store instances one contract run probes plus the
// transaction surface the contract's Runner-parameterized writes run through.
// The memory factory returns the store as its own peer (single-instance
// semantics) and a transaction that hands the write a nil Runner — the memory
// store's transaction is its mutex, so the runner is accepted and unused; the
// PostgreSQL factory returns two stores over one pool (cross-instance
// guarantees) and the pool's own WithRunnerTx as the transaction surface, the
// one agreed way a business operation spans the store's statements.
type StorePair struct {
	Primary objectmodel.Store
	Peer    objectmodel.Store
	// InTx runs one write callback inside the pair's transaction, handing it
	// the Runner the contract's writes require, and commits when the callback
	// succeeds — the suite's stand-in for the service's own commit path.
	InTx func(ctx context.Context, fn func(ctx context.Context, r persistence.Runner) error) error
}

// Factory builds one fresh pair for one suite section: the state a section
// sees is born with it, so no section can inherit another's rows.
type Factory func(tb TB) StorePair

// RunContract runs the full objectstore store contract suite as sequential
// sections, each against a fresh pair from the factory: the kind registry,
// the blob reference arithmetic, the object and version chain with its
// fences, the attachment bindings, the transfer sessions, the tenant usage
// counts, the isolation probes, and the cross-instance guarantees. The now
// function supplies the suite's reference clock; the factory decides how the
// stores judge their own time.
func RunContract(tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	ctx := context.Background()
	contractPlatform(ctx, section(tb, "platform"), factory, now)
	contractBlobs(ctx, section(tb, "blobs"), factory, now)
	contractObjects(ctx, section(tb, "objects"), factory, now)
	contractAttachments(ctx, section(tb, "attachments"), factory, now)
	contractTransfers(ctx, section(tb, "transfers"), factory, now)
	contractUsage(ctx, section(tb, "usage"), factory, now)
	contractIsolationProbes(ctx, section(tb, "isolation-probes"), factory, now)
	contractCrossInstance(ctx, section(tb, "cross-instance"), factory, now)
}

// The store fault codes the suite probes: fixed technical identifiers both
// stores declare locally with the same names and values, so the suite holds
// them to the same strings — the crypt package precedent.
const (
	codeNoContext   = "STORE-NO-CONTEXT"
	codeDenied      = "STORE-DENIED"
	codeWrongTenant = "STORE-WRONG-TENANT"
)

// contractKind is the suite's fixed kind slug: the registry's dot grammar
// accepts it, and every section registers it into its own fresh pair, so the
// slug is shared data, never shared state.
const contractKind = objectmodel.KindSlug("contract.object")

// serviceContext builds the platform tenant's service security context: the
// suite's service operations run as a fresh service principal per suite run.
func serviceContext(tb TB) identity.SecurityContext {
	tb.Helper()
	sec, err := identity.NewServiceContext(identity.NewPrincipalID(), identity.PlatformTenantID)
	if err != nil {
		tb.Fatalf("constructing the service context failed: %v", err)
	}
	return sec
}

// subjectContext builds one student principal's security context in the
// platform tenant: the owner policies' reader.
func subjectContext(tb TB, principal identity.PrincipalID) identity.SecurityContext {
	tb.Helper()
	sec, err := identity.NewRehydratedContext(principal, identity.PlatformTenantID)
	if err != nil {
		tb.Fatalf("constructing the subject context failed: %v", err)
	}
	return sec
}

// foreignContext builds a service security context in a tenant that owns
// nothing: the wrong-tenant probes' actor.
func foreignContext(tb TB) identity.SecurityContext {
	tb.Helper()
	sec, err := identity.NewServiceContext(identity.NewPrincipalID(), identity.TenantID{0x11})
	if err != nil {
		tb.Fatalf("constructing the foreign service context failed: %v", err)
	}
	return sec
}

// foreignSubjectContext builds a student principal's security context in the
// foreign tenant: the wrong-tenant subject probe's actor.
func foreignSubjectContext(tb TB) identity.SecurityContext {
	tb.Helper()
	sec, err := identity.NewRehydratedContext(identity.NewPrincipalID(), identity.TenantID{0x11})
	if err != nil {
		tb.Fatalf("constructing the foreign subject context failed: %v", err)
	}
	return sec
}

// withActor returns a context carrying the actor's security context and, with
// it, the row-level security stamp the persistence Runner writes into every
// transaction the context opens: one attach, both halves.
func withActor(ctx context.Context, sec identity.SecurityContext) context.Context {
	return identity.WithContext(ctx, sec)
}

// write runs one write callback inside the pair's transaction and fails the
// section when it errors: the suite's stand-in for the service's commit path.
func write(ctx context.Context, tb TB, pair StorePair, fn func(ctx context.Context, r persistence.Runner) error) {
	tb.Helper()
	if pair.InTx == nil {
		tb.Fatalf("the contract pair carries no transaction surface")
	}
	if err := pair.InTx(ctx, fn); err != nil {
		tb.Fatalf("the caller's transaction failed: %v", err)
	}
}

// attempt runs one write callback inside the pair's transaction and returns
// the error the store answered: the refused-write probes read it, and the
// transaction's rollback keeps every refusal state-free.
func attempt(ctx context.Context, pair StorePair, fn func(ctx context.Context, r persistence.Runner) error) error {
	return pair.InTx(ctx, fn)
}

// registerKind commits one fresh kind registration and returns the record:
// the sections that build objects and transfer sessions need the registry row
// first, exactly as the service's commit paths do.
func registerKind(ctx context.Context, tb TB, pair StorePair, now func() time.Time) objectmodel.KindRecord {
	tb.Helper()
	rec := newKindRecord(tb, now())
	write(ctx, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.RegisterKind(ctx, r, rec)
		return err
	})
	return rec
}

// contractPlatform proves the kind registry: registration round-trips, the
// slug is unique, an unknown slug is not-found, deprecation is a recorded
// state change, and the registry's wall is the actor kind — a non-service
// context reads nothing, while the registry is deliberately global for
// service actors of every tenant.
func contractPlatform(ctx context.Context, tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withActor(ctx, serviceContext(tb))
	subject := withActor(ctx, subjectContext(tb, identity.NewPrincipalID()))
	foreign := withActor(ctx, foreignContext(tb))

	rec := newKindRecord(tb, now())
	var storedKind objectmodel.KindRecord
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		var err error
		storedKind, err = pair.Primary.RegisterKind(ctx, r, rec)
		return err
	})
	if storedKind.Kind != rec.Kind || storedKind.ID != rec.ID || storedKind.State != objectmodel.KindActive {
		tb.Fatalf("the registered kind did not round-trip: %+v vs %+v", storedKind, rec)
	}
	loaded, err := pair.Primary.Kind(service, contractKind)
	if err != nil {
		tb.Fatalf("loading the kind failed: %v", err)
	}
	if loaded.ID != rec.ID || loaded.RetentionClass != objectmodel.ClassStandard ||
		loaded.MaxSizeBytes != rec.MaxSizeBytes || loaded.State != objectmodel.KindActive {
		tb.Fatalf("the loaded kind drifted: %+v vs %+v", loaded, rec)
	}
	if !sameJSON(tb, loaded.MetadataSchema, rec.MetadataSchema) {
		tb.Fatalf("the kind's schema did not round-trip semantically: %s vs %s", loaded.MetadataSchema, rec.MetadataSchema)
	}
	if len(loaded.MediaFamilies) != 1 || loaded.MediaFamilies[0] != objectmodel.MediaText {
		tb.Fatalf("the kind's media families did not round-trip: %v", loaded.MediaFamilies)
	}

	// The slug is data with one row: a second registration of the same slug
	// is the exists sentinel, whatever identifier it carries.
	duplicate := newKindRecord(tb, now())
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.RegisterKind(ctx, r, duplicate)
		return err
	})
	if !errors.Is(err, objectmodel.ErrKindExists) {
		tb.Fatalf("re-registering the slug must be the exists sentinel, got %v", err)
	}
	// An unknown slug is not-found.
	if _, err := pair.Primary.Kind(service, objectmodel.KindSlug("contract.absent")); !errors.Is(err, objectmodel.ErrKindNotFound) {
		tb.Fatalf("an unknown slug must be the not-found sentinel, got %v", err)
	}

	// Deprecation is a recorded state change: the row stays, the state moves.
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetKindState(ctx, r, contractKind, objectmodel.KindDeprecated, now())
	})
	deprecated, err := pair.Primary.Kind(service, contractKind)
	if err != nil {
		tb.Fatalf("reloading the deprecated kind failed: %v", err)
	}
	if deprecated.State != objectmodel.KindDeprecated {
		tb.Fatalf("the kind state must record the deprecation, got %s", deprecated.State)
	}
	// Deprecating an unknown slug is not-found.
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetKindState(ctx, r, objectmodel.KindSlug("contract.absent"), objectmodel.KindDeprecated, now())
	})
	if !errors.Is(err, objectmodel.ErrKindNotFound) {
		tb.Fatalf("deprecating an unknown slug must be the not-found sentinel, got %v", err)
	}

	// The registry's wall is the actor kind: a non-service context reads no
	// row, and no row is the not-found sentinel.
	if _, err := pair.Primary.Kind(subject, contractKind); !errors.Is(err, objectmodel.ErrKindNotFound) {
		tb.Fatalf("a subject context must not read the kind registry, got %v", err)
	}
	// The registry is global for service actors: a foreign tenant's service
	// context reads the same registry row — the table carries no tenant
	// column, and its policy grants the service actor kind across tenants.
	foreignLoaded, err := pair.Primary.Kind(foreign, contractKind)
	if err != nil || foreignLoaded.ID != rec.ID {
		tb.Fatalf("the kind registry must be readable by a foreign tenant's service context: %v %+v", err, foreignLoaded)
	}
	// A foreign tenant's service context may register its own kind through
	// the peer: the registry is service data, never tenant-scoped.
	foreignKind := newKindRecord(tb, now())
	foreignKind.Kind = objectmodel.KindSlug("contract.foreign")
	write(foreign, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Peer.RegisterKind(ctx, r, foreignKind)
		return err
	})
	if _, err := pair.Primary.Kind(service, foreignKind.Kind); err != nil {
		tb.Fatalf("the foreign-registered kind must be visible to the service context: %v", err)
	}
}

// contractBlobs proves the dedup identity's arithmetic: two references create
// the row once and raise the count to two, the row's own fields are written
// on insert only, releases lower the count to a floor of zero, the recount
// from the version rows is the drift check's ground truth, and the state
// changes, the verified stamps and the audit sample follow the shipped
// vocabulary.
func contractBlobs(ctx context.Context, tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withActor(ctx, serviceContext(tb))
	platform := identity.PlatformTenantID

	first := newBlobRecord(tb, "arithmetic", 100, now())
	var storedBlob objectmodel.BlobRecord
	var created bool
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		var err error
		storedBlob, created, err = pair.Primary.ReferenceBlob(ctx, r, first)
		return err
	})
	if !created || storedBlob.RefCount != 1 || storedBlob.ID != first.ID {
		tb.Fatalf("the first reference must create the row with count one: %+v created=%v", storedBlob, created)
	}
	// The second reference of the same content address: created once more is
	// a lie, and its claimed size and key version must not rewrite the row.
	second := newBlobRecord(tb, "arithmetic", 999, now())
	second.ID = objectmodel.NewBlobID()
	second.KeyVersion = 7
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		var err error
		storedBlob, created, err = pair.Primary.ReferenceBlob(ctx, r, second)
		return err
	})
	if created || storedBlob.RefCount != 2 || storedBlob.ID != first.ID {
		tb.Fatalf("the second reference must raise the existing row only: %+v created=%v", storedBlob, created)
	}
	if storedBlob.Size != 100 || storedBlob.KeyVersion != 1 {
		tb.Fatalf("the row's own fields are written on insert only: %+v", storedBlob)
	}
	ref := blobRefOf(first)
	loaded, err := pair.Primary.Blob(service, ref)
	if err != nil {
		tb.Fatalf("loading the blob failed: %v", err)
	}
	if loaded.RefCount != 2 || loaded.ProviderKey != first.ProviderKey {
		tb.Fatalf("the blob did not round-trip by its dedup identity: %+v", loaded)
	}

	// The version rows that cite the blob are the drift check's ground truth:
	// an object whose first two versions cite the content address counts two.
	kind := registerKind(service, tb, pair, now)
	owner := identity.NewPrincipalID()
	object := newObjectRecord(tb, kind.Kind, owner, now())
	initial := newVersionRecord(tb, object, 1, objectmodel.ReasonInitial, now())
	initial.BlobHash = first.Hash
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertObject(ctx, r, object, initial, nil)
		return err
	})
	revision := newVersionRecord(tb, object, 2, objectmodel.ReasonRevision, now())
	revision.BlobHash = first.Hash
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.AppendObjectVersion(ctx, r, revision, 1)
		return err
	})
	cited, err := pair.Primary.CountBlobReferences(service, platform, ref)
	if err != nil || cited != 2 {
		tb.Fatalf("the recount must agree with the citing version rows, got %d err=%v", cited, err)
	}
	// The citing objects are the integrity fan-out's seed set: the distinct
	// objects whose versions cite the content address, one identity however
	// many versions cite it.
	citing, err := pair.Primary.ObjectsCitingBlob(service, platform, ref)
	if err != nil || len(citing) != 1 || citing[0] != object.ID {
		tb.Fatalf("the citing objects must be the one object exactly once, got %+v err=%v", citing, err)
	}
	// A blob no version cites seeds an empty fan-out.
	uncited := objectmodel.BlobRef{
		Tenant: identity.PlatformTenantID, Algorithm: objectmodel.AlgorithmSHA256, Hash: suiteHash("uncited"),
	}
	if empty, err := pair.Primary.ObjectsCitingBlob(service, platform, uncited); err != nil || len(empty) != 0 {
		tb.Fatalf("an uncited blob must answer the empty seed set, got %+v err=%v", empty, err)
	}

	// Two releases bring the count to zero — the orphan class, a
	// classification, never a deletion.
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.ReleaseBlob(ctx, r, ref, now())
	})
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.ReleaseBlob(ctx, r, ref, now())
	})
	zeroed, err := pair.Primary.Blob(service, ref)
	if err != nil {
		tb.Fatalf("reloading the released blob failed: %v", err)
	}
	if zeroed.RefCount != 0 {
		tb.Fatalf("the count must reach zero, got %d", zeroed.RefCount)
	}
	// The floor: a release below zero never drives the count negative. The
	// two stores' documented answers differ on the refusal — the PostgreSQL
	// store answers ErrBlobNotFound (absence and refusal are the same
	// answer) while the memory store treats it as the conditional update's
	// no-op — so the suite pins the one behavior both agree on: the count
	// floors at zero and no other error may appear. The stricter wall is the
	// PostgreSQL store's; the divergence is a reported parity note.
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.ReleaseBlob(ctx, r, ref, now())
	})
	if err != nil && !errors.Is(err, objectmodel.ErrBlobNotFound) {
		tb.Fatalf("a third release must be the not-found refusal or the count's no-op, got %v", err)
	}
	floored, err := pair.Primary.Blob(service, ref)
	if err != nil {
		tb.Fatalf("reloading the floored blob failed: %v", err)
	}
	if floored.RefCount != 0 {
		tb.Fatalf("the count must floor at zero, got %d", floored.RefCount)
	}
	// The recount is the ground truth: the released count is zero while two
	// version rows still cite the content address — the drift the
	// reconciliation sweeper converges.
	cited, err = pair.Primary.CountBlobReferences(service, platform, ref)
	if err != nil || cited != 2 {
		tb.Fatalf("the recount must still see the citing version rows, got %d err=%v", cited, err)
	}

	// The verified stamps order the audit sample, oldest first, and the
	// quarantine leaves the sample.
	other := newBlobRecord(tb, "audit", 20, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, _, err := pair.Primary.ReferenceBlob(ctx, r, other)
		return err
	})
	otherRef := blobRefOf(other)
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.TouchBlobVerified(ctx, r, ref, stored(now()))
	})
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.TouchBlobVerified(ctx, r, otherRef, stored(now()).Add(time.Hour))
	})
	sample, err := pair.Primary.BlobsForAudit(service, platform, 10)
	if err != nil {
		tb.Fatalf("loading the audit sample failed: %v", err)
	}
	if len(sample) != 2 || sample[0].Hash != first.Hash || sample[1].Hash != other.Hash {
		tb.Fatalf("the sample must be oldest-verified first: %+v", sample)
	}
	bounded, err := pair.Primary.BlobsForAudit(service, platform, 1)
	if err != nil || len(bounded) != 1 || bounded[0].Hash != first.Hash {
		tb.Fatalf("the bounded sample must carry only the oldest, got %+v err=%v", bounded, err)
	}
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetBlobState(ctx, r, ref, objectmodel.BlobQuarantined, now())
	})
	remaining, err := pair.Primary.BlobsForAudit(service, platform, 10)
	if err != nil || len(remaining) != 1 || remaining[0].Hash != other.Hash {
		tb.Fatalf("a quarantined blob must leave the audit sample, got %+v err=%v", remaining, err)
	}
	// A state change for a blob that does not exist is the not-found
	// sentinel, never a row touched.
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetBlobState(ctx, r, blobRefOf(newBlobRecord(tb, "absent", 1, now())), objectmodel.BlobQuarantined, now())
	})
	if !errors.Is(err, objectmodel.ErrBlobNotFound) {
		tb.Fatalf("an absent blob's state change must be the not-found sentinel, got %v", err)
	}
}

// contractObjects proves the atomic object insert, the version chain's append
// fence with its rollback, the keyset listing's pagination, the lifecycle
// state's fence, and the metadata-only version shape.
func contractObjects(ctx context.Context, tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withActor(ctx, serviceContext(tb))
	platform := identity.PlatformTenantID

	kind := registerKind(service, tb, pair, now)
	owner := identity.NewPrincipalID()
	object := newObjectRecord(tb, kind.Kind, owner, now())
	first := newVersionRecord(tb, object, 1, objectmodel.ReasonInitial, now())
	binding := newAttachmentRecord(tb, object, owner, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertObject(ctx, r, object, first, []objectmodel.Attachment{binding})
		return err
	})
	loaded, err := pair.Primary.Object(service, platform, object.ID)
	if err != nil {
		tb.Fatalf("loading the object failed: %v", err)
	}
	if loaded.ID != object.ID || loaded.Kind != kind.Kind || loaded.Owner != owner ||
		loaded.State != objectmodel.ObjectActive || loaded.CurrentVersion != 1 {
		tb.Fatalf("the loaded object drifted: %+v vs %+v", loaded, object)
	}
	if !loaded.CreatedAt.Equal(object.CreatedAt) {
		tb.Fatalf("the object's creation time did not round-trip: %v vs %v", loaded.CreatedAt, object.CreatedAt)
	}
	loadedVersion, err := pair.Primary.ObjectVersion(service, platform, object.ID, 1)
	if err != nil {
		tb.Fatalf("loading the first version failed: %v", err)
	}
	if loadedVersion.BlobHash != first.BlobHash || loadedVersion.Reason != objectmodel.ReasonInitial ||
		loadedVersion.Basis != identity.ReasonOwnerRule || loadedVersion.Actor != owner {
		tb.Fatalf("the loaded version drifted: %+v vs %+v", loadedVersion, first)
	}
	if !sameJSON(tb, loadedVersion.Metadata, first.Metadata) {
		tb.Fatalf("the version's metadata did not round-trip semantically: %s vs %s", loadedVersion.Metadata, first.Metadata)
	}
	current, err := pair.Primary.CurrentVersion(service, platform, object.ID)
	if err != nil || current.Version != 1 {
		tb.Fatalf("the current version must resolve through the projection: %v %+v", err, current)
	}
	if bindings, err := pair.Primary.AttachmentsByObject(service, platform, object.ID); err != nil || len(bindings) != 1 || bindings[0].ID != binding.ID {
		tb.Fatalf("the inserted object must carry its one binding, got %+v err=%v", bindings, err)
	}

	// The append fence: the expected number holds, the projection moves.
	second := newVersionRecord(tb, object, 2, objectmodel.ReasonRevision, now())
	var appended objectmodel.ObjectRecord
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		var err error
		appended, err = pair.Primary.AppendObjectVersion(ctx, r, second, 1)
		return err
	})
	if appended.CurrentVersion != 2 {
		tb.Fatalf("the append must move the projection to two, got %d", appended.CurrentVersion)
	}
	current, err = pair.Primary.CurrentVersion(service, platform, object.ID)
	if err != nil || current.Version != 2 || current.BlobHash != second.BlobHash {
		tb.Fatalf("the appended version must be current: %v %+v", err, current)
	}
	// A stale fence loses, and the refusal leaves the chain untouched: the
	// caller's transaction rolls the refused append back with it.
	stale := newVersionRecord(tb, object, 3, objectmodel.ReasonRevision, now())
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.AppendObjectVersion(ctx, r, stale, 1)
		return err
	})
	if !errors.Is(err, objectmodel.ErrVersionStale) {
		tb.Fatalf("a stale fence must be the stale sentinel, got %v", err)
	}
	current, err = pair.Primary.CurrentVersion(service, platform, object.ID)
	if err != nil || current.Version != 2 {
		tb.Fatalf("the refused append must leave the chain untouched: %v %+v", err, current)
	}

	// The keyset listing pages by the time-ordered identifier: three objects
	// of the kind, two then one.
	late := newObjectRecord(tb, kind.Kind, owner, now())
	lateVersion := newVersionRecord(tb, late, 1, objectmodel.ReasonInitial, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertObject(ctx, r, late, lateVersion, nil)
		return err
	})
	last := newObjectRecord(tb, kind.Kind, owner, now())
	lastVersion := newVersionRecord(tb, last, 1, objectmodel.ReasonInitial, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertObject(ctx, r, last, lastVersion, nil)
		return err
	})
	ids := []objectmodel.ObjectID{object.ID, late.ID, last.ID}
	ascending(ids)
	page, err := pair.Primary.ListObjectsByKind(service, platform, kind.Kind, objectmodel.ObjectID{}, 2)
	if err != nil {
		tb.Fatalf("listing the first page failed: %v", err)
	}
	if len(page) != 2 || page[0].ID != ids[0] || page[1].ID != ids[1] {
		tb.Fatalf("the first page must carry the two oldest by identifier, got %+v", page)
	}
	tail, err := pair.Primary.ListObjectsByKind(service, platform, kind.Kind, page[1].ID, 2)
	if err != nil || len(tail) != 1 || tail[0].ID != ids[2] {
		tb.Fatalf("the cursor must page past the first two, got %+v err=%v", tail, err)
	}
	full, err := pair.Primary.ListObjectsByKind(service, platform, kind.Kind, objectmodel.ObjectID{}, 10)
	if err != nil || len(full) != 3 {
		tb.Fatalf("the unpaginated listing must carry all three, got %+v err=%v", full, err)
	}
	for i := 1; i < len(full); i++ {
		if bytes.Compare(full[i-1].ID[:], full[i].ID[:]) >= 0 {
			tb.Fatalf("the listing must ascend by identifier, got %s then %s", full[i-1].ID, full[i].ID)
		}
	}

	// The lifecycle state's fence: the expected state moves, a stale one
	// loses.
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetObjectState(ctx, r, platform, object.ID, objectmodel.ObjectActive, objectmodel.ObjectDormant, now())
	})
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetObjectState(ctx, r, platform, object.ID, objectmodel.ObjectActive, objectmodel.ObjectArchived, now())
	})
	if !errors.Is(err, objectmodel.ErrStateStale) {
		tb.Fatalf("a stale state transition must be the stale sentinel, got %v", err)
	}
	moved, err := pair.Primary.Object(service, platform, object.ID)
	if err != nil || moved.State != objectmodel.ObjectDormant {
		tb.Fatalf("the object must record the dormant state: %v %+v", err, moved)
	}

	// A metadata-only version carries the absent blob pair end to end.
	metadataOnly := newVersionRecord(tb, object, 3, objectmodel.ReasonRevision, now())
	metadataOnly.BlobHash = objectmodel.ContentHash{}
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.AppendObjectVersion(ctx, r, metadataOnly, 2)
		return err
	})
	bare, err := pair.Primary.ObjectVersion(service, platform, object.ID, 3)
	if err != nil {
		tb.Fatalf("loading the metadata-only version failed: %v", err)
	}
	if !bare.BlobHash.IsZero() {
		tb.Fatalf("a metadata-only version must carry the zero hash, got %s", bare.BlobHash)
	}
	if _, err := pair.Primary.ObjectVersion(service, platform, object.ID, 9); !errors.Is(err, objectmodel.ErrVersionNotFound) {
		tb.Fatalf("an absent version must be the not-found sentinel, got %v", err)
	}
	if _, err := pair.Primary.Object(service, platform, objectmodel.NewObjectID()); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		tb.Fatalf("an absent object must be the not-found sentinel, got %v", err)
	}
}

// contractAttachments proves the binding surface: bind, the live-duplicate
// refusal, the listing's live-first order, the detach with its reason and
// history, the re-bind after a detach, and the supersession sweep's count.
func contractAttachments(ctx context.Context, tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withActor(ctx, serviceContext(tb))
	platform := identity.PlatformTenantID

	kind := registerKind(service, tb, pair, now)
	owner := identity.NewPrincipalID()
	object := newObjectRecord(tb, kind.Kind, owner, now())
	first := newVersionRecord(tb, object, 1, objectmodel.ReasonInitial, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertObject(ctx, r, object, first, nil)
		return err
	})

	binding := newAttachmentRecord(tb, object, owner, now())
	var bound objectmodel.Attachment
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		var err error
		bound, err = pair.Primary.BindAttachment(ctx, r, binding)
		return err
	})
	if bound.ID != binding.ID || bound.AnchorKind != objectmodel.AnchorPrincipal || bound.AnchorRef != [16]byte(owner) {
		tb.Fatalf("the binding did not round-trip: %+v vs %+v", bound, binding)
	}
	// A live duplicate is the exists sentinel, whatever role it claims.
	duplicate := newAttachmentRecord(tb, object, owner, now())
	duplicate.Role = objectmodel.AttachmentRole("contract.other")
	err := attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.BindAttachment(ctx, r, duplicate)
		return err
	})
	if !errors.Is(err, objectmodel.ErrAttachmentExists) {
		tb.Fatalf("a live duplicate binding must be the exists sentinel, got %v", err)
	}

	// A second binding on another anchor holds the same object.
	stranger := identity.NewPrincipalID()
	second := newAttachmentRecord(tb, object, stranger, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.BindAttachment(ctx, r, second)
		return err
	})
	byObject, err := pair.Primary.AttachmentsByObject(service, platform, object.ID)
	if err != nil || len(byObject) != 2 {
		tb.Fatalf("the object must carry two live bindings, got %+v err=%v", byObject, err)
	}
	for _, rec := range byObject {
		if rec.IsDetached {
			tb.Fatalf("a fresh binding must be live, got %+v", rec)
		}
	}

	// The detach closes the binding with its reason and keeps the history;
	// the anchor's live list drops it, and a second detach is not-found.
	detachedAt := stored(now().Add(time.Minute))
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.DetachAttachment(ctx, r, platform, binding.ID, "contract-superseded", detachedAt)
	})
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.DetachAttachment(ctx, r, platform, binding.ID, "twice", detachedAt)
	})
	if !errors.Is(err, objectmodel.ErrAttachmentNotFound) {
		tb.Fatalf("re-detaching must be the not-found sentinel, got %v", err)
	}
	history, err := pair.Primary.AttachmentsByObject(service, platform, object.ID)
	if err != nil || len(history) != 2 {
		tb.Fatalf("the object must keep both bindings in its history, got %+v err=%v", history, err)
	}
	// Live first, detached last — the agreed order. The two stores sort the
	// detached class by different clocks (bound time there, detach time
	// here), so the class order is the pinned contract, never the
	// intra-class order.
	if history[0].IsDetached || !history[1].IsDetached || history[1].ID != binding.ID {
		tb.Fatalf("the detached binding must sort last: %+v", history)
	}
	if history[1].DetachReason != "contract-superseded" || !history[1].DetachedAt.Equal(detachedAt) {
		tb.Fatalf("the detach must keep its reason and time: %+v", history[1])
	}
	live, err := pair.Primary.AttachmentsByAnchor(service, platform, objectmodel.AnchorPrincipal, [16]byte(owner))
	if err != nil || len(live) != 0 {
		tb.Fatalf("the anchor's live list must drop the detached binding, got %+v err=%v", live, err)
	}

	// A re-bind of the same pair is allowed once the prior binding is
	// history: the unique wall covers the live rows only.
	rebound := newAttachmentRecord(tb, object, owner, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.BindAttachment(ctx, r, rebound)
		return err
	})
	// The supersession sweep closes every live binding and counts them.
	third := newAttachmentRecord(tb, object, identity.NewPrincipalID(), now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.BindAttachment(ctx, r, third)
		return err
	})
	var closed int64
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		var err error
		closed, err = pair.Primary.DetachAllForObject(ctx, r, platform, object.ID, "contract-superseded", detachedAt)
		return err
	})
	if closed != 3 {
		tb.Fatalf("the supersession sweep must close every live binding, got %d", closed)
	}
	// A second sweep closes nothing: the conditional update's zero-row
	// answer, never a fault.
	var again int64
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		var err error
		again, err = pair.Primary.DetachAllForObject(ctx, r, platform, object.ID, "contract-superseded", detachedAt)
		return err
	})
	if again != 0 {
		tb.Fatalf("a second sweep must close nothing, got %d", again)
	}
	final, err := pair.Primary.AttachmentsByAnchor(service, platform, objectmodel.AnchorPrincipal, [16]byte(owner))
	if err != nil || len(final) != 0 {
		tb.Fatalf("the anchor must carry no live binding after the sweep, got %+v err=%v", final, err)
	}
}

// contractTransfers proves the session surface: the staging round trip, the
// expiry listing the reconciliation sweeper consumes — oldest expiry first,
// nothing before expiry, everything after — and the conditional state flip
// whose stale and re-presented transitions are refused.
func contractTransfers(ctx context.Context, tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withActor(ctx, serviceContext(tb))
	platform := identity.PlatformTenantID

	kind := registerKind(service, tb, pair, now)
	owner := identity.NewPrincipalID()

	future := newTransferRecord(tb, kind.Kind, owner, now().Add(time.Hour))
	var storedSession objectmodel.TransferRecord
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		var err error
		storedSession, err = pair.Primary.InsertTransfer(ctx, r, future)
		return err
	})
	if storedSession.ID != future.ID || storedSession.State != objectmodel.TransferStaging {
		tb.Fatalf("the stored session drifted: %+v vs %+v", storedSession, future)
	}
	loaded, err := pair.Primary.Transfer(service, platform, future.ID)
	if err != nil {
		tb.Fatalf("loading the session failed: %v", err)
	}
	if loaded.Kind != kind.Kind || loaded.Owner != owner || loaded.Direction != objectmodel.TransferUpload ||
		loaded.DeclaredSize != future.DeclaredSize || !loaded.DeclaredHash.IsZero() {
		tb.Fatalf("the loaded session drifted: %+v vs %+v", loaded, future)
	}

	// Nothing has expired yet.
	none, err := pair.Primary.ExpiredStagingTransfers(service, platform, now(), 10)
	if err != nil || len(none) != 0 {
		tb.Fatalf("no session may be expired yet, got %+v err=%v", none, err)
	}
	// Two sessions past their expiry: the sweeper's listing is oldest expiry
	// first and bounded by the limit.
	older := newTransferRecord(tb, kind.Kind, owner, now().Add(-2*time.Hour))
	newer := newTransferRecord(tb, kind.Kind, owner, now().Add(-time.Hour))
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		if _, err := pair.Primary.InsertTransfer(ctx, r, newer); err != nil {
			return err
		}
		_, err := pair.Primary.InsertTransfer(ctx, r, older)
		return err
	})
	expired, err := pair.Primary.ExpiredStagingTransfers(service, platform, now(), 10)
	if err != nil || len(expired) != 2 || expired[0].ID != older.ID || expired[1].ID != newer.ID {
		tb.Fatalf("the expired listing must be oldest expiry first, got %+v err=%v", expired, err)
	}
	bounded, err := pair.Primary.ExpiredStagingTransfers(service, platform, now(), 1)
	if err != nil || len(bounded) != 1 || bounded[0].ID != older.ID {
		tb.Fatalf("the bounded listing must carry only the oldest expiry, got %+v err=%v", bounded, err)
	}
	// After the future session's expiry passes, a later cutoff sweeps it too.
	swept, err := pair.Primary.ExpiredStagingTransfers(service, platform, now().Add(2*time.Hour), 10)
	if err != nil || len(swept) != 3 || swept[0].ID != older.ID || swept[1].ID != newer.ID || swept[2].ID != future.ID {
		tb.Fatalf("the later cutoff must sweep every staging session oldest first, got %+v err=%v", swept, err)
	}

	// The conditional flip: staging to committed moves, and the committed
	// session refuses every presentation built on the staging facts —
	// the service dedups before it calls, and immutability is the fence's
	// answer to every stale presentation.
	commitAt := stored(now().Add(time.Minute))
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetTransferState(ctx, r, platform, future.ID, objectmodel.TransferStaging, objectmodel.TransferCommitted, commitAt)
	})
	moved, err := pair.Primary.Transfer(service, platform, future.ID)
	if err != nil || moved.State != objectmodel.TransferCommitted {
		tb.Fatalf("the session must record the commit: %v %+v", err, moved)
	}
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetTransferState(ctx, r, platform, future.ID, objectmodel.TransferStaging, objectmodel.TransferCommitted, commitAt)
	})
	if !errors.Is(err, objectmodel.ErrTransferState) {
		tb.Fatalf("a re-presented commit must be the wrong-state sentinel, got %v", err)
	}
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetTransferState(ctx, r, platform, future.ID, objectmodel.TransferStaging, objectmodel.TransferAbandoned, commitAt)
	})
	if !errors.Is(err, objectmodel.ErrTransferState) {
		tb.Fatalf("a committed session must refuse its stale presentations, got %v", err)
	}
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetTransferState(ctx, r, platform, objectmodel.NewTransferID(), objectmodel.TransferStaging, objectmodel.TransferFailed, commitAt)
	})
	if !errors.Is(err, objectmodel.ErrTransferState) {
		tb.Fatalf("a missing session's transition must be the wrong-state sentinel, got %v", err)
	}
	if _, err := pair.Primary.Transfer(service, platform, objectmodel.NewTransferID()); !errors.Is(err, objectmodel.ErrTransferNotFound) {
		tb.Fatalf("an absent session must be the not-found sentinel, got %v", err)
	}
	// The committed session left the sweeper's listing.
	remaining, err := pair.Primary.ExpiredStagingTransfers(service, platform, now().Add(2*time.Hour), 10)
	if err != nil || len(remaining) != 2 || remaining[0].ID != older.ID || remaining[1].ID != newer.ID {
		tb.Fatalf("only the still-staging sessions may remain, got %+v err=%v", remaining, err)
	}
}

// contractUsage proves the quota check's ground truth: bytes over every blob
// row of the tenant — the committed footprint, with quarantined and orphaned
// bytes still counting — plus the object and version counts.
func contractUsage(ctx context.Context, tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	service := withActor(ctx, serviceContext(tb))
	platform := identity.PlatformTenantID

	empty, err := pair.Primary.TenantUsage(service, platform)
	if err != nil {
		tb.Fatalf("reading the empty usage failed: %v", err)
	}
	if empty.Bytes != 0 || empty.Objects != 0 || empty.Versions != 0 {
		tb.Fatalf("a fresh pair must answer zero usage, got %+v", empty)
	}

	kind := registerKind(service, tb, pair, now)
	owner := identity.NewPrincipalID()
	blob := newBlobRecord(tb, "usage", 100, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, _, err := pair.Primary.ReferenceBlob(ctx, r, blob)
		return err
	})
	afterBlob, err := pair.Primary.TenantUsage(service, platform)
	if err != nil {
		tb.Fatalf("reading the usage after the reference failed: %v", err)
	}
	if afterBlob.Bytes != 100 || afterBlob.Objects != 0 || afterBlob.Versions != 0 {
		tb.Fatalf("the usage must count the blob's bytes only, got %+v", afterBlob)
	}

	object := newObjectRecord(tb, kind.Kind, owner, now())
	initial := newVersionRecord(tb, object, 1, objectmodel.ReasonInitial, now())
	initial.BlobHash = blob.Hash
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertObject(ctx, r, object, initial, nil)
		return err
	})
	revision := newVersionRecord(tb, object, 2, objectmodel.ReasonRevision, now())
	revision.BlobHash = blob.Hash
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.AppendObjectVersion(ctx, r, revision, 1)
		return err
	})
	usage, err := pair.Primary.TenantUsage(service, platform)
	if err != nil {
		tb.Fatalf("reading the usage after the commit failed: %v", err)
	}
	if usage.Bytes != 100 || usage.Objects != 1 || usage.Versions != 2 {
		tb.Fatalf("the usage must count the committed footprint, got %+v", usage)
	}

	// The committed-footprint choice: a quarantined blob and a released blob
	// still count — the orphan class is transient housekeeping, not a
	// discount.
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		if err := pair.Primary.SetBlobState(ctx, r, blobRefOf(blob), objectmodel.BlobQuarantined, now()); err != nil {
			return err
		}
		return pair.Primary.ReleaseBlob(ctx, r, blobRefOf(blob), now())
	})
	final, err := pair.Primary.TenantUsage(service, platform)
	if err != nil {
		tb.Fatalf("reading the usage after the quarantine failed: %v", err)
	}
	if final.Bytes != 100 || final.Objects != 1 || final.Versions != 2 {
		tb.Fatalf("quarantined and orphaned bytes must still count, got %+v", final)
	}
}

// contractIsolationProbes prove the one property that is a breach when wrong:
// no context is a fault before any state is touched, a foreign tenant's
// questions answer exactly as missing rows would, a subject context reads
// only its own object records and its own principal-anchored bindings and
// writes nothing at all, and the service context sees its whole tenant.
//
// The foreign-tenant probes ask by the asking context's own tenant — the
// honest ask, and the wall both stores agree on. A read whose tenant
// parameter claims a tenant the context does not hold diverges between the
// stores (the PostgreSQL store's wrong-tenant fault against the memory
// store's not-found sentinel) and is a reported parity note, not an asserted
// contract.
func contractIsolationProbes(ctx context.Context, tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	serviceSec := serviceContext(tb)
	service := withActor(ctx, serviceSec)
	platform := identity.PlatformTenantID
	subjectID := identity.NewPrincipalID()
	strangerID := identity.NewPrincipalID()
	subject := withActor(ctx, subjectContext(tb, subjectID))
	stranger := withActor(ctx, subjectContext(tb, strangerID))
	foreignSec := foreignContext(tb)
	foreign := withActor(ctx, foreignSec)
	foreignTenant := foreignSec.Tenant()
	foreignSubject := withActor(ctx, foreignSubjectContext(tb))
	plain := ctx

	// The world the service context creates: a kind, a blob, the subject's
	// object carrying its own anchored binding and a stranger's binding, a
	// stranger's object, a system object with a system-anchored binding, and
	// an expired staging session.
	kind := registerKind(service, tb, pair, now)
	blob := newBlobRecord(tb, "isolation", 10, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, _, err := pair.Primary.ReferenceBlob(ctx, r, blob)
		return err
	})
	ref := blobRefOf(blob)
	owned := newObjectRecord(tb, kind.Kind, subjectID, now())
	ownedVersion := newVersionRecord(tb, owned, 1, objectmodel.ReasonInitial, now())
	ownedVersion.BlobHash = blob.Hash
	ownBinding := newAttachmentRecord(tb, owned, subjectID, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertObject(ctx, r, owned, ownedVersion, []objectmodel.Attachment{ownBinding})
		return err
	})
	strangerObject := newObjectRecord(tb, kind.Kind, strangerID, now())
	strangerVersion := newVersionRecord(tb, strangerObject, 1, objectmodel.ReasonInitial, now())
	strangerVersion.BlobHash = blob.Hash
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertObject(ctx, r, strangerObject, strangerVersion, nil)
		return err
	})
	system := newObjectRecord(tb, kind.Kind, identity.PrincipalID{}, now())
	systemVersion := newVersionRecord(tb, system, 1, objectmodel.ReasonInitial, now())
	systemVersion.BlobHash = blob.Hash
	systemVersion.Actor = serviceSec.Principal()
	systemAnchor := [16]byte{0x5a}
	var systemBinding objectmodel.Attachment
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		if _, err := pair.Primary.InsertObject(ctx, r, system, systemVersion, nil); err != nil {
			return err
		}
		var err error
		systemBinding, err = pair.Primary.BindAttachment(ctx, r, objectmodel.Attachment{
			ID:         objectmodel.NewAttachmentID(),
			Tenant:     platform,
			AnchorKind: objectmodel.AnchorSystem,
			AnchorRef:  systemAnchor,
			Object:     system.ID,
			Role:       objectmodel.AttachmentRole("contract.source"),
			Visibility: objectmodel.VisibilityPrivate,
			Binder:     serviceSec.Principal(),
			BoundAt:    stored(now()),
		})
		return err
	})
	otherBinding := newAttachmentRecord(tb, owned, strangerID, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.BindAttachment(ctx, r, otherBinding)
		return err
	})
	session := newTransferRecord(tb, kind.Kind, subjectID, now().Add(-time.Hour))
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertTransfer(ctx, r, session)
		return err
	})

	// No context is a fault on every read path, before any state is touched.
	if _, err := pair.Primary.Kind(plain, contractKind); !isNoContextFault(err) {
		tb.Fatalf("Kind without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.Blob(plain, ref); !isNoContextFault(err) {
		tb.Fatalf("Blob without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.BlobsForAudit(plain, platform, 10); !isNoContextFault(err) {
		tb.Fatalf("BlobsForAudit without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.CountBlobReferences(plain, platform, ref); !isNoContextFault(err) {
		tb.Fatalf("CountBlobReferences without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.ObjectsCitingBlob(plain, platform, ref); !isNoContextFault(err) {
		tb.Fatalf("ObjectsCitingBlob without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.TenantUsage(plain, platform); !isNoContextFault(err) {
		tb.Fatalf("TenantUsage without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.Object(plain, platform, owned.ID); !isNoContextFault(err) {
		tb.Fatalf("Object without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.ObjectVersion(plain, platform, owned.ID, 1); !isNoContextFault(err) {
		tb.Fatalf("ObjectVersion without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.CurrentVersion(plain, platform, owned.ID); !isNoContextFault(err) {
		tb.Fatalf("CurrentVersion without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.ListObjectsByKind(plain, platform, contractKind, objectmodel.ObjectID{}, 10); !isNoContextFault(err) {
		tb.Fatalf("ListObjectsByKind without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.AttachmentsByObject(plain, platform, owned.ID); !isNoContextFault(err) {
		tb.Fatalf("AttachmentsByObject without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.AttachmentsByAnchor(plain, platform, objectmodel.AnchorPrincipal, [16]byte(subjectID)); !isNoContextFault(err) {
		tb.Fatalf("AttachmentsByAnchor without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.Transfer(plain, platform, session.ID); !isNoContextFault(err) {
		tb.Fatalf("Transfer without a security context must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.ExpiredStagingTransfers(plain, platform, now(), 10); !isNoContextFault(err) {
		tb.Fatalf("ExpiredStagingTransfers without a security context must be the no-context fault, got %v", err)
	}
	// The contextless writes are the same fault, and they touch nothing: the
	// object and the blob they named still do not exist.
	freshObject := newObjectRecord(tb, kind.Kind, subjectID, now())
	freshVersion := newVersionRecord(tb, freshObject, 1, objectmodel.ReasonInitial, now())
	if err := attempt(plain, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertObject(ctx, r, freshObject, freshVersion, nil)
		return err
	}); !isNoContextFault(err) {
		tb.Fatalf("a contextless object insert must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.Object(service, platform, freshObject.ID); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		tb.Fatalf("a contextless insert must not touch state, got %v", err)
	}
	absentBlob := newBlobRecord(tb, "isolation-absent", 1, now())
	if err := attempt(plain, pair, func(ctx context.Context, r persistence.Runner) error {
		_, _, err := pair.Primary.ReferenceBlob(ctx, r, absentBlob)
		return err
	}); !isNoContextFault(err) {
		tb.Fatalf("a contextless blob reference must be the no-context fault, got %v", err)
	}
	if _, err := pair.Primary.Blob(service, blobRefOf(absentBlob)); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		tb.Fatalf("a contextless reference must not touch state, got %v", err)
	}

	// A foreign tenant's service context asks by its own tenant, and every
	// read answers the not-found sentinel or the empty list: the platform
	// tenant's rows are indistinguishable from missing ones.
	if _, err := pair.Primary.Blob(foreign, objectmodel.BlobRef{Tenant: foreignTenant, Algorithm: ref.Algorithm, Hash: ref.Hash}); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		tb.Fatalf("a foreign tenant's blob read must be not-found, got %v", err)
	}
	if _, err := pair.Primary.Object(foreign, foreignTenant, owned.ID); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		tb.Fatalf("a foreign tenant's object read must be not-found, got %v", err)
	}
	if _, err := pair.Primary.ObjectVersion(foreign, foreignTenant, owned.ID, 1); !errors.Is(err, objectmodel.ErrVersionNotFound) {
		tb.Fatalf("a foreign tenant's version read must be not-found, got %v", err)
	}
	if _, err := pair.Primary.CurrentVersion(foreign, foreignTenant, owned.ID); !errors.Is(err, objectmodel.ErrVersionNotFound) {
		tb.Fatalf("a foreign tenant's current version must be not-found, got %v", err)
	}
	if _, err := pair.Primary.Transfer(foreign, foreignTenant, session.ID); !errors.Is(err, objectmodel.ErrTransferNotFound) {
		tb.Fatalf("a foreign tenant's session read must be not-found, got %v", err)
	}
	if bindings, err := pair.Primary.AttachmentsByObject(foreign, foreignTenant, owned.ID); err != nil || len(bindings) != 0 {
		tb.Fatalf("a foreign tenant's object must carry no visible bindings, got %+v err=%v", bindings, err)
	}
	if bindings, err := pair.Primary.AttachmentsByAnchor(foreign, foreignTenant, objectmodel.AnchorPrincipal, [16]byte(subjectID)); err != nil || len(bindings) != 0 {
		tb.Fatalf("a foreign tenant's anchor must carry no visible bindings, got %+v err=%v", bindings, err)
	}
	if listed, err := pair.Primary.ListObjectsByKind(foreign, foreignTenant, contractKind, objectmodel.ObjectID{}, 10); err != nil || len(listed) != 0 {
		tb.Fatalf("a foreign tenant's listing must be empty, got %+v err=%v", listed, err)
	}
	if sample, err := pair.Primary.BlobsForAudit(foreign, foreignTenant, 10); err != nil || len(sample) != 0 {
		tb.Fatalf("a foreign tenant's audit sample must be empty, got %+v err=%v", sample, err)
	}
	if expired, err := pair.Primary.ExpiredStagingTransfers(foreign, foreignTenant, now(), 10); err != nil || len(expired) != 0 {
		tb.Fatalf("a foreign tenant's sweep must be empty, got %+v err=%v", expired, err)
	}
	if count, err := pair.Primary.CountBlobReferences(foreign, foreignTenant, objectmodel.BlobRef{Tenant: foreignTenant, Algorithm: ref.Algorithm, Hash: ref.Hash}); err != nil || count != 0 {
		tb.Fatalf("a foreign tenant's recount must count nothing, got %d err=%v", count, err)
	}
	if citing, err := pair.Primary.ObjectsCitingBlob(foreign, foreignTenant, objectmodel.BlobRef{Tenant: foreignTenant, Algorithm: ref.Algorithm, Hash: ref.Hash}); err != nil || len(citing) != 0 {
		tb.Fatalf("a foreign tenant's citing set must be empty, got %+v err=%v", citing, err)
	}
	if usage, err := pair.Primary.TenantUsage(foreign, foreignTenant); err != nil || usage.Bytes != 0 || usage.Objects != 0 || usage.Versions != 0 {
		tb.Fatalf("a foreign tenant's usage must be zero, got %+v err=%v", usage, err)
	}
	// The registry is the one read a foreign service context shares: global
	// data behind the actor-kind wall.
	if k, err := pair.Primary.Kind(foreign, contractKind); err != nil || k.ID != kind.ID {
		tb.Fatalf("the global kind registry must be readable by a foreign service context: %v %+v", err, k)
	}
	// The foreign context's fenced writes see the zero-row answers and touch
	// nothing of the platform tenant's.
	if err := attempt(foreign, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetObjectState(ctx, r, foreignTenant, owned.ID, objectmodel.ObjectActive, objectmodel.ObjectDormant, now())
	}); !errors.Is(err, objectmodel.ErrStateStale) {
		tb.Fatalf("a foreign tenant's state change must be the stale sentinel, got %v", err)
	}
	if err := attempt(foreign, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetTransferState(ctx, r, foreignTenant, session.ID, objectmodel.TransferStaging, objectmodel.TransferFailed, now())
	}); !errors.Is(err, objectmodel.ErrTransferState) {
		tb.Fatalf("a foreign tenant's session state change must be the wrong-state sentinel, got %v", err)
	}
	// A foreign write claiming the platform tenant is the wrong-tenant fault
	// before any state is touched: the tenant is resolved by the system,
	// never claimed by the caller.
	claimedBlob := newBlobRecord(tb, "isolation-claimed", 10, now())
	if err := attempt(foreign, pair, func(ctx context.Context, r persistence.Runner) error {
		_, _, err := pair.Primary.ReferenceBlob(ctx, r, claimedBlob)
		return err
	}); !isWrongTenantFault(err) {
		tb.Fatalf("a record claiming a tenant the context does not hold must be the wrong-tenant fault, got %v", err)
	}
	claimedObject := newObjectRecord(tb, kind.Kind, subjectID, now())
	claimedVersion := newVersionRecord(tb, claimedObject, 1, objectmodel.ReasonInitial, now())
	if err := attempt(foreign, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertObject(ctx, r, claimedObject, claimedVersion, nil)
		return err
	}); !isWrongTenantFault(err) {
		tb.Fatalf("an object claiming a tenant the context does not hold must be the wrong-tenant fault, got %v", err)
	}
	if _, err := pair.Primary.Object(service, platform, claimedObject.ID); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		tb.Fatalf("the refused foreign write must not touch state, got %v", err)
	}

	// A foreign subject context answers the same nothing inside its own
	// tenant, and the registry answers it nothing.
	if _, err := pair.Primary.Object(foreignSubject, foreignTenant, owned.ID); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		tb.Fatalf("a foreign subject's object read must be not-found, got %v", err)
	}
	if listed, err := pair.Primary.ListObjectsByKind(foreignSubject, foreignTenant, contractKind, objectmodel.ObjectID{}, 10); err != nil || len(listed) != 0 {
		tb.Fatalf("a foreign subject's listing must be empty, got %+v err=%v", listed, err)
	}
	if usage, err := pair.Primary.TenantUsage(foreignSubject, foreignTenant); err != nil || usage.Bytes != 0 || usage.Objects != 0 || usage.Versions != 0 {
		tb.Fatalf("a foreign subject's usage must be zero, got %+v err=%v", usage, err)
	}
	if _, err := pair.Primary.Kind(foreignSubject, contractKind); !errors.Is(err, objectmodel.ErrKindNotFound) {
		tb.Fatalf("the kind registry must answer a foreign subject nothing, got %v", err)
	}

	// The subject context in its own tenant: the owner policies grant it
	// exactly its own object records and its own principal-anchored
	// bindings, and every other surface answers the same nothing a missing
	// row would.
	if visible, err := pair.Primary.Object(subject, platform, owned.ID); err != nil || visible.ID != owned.ID || visible.Owner != subjectID {
		tb.Fatalf("the subject must read its own object record: %v %+v", err, visible)
	}
	if _, err := pair.Primary.Object(subject, platform, strangerObject.ID); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		tb.Fatalf("another principal's object must be not-found for the subject, got %v", err)
	}
	if _, err := pair.Primary.Object(subject, platform, system.ID); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		tb.Fatalf("a system object must be not-found for the subject, got %v", err)
	}
	if _, err := pair.Primary.Object(subject, platform, objectmodel.NewObjectID()); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		tb.Fatalf("a missing object must be not-found, got %v", err)
	}
	if listed, err := pair.Primary.ListObjectsByKind(subject, platform, contractKind, objectmodel.ObjectID{}, 10); err != nil || len(listed) != 1 || listed[0].ID != owned.ID {
		tb.Fatalf("the subject's listing must be exactly its own object, got %+v err=%v", listed, err)
	}
	if bindings, err := pair.Primary.AttachmentsByAnchor(subject, platform, objectmodel.AnchorPrincipal, [16]byte(subjectID)); err != nil || len(bindings) != 1 || bindings[0].ID != ownBinding.ID {
		tb.Fatalf("the subject's anchor must list exactly its own binding, got %+v err=%v", bindings, err)
	}
	if bindings, err := pair.Primary.AttachmentsByAnchor(subject, platform, objectmodel.AnchorPrincipal, [16]byte(strangerID)); err != nil || len(bindings) != 0 {
		tb.Fatalf("another principal's anchor must be empty for the subject, got %+v err=%v", bindings, err)
	}
	if bindings, err := pair.Primary.AttachmentsByAnchor(subject, platform, objectmodel.AnchorSystem, systemAnchor); err != nil || len(bindings) != 0 {
		tb.Fatalf("a system anchor must be empty for the subject, got %+v err=%v", bindings, err)
	}
	if bindings, err := pair.Primary.AttachmentsByObject(subject, platform, owned.ID); err != nil || len(bindings) != 1 || bindings[0].ID != ownBinding.ID {
		tb.Fatalf("the subject must see only its own anchored binding on its own object, got %+v err=%v", bindings, err)
	}
	if bindings, err := pair.Primary.AttachmentsByObject(subject, platform, strangerObject.ID); err != nil || len(bindings) != 0 {
		tb.Fatalf("another principal's object must carry no visible bindings for the subject, got %+v err=%v", bindings, err)
	}
	if _, err := pair.Primary.Kind(subject, contractKind); !errors.Is(err, objectmodel.ErrKindNotFound) {
		tb.Fatalf("the kind registry must answer the subject nothing, got %v", err)
	}
	if _, err := pair.Primary.Blob(subject, ref); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		tb.Fatalf("the blob table must answer the subject nothing, got %v", err)
	}
	if _, err := pair.Primary.ObjectVersion(subject, platform, owned.ID, 1); !errors.Is(err, objectmodel.ErrVersionNotFound) {
		tb.Fatalf("the version table must answer the subject nothing, got %v", err)
	}
	if _, err := pair.Primary.CurrentVersion(subject, platform, owned.ID); !errors.Is(err, objectmodel.ErrVersionNotFound) {
		tb.Fatalf("the current version must answer the subject nothing, got %v", err)
	}
	if _, err := pair.Primary.Transfer(subject, platform, session.ID); !errors.Is(err, objectmodel.ErrTransferNotFound) {
		tb.Fatalf("the transfer table must answer the subject nothing, got %v", err)
	}
	if sample, err := pair.Primary.BlobsForAudit(subject, platform, 10); err != nil || len(sample) != 0 {
		tb.Fatalf("the audit sample must answer the subject nothing, got %+v err=%v", sample, err)
	}
	if expired, err := pair.Primary.ExpiredStagingTransfers(subject, platform, now(), 10); err != nil || len(expired) != 0 {
		tb.Fatalf("the expiry sweep must answer the subject nothing, got %+v err=%v", expired, err)
	}
	if count, err := pair.Primary.CountBlobReferences(subject, platform, ref); err != nil || count != 0 {
		tb.Fatalf("the recount must answer the subject nothing, got %d err=%v", count, err)
	}
	if citing, err := pair.Primary.ObjectsCitingBlob(subject, platform, ref); err != nil || len(citing) != 0 {
		tb.Fatalf("the citing set must answer the subject nothing, got %+v err=%v", citing, err)
	}
	// The usage shape under the owner policies: no bytes, no versions, and
	// exactly the subject's own object records.
	usage, err := pair.Primary.TenantUsage(subject, platform)
	if err != nil {
		tb.Fatalf("the subject's usage read must answer cleanly, got %v", err)
	}
	if usage.Bytes != 0 || usage.Objects != 1 || usage.Versions != 0 {
		tb.Fatalf("the subject's usage must count exactly its own objects, got %+v", usage)
	}
	// The stranger answers the same nothing about the subject's world.
	if _, err := pair.Primary.Object(stranger, platform, owned.ID); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		tb.Fatalf("the subject's object must be not-found for the stranger, got %v", err)
	}
	if bindings, err := pair.Primary.AttachmentsByAnchor(stranger, platform, objectmodel.AnchorPrincipal, [16]byte(subjectID)); err != nil || len(bindings) != 0 {
		tb.Fatalf("the subject's anchor must be empty for the stranger, got %+v err=%v", bindings, err)
	}

	// Every write surface denies the subject context with the clean
	// authorization fault.
	deniedKind := newKindRecord(tb, now())
	deniedKind.Kind = objectmodel.KindSlug("contract.denied")
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.RegisterKind(ctx, r, deniedKind)
		return err
	}); !isDeniedFault(err) {
		tb.Fatalf("RegisterKind by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetKindState(ctx, r, contractKind, objectmodel.KindDeprecated, now())
	}); !isDeniedFault(err) {
		tb.Fatalf("SetKindState by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		_, _, err := pair.Primary.ReferenceBlob(ctx, r, newBlobRecord(tb, "denied", 1, now()))
		return err
	}); !isDeniedFault(err) {
		tb.Fatalf("ReferenceBlob by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.ReleaseBlob(ctx, r, ref, now())
	}); !isDeniedFault(err) {
		tb.Fatalf("ReleaseBlob by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetBlobState(ctx, r, ref, objectmodel.BlobQuarantined, now())
	}); !isDeniedFault(err) {
		tb.Fatalf("SetBlobState by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.TouchBlobVerified(ctx, r, ref, now())
	}); !isDeniedFault(err) {
		tb.Fatalf("TouchBlobVerified by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		fresh := newObjectRecord(tb, kind.Kind, subjectID, now())
		_, err := pair.Primary.InsertObject(ctx, r, fresh, newVersionRecord(tb, fresh, 1, objectmodel.ReasonInitial, now()), nil)
		return err
	}); !isDeniedFault(err) {
		tb.Fatalf("InsertObject by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.AppendObjectVersion(ctx, r, newVersionRecord(tb, owned, 2, objectmodel.ReasonRevision, now()), 1)
		return err
	}); !isDeniedFault(err) {
		tb.Fatalf("AppendObjectVersion by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetObjectState(ctx, r, platform, owned.ID, objectmodel.ObjectActive, objectmodel.ObjectDormant, now())
	}); !isDeniedFault(err) {
		tb.Fatalf("SetObjectState by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.BindAttachment(ctx, r, newAttachmentRecord(tb, owned, subjectID, now()))
		return err
	}); !isDeniedFault(err) {
		tb.Fatalf("BindAttachment by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.DetachAttachment(ctx, r, platform, ownBinding.ID, "contract-superseded", now())
	}); !isDeniedFault(err) {
		tb.Fatalf("DetachAttachment by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.DetachAllForObject(ctx, r, platform, owned.ID, "contract-superseded", now())
		return err
	}); !isDeniedFault(err) {
		tb.Fatalf("DetachAllForObject by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertTransfer(ctx, r, newTransferRecord(tb, kind.Kind, subjectID, now()))
		return err
	}); !isDeniedFault(err) {
		tb.Fatalf("InsertTransfer by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetTransferState(ctx, r, platform, session.ID, objectmodel.TransferStaging, objectmodel.TransferFailed, now())
	}); !isDeniedFault(err) {
		tb.Fatalf("SetTransferState by a subject context must be the denied fault, got %v", err)
	}
	if err := attempt(subject, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.InsertIntegrityCheck(ctx, r, objectmodel.IntegrityCheck{
			ID:        objectmodel.NewCheckID(),
			Tenant:    platform,
			Blob:      ref,
			CheckType: objectmodel.CheckTypeRead,
			Outcome:   objectmodel.OutcomePassed,
			Checker:   identity.NewPrincipalID(),
			CheckedAt: now(),
			Detail:    "",
		})
	}); !isDeniedFault(err) {
		tb.Fatalf("InsertIntegrityCheck by a subject context must be the denied fault, got %v", err)
	}
	// The denials touched nothing: the object stands active with its two live
	// bindings, the blob keeps its count, and the session stays staging.
	standing, err := pair.Primary.Object(service, platform, owned.ID)
	if err != nil || standing.State != objectmodel.ObjectActive || standing.CurrentVersion != 1 {
		tb.Fatalf("the denied writes must not touch the object: %v %+v", err, standing)
	}
	if bindings, err := pair.Primary.AttachmentsByObject(service, platform, owned.ID); err != nil || len(bindings) != 2 {
		tb.Fatalf("the denied writes must not touch the bindings, got %+v err=%v", bindings, err)
	}
	loadedBlob, err := pair.Primary.Blob(service, ref)
	if err != nil || loadedBlob.RefCount != 1 || loadedBlob.State != objectmodel.BlobAvailable {
		tb.Fatalf("the denied writes must not touch the blob: %v %+v", err, loadedBlob)
	}
	standingSession, err := pair.Primary.Transfer(service, platform, session.ID)
	if err != nil || standingSession.State != objectmodel.TransferStaging {
		tb.Fatalf("the denied writes must not touch the session: %v %+v", err, standingSession)
	}

	// The service context sees — and may change — everything its tenant
	// holds, including another principal's object and the system anchor.
	if _, err := pair.Primary.Object(service, platform, strangerObject.ID); err != nil {
		tb.Fatalf("the service context must read another principal's object: %v", err)
	}
	if _, err := pair.Primary.Object(service, platform, system.ID); err != nil {
		tb.Fatalf("the service context must read a system object: %v", err)
	}
	if bindings, err := pair.Primary.AttachmentsByObject(service, platform, owned.ID); err != nil || len(bindings) != 2 {
		tb.Fatalf("the service context must see both bindings on the subject's object, got %+v err=%v", bindings, err)
	}
	if bindings, err := pair.Primary.AttachmentsByAnchor(service, platform, objectmodel.AnchorSystem, systemAnchor); err != nil || len(bindings) != 1 || bindings[0].ID != systemBinding.ID {
		tb.Fatalf("the service context must see the system anchor's binding, got %+v err=%v", bindings, err)
	}
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		return pair.Primary.SetObjectState(ctx, r, platform, strangerObject.ID, objectmodel.ObjectActive, objectmodel.ObjectArchived, now())
	})
	archived, err := pair.Primary.Object(service, platform, strangerObject.ID)
	if err != nil || archived.State != objectmodel.ObjectArchived {
		tb.Fatalf("the service context must write another principal's object state: %v %+v", err, archived)
	}
}

// contractCrossInstance proves the pair's cross-instance guarantees: a write
// through the primary is visible through the peer, and a fenced append
// through the primary makes the same append through the peer stale — the
// fence is the store's truth, never the instance's.
func contractCrossInstance(ctx context.Context, tb TB, factory Factory, now func() time.Time) {
	tb.Helper()
	pair := factory(tb)
	if pair.Primary == nil || pair.Peer == nil {
		tb.Fatal("the contract pair must carry both stores")
	}
	service := withActor(ctx, serviceContext(tb))
	platform := identity.PlatformTenantID

	kind := registerKind(service, tb, pair, now)
	owner := identity.NewPrincipalID()
	object := newObjectRecord(tb, kind.Kind, owner, now())
	first := newVersionRecord(tb, object, 1, objectmodel.ReasonInitial, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.InsertObject(ctx, r, object, first, nil)
		return err
	})
	// The write through the primary is visible through the peer.
	loaded, err := pair.Peer.Object(service, platform, object.ID)
	if err != nil || loaded.ID != object.ID || loaded.CurrentVersion != 1 {
		tb.Fatalf("the peer must read the primary's write: %v %+v", err, loaded)
	}
	current, err := pair.Peer.CurrentVersion(service, platform, object.ID)
	if err != nil || current.Version != 1 || current.BlobHash != first.BlobHash {
		tb.Fatalf("the peer must resolve the primary's current version: %v %+v", err, current)
	}
	// The fenced append through the primary moves the projection.
	second := newVersionRecord(tb, object, 2, objectmodel.ReasonRevision, now())
	write(service, tb, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Primary.AppendObjectVersion(ctx, r, second, 1)
		return err
	})
	// The same append through the peer is stale: the fence moved first.
	err = attempt(service, pair, func(ctx context.Context, r persistence.Runner) error {
		_, err := pair.Peer.AppendObjectVersion(ctx, r, second, 1)
		return err
	})
	if !errors.Is(err, objectmodel.ErrVersionStale) {
		tb.Fatalf("the peer's stale append must be the stale sentinel, got %v", err)
	}
	// The peer resolves the moved chain.
	current, err = pair.Peer.CurrentVersion(service, platform, object.ID)
	if err != nil || current.Version != 2 || current.BlobHash != second.BlobHash {
		tb.Fatalf("the peer must resolve the moved chain: %v %+v", err, current)
	}
}

// suiteHash derives one blob's content address from a seed value: distinct
// seeds are distinct addresses, and the suite's fixtures are content-free
// technical patterns.
func suiteHash(seed string) objectmodel.ContentHash {
	sum := sha256.Sum256([]byte("objectstore-storetest:" + seed))
	return objectmodel.ContentHash(sum)
}

// newKindRecord builds one complete kind record for the suite's fixed slug.
func newKindRecord(tb TB, at time.Time) objectmodel.KindRecord {
	tb.Helper()
	stamp := stored(at)
	return objectmodel.KindRecord{
		ID:             objectmodel.NewKindID(),
		Kind:           contractKind,
		MetadataSchema: []byte(`{"v":1,"fields":{"topic":"string"}}`),
		MaxSizeBytes:   4096,
		MediaFamilies:  []objectmodel.MediaFamily{objectmodel.MediaText},
		RetentionClass: objectmodel.ClassStandard,
		State:          objectmodel.KindActive,
		CreatedBy:      identity.NewPrincipalID(),
		CreatedAt:      stamp,
		UpdatedAt:      stamp,
	}
}

// newBlobRecord builds one complete blob record for the platform tenant, with
// its content address derived from the seed and the provider key derived from
// the address. The presented reference count is one: the memory store honors
// the presented count on insert and the PostgreSQL store writes one on
// insert, so one is the count both agree the first reference creates.
func newBlobRecord(tb TB, seed string, size int64, at time.Time) objectmodel.BlobRecord {
	tb.Helper()
	ref := objectmodel.BlobRef{
		Tenant:    identity.PlatformTenantID,
		Algorithm: objectmodel.AlgorithmSHA256,
		Hash:      suiteHash(seed),
	}
	stamp := stored(at)
	return objectmodel.BlobRecord{
		ID:           objectmodel.NewBlobID(),
		Tenant:       ref.Tenant,
		Algorithm:    ref.Algorithm,
		Hash:         ref.Hash,
		Size:         size,
		ProviderKey:  ref.Key(),
		KeyVersion:   1,
		RefCount:     1,
		State:        objectmodel.BlobAvailable,
		FirstSeenAt:  stamp,
		LastVerified: stamp,
		UpdatedAt:    stamp,
	}
}

// blobRefOf renders one blob record's dedup identity.
func blobRefOf(rec objectmodel.BlobRecord) objectmodel.BlobRef {
	return objectmodel.BlobRef{Tenant: rec.Tenant, Algorithm: rec.Algorithm, Hash: rec.Hash}
}

// newObjectRecord builds one complete object record for the platform tenant.
func newObjectRecord(tb TB, kind objectmodel.KindSlug, owner identity.PrincipalID, at time.Time) objectmodel.ObjectRecord {
	tb.Helper()
	stamp := stored(at)
	return objectmodel.ObjectRecord{
		ID:             objectmodel.NewObjectID(),
		Tenant:         identity.PlatformTenantID,
		Kind:           kind,
		Owner:          owner,
		State:          objectmodel.ObjectActive,
		CurrentVersion: 1,
		CreatedAt:      stamp,
		UpdatedAt:      stamp,
	}
}

// newVersionRecord builds one complete version record for the object, with
// the object's owner as the acting principal.
func newVersionRecord(tb TB, object objectmodel.ObjectRecord, number int, reason objectmodel.VersionReason, at time.Time) objectmodel.ObjectVersion {
	tb.Helper()
	return objectmodel.ObjectVersion{
		Object:      object.ID,
		Version:     number,
		Tenant:      object.Tenant,
		BlobHash:    suiteHash(fmt.Sprintf("object-%s-version-%d", object.ID.String(), number)),
		Metadata:    []byte(`{"v":1}`),
		Reason:      reason,
		Actor:       object.Owner,
		Basis:       identity.ReasonOwnerRule,
		Correlation: "",
		CreatedAt:   stored(at),
	}
}

// newAttachmentRecord builds one complete binding between the object and the
// principal anchor.
func newAttachmentRecord(tb TB, object objectmodel.ObjectRecord, anchor identity.PrincipalID, at time.Time) objectmodel.Attachment {
	tb.Helper()
	return objectmodel.Attachment{
		ID:         objectmodel.NewAttachmentID(),
		Tenant:     object.Tenant,
		AnchorKind: objectmodel.AnchorPrincipal,
		AnchorRef:  [16]byte(anchor),
		Object:     object.ID,
		Role:       objectmodel.AttachmentRole("contract.source"),
		Visibility: objectmodel.VisibilityPrivate,
		Binder:     anchor,
		BoundAt:    stored(at),
	}
}

// newTransferRecord builds one complete staging upload session.
func newTransferRecord(tb TB, kind objectmodel.KindSlug, owner identity.PrincipalID, expires time.Time) objectmodel.TransferRecord {
	tb.Helper()
	stamp := stored(expires)
	return objectmodel.TransferRecord{
		ID:               objectmodel.NewTransferID(),
		Tenant:           identity.PlatformTenantID,
		Kind:             kind,
		Owner:            owner,
		Object:           objectmodel.NewObjectID(),
		Direction:        objectmodel.TransferUpload,
		DeclaredSize:     128,
		ProviderUploadID: "",
		State:            objectmodel.TransferStaging,
		StagingExpiresAt: stamp,
		CreatedAt:        stamp,
		UpdatedAt:        stamp,
	}
}

// ascending orders object identifiers by their byte order: the order the
// time-ordered identifiers and the keyset pagination share.
func ascending(ids []objectmodel.ObjectID) {
	sort.Slice(ids, func(i, j int) bool {
		return bytes.Compare(ids[i][:], ids[j][:]) < 0
	})
}

// stored truncates a suite clock reading to the database's microsecond
// precision, so records built by the suite round-trip through timestamptz
// exactly — the same discipline the identity and jobs store suites apply.
func stored(now time.Time) time.Time {
	return now.Truncate(time.Microsecond)
}

// sameJSON proves two documents are the same JSON document: the database
// stores metadata as jsonb, which renders in its canonical form, so the
// honest comparison is semantic, not byte-wise.
func sameJSON(tb TB, have, want []byte) bool {
	tb.Helper()
	var parsedHave, parsedWant any
	if err := json.Unmarshal(have, &parsedHave); err != nil {
		tb.Fatalf("the stored document is not JSON: %v", err)
	}
	if err := json.Unmarshal(want, &parsedWant); err != nil {
		tb.Fatalf("the expected document is not JSON: %v", err)
	}
	return reflect.DeepEqual(parsedHave, parsedWant)
}

// isNoContextFault reports whether the error is the no-context fault.
func isNoContextFault(err error) bool {
	var fault *faults.Fault
	if errors.As(err, &fault) {
		return fault.Code() == codeNoContext && fault.Category() == faults.CategoryValidation
	}
	return false
}

// isDeniedFault reports whether the error is the write surface's denial.
func isDeniedFault(err error) bool {
	var fault *faults.Fault
	if errors.As(err, &fault) {
		return fault.Code() == codeDenied && fault.Category() == faults.CategoryAuthorization
	}
	return false
}

// isWrongTenantFault reports whether the error is the wrong-tenant fault.
func isWrongTenantFault(err error) bool {
	var fault *faults.Fault
	if errors.As(err, &fault) {
		return fault.Code() == codeWrongTenant && fault.Category() == faults.CategoryAuthorization
	}
	return false
}

// section returns the TB view that prefixes failures with the section name.
func section(tb TB, name string) TB {
	return sectionTB{tb: tb, name: name}
}

// sectionTB prefixes every failure with the contract section's name.
type sectionTB struct {
	tb   TB
	name string
}

// Helper forwards to the wrapped driver.
func (s sectionTB) Helper() { s.tb.Helper() }

// Fatalf fails with the section prefix.
func (s sectionTB) Fatalf(format string, args ...any) {
	s.tb.Fatalf(fmt.Sprintf("%s: %s", s.name, format), args...)
}

// Errorf reports with the section prefix.
func (s sectionTB) Errorf(format string, args ...any) {
	s.tb.Errorf(fmt.Sprintf("%s: %s", s.name, format), args...)
}

// Fatal fails with the section prefix.
func (s sectionTB) Fatal(args ...any) {
	s.tb.Fatal(append([]any{s.name + ":"}, args...)...)
}

// Cleanup registers cleanup with the wrapped driver.
func (s sectionTB) Cleanup(f func()) { s.tb.Cleanup(f) }
