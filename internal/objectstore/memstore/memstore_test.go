package memstore

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/storetest"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// fixture is one test's store, clock, actors and registered kind.
type fixture struct {
	store     *Store
	clock     time.Time
	service   context.Context
	student   context.Context
	foreign   context.Context
	studentID identity.PrincipalID
	kind      objectmodel.KindRecord
}

// newFixture constructs the store, the service and student contexts in the
// platform tenant, a foreign service context in another tenant, and the one
// registered kind every record builder names.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	clock := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	store := New(func() time.Time { return clock })
	serviceSec, err := identity.NewServiceContext(identity.NewPrincipalID(), identity.PlatformTenantID)
	if err != nil {
		t.Fatalf("service context: %v", err)
	}
	studentID := identity.NewPrincipalID()
	studentSec, err := identity.NewRehydratedContext(studentID, identity.PlatformTenantID)
	if err != nil {
		t.Fatalf("student context: %v", err)
	}
	foreignSec, err := identity.NewServiceContext(identity.NewPrincipalID(), identity.TenantID{0x33})
	if err != nil {
		t.Fatalf("foreign context: %v", err)
	}
	f := &fixture{
		store:     store,
		clock:     clock,
		service:   identity.WithContext(context.Background(), serviceSec),
		student:   identity.WithContext(context.Background(), studentSec),
		foreign:   identity.WithContext(context.Background(), foreignSec),
		studentID: studentID,
	}
	f.kind = f.buildKind("notebook.entry")
	if _, err := store.RegisterKind(f.service, nil, f.kind); err != nil {
		t.Fatalf("register kind: %v", err)
	}
	return f
}

// testHash builds one content hash from a byte pattern: distinct seeds are
// distinct addresses.
func testHash(seed byte) objectmodel.ContentHash {
	var hash objectmodel.ContentHash
	for i := range hash {
		hash[i] = seed + byte(i)
	}
	return hash
}

// testID builds one raw object identifier with a known byte order, so
// keyset pagination is asserted on identifiers whose order the test picks.
func testID(seed byte) objectmodel.ObjectID {
	var id objectmodel.ObjectID
	id[15] = seed
	return id
}

// buildKind builds one valid kind record for the slug.
func (f *fixture) buildKind(slug string) objectmodel.KindRecord {
	return objectmodel.KindRecord{
		ID:             objectmodel.NewKindID(),
		Kind:           objectmodel.KindSlug(slug),
		MetadataSchema: []byte(`{"v":1,"fields":{"topic":"string"}}`),
		MaxSizeBytes:   4096,
		MediaFamilies:  []objectmodel.MediaFamily{objectmodel.MediaText},
		RetentionClass: objectmodel.ClassStandard,
		State:          objectmodel.KindActive,
		CreatedBy:      identity.NewPrincipalID(),
		CreatedAt:      f.clock,
		UpdatedAt:      f.clock,
	}
}

// buildBlob builds one valid blob record for a content-hash seed.
func (f *fixture) buildBlob(seed byte) objectmodel.BlobRecord {
	ref := objectmodel.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectmodel.AlgorithmSHA256, Hash: testHash(seed)}
	return objectmodel.BlobRecord{
		ID:          objectmodel.NewBlobID(),
		Tenant:      ref.Tenant,
		Algorithm:   ref.Algorithm,
		Hash:        ref.Hash,
		Size:        int64(seed) * 10,
		ProviderKey: ref.Key(),
		KeyVersion:  1,
		RefCount:    1,
		State:       objectmodel.BlobAvailable,
	}
}

// blobRef renders one built blob's dedup identity.
func blobRef(rec objectmodel.BlobRecord) objectmodel.BlobRef {
	return objectmodel.BlobRef{Tenant: rec.Tenant, Algorithm: rec.Algorithm, Hash: rec.Hash}
}

// buildObject builds one valid object record.
func (f *fixture) buildObject(id objectmodel.ObjectID, owner identity.PrincipalID) objectmodel.ObjectRecord {
	return objectmodel.ObjectRecord{
		ID:             id,
		Tenant:         identity.PlatformTenantID,
		Kind:           f.kind.Kind,
		Owner:          owner,
		State:          objectmodel.ObjectActive,
		CurrentVersion: 1,
		CreatedAt:      f.clock,
		UpdatedAt:      f.clock,
	}
}

// buildVersion builds one valid version record for the object.
func (f *fixture) buildVersion(object objectmodel.ObjectID, number int, hash objectmodel.ContentHash) objectmodel.ObjectVersion {
	reason := objectmodel.ReasonRevision
	if number == 1 {
		reason = objectmodel.ReasonInitial
	}
	return objectmodel.ObjectVersion{
		Object:      object,
		Version:     number,
		Tenant:      identity.PlatformTenantID,
		BlobHash:    hash,
		Metadata:    []byte(fmt.Sprintf(`{"number":%d}`, number)),
		Reason:      reason,
		Actor:       identity.NewPrincipalID(),
		Basis:       identity.ReasonServiceGrant,
		Correlation: fmt.Sprintf("test-%d", number),
		CreatedAt:   f.clock.Add(time.Duration(number) * time.Minute),
	}
}

// buildAttachment builds one valid binding between the object and the
// anchor.
func (f *fixture) buildAttachment(object objectmodel.ObjectID, anchor objectmodel.AnchorKind, ref [16]byte) objectmodel.Attachment {
	return objectmodel.Attachment{
		ID:         objectmodel.NewAttachmentID(),
		Tenant:     identity.PlatformTenantID,
		AnchorKind: anchor,
		AnchorRef:  ref,
		Object:     object,
		Role:       "notebook.source",
		Visibility: objectmodel.VisibilityPrivate,
		Binder:     identity.NewPrincipalID(),
		BoundAt:    f.clock,
	}
}

// buildTransfer builds one valid staging upload session.
func (f *fixture) buildTransfer(object objectmodel.ObjectID, expires time.Time) objectmodel.TransferRecord {
	return objectmodel.TransferRecord{
		ID:               objectmodel.NewTransferID(),
		Tenant:           identity.PlatformTenantID,
		Kind:             f.kind.Kind,
		Owner:            f.studentID,
		Object:           object,
		Direction:        objectmodel.TransferUpload,
		DeclaredSize:     128,
		DeclaredHash:     testHash(9),
		ProviderUploadID: "upload-token",
		State:            objectmodel.TransferStaging,
		StagingExpiresAt: expires,
		CreatedAt:        f.clock,
		UpdatedAt:        f.clock,
	}
}

// buildCheck builds one valid integrity-check row.
func (f *fixture) buildCheck(ref objectmodel.BlobRef) objectmodel.IntegrityCheck {
	return objectmodel.IntegrityCheck{
		ID:        objectmodel.NewCheckID(),
		Tenant:    identity.PlatformTenantID,
		Blob:      ref,
		CheckType: objectmodel.CheckTypeIngest,
		Outcome:   objectmodel.OutcomePassed,
		Checker:   identity.NewPrincipalID(),
		CheckedAt: f.clock,
		Detail:    "bytes matched the content address",
	}
}

// mustInsertObject registers the blob, then inserts the object with its
// first version and no bindings, and fails the test on any refusal.
func (f *fixture) mustInsertObject(t *testing.T, id objectmodel.ObjectID, owner identity.PrincipalID) (objectmodel.ObjectRecord, objectmodel.BlobRecord) {
	t.Helper()
	blob := f.buildBlob(1)
	if _, _, err := f.store.ReferenceBlob(f.service, nil, blob); err != nil {
		t.Fatalf("reference blob: %v", err)
	}
	object := f.buildObject(id, owner)
	version := f.buildVersion(id, 1, blob.Hash)
	if _, err := f.store.InsertObject(f.service, nil, object, version, nil); err != nil {
		t.Fatalf("insert object: %v", err)
	}
	return object, blob
}

// isFault reports whether the error carries the expected code and category.
func isFault(err error, code string, category faults.Category) bool {
	var fault *faults.Fault
	return errors.As(err, &fault) && fault.Code() == code && fault.Category() == category
}

// TestNewRequiresAClock proves the construction gate: the store judges blob
// stamps by its injected clock, so a missing clock is refused loudly.
func TestNewRequiresAClock(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("a nil clock must be refused at construction")
		}
	}()
	New(nil)
}

// TestKindRegistryRoundTrip proves the kind surface's round trip, its
// duplicate refusal, its shape refusal and its actor wall, and that the
// stored record never aliases the caller's bytes.
func TestKindRegistryRoundTrip(t *testing.T) {
	f := newFixture(t)
	loaded, err := f.store.Kind(f.service, f.kind.Kind)
	if err != nil {
		t.Fatalf("kind load: %v", err)
	}
	if loaded.ID != f.kind.ID || loaded.RetentionClass != f.kind.RetentionClass || loaded.State != f.kind.State {
		t.Fatalf("the kind did not round-trip: %+v", loaded)
	}
	if string(loaded.MetadataSchema) != string(f.kind.MetadataSchema) {
		t.Fatalf("the kind's schema did not round-trip: %q", loaded.MetadataSchema)
	}
	// Copies out: mutating the returned record must not touch stored state.
	loaded.MetadataSchema[0] = 'X'
	again, err := f.store.Kind(f.service, f.kind.Kind)
	if err != nil {
		t.Fatalf("kind reload: %v", err)
	}
	if again.MetadataSchema[0] == 'X' {
		t.Fatal("the returned kind record must be a copy, not stored state")
	}
	// Copies in: mutating the caller's record after registration must not
	// touch stored state either.
	rec := f.buildKind("notebook.section")
	registered, err := f.store.RegisterKind(f.service, nil, rec)
	if err != nil {
		t.Fatalf("register second kind: %v", err)
	}
	rec.MetadataSchema[0] = 'X'
	stored, err := f.store.Kind(f.service, "notebook.section")
	if err != nil {
		t.Fatalf("load second kind: %v", err)
	}
	if stored.MetadataSchema[0] == 'X' {
		t.Fatal("the stored kind must not alias the caller's record")
	}
	if registered.Kind != rec.Kind {
		t.Fatalf("the registered kind did not round-trip: %+v", registered)
	}
	// The slug already existing is the exists sentinel.
	if _, err := f.store.RegisterKind(f.service, nil, f.buildKind("notebook.entry")); !errors.Is(err, objectmodel.ErrKindExists) {
		t.Fatalf("a duplicate slug must be the exists sentinel, got %v", err)
	}
	// A duplicate identifier under a fresh slug is a defect, refused loudly.
	duplicate := f.buildKind("notebook.duplicate")
	duplicate.ID = f.kind.ID
	if _, err := f.store.RegisterKind(f.service, nil, duplicate); !isFault(err, codeDuplicateRecord, faults.CategoryInternal) {
		t.Fatalf("a duplicate kind identifier must be the duplicate-record fault, got %v", err)
	}
	// An unknown slug is not-found, and a malformed slug is a shape refusal.
	if _, err := f.store.Kind(f.service, "notebook.absent"); !errors.Is(err, objectmodel.ErrKindNotFound) {
		t.Fatalf("an unknown slug must be not-found, got %v", err)
	}
	badSlug := f.buildKind("not-a-slug")
	if _, err := f.store.RegisterKind(f.service, nil, badSlug); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("a malformed slug must be the shape fault, got %v", err)
	}
	// Governance state is recorded with its update stamp.
	if err := f.store.SetKindState(f.service, nil, f.kind.Kind, objectmodel.KindDeprecated, f.clock.Add(time.Hour)); err != nil {
		t.Fatalf("set kind state: %v", err)
	}
	deprecated, err := f.store.Kind(f.service, f.kind.Kind)
	if err != nil {
		t.Fatalf("reload deprecated kind: %v", err)
	}
	if deprecated.State != objectmodel.KindDeprecated || !deprecated.UpdatedAt.Equal(f.clock.Add(time.Hour)) {
		t.Fatalf("the kind's state change did not round-trip: %+v", deprecated)
	}
	if err := f.store.SetKindState(f.service, nil, "notebook.absent", objectmodel.KindDraft, f.clock); !errors.Is(err, objectmodel.ErrKindNotFound) {
		t.Fatalf("an unknown slug's state change must be not-found, got %v", err)
	}
	if err := f.store.SetKindState(f.service, nil, f.kind.Kind, objectmodel.KindState("unknown"), f.clock); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("an unknown kind state must be the shape fault, got %v", err)
	}
	// A duplicate identifier refuses even when the map key differs.
	dup := f.buildKind("notebook.clash")
	dup.ID = registered.ID
	if _, err := f.store.RegisterKind(f.service, nil, dup); !isFault(err, codeDuplicateRecord, faults.CategoryInternal) {
		t.Fatalf("a duplicate kind identifier must be refused, got %v", err)
	}
}

// TestBlobReferenceAndReleaseArithmetic proves the dedup identity, the
// count arithmetic with its floor, and that the orphan class is a count,
// never a state change on release.
func TestBlobReferenceAndReleaseArithmetic(t *testing.T) {
	f := newFixture(t)
	blob := f.buildBlob(7)
	first, created, err := f.store.ReferenceBlob(f.service, nil, blob)
	if err != nil {
		t.Fatalf("first reference: %v", err)
	}
	if !created || first.RefCount != 1 {
		t.Fatalf("the first reference must create the row with its presented count, got created=%v count=%d", created, first.RefCount)
	}
	if !first.FirstSeenAt.Equal(f.clock) || !first.LastVerified.Equal(f.clock) || !first.UpdatedAt.Equal(f.clock) {
		t.Fatalf("a created blob's stamps must be the clock's now: %+v", first)
	}
	// The same content address is one row with a raised count.
	second := f.buildBlob(7)
	second.ID = objectmodel.NewBlobID()
	second.Size = 999
	raised, created, err := f.store.ReferenceBlob(f.service, nil, second)
	if err != nil {
		t.Fatalf("second reference: %v", err)
	}
	if created || raised.RefCount != 2 || raised.Size != first.Size || raised.ID != first.ID {
		t.Fatalf("a re-reference must raise the existing row only: %+v created=%v", raised, created)
	}
	// A different hash is a different row.
	other, created, err := f.store.ReferenceBlob(f.service, nil, f.buildBlob(8))
	if err != nil {
		t.Fatalf("other reference: %v", err)
	}
	if !created || other.ID == first.ID {
		t.Fatalf("a different content address must be a new row, got %+v", other)
	}
	// The row loads by its dedup identity.
	loaded, err := f.store.Blob(f.service, blobRef(blob))
	if err != nil {
		t.Fatalf("blob load: %v", err)
	}
	if loaded.RefCount != 2 {
		t.Fatalf("the blob's count must be 2, got %d", loaded.RefCount)
	}
	if _, err := f.store.Blob(f.service, objectmodel.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectmodel.AlgorithmSHA256, Hash: testHash(99)}); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("an unknown blob must be not-found, got %v", err)
	}
	// Release lowers the count and stamps the update.
	if err := f.store.ReleaseBlob(f.service, nil, blobRef(blob), f.clock.Add(time.Minute)); err != nil {
		t.Fatalf("release: %v", err)
	}
	loaded, err = f.store.Blob(f.service, blobRef(blob))
	if err != nil {
		t.Fatalf("blob reload: %v", err)
	}
	if loaded.RefCount != 1 || !loaded.UpdatedAt.Equal(f.clock.Add(time.Minute)) {
		t.Fatalf("the release must lower the count and stamp the update: %+v", loaded)
	}
	// Release to zero: the count is zero, the state is untouched — the
	// orphan class is a classification the sweeper records, never a state
	// change here.
	if err := f.store.ReleaseBlob(f.service, nil, blobRef(blob), f.clock.Add(2*time.Minute)); err != nil {
		t.Fatalf("release to zero: %v", err)
	}
	loaded, err = f.store.Blob(f.service, blobRef(blob))
	if err != nil {
		t.Fatalf("blob reload at zero: %v", err)
	}
	if loaded.RefCount != 0 || loaded.State != objectmodel.BlobAvailable {
		t.Fatalf("the orphan class is a zero count, never a state change: %+v", loaded)
	}
	// The floor: a release below zero is the count's own no-op.
	if err := f.store.ReleaseBlob(f.service, nil, blobRef(blob), f.clock.Add(3*time.Minute)); err != nil {
		t.Fatalf("release below zero: %v", err)
	}
	loaded, err = f.store.Blob(f.service, blobRef(blob))
	if err != nil {
		t.Fatalf("blob reload at floor: %v", err)
	}
	if loaded.RefCount != 0 {
		t.Fatalf("the count must floor at zero, got %d", loaded.RefCount)
	}
	// A release naming no row is the conditional update's no-op.
	if err := f.store.ReleaseBlob(f.service, nil, objectmodel.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectmodel.AlgorithmSHA256, Hash: testHash(98)}, f.clock); err != nil {
		t.Fatalf("an unknown release must be a no-op, got %v", err)
	}
	// A duplicate identifier with a fresh identity is a defect, refused
	// loudly.
	clash := f.buildBlob(7)
	clash.Hash = testHash(10)
	clash.ProviderKey = objectmodel.BlobRef{Tenant: clash.Tenant, Algorithm: clash.Algorithm, Hash: clash.Hash}.Key()
	clash.ID = first.ID
	if _, _, err := f.store.ReferenceBlob(f.service, nil, clash); !isFault(err, codeDuplicateRecord, faults.CategoryInternal) {
		t.Fatalf("a duplicate blob identifier must be the duplicate-record fault, got %v", err)
	}
	// State changes and the verified stamp round-trip.
	if err := f.store.SetBlobState(f.service, nil, blobRef(other), objectmodel.BlobQuarantined, f.clock.Add(time.Hour)); err != nil {
		t.Fatalf("set blob state: %v", err)
	}
	quarantined, err := f.store.Blob(f.service, blobRef(other))
	if err != nil {
		t.Fatalf("reload quarantined: %v", err)
	}
	if quarantined.State != objectmodel.BlobQuarantined || !quarantined.UpdatedAt.Equal(f.clock.Add(time.Hour)) {
		t.Fatalf("the blob's quarantine did not round-trip: %+v", quarantined)
	}
	if err := f.store.SetBlobState(f.service, nil, blobRef(other), objectmodel.BlobOrphaned, f.clock.Add(2*time.Hour)); err != nil {
		t.Fatalf("set blob state to orphaned: %v", err)
	}
	if err := f.store.TouchBlobVerified(f.service, nil, blobRef(other), f.clock.Add(3*time.Hour)); err != nil {
		t.Fatalf("touch verified: %v", err)
	}
	touched, err := f.store.Blob(f.service, blobRef(other))
	if err != nil {
		t.Fatalf("reload touched: %v", err)
	}
	if !touched.LastVerified.Equal(f.clock.Add(3*time.Hour)) || touched.State != objectmodel.BlobOrphaned {
		t.Fatalf("the verified stamp did not round-trip: %+v", touched)
	}
	// A reserved state is refused: no shipped code path may set it.
	if err := f.store.SetBlobState(f.service, nil, blobRef(other), objectmodel.BlobPurgePending, f.clock); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("a reserved blob state must be the shape fault, got %v", err)
	}
	if err := f.store.SetBlobState(f.service, nil, objectmodel.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectmodel.AlgorithmSHA256, Hash: testHash(97)}, objectmodel.BlobAvailable, f.clock); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("an unknown blob's state change must be not-found, got %v", err)
	}
	if err := f.store.TouchBlobVerified(f.service, nil, objectmodel.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectmodel.AlgorithmSHA256, Hash: testHash(96)}, f.clock); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("an unknown blob's touch must be not-found, got %v", err)
	}
	// A record whose key is not its own content address is a shape refusal.
	badKey := f.buildBlob(11)
	badKey.ProviderKey = "t/nowhere"
	if _, _, err := f.store.ReferenceBlob(f.service, nil, badKey); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("a mismatched provider key must be the shape fault, got %v", err)
	}
}

// TestObjectAndVersionChain proves the atomic insert, the fence, the stale
// refusal and the correction coupling on the append-only chain.
func TestObjectAndVersionChain(t *testing.T) {
	f := newFixture(t)
	id := objectmodel.NewObjectID()
	object, blob := f.mustInsertObject(t, id, f.studentID)
	loaded, err := f.store.Object(f.service, identity.PlatformTenantID, id)
	if err != nil {
		t.Fatalf("object load: %v", err)
	}
	if loaded != object {
		t.Fatalf("the object did not round-trip: %+v", loaded)
	}
	if _, err := f.store.Object(f.service, identity.PlatformTenantID, objectmodel.NewObjectID()); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		t.Fatalf("an unknown object must be not-found, got %v", err)
	}
	version, err := f.store.ObjectVersion(f.service, identity.PlatformTenantID, id, 1)
	if err != nil {
		t.Fatalf("version load: %v", err)
	}
	if version.BlobHash != blob.Hash || version.Reason != objectmodel.ReasonInitial {
		t.Fatalf("the first version did not round-trip: %+v", version)
	}
	// Copies out: the returned metadata must not alias stored state.
	version.Metadata[0] = 'X'
	reloaded, err := f.store.ObjectVersion(f.service, identity.PlatformTenantID, id, 1)
	if err != nil {
		t.Fatalf("version reload: %v", err)
	}
	if reloaded.Metadata[0] == 'X' {
		t.Fatal("the returned version must be a copy, not stored state")
	}
	current, err := f.store.CurrentVersion(f.service, identity.PlatformTenantID, id)
	if err != nil {
		t.Fatalf("current version: %v", err)
	}
	if current.Version != 1 {
		t.Fatalf("the current version must be the first, got %d", current.Version)
	}
	if _, err := f.store.ObjectVersion(f.service, identity.PlatformTenantID, id, 9); !errors.Is(err, objectmodel.ErrVersionNotFound) {
		t.Fatalf("an unknown version must be not-found, got %v", err)
	}
	// Append the second version behind the fence.
	second := f.buildVersion(id, 2, testHash(2))
	updated, err := f.store.AppendObjectVersion(f.service, nil, second, 1)
	if err != nil {
		t.Fatalf("append second version: %v", err)
	}
	if updated.CurrentVersion != 2 || !updated.UpdatedAt.Equal(second.CreatedAt) {
		t.Fatalf("the projection must follow the chain: %+v", updated)
	}
	current, err = f.store.CurrentVersion(f.service, identity.PlatformTenantID, id)
	if err != nil {
		t.Fatalf("current version after append: %v", err)
	}
	if current.Version != 2 || !current.CreatedAt.Equal(second.CreatedAt) {
		t.Fatalf("the appended version must be current: %+v", current)
	}
	// A stale fence loses.
	stale := f.buildVersion(id, 3, testHash(3))
	if _, err := f.store.AppendObjectVersion(f.service, nil, stale, 1); !errors.Is(err, objectmodel.ErrVersionStale) {
		t.Fatalf("a stale fence must be the stale sentinel, got %v", err)
	}
	// An object invisible to the caller can present no fence at all.
	ghost := f.buildVersion(objectmodel.NewObjectID(), 2, testHash(4))
	if _, err := f.store.AppendObjectVersion(f.service, nil, ghost, 1); !errors.Is(err, objectmodel.ErrVersionStale) {
		t.Fatalf("an invisible object's append must be the stale sentinel, got %v", err)
	}
	// A version that disagrees with the fence it is offered with is a shape
	// refusal: the fence holds, the number does not follow it.
	disagree := f.buildVersion(id, 4, testHash(5))
	if _, err := f.store.AppendObjectVersion(f.service, nil, disagree, 2); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("a version that does not follow its fence must be the shape fault, got %v", err)
	}
	// A correction names an earlier version; one that names itself is a
	// shape refusal the model declares.
	correction := f.buildVersion(id, 3, testHash(6))
	correction.Reason = objectmodel.ReasonCorrect
	correction.CorrectsVersion = 3
	if _, err := f.store.AppendObjectVersion(f.service, nil, correction, 2); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("a correction naming itself must be the shape fault, got %v", err)
	}
	correction.CorrectsVersion = 1
	fixed, err := f.store.AppendObjectVersion(f.service, nil, correction, 2)
	if err != nil {
		t.Fatalf("append correction: %v", err)
	}
	if fixed.CurrentVersion != 3 {
		t.Fatalf("the correction must advance the projection, got %d", fixed.CurrentVersion)
	}
	// The insert surface's own couplings.
	blob2 := f.buildBlob(2)
	if _, _, err := f.store.ReferenceBlob(f.service, nil, blob2); err != nil {
		t.Fatalf("reference blob for insert: %v", err)
	}
	duplicate := f.buildObject(id, f.studentID)
	duplicateVersion := f.buildVersion(id, 1, blob2.Hash)
	if _, err := f.store.InsertObject(f.service, nil, duplicate, duplicateVersion, nil); !isFault(err, codeDuplicateRecord, faults.CategoryInternal) {
		t.Fatalf("a duplicate object identifier must be the duplicate-record fault, got %v", err)
	}
	unregistered := f.buildObject(objectmodel.NewObjectID(), f.studentID)
	unregistered.Kind = "notebook.unregistered"
	if _, err := f.store.InsertObject(f.service, nil, unregistered, f.buildVersion(unregistered.ID, 1, blob2.Hash), nil); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("an unregistered kind must be the shape fault, got %v", err)
	}
	notFirst := f.buildObject(objectmodel.NewObjectID(), f.studentID)
	notFirstVersion := f.buildVersion(notFirst.ID, 2, blob2.Hash)
	if _, err := f.store.InsertObject(f.service, nil, notFirst, notFirstVersion, nil); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("a first insert whose version is not one must be the shape fault, got %v", err)
	}
	misprojected := f.buildObject(objectmodel.NewObjectID(), f.studentID)
	misprojected.CurrentVersion = 4
	if _, err := f.store.InsertObject(f.service, nil, misprojected, f.buildVersion(misprojected.ID, 1, blob2.Hash), nil); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("a first insert whose projection is not one must be the shape fault, got %v", err)
	}
	stray := f.buildObject(objectmodel.NewObjectID(), f.studentID)
	strayVersion := f.buildVersion(objectmodel.NewObjectID(), 1, blob2.Hash)
	if _, err := f.store.InsertObject(f.service, nil, stray, strayVersion, nil); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("a version naming another object must be the shape fault, got %v", err)
	}
}

// TestObjectStateFence proves the lifecycle state change's from-state fence
// and its stale refusal.
func TestObjectStateFence(t *testing.T) {
	f := newFixture(t)
	id := objectmodel.NewObjectID()
	f.mustInsertObject(t, id, f.studentID)
	at := f.clock.Add(time.Hour)
	if err := f.store.SetObjectState(f.service, nil, identity.PlatformTenantID, id, objectmodel.ObjectActive, objectmodel.ObjectDormant, at); err != nil {
		t.Fatalf("state change: %v", err)
	}
	changed, err := f.store.Object(f.service, identity.PlatformTenantID, id)
	if err != nil {
		t.Fatalf("object reload: %v", err)
	}
	if changed.State != objectmodel.ObjectDormant || !changed.UpdatedAt.Equal(at) {
		t.Fatalf("the state change did not round-trip: %+v", changed)
	}
	if err := f.store.SetObjectState(f.service, nil, identity.PlatformTenantID, id, objectmodel.ObjectActive, objectmodel.ObjectArchived, at); !errors.Is(err, objectmodel.ErrStateStale) {
		t.Fatalf("a stale state fence must be the stale sentinel, got %v", err)
	}
	if err := f.store.SetObjectState(f.service, nil, identity.PlatformTenantID, objectmodel.NewObjectID(), objectmodel.ObjectActive, objectmodel.ObjectDormant, at); !errors.Is(err, objectmodel.ErrStateStale) {
		t.Fatalf("an invisible object's state change must be the stale sentinel, got %v", err)
	}
	// A reserved target state is refused: no shipped code path may set it.
	if err := f.store.SetObjectState(f.service, nil, identity.PlatformTenantID, id, objectmodel.ObjectDormant, objectmodel.ObjectPurgePending, at); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("a reserved object state must be the shape fault, got %v", err)
	}
}

// TestAttachmentLifecycle proves the binding round trip, the live-duplicate
// refusal, the detach discipline and the supersession sweep.
func TestAttachmentLifecycle(t *testing.T) {
	f := newFixture(t)
	id := objectmodel.NewObjectID()
	f.mustInsertObject(t, id, f.studentID)
	anchor := [16]byte(f.studentID)
	binding := f.buildAttachment(id, objectmodel.AnchorPrincipal, anchor)
	bound, err := f.store.BindAttachment(f.service, nil, binding)
	if err != nil {
		t.Fatalf("bind: %v", err)
	}
	if bound != binding {
		t.Fatalf("the binding did not round-trip: %+v", bound)
	}
	// A live duplicate is the exists sentinel, and stays one for a second
	// caller with a fresh identifier.
	duplicate := f.buildAttachment(id, objectmodel.AnchorPrincipal, anchor)
	if _, err := f.store.BindAttachment(f.service, nil, duplicate); !errors.Is(err, objectmodel.ErrAttachmentExists) {
		t.Fatalf("a live duplicate must be the exists sentinel, got %v", err)
	}
	// A different anchor binds cleanly.
	otherAnchor := f.buildAttachment(id, objectmodel.AnchorSystem, [16]byte{0x01})
	if _, err := f.store.BindAttachment(f.service, nil, otherAnchor); err != nil {
		t.Fatalf("bind system anchor: %v", err)
	}
	byObject, err := f.store.AttachmentsByObject(f.service, identity.PlatformTenantID, id)
	if err != nil {
		t.Fatalf("list by object: %v", err)
	}
	if len(byObject) != 2 {
		t.Fatalf("the object must carry two live bindings, got %d", len(byObject))
	}
	byAnchor, err := f.store.AttachmentsByAnchor(f.service, identity.PlatformTenantID, objectmodel.AnchorPrincipal, anchor)
	if err != nil {
		t.Fatalf("list by anchor: %v", err)
	}
	if len(byAnchor) != 1 || byAnchor[0].ID != binding.ID {
		t.Fatalf("the anchor must list its live binding, got %+v", byAnchor)
	}
	// A binding naming no visible object is a shape refusal.
	ghost := f.buildAttachment(objectmodel.NewObjectID(), objectmodel.AnchorPrincipal, anchor)
	if _, err := f.store.BindAttachment(f.service, nil, ghost); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("a binding to an invisible object must be the shape fault, got %v", err)
	}
	// A duplicate identifier is a defect, refused loudly.
	clash := f.buildAttachment(id, objectmodel.AnchorPrincipal, [16]byte{0x02})
	clash.ID = binding.ID
	if _, err := f.store.BindAttachment(f.service, nil, clash); !isFault(err, codeDuplicateRecord, faults.CategoryInternal) {
		t.Fatalf("a duplicate binding identifier must be the duplicate-record fault, got %v", err)
	}
	// Detach with a reason; absence — missing or already detached — is the
	// not-found sentinel; a detach without a reason is refused.
	detachedAt := f.clock.Add(time.Hour)
	if err := f.store.DetachAttachment(f.service, nil, identity.PlatformTenantID, binding.ID, "superseded", detachedAt); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if err := f.store.DetachAttachment(f.service, nil, identity.PlatformTenantID, binding.ID, "superseded", detachedAt); !errors.Is(err, objectmodel.ErrAttachmentNotFound) {
		t.Fatalf("a second detach must be not-found, got %v", err)
	}
	if err := f.store.DetachAttachment(f.service, nil, identity.PlatformTenantID, objectmodel.NewAttachmentID(), "superseded", detachedAt); !errors.Is(err, objectmodel.ErrAttachmentNotFound) {
		t.Fatalf("an unknown binding's detach must be not-found, got %v", err)
	}
	if err := f.store.DetachAttachment(f.service, nil, identity.PlatformTenantID, otherAnchor.ID, "", detachedAt); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("a reasonless detach must be the shape fault, got %v", err)
	}
	// The detached binding sorts last, and the anchor list drops it.
	byObject, err = f.store.AttachmentsByObject(f.service, identity.PlatformTenantID, id)
	if err != nil {
		t.Fatalf("list by object after detach: %v", err)
	}
	if len(byObject) != 2 || byObject[0].ID != otherAnchor.ID || byObject[1].ID != binding.ID {
		t.Fatalf("the detached binding must sort last, got %+v", byObject)
	}
	if byObject[1].DetachReason != "superseded" || !byObject[1].DetachedAt.Equal(detachedAt) {
		t.Fatalf("the detach did not round-trip: %+v", byObject[1])
	}
	byAnchor, err = f.store.AttachmentsByAnchor(f.service, identity.PlatformTenantID, objectmodel.AnchorPrincipal, anchor)
	if err != nil {
		t.Fatalf("list by anchor after detach: %v", err)
	}
	if len(byAnchor) != 0 {
		t.Fatalf("the anchor list must drop detached bindings, got %d", len(byAnchor))
	}
	// Re-binding the same pair after the detach is allowed.
	rebound := f.buildAttachment(id, objectmodel.AnchorPrincipal, anchor)
	if _, err := f.store.BindAttachment(f.service, nil, rebound); err != nil {
		t.Fatalf("rebind after detach: %v", err)
	}
	// The supersession sweep closes every live binding and counts them.
	sweptAt := f.clock.Add(2 * time.Hour)
	swept, err := f.store.DetachAllForObject(f.service, nil, identity.PlatformTenantID, id, "superseded", sweptAt)
	if err != nil {
		t.Fatalf("detach all: %v", err)
	}
	if swept != 2 {
		t.Fatalf("the sweep must close both live bindings, got %d", swept)
	}
	again, err := f.store.DetachAllForObject(f.service, nil, identity.PlatformTenantID, id, "superseded", sweptAt)
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if again != 0 {
		t.Fatalf("a second sweep must close nothing, got %d", again)
	}
	// A sweep of an object with no live binding is a zero even without a
	// reason — the conditional update's zero-row answer.
	if count, err := f.store.DetachAllForObject(f.service, nil, identity.PlatformTenantID, objectmodel.NewObjectID(), "", sweptAt); err != nil || count != 0 {
		t.Fatalf("an empty sweep must be a zero no-op, got count=%d err=%v", count, err)
	}
	// A reasonless sweep of a live binding is refused.
	third := f.buildAttachment(id, objectmodel.AnchorPrincipal, anchor)
	if _, err := f.store.BindAttachment(f.service, nil, third); err != nil {
		t.Fatalf("bind third: %v", err)
	}
	if _, err := f.store.DetachAllForObject(f.service, nil, identity.PlatformTenantID, id, "", sweptAt); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("a reasonless sweep must be the shape fault, got %v", err)
	}
	// Insert-time bindings carry the same live-duplicate rule.
	blob := f.buildBlob(3)
	if _, _, err := f.store.ReferenceBlob(f.service, nil, blob); err != nil {
		t.Fatalf("reference blob for insert: %v", err)
	}
	paired := objectmodel.NewObjectID()
	insertVersion := f.buildVersion(paired, 1, blob.Hash)
	first := f.buildAttachment(paired, objectmodel.AnchorPrincipal, [16]byte{0x03})
	second := f.buildAttachment(paired, objectmodel.AnchorPrincipal, [16]byte{0x03})
	if _, err := f.store.InsertObject(f.service, nil, f.buildObject(paired, f.studentID), insertVersion, []objectmodel.Attachment{first, second}); !errors.Is(err, objectmodel.ErrAttachmentExists) {
		t.Fatalf("duplicate insert-time bindings must be the exists sentinel, got %v", err)
	}
	second.AnchorRef = [16]byte{0x04}
	if _, err := f.store.InsertObject(f.service, nil, f.buildObject(paired, f.studentID), insertVersion, []objectmodel.Attachment{first, second}); err != nil {
		t.Fatalf("insert with distinct bindings: %v", err)
	}
}

// TestTransferSessions proves the session round trip, the state fence and
// the expiry sweep's ordering.
func TestTransferSessions(t *testing.T) {
	f := newFixture(t)
	object := objectmodel.NewObjectID()
	early := f.buildTransfer(object, f.clock.Add(-2*time.Hour))
	late := f.buildTransfer(object, f.clock.Add(-1*time.Hour))
	unexpired := f.buildTransfer(object, f.clock.Add(time.Hour))
	if _, err := f.store.InsertTransfer(f.service, nil, early); err != nil {
		t.Fatalf("insert early: %v", err)
	}
	if _, err := f.store.InsertTransfer(f.service, nil, late); err != nil {
		t.Fatalf("insert late: %v", err)
	}
	if _, err := f.store.InsertTransfer(f.service, nil, unexpired); err != nil {
		t.Fatalf("insert unexpired: %v", err)
	}
	loaded, err := f.store.Transfer(f.service, identity.PlatformTenantID, early.ID)
	if err != nil {
		t.Fatalf("transfer load: %v", err)
	}
	if loaded.ID != early.ID || loaded.State != objectmodel.TransferStaging {
		t.Fatalf("the transfer did not round-trip: %+v", loaded)
	}
	if _, err := f.store.Transfer(f.service, identity.PlatformTenantID, objectmodel.NewTransferID()); !errors.Is(err, objectmodel.ErrTransferNotFound) {
		t.Fatalf("an unknown transfer must be not-found, got %v", err)
	}
	// The state fence: a committed session re-presented with its old facts
	// is the wrong-state refusal.
	commitAt := f.clock.Add(time.Minute)
	if err := f.store.SetTransferState(f.service, nil, identity.PlatformTenantID, unexpired.ID, objectmodel.TransferStaging, objectmodel.TransferCommitted, commitAt); err != nil {
		t.Fatalf("commit: %v", err)
	}
	committed, err := f.store.Transfer(f.service, identity.PlatformTenantID, unexpired.ID)
	if err != nil {
		t.Fatalf("reload committed: %v", err)
	}
	if committed.State != objectmodel.TransferCommitted || !committed.UpdatedAt.Equal(commitAt) {
		t.Fatalf("the commit did not round-trip: %+v", committed)
	}
	if err := f.store.SetTransferState(f.service, nil, identity.PlatformTenantID, unexpired.ID, objectmodel.TransferStaging, objectmodel.TransferCommitted, commitAt); !errors.Is(err, objectmodel.ErrTransferState) {
		t.Fatalf("a re-presented commit must be the wrong-state sentinel, got %v", err)
	}
	if err := f.store.SetTransferState(f.service, nil, identity.PlatformTenantID, early.ID, objectmodel.TransferCommitted, objectmodel.TransferFailed, commitAt); !errors.Is(err, objectmodel.ErrTransferState) {
		t.Fatalf("a wrong from-state must be the wrong-state sentinel, got %v", err)
	}
	if err := f.store.SetTransferState(f.service, nil, identity.PlatformTenantID, objectmodel.NewTransferID(), objectmodel.TransferStaging, objectmodel.TransferFailed, commitAt); !errors.Is(err, objectmodel.ErrTransferState) {
		t.Fatalf("an invisible session's state change must be the wrong-state sentinel, got %v", err)
	}
	if err := f.store.SetTransferState(f.service, nil, identity.PlatformTenantID, early.ID, objectmodel.TransferStaging, objectmodel.TransferState("unknown"), commitAt); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("an unknown transfer state must be the shape fault, got %v", err)
	}
	// The expiry sweep lists only staging sessions strictly past the
	// cutoff, oldest first.
	expired, err := f.store.ExpiredStagingTransfers(f.service, identity.PlatformTenantID, f.clock, 0)
	if err != nil {
		t.Fatalf("expired listing: %v", err)
	}
	if len(expired) != 2 || expired[0].ID != early.ID || expired[1].ID != late.ID {
		t.Fatalf("the sweep must list the expired staging sessions oldest first, got %+v", expired)
	}
	capped, err := f.store.ExpiredStagingTransfers(f.service, identity.PlatformTenantID, f.clock, 1)
	if err != nil {
		t.Fatalf("capped listing: %v", err)
	}
	if len(capped) != 1 || capped[0].ID != early.ID {
		t.Fatalf("the capped sweep must keep the oldest candidate, got %+v", capped)
	}
	none, err := f.store.ExpiredStagingTransfers(f.service, identity.PlatformTenantID, f.clock.Add(-3*time.Hour), 0)
	if err != nil {
		t.Fatalf("empty listing: %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("a cutoff before every expiry must list nothing, got %d", len(none))
	}
	// The insert surface's own couplings.
	duplicate := f.buildTransfer(object, f.clock.Add(time.Hour))
	duplicate.ID = early.ID
	if _, err := f.store.InsertTransfer(f.service, nil, duplicate); !isFault(err, codeDuplicateRecord, faults.CategoryInternal) {
		t.Fatalf("a duplicate session identifier must be the duplicate-record fault, got %v", err)
	}
	unregistered := f.buildTransfer(object, f.clock.Add(time.Hour))
	unregistered.Kind = "notebook.unregistered"
	if _, err := f.store.InsertTransfer(f.service, nil, unregistered); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("an unregistered kind must be the shape fault, got %v", err)
	}
}

// TestIntegrityCheckAppend proves the integrity trail's append surface and
// its duplicate refusal.
func TestIntegrityCheckAppend(t *testing.T) {
	f := newFixture(t)
	blob := f.buildBlob(5)
	if _, _, err := f.store.ReferenceBlob(f.service, nil, blob); err != nil {
		t.Fatalf("reference blob: %v", err)
	}
	check := f.buildCheck(blobRef(blob))
	if err := f.store.InsertIntegrityCheck(f.service, nil, check); err != nil {
		t.Fatalf("insert check: %v", err)
	}
	duplicate := f.buildCheck(blobRef(blob))
	duplicate.ID = check.ID
	if err := f.store.InsertIntegrityCheck(f.service, nil, duplicate); !isFault(err, codeDuplicateRecord, faults.CategoryInternal) {
		t.Fatalf("a duplicate check identifier must be the duplicate-record fault, got %v", err)
	}
	bad := f.buildCheck(blobRef(blob))
	bad.CheckType = "unknown"
	if err := f.store.InsertIntegrityCheck(f.service, nil, bad); !isFault(err, codeRecordShape, faults.CategoryValidation) {
		t.Fatalf("an unknown check type must be the shape fault, got %v", err)
	}
}

// TestAuditSampleOrdering proves the audit candidates' availability filter,
// oldest-verified ordering and limit.
func TestAuditSampleOrdering(t *testing.T) {
	f := newFixture(t)
	var refs []objectmodel.BlobRef
	for seed := byte(1); seed <= 3; seed++ {
		blob := f.buildBlob(seed)
		if _, _, err := f.store.ReferenceBlob(f.service, nil, blob); err != nil {
			t.Fatalf("reference blob %d: %v", seed, err)
		}
		refs = append(refs, blobRef(blob))
		// Distinct verified stamps, newest for the lowest seed so the
		// ordering is proven, not assumed.
		verified := f.clock.Add(time.Duration(4-seed) * time.Hour)
		if err := f.store.TouchBlobVerified(f.service, nil, blobRef(blob), verified); err != nil {
			t.Fatalf("touch blob %d: %v", seed, err)
		}
	}
	// A quarantined blob is not an audit candidate.
	quarantined := f.buildBlob(4)
	if _, _, err := f.store.ReferenceBlob(f.service, nil, quarantined); err != nil {
		t.Fatalf("reference quarantined: %v", err)
	}
	if err := f.store.SetBlobState(f.service, nil, blobRef(quarantined), objectmodel.BlobQuarantined, f.clock); err != nil {
		t.Fatalf("quarantine: %v", err)
	}
	sample, err := f.store.BlobsForAudit(f.service, identity.PlatformTenantID, 0)
	if err != nil {
		t.Fatalf("audit sample: %v", err)
	}
	if len(sample) != 3 {
		t.Fatalf("the sample must list the three available blobs, got %d", len(sample))
	}
	for i, ref := range sample {
		if ref != refs[2-i] {
			t.Fatalf("the sample must be oldest-verified first, got %+v want %+v at %d", ref, refs[2-i], i)
		}
	}
	capped, err := f.store.BlobsForAudit(f.service, identity.PlatformTenantID, 2)
	if err != nil {
		t.Fatalf("capped sample: %v", err)
	}
	if len(capped) != 2 || capped[0] != refs[2] || capped[1] != refs[1] {
		t.Fatalf("the capped sample must keep the two oldest, got %+v", capped)
	}
}

// TestCountBlobReferencesAndUsage proves the drift-check recount and the
// quota footprint, each exactly as its own tables' policies grant.
func TestCountBlobReferencesAndUsage(t *testing.T) {
	f := newFixture(t)
	cited := f.buildBlob(1)
	if _, _, err := f.store.ReferenceBlob(f.service, nil, cited); err != nil {
		t.Fatalf("reference cited blob: %v", err)
	}
	uncited := f.buildBlob(2)
	if _, _, err := f.store.ReferenceBlob(f.service, nil, uncited); err != nil {
		t.Fatalf("reference uncited blob: %v", err)
	}
	first := objectmodel.NewObjectID()
	f.mustInsertObject(t, first, f.studentID)
	// The second object belongs to another principal: the usage counts rows,
	// never owners, and the owner policy decides who sees them.
	second := objectmodel.NewObjectID()
	secondBlob := f.buildBlob(1)
	if _, _, err := f.store.ReferenceBlob(f.service, nil, secondBlob); err != nil {
		t.Fatalf("reference second blob: %v", err)
	}
	secondObject := f.buildObject(second, identity.NewPrincipalID())
	if _, err := f.store.InsertObject(f.service, nil, secondObject, f.buildVersion(second, 1, secondBlob.Hash), nil); err != nil {
		t.Fatalf("insert second object: %v", err)
	}
	// Two versions cite the blob: both objects' first versions.
	secondVersion := f.buildVersion(second, 2, cited.Hash)
	if _, err := f.store.AppendObjectVersion(f.service, nil, secondVersion, 1); err != nil {
		t.Fatalf("append citing version: %v", err)
	}
	// A metadata-only version cites nothing.
	metadataOnly := f.buildVersion(first, 2, objectmodel.ContentHash{})
	if _, err := f.store.AppendObjectVersion(f.service, nil, metadataOnly, 1); err != nil {
		t.Fatalf("append metadata-only version: %v", err)
	}
	count, err := f.store.CountBlobReferences(f.service, identity.PlatformTenantID, blobRef(cited))
	if err != nil {
		t.Fatalf("count references: %v", err)
	}
	if count != 3 {
		t.Fatalf("the recount must count every version row citing the blob, got %d", count)
	}
	otherCount, err := f.store.CountBlobReferences(f.service, identity.PlatformTenantID, blobRef(uncited))
	if err != nil {
		t.Fatalf("count uncited: %v", err)
	}
	if otherCount != 0 {
		t.Fatalf("an uncited blob must recount to zero, got %d", otherCount)
	}
	usage, err := f.store.TenantUsage(f.service, identity.PlatformTenantID)
	if err != nil {
		t.Fatalf("tenant usage: %v", err)
	}
	if usage.Bytes != cited.Size+uncited.Size {
		t.Fatalf("the usage must count every blob byte, got %d", usage.Bytes)
	}
	if usage.Objects != 2 || usage.Versions != 4 {
		t.Fatalf("the usage must count two objects and four versions, got %+v", usage)
	}
	// A foreign tenant's question counts nothing.
	foreignUsage, err := f.store.TenantUsage(f.foreign, identity.PlatformTenantID)
	if err != nil {
		t.Fatalf("foreign usage: %v", err)
	}
	if foreignUsage != (objectmodel.TenantUsage{}) {
		t.Fatalf("a foreign tenant's usage question must count nothing, got %+v", foreignUsage)
	}
	if count, err := f.store.CountBlobReferences(f.foreign, identity.PlatformTenantID, blobRef(cited)); err != nil || count != 0 {
		t.Fatalf("a foreign tenant's recount must be zero, got count=%d err=%v", count, err)
	}
	// A student sees only its own records: no bytes, its objects, no
	// versions — the three policies' exact shape.
	studentUsage, err := f.store.TenantUsage(f.student, identity.PlatformTenantID)
	if err != nil {
		t.Fatalf("student usage: %v", err)
	}
	if studentUsage.Bytes != 0 || studentUsage.Objects != 1 || studentUsage.Versions != 0 {
		t.Fatalf("a student's usage must be its own records only, got %+v", studentUsage)
	}
}

// TestListObjectsByKindKeysetPagination proves the kind listing's order,
// its exclusive cursor, its limit contract and its owner filter.
func TestListObjectsByKindKeysetPagination(t *testing.T) {
	f := newFixture(t)
	other := identity.NewPrincipalID()
	for seed := byte(1); seed <= 5; seed++ {
		owner := f.studentID
		if seed%2 == 0 {
			owner = other
		}
		f.mustInsertObject(t, testID(seed), owner)
	}
	page, err := f.store.ListObjectsByKind(f.service, identity.PlatformTenantID, f.kind.Kind, objectmodel.ObjectID{}, 2)
	if err != nil {
		t.Fatalf("first page: %v", err)
	}
	if len(page) != 2 || page[0].ID != testID(1) || page[1].ID != testID(2) {
		t.Fatalf("the first page must be the two oldest in identifier order, got %+v", page)
	}
	page, err = f.store.ListObjectsByKind(f.service, identity.PlatformTenantID, f.kind.Kind, page[1].ID, 2)
	if err != nil {
		t.Fatalf("second page: %v", err)
	}
	if len(page) != 2 || page[0].ID != testID(3) || page[1].ID != testID(4) {
		t.Fatalf("the cursor must be exclusive, got %+v", page)
	}
	page, err = f.store.ListObjectsByKind(f.service, identity.PlatformTenantID, f.kind.Kind, page[1].ID, 2)
	if err != nil {
		t.Fatalf("third page: %v", err)
	}
	if len(page) != 1 || page[0].ID != testID(5) {
		t.Fatalf("the last page must carry the remainder, got %+v", page)
	}
	all, err := f.store.ListObjectsByKind(f.service, identity.PlatformTenantID, f.kind.Kind, objectmodel.ObjectID{}, 0)
	if err != nil {
		t.Fatalf("unbounded list: %v", err)
	}
	if len(all) != 5 {
		t.Fatalf("a non-positive limit must return every object, got %d", len(all))
	}
	// Another kind's listing is empty.
	if none, err := f.store.ListObjectsByKind(f.service, identity.PlatformTenantID, "notebook.absent", objectmodel.ObjectID{}, 0); err != nil || len(none) != 0 {
		t.Fatalf("an absent kind must list nothing, got %+v err=%v", none, err)
	}
	// The owner filter: a student sees only its own objects.
	owned, err := f.store.ListObjectsByKind(f.student, identity.PlatformTenantID, f.kind.Kind, objectmodel.ObjectID{}, 0)
	if err != nil {
		t.Fatalf("student list: %v", err)
	}
	if len(owned) != 3 {
		t.Fatalf("the student must see only its three objects, got %d", len(owned))
	}
	for _, rec := range owned {
		if rec.Owner != f.studentID {
			t.Fatalf("the student's list must carry only its own records, got %+v", rec)
		}
	}
}

// TestNoContextIsAFaultOnEveryMethod proves the store refuses
// unauthenticated calls with the fixed fault before any state is touched.
func TestNoContextIsAFaultOnEveryMethod(t *testing.T) {
	f := newFixture(t)
	plain := context.Background()
	ref := objectmodel.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectmodel.AlgorithmSHA256, Hash: testHash(1)}
	object := f.buildObject(objectmodel.NewObjectID(), f.studentID)
	version := f.buildVersion(object.ID, 1, testHash(1))
	calls := []struct {
		name string
		call func() error
	}{
		{"RegisterKind", func() error {
			_, err := f.store.RegisterKind(plain, nil, f.buildKind("notebook.plain"))
			return err
		}},
		{"Kind", func() error {
			_, err := f.store.Kind(plain, f.kind.Kind)
			return err
		}},
		{"SetKindState", func() error {
			return f.store.SetKindState(plain, nil, f.kind.Kind, objectmodel.KindDeprecated, f.clock)
		}},
		{"ReferenceBlob", func() error {
			_, _, err := f.store.ReferenceBlob(plain, nil, f.buildBlob(1))
			return err
		}},
		{"Blob", func() error {
			_, err := f.store.Blob(plain, ref)
			return err
		}},
		{"ReleaseBlob", func() error {
			return f.store.ReleaseBlob(plain, nil, ref, f.clock)
		}},
		{"SetBlobState", func() error {
			return f.store.SetBlobState(plain, nil, ref, objectmodel.BlobQuarantined, f.clock)
		}},
		{"TouchBlobVerified", func() error {
			return f.store.TouchBlobVerified(plain, nil, ref, f.clock)
		}},
		{"BlobsForAudit", func() error {
			_, err := f.store.BlobsForAudit(plain, identity.PlatformTenantID, 0)
			return err
		}},
		{"CountBlobReferences", func() error {
			_, err := f.store.CountBlobReferences(plain, identity.PlatformTenantID, ref)
			return err
		}},
		{"TenantUsage", func() error {
			_, err := f.store.TenantUsage(plain, identity.PlatformTenantID)
			return err
		}},
		{"InsertObject", func() error {
			_, err := f.store.InsertObject(plain, nil, object, version, nil)
			return err
		}},
		{"Object", func() error {
			_, err := f.store.Object(plain, identity.PlatformTenantID, object.ID)
			return err
		}},
		{"AppendObjectVersion", func() error {
			_, err := f.store.AppendObjectVersion(plain, nil, version, 1)
			return err
		}},
		{"ObjectVersion", func() error {
			_, err := f.store.ObjectVersion(plain, identity.PlatformTenantID, object.ID, 1)
			return err
		}},
		{"CurrentVersion", func() error {
			_, err := f.store.CurrentVersion(plain, identity.PlatformTenantID, object.ID)
			return err
		}},
		{"ListObjectsByKind", func() error {
			_, err := f.store.ListObjectsByKind(plain, identity.PlatformTenantID, f.kind.Kind, objectmodel.ObjectID{}, 0)
			return err
		}},
		{"SetObjectState", func() error {
			return f.store.SetObjectState(plain, nil, identity.PlatformTenantID, object.ID, objectmodel.ObjectActive, objectmodel.ObjectDormant, f.clock)
		}},
		{"BindAttachment", func() error {
			_, err := f.store.BindAttachment(plain, nil, f.buildAttachment(object.ID, objectmodel.AnchorPrincipal, [16]byte(f.studentID)))
			return err
		}},
		{"DetachAttachment", func() error {
			return f.store.DetachAttachment(plain, nil, identity.PlatformTenantID, objectmodel.NewAttachmentID(), "superseded", f.clock)
		}},
		{"DetachAllForObject", func() error {
			_, err := f.store.DetachAllForObject(plain, nil, identity.PlatformTenantID, object.ID, "superseded", f.clock)
			return err
		}},
		{"AttachmentsByObject", func() error {
			_, err := f.store.AttachmentsByObject(plain, identity.PlatformTenantID, object.ID)
			return err
		}},
		{"AttachmentsByAnchor", func() error {
			_, err := f.store.AttachmentsByAnchor(plain, identity.PlatformTenantID, objectmodel.AnchorPrincipal, [16]byte(f.studentID))
			return err
		}},
		{"InsertTransfer", func() error {
			_, err := f.store.InsertTransfer(plain, nil, f.buildTransfer(object.ID, f.clock))
			return err
		}},
		{"Transfer", func() error {
			_, err := f.store.Transfer(plain, identity.PlatformTenantID, objectmodel.NewTransferID())
			return err
		}},
		{"SetTransferState", func() error {
			return f.store.SetTransferState(plain, nil, identity.PlatformTenantID, objectmodel.NewTransferID(), objectmodel.TransferStaging, objectmodel.TransferFailed, f.clock)
		}},
		{"ExpiredStagingTransfers", func() error {
			_, err := f.store.ExpiredStagingTransfers(plain, identity.PlatformTenantID, f.clock, 0)
			return err
		}},
		{"InsertIntegrityCheck", func() error {
			return f.store.InsertIntegrityCheck(plain, nil, f.buildCheck(ref))
		}},
	}
	for _, call := range calls {
		if err := call.call(); !isFault(err, codeNoContext, faults.CategoryValidation) {
			t.Fatalf("%s without a security context must be the no-context validation fault, got %v", call.name, err)
		}
	}
	// The refusal happens before any state is touched: the object and the
	// blob the contextless calls named still do not exist.
	if _, err := f.store.Object(f.service, identity.PlatformTenantID, object.ID); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		t.Fatalf("a contextless insert must not touch state, got %v", err)
	}
	if _, err := f.store.Blob(f.service, ref); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("a contextless reference must not touch state, got %v", err)
	}
}

// TestForeignTenantIsIndistinguishableFromMissing proves the tenant wall:
// a foreign tenant's rows answer exactly as missing ones, its questions see
// the same nothing, and its claims on another tenant are refused.
func TestForeignTenantIsIndistinguishableFromMissing(t *testing.T) {
	f := newFixture(t)
	id := objectmodel.NewObjectID()
	_, blob := f.mustInsertObject(t, id, f.studentID)
	binding := f.buildAttachment(id, objectmodel.AnchorPrincipal, [16]byte(f.studentID))
	if _, err := f.store.BindAttachment(f.service, nil, binding); err != nil {
		t.Fatalf("bind: %v", err)
	}
	transfer := f.buildTransfer(id, f.clock.Add(-time.Hour))
	if _, err := f.store.InsertTransfer(f.service, nil, transfer); err != nil {
		t.Fatalf("insert transfer: %v", err)
	}
	// A foreign service context reads the platform tenant's rows as
	// not-found, indistinguishable from rows that never existed.
	if _, err := f.store.Object(f.foreign, identity.PlatformTenantID, id); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		t.Fatalf("a foreign context's object read must be not-found, got %v", err)
	}
	if _, err := f.store.Object(f.foreign, identity.TenantID{0x33}, id); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		t.Fatalf("a foreign tenant's own question must be not-found, got %v", err)
	}
	if _, err := f.store.Blob(f.foreign, blobRef(blob)); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("a foreign context's blob read must be not-found, got %v", err)
	}
	if _, err := f.store.ObjectVersion(f.foreign, identity.PlatformTenantID, id, 1); !errors.Is(err, objectmodel.ErrVersionNotFound) {
		t.Fatalf("a foreign context's version read must be not-found, got %v", err)
	}
	if _, err := f.store.CurrentVersion(f.foreign, identity.PlatformTenantID, id); !errors.Is(err, objectmodel.ErrVersionNotFound) {
		t.Fatalf("a foreign context's current version must be not-found, got %v", err)
	}
	if _, err := f.store.Transfer(f.foreign, identity.PlatformTenantID, transfer.ID); !errors.Is(err, objectmodel.ErrTransferNotFound) {
		t.Fatalf("a foreign context's transfer read must be not-found, got %v", err)
	}
	if rows, err := f.store.AttachmentsByObject(f.foreign, identity.PlatformTenantID, id); err != nil || len(rows) != 0 {
		t.Fatalf("a foreign context's binding list must be empty, got %+v err=%v", rows, err)
	}
	if rows, err := f.store.AttachmentsByAnchor(f.foreign, identity.PlatformTenantID, objectmodel.AnchorPrincipal, [16]byte(f.studentID)); err != nil || len(rows) != 0 {
		t.Fatalf("a foreign context's anchor list must be empty, got %+v err=%v", rows, err)
	}
	if rows, err := f.store.ListObjectsByKind(f.foreign, identity.PlatformTenantID, f.kind.Kind, objectmodel.ObjectID{}, 0); err != nil || len(rows) != 0 {
		t.Fatalf("a foreign context's kind listing must be empty, got %+v err=%v", rows, err)
	}
	if rows, err := f.store.BlobsForAudit(f.foreign, identity.PlatformTenantID, 0); err != nil || len(rows) != 0 {
		t.Fatalf("a foreign context's audit sample must be empty, got %+v err=%v", rows, err)
	}
	if rows, err := f.store.ExpiredStagingTransfers(f.foreign, identity.PlatformTenantID, f.clock, 0); err != nil || len(rows) != 0 {
		t.Fatalf("a foreign context's sweep must be empty, got %+v err=%v", rows, err)
	}
	// The foreign tenant's fenced writes see the zero-row answers.
	if err := f.store.SetObjectState(f.foreign, nil, identity.PlatformTenantID, id, objectmodel.ObjectActive, objectmodel.ObjectDormant, f.clock); !errors.Is(err, objectmodel.ErrStateStale) {
		t.Fatalf("a foreign context's state change must be the stale sentinel, got %v", err)
	}
	if err := f.store.SetTransferState(f.foreign, nil, identity.PlatformTenantID, transfer.ID, objectmodel.TransferStaging, objectmodel.TransferFailed, f.clock); !errors.Is(err, objectmodel.ErrTransferState) {
		t.Fatalf("a foreign context's transfer state change must be the wrong-state sentinel, got %v", err)
	}
	if err := f.store.DetachAttachment(f.foreign, nil, identity.PlatformTenantID, binding.ID, "superseded", f.clock); !errors.Is(err, objectmodel.ErrAttachmentNotFound) {
		t.Fatalf("a foreign context's detach must be not-found, got %v", err)
	}
	if err := f.store.ReleaseBlob(f.foreign, nil, blobRef(blob), f.clock); err != nil {
		t.Fatalf("a foreign context's release must be the count's no-op, got %v", err)
	}
	if err := f.store.SetBlobState(f.foreign, nil, blobRef(blob), objectmodel.BlobQuarantined, f.clock); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("a foreign context's blob state change must be not-found, got %v", err)
	}
	if err := f.store.TouchBlobVerified(f.foreign, nil, blobRef(blob), f.clock); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("a foreign context's verified touch must be not-found, got %v", err)
	}
	if count, err := f.store.DetachAllForObject(f.foreign, nil, identity.PlatformTenantID, id, "superseded", f.clock); err != nil || count != 0 {
		t.Fatalf("a foreign context's sweep must close nothing, got count=%d err=%v", count, err)
	}
	// The release was a no-op: the count is intact for the owning tenant.
	loaded, err := f.store.Blob(f.service, blobRef(blob))
	if err != nil {
		t.Fatalf("reload blob: %v", err)
	}
	if loaded.RefCount != 1 {
		t.Fatalf("the foreign no-op must not move the count, got %d", loaded.RefCount)
	}
	// A record claiming a foreign tenant is refused before any state is
	// touched — the WITH CHECK mirror.
	foreignBlob := f.buildBlob(1)
	foreignBlob.Tenant = identity.TenantID{0x33}
	foreignBlob.ProviderKey = objectmodel.BlobRef{Tenant: foreignBlob.Tenant, Algorithm: foreignBlob.Algorithm, Hash: foreignBlob.Hash}.Key()
	if _, _, err := f.store.ReferenceBlob(f.service, nil, foreignBlob); !isFault(err, codeWrongTenant, faults.CategoryAuthorization) {
		t.Fatalf("a record claiming a foreign tenant must be the wrong-tenant fault, got %v", err)
	}
	foreignObject := f.buildObject(objectmodel.NewObjectID(), f.studentID)
	foreignObject.Tenant = identity.TenantID{0x33}
	if _, err := f.store.InsertObject(f.service, nil, foreignObject, f.buildVersion(foreignObject.ID, 1, blob.Hash), nil); !isFault(err, codeWrongTenant, faults.CategoryAuthorization) {
		t.Fatalf("an object claiming a foreign tenant must be the wrong-tenant fault, got %v", err)
	}
	foreignVersion := f.buildVersion(id, 2, blob.Hash)
	foreignVersion.Tenant = identity.TenantID{0x33}
	if _, err := f.store.AppendObjectVersion(f.service, nil, foreignVersion, 1); !isFault(err, codeWrongTenant, faults.CategoryAuthorization) {
		t.Fatalf("a version claiming a foreign tenant must be the wrong-tenant fault, got %v", err)
	}
	foreignTransfer := f.buildTransfer(id, f.clock)
	foreignTransfer.Tenant = identity.TenantID{0x33}
	if _, err := f.store.InsertTransfer(f.service, nil, foreignTransfer); !isFault(err, codeWrongTenant, faults.CategoryAuthorization) {
		t.Fatalf("a transfer claiming a foreign tenant must be the wrong-tenant fault, got %v", err)
	}
	foreignBinding := f.buildAttachment(id, objectmodel.AnchorPrincipal, [16]byte{0x09})
	foreignBinding.Tenant = identity.TenantID{0x33}
	if _, err := f.store.BindAttachment(f.service, nil, foreignBinding); !isFault(err, codeWrongTenant, faults.CategoryAuthorization) {
		t.Fatalf("a binding claiming a foreign tenant must be the wrong-tenant fault, got %v", err)
	}
	foreignCheck := f.buildCheck(blobRef(blob))
	foreignCheck.Tenant = identity.TenantID{0x33}
	if err := f.store.InsertIntegrityCheck(f.service, nil, foreignCheck); !isFault(err, codeWrongTenant, faults.CategoryAuthorization) {
		t.Fatalf("an integrity check claiming a foreign tenant must be the wrong-tenant fault, got %v", err)
	}
	// An insert whose binding claims a foreign tenant is refused with the
	// whole insert.
	mixedBinding := f.buildAttachment(objectmodel.NewObjectID(), objectmodel.AnchorPrincipal, [16]byte{0x0a})
	mixedBinding.Tenant = identity.TenantID{0x33}
	freshObject := f.buildObject(objectmodel.NewObjectID(), f.studentID)
	if _, err := f.store.InsertObject(f.service, nil, freshObject, f.buildVersion(freshObject.ID, 1, blob.Hash), []objectmodel.Attachment{mixedBinding}); !isFault(err, codeWrongTenant, faults.CategoryAuthorization) {
		t.Fatalf("a foreign-tenant binding inside an insert must refuse the whole insert, got %v", err)
	}
	// Nothing above touched state: the object still has one live binding
	// and no version beyond the first.
	if rows, err := f.store.AttachmentsByObject(f.service, identity.PlatformTenantID, id); err != nil || len(rows) != 1 {
		t.Fatalf("the refused writes must not touch state, got %+v err=%v", rows, err)
	}
	if _, err := f.store.ObjectVersion(f.service, identity.PlatformTenantID, id, 2); !errors.Is(err, objectmodel.ErrVersionNotFound) {
		t.Fatalf("the refused append must not touch state, got %v", err)
	}
	if _, err := f.store.Object(f.service, identity.PlatformTenantID, freshObject.ID); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		t.Fatalf("the refused insert must not touch state, got %v", err)
	}
}

// TestStudentContextCannotWrite proves the actor wall: every write surface
// is the service grant's alone.
func TestStudentContextCannotWrite(t *testing.T) {
	f := newFixture(t)
	id := objectmodel.NewObjectID()
	_, blob := f.mustInsertObject(t, id, f.studentID)
	binding := f.buildAttachment(id, objectmodel.AnchorPrincipal, [16]byte(f.studentID))
	if _, err := f.store.BindAttachment(f.service, nil, binding); err != nil {
		t.Fatalf("bind: %v", err)
	}
	transfer := f.buildTransfer(id, f.clock)
	if _, err := f.store.InsertTransfer(f.service, nil, transfer); err != nil {
		t.Fatalf("insert transfer: %v", err)
	}
	ref := blobRef(blob)
	calls := []struct {
		name string
		call func() error
	}{
		{"RegisterKind", func() error {
			_, err := f.store.RegisterKind(f.student, nil, f.buildKind("notebook.student"))
			return err
		}},
		{"SetKindState", func() error {
			return f.store.SetKindState(f.student, nil, f.kind.Kind, objectmodel.KindDeprecated, f.clock)
		}},
		{"ReferenceBlob", func() error {
			_, _, err := f.store.ReferenceBlob(f.student, nil, f.buildBlob(2))
			return err
		}},
		{"ReleaseBlob", func() error {
			return f.store.ReleaseBlob(f.student, nil, ref, f.clock)
		}},
		{"SetBlobState", func() error {
			return f.store.SetBlobState(f.student, nil, ref, objectmodel.BlobQuarantined, f.clock)
		}},
		{"TouchBlobVerified", func() error {
			return f.store.TouchBlobVerified(f.student, nil, ref, f.clock)
		}},
		{"InsertObject", func() error {
			fresh := f.buildObject(objectmodel.NewObjectID(), f.studentID)
			_, err := f.store.InsertObject(f.student, nil, fresh, f.buildVersion(fresh.ID, 1, blob.Hash), nil)
			return err
		}},
		{"AppendObjectVersion", func() error {
			_, err := f.store.AppendObjectVersion(f.student, nil, f.buildVersion(id, 2, blob.Hash), 1)
			return err
		}},
		{"SetObjectState", func() error {
			return f.store.SetObjectState(f.student, nil, identity.PlatformTenantID, id, objectmodel.ObjectActive, objectmodel.ObjectDormant, f.clock)
		}},
		{"BindAttachment", func() error {
			_, err := f.store.BindAttachment(f.student, nil, f.buildAttachment(id, objectmodel.AnchorPrincipal, [16]byte{0x05}))
			return err
		}},
		{"DetachAttachment", func() error {
			return f.store.DetachAttachment(f.student, nil, identity.PlatformTenantID, binding.ID, "superseded", f.clock)
		}},
		{"DetachAllForObject", func() error {
			_, err := f.store.DetachAllForObject(f.student, nil, identity.PlatformTenantID, id, "superseded", f.clock)
			return err
		}},
		{"InsertTransfer", func() error {
			_, err := f.store.InsertTransfer(f.student, nil, f.buildTransfer(id, f.clock))
			return err
		}},
		{"SetTransferState", func() error {
			return f.store.SetTransferState(f.student, nil, identity.PlatformTenantID, transfer.ID, objectmodel.TransferStaging, objectmodel.TransferFailed, f.clock)
		}},
		{"InsertIntegrityCheck", func() error {
			return f.store.InsertIntegrityCheck(f.student, nil, f.buildCheck(ref))
		}},
	}
	for _, call := range calls {
		if err := call.call(); !isFault(err, codeDenied, faults.CategoryAuthorization) {
			t.Fatalf("%s by a student context must be the denied authorization fault, got %v", call.name, err)
		}
	}
	// The refusals touched nothing: the count, the binding, the projection
	// and the session all stand exactly as the service context left them.
	loaded, err := f.store.Blob(f.service, ref)
	if err != nil {
		t.Fatalf("reload blob: %v", err)
	}
	if loaded.RefCount != 1 || loaded.State != objectmodel.BlobAvailable {
		t.Fatalf("the denied writes must not touch the blob, got %+v", loaded)
	}
	if rows, err := f.store.AttachmentsByObject(f.service, identity.PlatformTenantID, id); err != nil || len(rows) != 1 || rows[0].IsDetached {
		t.Fatalf("the denied writes must not touch the binding, got %+v err=%v", rows, err)
	}
	if rec, err := f.store.Object(f.service, identity.PlatformTenantID, id); err != nil || rec.CurrentVersion != 1 || rec.State != objectmodel.ObjectActive {
		t.Fatalf("the denied writes must not touch the object, got %+v err=%v", rec, err)
	}
	if rec, err := f.store.Transfer(f.service, identity.PlatformTenantID, transfer.ID); err != nil || rec.State != objectmodel.TransferStaging {
		t.Fatalf("the denied writes must not touch the session, got %+v err=%v", rec, err)
	}
}

// TestStudentReadsOnlyItsOwnRows proves the read walls: the owner policy on
// object records, the anchor policy on attachments, and the service-only
// grant everywhere else.
func TestStudentReadsOnlyItsOwnRows(t *testing.T) {
	f := newFixture(t)
	other := identity.NewPrincipalID()
	// The student's object and another principal's object, both with
	// versions and bindings.
	owned := objectmodel.NewObjectID()
	_, ownedBlob := f.mustInsertObject(t, owned, f.studentID)
	stranger := objectmodel.NewObjectID()
	_, strangerBlob := f.mustInsertObject(t, stranger, other)
	// A system object with no owner is service-only.
	system := f.buildObject(objectmodel.NewObjectID(), identity.PrincipalID{})
	if _, _, err := f.store.ReferenceBlob(f.service, nil, f.buildBlob(3)); err != nil {
		t.Fatalf("reference system blob: %v", err)
	}
	if _, err := f.store.InsertObject(f.service, nil, system, f.buildVersion(system.ID, 1, testHash(3)), nil); err != nil {
		t.Fatalf("insert system object: %v", err)
	}
	// Bindings: the student's own anchor, the other principal's anchor and
	// a system anchor, including one binding on the student's own object
	// that belongs to the other principal.
	own := f.buildAttachment(owned, objectmodel.AnchorPrincipal, [16]byte(f.studentID))
	if _, err := f.store.BindAttachment(f.service, nil, own); err != nil {
		t.Fatalf("bind own: %v", err)
	}
	strangerOnOwned := f.buildAttachment(owned, objectmodel.AnchorPrincipal, [16]byte(other))
	if _, err := f.store.BindAttachment(f.service, nil, strangerOnOwned); err != nil {
		t.Fatalf("bind stranger on owned: %v", err)
	}
	strangerBinding := f.buildAttachment(stranger, objectmodel.AnchorPrincipal, [16]byte(other))
	if _, err := f.store.BindAttachment(f.service, nil, strangerBinding); err != nil {
		t.Fatalf("bind stranger: %v", err)
	}
	systemBinding := f.buildAttachment(system.ID, objectmodel.AnchorSystem, [16]byte{0x01})
	if _, err := f.store.BindAttachment(f.service, nil, systemBinding); err != nil {
		t.Fatalf("bind system: %v", err)
	}
	transfer := f.buildTransfer(owned, f.clock.Add(-time.Hour))
	if _, err := f.store.InsertTransfer(f.service, nil, transfer); err != nil {
		t.Fatalf("insert transfer: %v", err)
	}
	// The student sees its own object and no other.
	if _, err := f.store.Object(f.student, identity.PlatformTenantID, owned); err != nil {
		t.Fatalf("the student must read its own object: %v", err)
	}
	if _, err := f.store.Object(f.student, identity.PlatformTenantID, stranger); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		t.Fatalf("another principal's object must be not-found for the student, got %v", err)
	}
	if _, err := f.store.Object(f.student, identity.PlatformTenantID, system.ID); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		t.Fatalf("a system object must be not-found for the student, got %v", err)
	}
	// The owner filter on the kind listing.
	listed, err := f.store.ListObjectsByKind(f.student, identity.PlatformTenantID, f.kind.Kind, objectmodel.ObjectID{}, 0)
	if err != nil {
		t.Fatalf("student listing: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != owned {
		t.Fatalf("the student's listing must be exactly its own object, got %+v", listed)
	}
	// The anchor filter: the student's own bindings only, even on its own
	// object, where the other principal's binding is invisible.
	byObject, err := f.store.AttachmentsByObject(f.student, identity.PlatformTenantID, owned)
	if err != nil {
		t.Fatalf("student bindings by object: %v", err)
	}
	if len(byObject) != 1 || byObject[0].ID != own.ID {
		t.Fatalf("the student must see only its own anchored binding, got %+v", byObject)
	}
	byAnchor, err := f.store.AttachmentsByAnchor(f.student, identity.PlatformTenantID, objectmodel.AnchorPrincipal, [16]byte(f.studentID))
	if err != nil {
		t.Fatalf("student bindings by anchor: %v", err)
	}
	if len(byAnchor) != 1 || byAnchor[0].ID != own.ID {
		t.Fatalf("the student's anchor must list exactly its binding, got %+v", byAnchor)
	}
	if rows, err := f.store.AttachmentsByAnchor(f.student, identity.PlatformTenantID, objectmodel.AnchorPrincipal, [16]byte(other)); err != nil || len(rows) != 0 {
		t.Fatalf("another principal's anchor must be empty for the student, got %+v err=%v", rows, err)
	}
	if rows, err := f.store.AttachmentsByAnchor(f.student, identity.PlatformTenantID, objectmodel.AnchorSystem, [16]byte{0x01}); err != nil || len(rows) != 0 {
		t.Fatalf("a system anchor must be empty for the student, got %+v err=%v", rows, err)
	}
	// The service-only surfaces answer the student nothing.
	if _, err := f.store.Kind(f.student, f.kind.Kind); !errors.Is(err, objectmodel.ErrKindNotFound) {
		t.Fatalf("the kind registry must answer the student nothing, got %v", err)
	}
	if _, err := f.store.Blob(f.student, blobRef(ownedBlob)); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("the blob table must answer the student nothing, got %v", err)
	}
	if _, err := f.store.ObjectVersion(f.student, identity.PlatformTenantID, owned, 1); !errors.Is(err, objectmodel.ErrVersionNotFound) {
		t.Fatalf("the version table must answer the student nothing, got %v", err)
	}
	if _, err := f.store.CurrentVersion(f.student, identity.PlatformTenantID, owned); !errors.Is(err, objectmodel.ErrVersionNotFound) {
		t.Fatalf("the current version must answer the student nothing, got %v", err)
	}
	if _, err := f.store.Transfer(f.student, identity.PlatformTenantID, transfer.ID); !errors.Is(err, objectmodel.ErrTransferNotFound) {
		t.Fatalf("the transfer table must answer the student nothing, got %v", err)
	}
	if rows, err := f.store.BlobsForAudit(f.student, identity.PlatformTenantID, 0); err != nil || len(rows) != 0 {
		t.Fatalf("the audit sample must answer the student nothing, got %+v err=%v", rows, err)
	}
	if rows, err := f.store.ExpiredStagingTransfers(f.student, identity.PlatformTenantID, f.clock, 0); err != nil || len(rows) != 0 {
		t.Fatalf("the expiry sweep must answer the student nothing, got %+v err=%v", rows, err)
	}
	if count, err := f.store.CountBlobReferences(f.student, identity.PlatformTenantID, blobRef(ownedBlob)); err != nil || count != 0 {
		t.Fatalf("the recount must answer the student nothing, got count=%d err=%v", count, err)
	}
	_ = strangerBlob
}

// TestServiceSeesTheWholeTenant proves the service grant: every row in the
// service's tenant is visible and writable, including system objects and
// system anchors.
func TestServiceSeesTheWholeTenant(t *testing.T) {
	f := newFixture(t)
	other := identity.NewPrincipalID()
	stranger := objectmodel.NewObjectID()
	f.mustInsertObject(t, stranger, other)
	system := f.buildObject(objectmodel.NewObjectID(), identity.PrincipalID{})
	if _, _, err := f.store.ReferenceBlob(f.service, nil, f.buildBlob(3)); err != nil {
		t.Fatalf("reference system blob: %v", err)
	}
	if _, err := f.store.InsertObject(f.service, nil, system, f.buildVersion(system.ID, 1, testHash(3)), nil); err != nil {
		t.Fatalf("insert system object: %v", err)
	}
	if _, err := f.store.Object(f.service, identity.PlatformTenantID, stranger); err != nil {
		t.Fatalf("the service context must read another principal's object: %v", err)
	}
	if _, err := f.store.Object(f.service, identity.PlatformTenantID, system.ID); err != nil {
		t.Fatalf("the service context must read a system object: %v", err)
	}
	// The system-anchored binding is visible to the service and to no one
	// else, and the service may detach what the student cannot even see.
	binding := f.buildAttachment(system.ID, objectmodel.AnchorSystem, [16]byte{0x01})
	if _, err := f.store.BindAttachment(f.service, nil, binding); err != nil {
		t.Fatalf("bind system anchor: %v", err)
	}
	byAnchor, err := f.store.AttachmentsByAnchor(f.service, identity.PlatformTenantID, objectmodel.AnchorSystem, [16]byte{0x01})
	if err != nil {
		t.Fatalf("service anchor list: %v", err)
	}
	if len(byAnchor) != 1 || byAnchor[0].ID != binding.ID {
		t.Fatalf("the service context must see the system anchor's binding, got %+v", byAnchor)
	}
	if err := f.store.SetObjectState(f.service, nil, identity.PlatformTenantID, stranger, objectmodel.ObjectActive, objectmodel.ObjectArchived, f.clock); err != nil {
		t.Fatalf("the service context must write another principal's object state: %v", err)
	}
}

// TestConcurrentAccessIsRaceClean proves the mutex is the transaction:
// concurrent references, releases, reads and fenced appends interleave
// without losing count, and the race detector watches every step.
func TestConcurrentAccessIsRaceClean(t *testing.T) {
	f := newFixture(t)
	// The raced blob keeps its own content address, apart from the one the
	// object insert references, so the arithmetic below is exact.
	raced := f.buildBlob(9)
	if _, _, err := f.store.ReferenceBlob(f.service, nil, raced); err != nil {
		t.Fatalf("first reference: %v", err)
	}
	id := objectmodel.NewObjectID()
	f.mustInsertObject(t, id, f.studentID)
	ref := blobRef(raced)
	const racers = 12
	var group sync.WaitGroup
	// Half the racers raise the count, a third lower it: the totals are
	// order-independent while the floor is never reached.
	for i := 0; i < racers; i++ {
		group.Add(1)
		go func(i int) {
			defer group.Done()
			if i%3 == 2 {
				if err := f.store.ReleaseBlob(f.service, nil, ref, f.clock); err != nil {
					t.Errorf("concurrent release: %v", err)
				}
				return
			}
			if _, _, err := f.store.ReferenceBlob(f.service, nil, raced); err != nil {
				t.Errorf("concurrent reference: %v", err)
			}
		}(i)
	}
	// The same racers read objects and append versions behind the fence:
	// every loser sees the stale sentinel and exactly one winner exists.
	for i := 0; i < racers; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			if _, err := f.store.Object(f.service, identity.PlatformTenantID, id); err != nil {
				t.Errorf("concurrent object read: %v", err)
			}
			version := f.buildVersion(id, 2, testHash(2))
			if _, err := f.store.AppendObjectVersion(f.service, nil, version, 1); err != nil && !errors.Is(err, objectmodel.ErrVersionStale) {
				t.Errorf("concurrent append: %v", err)
			}
		}()
	}
	group.Wait()
	loaded, err := f.store.Blob(f.service, ref)
	if err != nil {
		t.Fatalf("reload blob: %v", err)
	}
	// Eight references raise the count by eight and four releases lower it
	// by four: the floor is never reached, so the arithmetic is exact.
	if loaded.RefCount != 1+8-4 {
		t.Fatalf("the concurrent arithmetic must be exact, got %d", loaded.RefCount)
	}
	object, err := f.store.Object(f.service, identity.PlatformTenantID, id)
	if err != nil {
		t.Fatalf("reload object: %v", err)
	}
	if object.CurrentVersion != 2 {
		t.Fatalf("exactly one concurrent append may win, got version %d", object.CurrentVersion)
	}
	_, err = f.store.CurrentVersion(f.service, identity.PlatformTenantID, id)
	if err != nil {
		t.Fatalf("current version after the race: %v", err)
	}
}

// now supplies the suite's reference clock.
func now() time.Time { return time.Now().UTC() }

// TestContractSuite runs the full shared contract suite, isolation probes
// included, against the in-memory store as its own peer: the memory model and
// the database are held to one contract on the one property where silent
// divergence would be a breach instead of a bug. The pair's transaction
// surface hands the writes a nil Runner — the memory store's transaction is
// its mutex, so the runner parameter is accepted and unused.
func TestContractSuite(t *testing.T) {
	storetest.RunContract(t, func(storetest.TB) storetest.StorePair {
		store := New(now)
		if store == nil {
			t.Fatal("the memory store must construct")
		}
		return storetest.StorePair{
			Primary: store,
			Peer:    store,
			InTx: func(ctx context.Context, fn func(ctx context.Context, r persistence.Runner) error) error {
				return fn(ctx, nil)
			},
		}
	}, now)
}

// TestCountBlobsAndSample proves the two new reads' walls and answers: the
// count mirrors the tenant's blob rows for the service actor, the sample
// lists the tenant's objects oldest-identifier first across every kind,
// and a foreign tenant's question refuses with the wrong-tenant fault on
// both — matching the PostgreSQL store's own refusal.
func TestCountBlobsAndSample(t *testing.T) {
	f := newFixture(t)
	f.mustInsertObject(t, objectmodel.NewObjectID(), identity.NewPrincipalID())
	count, err := f.store.CountBlobs(f.service, identity.PlatformTenantID)
	if err != nil || count != 1 {
		t.Fatalf("the count answers the tenant's blob rows: %d err=%v", count, err)
	}
	sample, err := f.store.ListObjectSample(f.service, identity.PlatformTenantID, 10)
	if err != nil || len(sample) != 1 {
		t.Fatalf("the sample lists the tenant's objects: %d err=%v", len(sample), err)
	}
	if sample[0].Tenant != identity.PlatformTenantID {
		t.Fatalf("the sample entry carries the tenant: %+v", sample[0])
	}
	// A foreign tenant's question refuses with the wrong-tenant fault.
	if _, err := f.store.CountBlobs(f.service, identity.TenantID{0x33}); err == nil {
		t.Fatal("the foreign count must refuse")
	} else if code, _ := faults.CodeOf(err); code != codeWrongTenant {
		t.Fatalf("the foreign count refuses with the wrong-tenant code: %s", code)
	}
	if _, err := f.store.ListObjectSample(f.service, identity.TenantID{0x33}, 10); err == nil {
		t.Fatal("the foreign sample must refuse")
	} else if code, _ := faults.CodeOf(err); code != codeWrongTenant {
		t.Fatalf("the foreign sample refuses with the wrong-tenant code: %s", code)
	}
	// The bounded sample cuts at the limit.
	bounded, err := f.store.ListObjectSample(f.service, identity.PlatformTenantID, 0)
	if err != nil || len(bounded) != 0 {
		t.Fatalf("the zero-limit sample answers empty: %d err=%v", len(bounded), err)
	}
}
