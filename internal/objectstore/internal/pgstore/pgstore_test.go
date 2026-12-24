// The objectstore PostgreSQL store's live-database tests: every test runs
// against its own fresh database, provisioned for a dedicated non-superuser
// application role — the RLS-proof shape, because superusers bypass
// row-level security unconditionally and a pool connected as one would
// prove nothing about the walls. The suite proves the kind registry, the
// blob reference arithmetic, the object and version chain with its fences
// and database rules, the attachment bindings, the transfer sessions, and
// the walls themselves: unstamped statements see no rows, a foreign
// tenant's context answers not-found, a non-service context is refused
// before any SQL, and every table's policies read the same stamped session
// variables the persistence Runner writes.

package pgstore

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/storetest"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// The store implements the objectmodel contract at compile time.
var _ objectmodel.Store = (*Store)(nil)

// testDSNDefault is the local development default for the test database
// service; CI provisions the same shape through the workflow service
// definition.
const testDSNDefault = "postgres://waxprep@127.0.0.1:5432/postgres?sslmode=disable"

// testDSNEnvName carries the connection URL for the test database service.
const testDSNEnvName = "WAXPREP_TEST_DATABASE_URL"

// dbCounter keeps every test on its own database, so package tests can run
// in parallel without colliding.
var dbCounter atomic.Int64

// now returns the suite's reference clock; the store itself judges time by
// the values it is handed.
func now() time.Time { return time.Now().UTC() }

// The stamped session variable names the row-level security policies read,
// duplicated from the persistence stamp's own fixed tokens so this suite
// pins the agreement between the DDL and the stamp without importing the
// identity tree's internal model.
const (
	stampTenantName    = "wax.tenant_id"
	stampPrincipalName = "wax.principal_id"
	stampActorKindName = "wax.actor_kind"
)

// codeIntegrityFault is the persistence translation table's code for a
// broken declared rule — the wrapped validation fault the database's CHECK
// constraints surface through the store.
const codeIntegrityFault = "PERSIST-INTEGRITY"

// testSettings are pool settings tuned for tests: small, fast and bounded.
func testSettings() persistence.Settings {
	return persistence.Settings{
		MinConns:                  1,
		MaxConns:                  4,
		ConnectTimeout:            3 * time.Second,
		MaxConnLifetime:           30 * time.Minute,
		MaxConnIdleTime:           5 * time.Minute,
		StatementTimeout:          10 * time.Second,
		LockTimeout:               10 * time.Second,
		IdleTxTimeout:             30 * time.Second,
		MigrationStatementTimeout: 30 * time.Second,
		MigrationLockTimeout:      10 * time.Second,
	}
}

// testLogger builds the shared logger writing to the test's discard stream,
// so the pool logs through the same constructed channel as production.
func testLogger(tb testing.TB) *logging.Logger {
	tb.Helper()
	logger, err := logging.New(slog.LevelInfo, io.Discard)
	if err != nil {
		tb.Fatalf("logger: %v", err)
	}
	return logger
}

// databaseDSN reads the test database service connection URL.
func databaseDSN(tb testing.TB) string {
	tb.Helper()
	dsn := os.Getenv(testDSNEnvName)
	if dsn == "" {
		dsn = testDSNDefault
	}
	return dsn
}

// testRolePassword is the dedicated application role's test credential. It
// matches the workflow's test service credential shape, exists only inside
// per-test databases, and is never a production secret.
const testRolePassword = "waxprep"

// createTestDatabase provisions one empty database for the test, owned by a
// dedicated non-superuser application role, and returns the role's
// connection URL. The role is the point: superusers bypass row-level
// security unconditionally, so a test pool connected as the provisioning
// superuser would prove nothing about the policies. The role owns the
// database (and therefore its public schema and tables), which is exactly
// the production shape the policies assume: FORCE ROW LEVEL SECURITY binds
// the owner, DDL works for migrations, and no BYPASSRLS exists anywhere.
func createTestDatabase(tb testing.TB) string {
	tb.Helper()
	base := databaseDSN(tb)
	cfg, err := pgx.ParseConfig(base)
	if err != nil {
		tb.Fatalf("parse test dsn: %v", err)
	}
	adminDatabase := cfg.Database
	if adminDatabase == "" {
		adminDatabase = "postgres"
	}
	name := fmt.Sprintf("waxprep_test_objectstore_pgstore_%d", dbCounter.Add(1))
	role := name + "_app"
	admin, err := pgx.ConnectConfig(context.Background(), withDatabase(cfg, adminDatabase))
	if err != nil {
		tb.Fatalf("connect admin: %v", err)
	}
	tb.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = admin.Exec(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", name))
		_, _ = admin.Exec(ctx, fmt.Sprintf("DROP ROLE IF EXISTS %s", role))
		_ = admin.Close(ctx)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := admin.Exec(ctx, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s'", role, testRolePassword)); err != nil {
		tb.Fatalf("create role: %v", err)
	}
	if _, err := admin.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s OWNER %s", name, role)); err != nil {
		tb.Fatalf("create database: %v", err)
	}
	return appRoleURL(base, name, role)
}

// appRoleURL rewrites the base URL to connect as the application role.
func appRoleURL(base string, database string, role string) string {
	parsed, err := url.Parse(base)
	if err != nil {
		return base
	}
	parsed.User = url.UserPassword(role, testRolePassword)
	parsed.Path = database
	return parsed.String()
}

// withDatabase copies the parsed config with a different database name.
func withDatabase(cfg *pgx.ConnConfig, database string) *pgx.ConnConfig {
	copied := cfg.Copy()
	copied.Database = database
	return copied
}

// testScope resolves a secrets scope carrying exactly the supplied
// connection URL, so the pool consumes its credential the way production
// does.
func testScope(tb testing.TB, dsn string) *secrets.Scope {
	tb.Helper()
	source := secrets.NewEnvSource(func() []string {
		return []string{"WAXPREP_SECRET_DATABASE_URL=" + dsn}
	})
	policy := secrets.Policy{AllowEnvironmentSource: true}
	vault, err := secrets.Resolve(context.Background(), source, policy, persistence.Requirement())
	if err != nil {
		tb.Fatalf("resolve vault: %v", err)
	}
	tb.Cleanup(func() { _ = vault.Close() })
	scope, err := vault.For(persistence.Consumer)
	if err != nil {
		tb.Fatalf("scope: %v", err)
	}
	return scope
}

// migrationHistoryFloor is the placeholder first step the test pools
// prepend: the global version sequence must ascend from one, and the
// objectstore steps begin at thirteen because jobs, the scheduler and
// identity hold one through twelve in production. The placeholder owns no
// tables and changes nothing.
var migrationHistoryFloor = persistence.Migration{
	Version:       1,
	Name:          "objectstore-tests-floor",
	Owner:         "internal/objectstore-tests",
	SQL:           "SELECT 1",
	Compatibility: persistence.CompatibilityCompatible,
}

// testMigrations assembles the test pools' migration list: the floor
// placeholder plus the objectstore steps.
func testMigrations() []persistence.Migration {
	return append([]persistence.Migration{migrationHistoryFloor}, Migrations()...)
}

// newTestPool constructs a started pool over a fresh database with the
// objectstore migrations applied.
func newTestPool(tb testing.TB) *persistence.Pool {
	tb.Helper()
	pool, err := persistence.New(testSettings(), testScope(tb, createTestDatabase(tb)), testLogger(tb), testMigrations())
	if err != nil {
		tb.Fatalf("new pool: %v", err)
	}
	if err := pool.Start(context.Background()); err != nil {
		tb.Fatalf("start pool: %v", err)
	}
	tb.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := pool.Stop(ctx); err != nil {
			tb.Errorf("stop pool: %v", err)
		}
	})
	return pool
}

// serviceContext builds the test service security context in the platform
// tenant.
func serviceContext(tb testing.TB) identity.SecurityContext {
	tb.Helper()
	sec, err := identity.NewServiceContext(identity.NewPrincipalID(), identity.PlatformTenantID)
	if err != nil {
		tb.Fatalf("service context: %v", err)
	}
	return sec
}

// foreignServiceContext builds a service security context in a tenant that
// owns nothing: the wrong-tenant probes' actor.
func foreignServiceContext(tb testing.TB) identity.SecurityContext {
	tb.Helper()
	sec, err := identity.NewServiceContext(identity.NewPrincipalID(), identity.TenantID(uuid.New()))
	if err != nil {
		tb.Fatalf("foreign service context: %v", err)
	}
	return sec
}

// subjectContext builds a student security context for one principal in the
// platform tenant: the owner policies' reader.
func subjectContext(tb testing.TB, principal identity.PrincipalID) identity.SecurityContext {
	tb.Helper()
	sec, err := identity.NewRehydratedContext(principal, identity.PlatformTenantID)
	if err != nil {
		tb.Fatalf("subject context: %v", err)
	}
	return sec
}

// committed runs fn inside one stamped transaction and fails the test when
// it errors: the shape the service's own commit paths use. The callback
// receives the transaction's own context, which carries the security
// context and the stamp the Runner writes.
func committed(t *testing.T, pool *persistence.Pool, ctx context.Context, fn func(ctx context.Context, r persistence.Runner) error) {
	t.Helper()
	if err := pool.WithRunnerTx(ctx, fn); err != nil {
		t.Fatalf("the caller's transaction failed: %v", err)
	}
}

// jsonEquivalent proves two JSON documents are the same document: the
// database stores metadata as jsonb, which renders in its canonical form
// with normalised whitespace and key order, so the honest comparison is
// semantic, not byte-wise.
func jsonEquivalent(t *testing.T, have, want []byte) {
	t.Helper()
	var parsedHave, parsedWant any
	if err := json.Unmarshal(have, &parsedHave); err != nil {
		t.Fatalf("the stored metadata is not JSON: %v", err)
	}
	if err := json.Unmarshal(want, &parsedWant); err != nil {
		t.Fatalf("the expected metadata is not JSON: %v", err)
	}
	if !reflect.DeepEqual(parsedHave, parsedWant) {
		t.Fatalf("the metadata must round-trip semantically: %s vs %s", have, want)
	}
}

// contentHash derives one blob's content address from a seed value.
func contentHash(seed string) objectmodel.ContentHash {
	sum := sha256.Sum256([]byte(seed))
	return objectmodel.ContentHash(sum)
}

// newKindRecord builds one complete kind record.
func newKindRecord(tb testing.TB) objectmodel.KindRecord {
	tb.Helper()
	at := now()
	return objectmodel.KindRecord{
		ID:             objectmodel.NewKindID(),
		Kind:           objectmodel.KindSlug("fixture.note"),
		MetadataSchema: []byte(`{"v":1}`),
		MaxSizeBytes:   4096,
		MediaFamilies:  []objectmodel.MediaFamily{objectmodel.MediaText},
		RetentionClass: objectmodel.ClassStandard,
		State:          objectmodel.KindActive,
		CreatedBy:      identity.NewPrincipalID(),
		CreatedAt:      at,
		UpdatedAt:      at,
	}
}

// newBlobRecord builds one complete blob record for the platform tenant,
// with its content address derived from the seed and the provider key
// derived from the address.
func newBlobRecord(tb testing.TB, seed string, size int64, at time.Time) objectmodel.BlobRecord {
	tb.Helper()
	ref := objectmodel.BlobRef{
		Tenant:    identity.PlatformTenantID,
		Algorithm: objectmodel.AlgorithmSHA256,
		Hash:      contentHash(seed),
	}
	return objectmodel.BlobRecord{
		ID:           objectmodel.NewBlobID(),
		Tenant:       ref.Tenant,
		Algorithm:    ref.Algorithm,
		Hash:         ref.Hash,
		Size:         size,
		ProviderKey:  ref.Key(),
		KeyVersion:   1,
		State:        objectmodel.BlobAvailable,
		FirstSeenAt:  at,
		LastVerified: at,
		UpdatedAt:    at,
	}
}

// blobRefOf renders one blob record's dedup identity.
func blobRefOf(rec objectmodel.BlobRecord) objectmodel.BlobRef {
	return objectmodel.BlobRef{Tenant: rec.Tenant, Algorithm: rec.Algorithm, Hash: rec.Hash}
}

// newObjectRecord builds one complete object record.
func newObjectRecord(tb testing.TB, kind objectmodel.KindSlug, owner identity.PrincipalID) objectmodel.ObjectRecord {
	tb.Helper()
	at := now()
	return objectmodel.ObjectRecord{
		ID:             objectmodel.NewObjectID(),
		Tenant:         identity.PlatformTenantID,
		Kind:           kind,
		Owner:          owner,
		State:          objectmodel.ObjectActive,
		CurrentVersion: 1,
		CreatedAt:      at,
		UpdatedAt:      at,
	}
}

// newVersionRecord builds one complete version record.
func newVersionRecord(tb testing.TB, object objectmodel.ObjectRecord, number int, reason objectmodel.VersionReason) objectmodel.ObjectVersion {
	tb.Helper()
	return objectmodel.ObjectVersion{
		Object:      object.ID,
		Version:     number,
		Tenant:      object.Tenant,
		BlobHash:    contentHash(fmt.Sprintf("object-%s-version-%d", object.ID, number)),
		Metadata:    []byte(`{"v":1}`),
		Reason:      reason,
		Actor:       object.Owner,
		Basis:       identity.ReasonOwnerRule,
		Correlation: "",
		CreatedAt:   now(),
	}
}

// newAttachmentRecord builds one complete attachment record binding the
// object to one principal anchor.
func newAttachmentRecord(tb testing.TB, object objectmodel.ObjectRecord, anchor identity.PrincipalID) objectmodel.Attachment {
	tb.Helper()
	return objectmodel.Attachment{
		ID:         objectmodel.NewAttachmentID(),
		Tenant:     object.Tenant,
		AnchorKind: objectmodel.AnchorPrincipal,
		AnchorRef:  anchor,
		Object:     object.ID,
		Role:       objectmodel.AttachmentRole("fixture.source"),
		Visibility: objectmodel.VisibilityPrivate,
		Binder:     anchor,
		BoundAt:    now(),
	}
}

// newTransferRecord builds one complete transfer session record.
func newTransferRecord(tb testing.TB, kind objectmodel.KindSlug, owner identity.PrincipalID, expires time.Time) objectmodel.TransferRecord {
	tb.Helper()
	at := now()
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
		StagingExpiresAt: expires,
		CreatedAt:        at,
		UpdatedAt:        at,
	}
}

// registerKind commits one kind registration and returns the record.
func registerKind(t *testing.T, store *Store, pool *persistence.Pool, ctx context.Context) objectmodel.KindRecord {
	t.Helper()
	rec := newKindRecord(t)
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.RegisterKind(ctx, r, rec)
		return err
	})
	return rec
}

// TestNewRejectsNilPool proves the construction gate.
func TestNewRejectsNilPool(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("a nil pool must be rejected at construction")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeNilPool {
		t.Fatalf("expected %s, got %v", codeNilPool, err)
	}
}

// TestNoContextIsAFault proves the store refuses unauthenticated calls with
// the fixed fault before any SQL runs, on both the read and the write
// surface.
func TestNoContextIsAFault(t *testing.T) {
	store, err := New(newTestPool(t))
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	if _, err := store.Kind(context.Background(), objectmodel.KindSlug("fixture.note")); err == nil {
		t.Fatal("a contextless read must be refused")
	} else {
		var fault *faults.Fault
		if !errors.As(err, &fault) || fault.Code() != codeNoContext || fault.Category() != faults.CategoryValidation {
			t.Fatalf("expected the no-context validation fault, got %v", err)
		}
	}
	// The write surface refuses the same way, and the refusal happens
	// before the Runner is ever touched.
	if _, _, err := store.ReferenceBlob(context.Background(), nil, newBlobRecord(t, "seed", 1, now())); err == nil {
		t.Fatal("a contextless write must be refused")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeNoContext {
		t.Fatalf("expected %s on the write surface, got %v", codeNoContext, err)
	}
}

// TestMigrationsAreIdempotent proves a second pool over the same database
// reuses the applied history instead of re-running it.
func TestMigrationsAreIdempotent(t *testing.T) {
	dsn := createTestDatabase(t)
	ctx := context.Background()
	first, err := persistence.New(testSettings(), testScope(t, dsn), testLogger(t), testMigrations())
	if err != nil {
		t.Fatalf("new first pool: %v", err)
	}
	if err := first.Start(ctx); err != nil {
		t.Fatalf("start first pool: %v", err)
	}
	second, err := persistence.New(testSettings(), testScope(t, dsn), testLogger(t), testMigrations())
	if err != nil {
		t.Fatalf("new second pool: %v", err)
	}
	if err := second.Start(ctx); err != nil {
		t.Fatalf("start second pool: %v", err)
	}
	cleanup := func(pool *persistence.Pool) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := pool.Stop(ctx); err != nil {
			t.Errorf("stop pool: %v", err)
		}
	}
	cleanup(second)
	cleanup(first)
}

// TestKindRoundTrip proves the kind registry's register, load, duplicate
// refusal and governance-state change, with the undeclared ceilings riding
// NULL and the declared families riding their typed vocabulary.
func TestKindRoundTrip(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx := identity.WithContext(context.Background(), serviceContext(t))

	rec := newKindRecord(t)
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		stored, err := store.RegisterKind(ctx, r, rec)
		if err != nil {
			return err
		}
		if stored.Kind != rec.Kind || stored.RetentionClass != rec.RetentionClass || stored.State != rec.State {
			t.Fatalf("the registered kind drifted: %+v vs %+v", stored, rec)
		}
		return nil
	})

	loaded, err := store.Kind(ctx, rec.Kind)
	if err != nil {
		t.Fatalf("load kind: %v", err)
	}
	if loaded.ID != rec.ID || loaded.Kind != rec.Kind || loaded.MaxSizeBytes != rec.MaxSizeBytes ||
		loaded.MultipartHintBytes != rec.MultipartHintBytes {
		t.Fatalf("the loaded kind drifted: %+v vs %+v", loaded, rec)
	}
	jsonEquivalent(t, loaded.MetadataSchema, rec.MetadataSchema)
	if len(loaded.MediaFamilies) != 1 || loaded.MediaFamilies[0] != objectmodel.MediaText {
		t.Fatalf("the media families must round-trip: %v", loaded.MediaFamilies)
	}
	if !loaded.DefaultPolicyID.IsZero() {
		t.Fatalf("an undeclared default policy must stay unset, got %s", loaded.DefaultPolicyID)
	}

	// The slug is data with one shape and one row: a second registration of
	// the same slug is the exists sentinel, not a second row.
	duplicate := newKindRecord(t)
	duplicate.Kind = rec.Kind
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.RegisterKind(ctx, r, duplicate)
		return err
	})
	if !errors.Is(err, objectmodel.ErrKindExists) {
		t.Fatalf("re-registering the slug must be ErrKindExists, got %v", err)
	}

	if _, err := store.Kind(ctx, objectmodel.KindSlug("fixture.absent")); !errors.Is(err, objectmodel.ErrKindNotFound) {
		t.Fatalf("an unknown slug must be ErrKindNotFound, got %v", err)
	}

	// Deprecation is a recorded state change: the registry keeps the row and
	// refuses nothing but new writes of the kind.
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.SetKindState(ctx, r, rec.Kind, objectmodel.KindDeprecated, now())
	})
	deprecated, err := store.Kind(ctx, rec.Kind)
	if err != nil {
		t.Fatalf("reload deprecated kind: %v", err)
	}
	if deprecated.State != objectmodel.KindDeprecated {
		t.Fatalf("the kind state must record the deprecation, got %s", deprecated.State)
	}
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.SetKindState(ctx, r, objectmodel.KindSlug("fixture.absent"), objectmodel.KindDeprecated, now())
	})
	if !errors.Is(err, objectmodel.ErrKindNotFound) {
		t.Fatalf("deprecating an unknown slug must be ErrKindNotFound, got %v", err)
	}
}

// TestBlobReferenceArithmetic proves the dedup identity's arithmetic: two
// references create the row once and raise the count to two, the row's own
// fields are written on insert only, two releases bring the count to zero,
// a third release is the not-found refusal, and the recount from the
// version rows agrees with the stored count.
func TestBlobReferenceArithmetic(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx := identity.WithContext(context.Background(), serviceContext(t))
	ref := newBlobRecord(t, "reference-arithmetic", 100, now()).Hash

	first := newBlobRecord(t, "reference-arithmetic", 100, now())
	first.Hash = ref
	first.ProviderKey = (objectmodel.BlobRef{Tenant: first.Tenant, Algorithm: first.Algorithm, Hash: ref}).Key()
	var created bool
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		stored, wasCreated, err := store.ReferenceBlob(ctx, r, first)
		if err != nil {
			return err
		}
		created = wasCreated
		if stored.RefCount != 1 || stored.Size != 100 {
			t.Fatalf("the first reference must create the row with count one: %+v", stored)
		}
		return nil
	})
	if !created {
		t.Fatal("the first reference must report the row created")
	}

	// The second reference of the same content address: created once more is
	// a lie, and its claimed size and key version must not rewrite the row.
	second := newBlobRecord(t, "reference-arithmetic", 999, now())
	second.Hash = ref
	second.KeyVersion = 7
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		stored, wasCreated, err := store.ReferenceBlob(ctx, r, second)
		if err != nil {
			return err
		}
		if wasCreated {
			t.Fatal("the second reference must not report the row created")
		}
		if stored.RefCount != 2 {
			t.Fatalf("the second reference must raise the count to two, got %d", stored.RefCount)
		}
		if stored.Size != 100 || stored.KeyVersion != 1 {
			t.Fatalf("the row's own fields are written on insert only: %+v", stored)
		}
		return nil
	})

	loaded, err := store.Blob(ctx, objectmodel.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectmodel.AlgorithmSHA256, Hash: ref})
	if err != nil {
		t.Fatalf("load blob: %v", err)
	}
	if loaded.RefCount != 2 {
		t.Fatalf("the stored count must be two, got %d", loaded.RefCount)
	}
	if loaded.ProviderKey != first.ProviderKey {
		t.Fatalf("the provider key must be the row's own derivation, got %s", loaded.ProviderKey)
	}

	// Two releases bring the count to zero — the orphan class, a
	// classification, never a deletion.
	dedupRef := objectmodel.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectmodel.AlgorithmSHA256, Hash: ref}
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.ReleaseBlob(ctx, r, dedupRef, now())
	})
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.ReleaseBlob(ctx, r, dedupRef, now())
	})
	zeroed, err := store.Blob(ctx, dedupRef)
	if err != nil {
		t.Fatalf("reload released blob: %v", err)
	}
	if zeroed.RefCount != 0 {
		t.Fatalf("the count must reach zero, got %d", zeroed.RefCount)
	}
	// A row at zero cannot be released again: absence and refusal are the
	// same answer.
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.ReleaseBlob(ctx, r, dedupRef, now())
	})
	if !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("releasing a zero-count blob must be ErrBlobNotFound, got %v", err)
	}
	// The recount from the version rows agrees: nothing cites the blob.
	count, err := store.CountBlobReferences(ctx, identity.PlatformTenantID, dedupRef)
	if err != nil {
		t.Fatalf("recount references: %v", err)
	}
	if count != 0 {
		t.Fatalf("the recount must agree with the stored count, got %d", count)
	}
}

// TestBlobStateAndAudit proves the state changes, the verified stamp and
// the audit sample: oldest-verified first, available rows only, the limit
// respected.
func TestBlobStateAndAudit(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx := identity.WithContext(context.Background(), serviceContext(t))

	older := newBlobRecord(t, "audit-older", 10, now().Add(-2*time.Hour))
	newer := newBlobRecord(t, "audit-newer", 20, now().Add(-1*time.Hour))
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		if _, _, err := store.ReferenceBlob(ctx, r, newer); err != nil {
			return err
		}
		_, _, err := store.ReferenceBlob(ctx, r, older)
		return err
	})

	sample, err := store.BlobsForAudit(ctx, identity.PlatformTenantID, 10)
	if err != nil {
		t.Fatalf("audit sample: %v", err)
	}
	if len(sample) != 2 {
		t.Fatalf("the sample must carry both available blobs, got %d", len(sample))
	}
	if sample[0].Hash != older.Hash || sample[1].Hash != newer.Hash {
		t.Fatalf("the sample must be oldest-verified first: %v then %v", sample[0].Hash, sample[1].Hash)
	}
	bounded, err := store.BlobsForAudit(ctx, identity.PlatformTenantID, 1)
	if err != nil {
		t.Fatalf("bounded sample: %v", err)
	}
	if len(bounded) != 1 || bounded[0].Hash != older.Hash {
		t.Fatalf("the bounded sample must carry only the oldest, got %v", bounded)
	}

	// Quarantine removes the blob from the sample and the verified stamp
	// moves the read trail.
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.SetBlobState(ctx, r, blobRefOf(older), objectmodel.BlobQuarantined, now())
	})
	remaining, err := store.BlobsForAudit(ctx, identity.PlatformTenantID, 10)
	if err != nil {
		t.Fatalf("sample after quarantine: %v", err)
	}
	if len(remaining) != 1 || remaining[0].Hash != newer.Hash {
		t.Fatalf("a quarantined blob must leave the sample, got %v", remaining)
	}
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.TouchBlobVerified(ctx, r, blobRefOf(newer), now().Add(time.Minute))
	})
	touched, err := store.Blob(ctx, blobRefOf(newer))
	if err != nil {
		t.Fatalf("reload touched blob: %v", err)
	}
	if !touched.LastVerified.After(newer.LastVerified) {
		t.Fatalf("the verified stamp must move, got %v", touched.LastVerified)
	}
	// A state change for a blob that does not exist is not-found.
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.SetBlobState(ctx, r, blobRefOf(newBlobRecord(t, "audit-absent", 1, now())), objectmodel.BlobQuarantined, now())
	})
	if !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("an absent blob's state change must be ErrBlobNotFound, got %v", err)
	}
}

// TestObjectAndVersionChain proves the atomic object insert, the version
// chain's append fence, the current-version resolution, the correction
// coupling's database refusal, the metadata-only shape, the lifecycle-state
// fence and the keyset listing.
func TestObjectAndVersionChain(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx := identity.WithContext(context.Background(), serviceContext(t))
	kind := registerKind(t, store, pool, ctx)
	owner := identity.NewPrincipalID()

	object := newObjectRecord(t, kind.Kind, owner)
	first := newVersionRecord(t, object, 1, objectmodel.ReasonInitial)
	anchor := newAttachmentRecord(t, object, owner)
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		stored, err := store.InsertObject(ctx, r, object, first, []objectmodel.Attachment{anchor})
		if err != nil {
			return err
		}
		if stored.ID != object.ID || stored.CurrentVersion != 1 {
			t.Fatalf("the stored object drifted: %+v", stored)
		}
		return nil
	})

	loaded, err := store.Object(ctx, identity.PlatformTenantID, object.ID)
	if err != nil {
		t.Fatalf("load object: %v", err)
	}
	if loaded.Kind != kind.Kind || loaded.Owner != owner || loaded.State != objectmodel.ObjectActive || loaded.CurrentVersion != 1 {
		t.Fatalf("the loaded object drifted: %+v", loaded)
	}
	loadedVersion, err := store.ObjectVersion(ctx, identity.PlatformTenantID, object.ID, 1)
	if err != nil {
		t.Fatalf("load first version: %v", err)
	}
	if loadedVersion.BlobHash != first.BlobHash || loadedVersion.Reason != objectmodel.ReasonInitial ||
		loadedVersion.Basis != identity.ReasonOwnerRule || loadedVersion.Actor != owner {
		t.Fatalf("the loaded version drifted: %+v", loadedVersion)
	}
	jsonEquivalent(t, loadedVersion.Metadata, first.Metadata)
	current, err := store.CurrentVersion(ctx, identity.PlatformTenantID, object.ID)
	if err != nil {
		t.Fatalf("load current version: %v", err)
	}
	if current.Version != 1 {
		t.Fatalf("the current version must resolve through the projection, got %d", current.Version)
	}

	// Append the second version under the fence.
	second := newVersionRecord(t, object, 2, objectmodel.ReasonRevision)
	var appended objectmodel.ObjectRecord
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		stored, err := store.AppendObjectVersion(ctx, r, second, 1)
		if err != nil {
			return err
		}
		appended = stored
		return nil
	})
	if appended.CurrentVersion != 2 {
		t.Fatalf("the append must move the projection to two, got %d", appended.CurrentVersion)
	}
	current, err = store.CurrentVersion(ctx, identity.PlatformTenantID, object.ID)
	if err != nil {
		t.Fatalf("resolve current after append: %v", err)
	}
	if current.Version != 2 || current.BlobHash != second.BlobHash {
		t.Fatalf("the current version must be the appended row, got %+v", current)
	}

	// A stale fence loses: the expected number already moved.
	stale := newVersionRecord(t, object, 3, objectmodel.ReasonRevision)
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.AppendObjectVersion(ctx, r, stale, 1)
		return err
	})
	if !errors.Is(err, objectmodel.ErrVersionStale) {
		t.Fatalf("a stale fence must be ErrVersionStale, got %v", err)
	}
	// An idempotent re-present of the same number is refused here too: the
	// service dedups before it calls.
	repeat := newVersionRecord(t, object, 2, objectmodel.ReasonRevision)
	repeat.BlobHash = second.BlobHash
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.AppendObjectVersion(ctx, r, repeat, 2)
		return err
	})
	if !errors.Is(err, objectmodel.ErrVersionStale) {
		t.Fatalf("re-presenting a version number must be ErrVersionStale, got %v", err)
	}

	// A correction names an earlier version, and the database enforces the
	// coupling: a correction naming its own number is a wrapped validation
	// fault, never a stored row.
	correction := newVersionRecord(t, object, 3, objectmodel.ReasonCorrect)
	correction.CorrectsVersion = 3
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.AppendObjectVersion(ctx, r, correction, 2)
		return err
	})
	if code, ok := faults.CodeOf(err); !ok || code != codeIntegrityFault {
		t.Fatalf("a correction naming its own number must be the integrity fault, got %v", err)
	} else if category, _, classified := faults.Classify(err); !classified || category != faults.CategoryValidation {
		t.Fatalf("the CHECK refusal must classify as validation, got %v", err)
	}
	// The refused append rolled back with its transaction: the chain still
	// ends at two.
	current, err = store.CurrentVersion(ctx, identity.PlatformTenantID, object.ID)
	if err != nil {
		t.Fatalf("resolve current after the refusal: %v", err)
	}
	if current.Version != 2 {
		t.Fatalf("the refused append must leave the chain untouched, got %d", current.Version)
	}

	// A well-formed correction lands and records the version it corrects.
	fixed := newVersionRecord(t, object, 3, objectmodel.ReasonCorrect)
	fixed.CorrectsVersion = 2
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.AppendObjectVersion(ctx, r, fixed, 2)
		return err
	})
	corrected, err := store.ObjectVersion(ctx, identity.PlatformTenantID, object.ID, 3)
	if err != nil {
		t.Fatalf("load the correction: %v", err)
	}
	if corrected.CorrectsVersion != 2 || corrected.Reason != objectmodel.ReasonCorrect {
		t.Fatalf("the correction must name the version it corrects, got %+v", corrected)
	}

	// A metadata-only version carries the absent blob pair end to end.
	metadataOnly := newVersionRecord(t, object, 4, objectmodel.ReasonRevision)
	metadataOnly.BlobHash = objectmodel.ContentHash{}
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.AppendObjectVersion(ctx, r, metadataOnly, 3)
		return err
	})
	bare, err := store.ObjectVersion(ctx, identity.PlatformTenantID, object.ID, 4)
	if err != nil {
		t.Fatalf("load the metadata-only version: %v", err)
	}
	if !bare.BlobHash.IsZero() {
		t.Fatalf("a metadata-only version must scan as the zero hash, got %s", bare.BlobHash)
	}
	if _, err := store.ObjectVersion(ctx, identity.PlatformTenantID, object.ID, 5); !errors.Is(err, objectmodel.ErrVersionNotFound) {
		t.Fatalf("an absent version must be ErrVersionNotFound, got %v", err)
	}

	// An append against an object that does not exist answers the foreign
	// key's integrity fault: the chain cannot grow a dangling row.
	absent := newObjectRecord(t, kind.Kind, owner)
	absentVersion := newVersionRecord(t, absent, 1, objectmodel.ReasonInitial)
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.AppendObjectVersion(ctx, r, absentVersion, 1)
		return err
	})
	if code, ok := faults.CodeOf(err); !ok || code != codeIntegrityFault {
		t.Fatalf("an append against a missing object must be the integrity fault, got %v", err)
	}

	// The lifecycle state's fence: the expected state moves, a stale one
	// loses, and the projection records the change.
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.SetObjectState(ctx, r, identity.PlatformTenantID, object.ID, objectmodel.ObjectActive, objectmodel.ObjectDormant, now())
	})
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.SetObjectState(ctx, r, identity.PlatformTenantID, object.ID, objectmodel.ObjectActive, objectmodel.ObjectArchived, now())
	})
	if !errors.Is(err, objectmodel.ErrStateStale) {
		t.Fatalf("a stale state transition must be ErrStateStale, got %v", err)
	}
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.SetObjectState(ctx, r, identity.PlatformTenantID, object.ID, objectmodel.ObjectDormant, objectmodel.ObjectArchived, now())
	})
	moved, err := store.Object(ctx, identity.PlatformTenantID, object.ID)
	if err != nil {
		t.Fatalf("reload object after the state moves: %v", err)
	}
	if moved.State != objectmodel.ObjectArchived {
		t.Fatalf("the object must record the archived state, got %s", moved.State)
	}

	// The keyset listing: every object of the kind, ascending by the
	// time-ordered identifier, and the cursor pages the tail.
	late := newObjectRecord(t, kind.Kind, owner)
	lateVersion := newVersionRecord(t, late, 1, objectmodel.ReasonInitial)
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.InsertObject(ctx, r, late, lateVersion, nil)
		return err
	})
	listed, err := store.ListObjectsByKind(ctx, identity.PlatformTenantID, kind.Kind, objectmodel.ObjectID{}, 10)
	if err != nil {
		t.Fatalf("list objects: %v", err)
	}
	if len(listed) != 2 {
		t.Fatalf("the listing must carry both objects, got %d", len(listed))
	}
	if !(listed[0].ID == object.ID && listed[1].ID == late.ID) && !(listed[0].ID == late.ID && listed[1].ID == object.ID) {
		t.Fatalf("the listing must carry exactly the two objects, got %v and %v", listed[0].ID, listed[1].ID)
	}
	if !(listed[0].ID.String() < listed[1].ID.String()) {
		t.Fatalf("the listing must ascend by identifier, got %s then %s", listed[0].ID, listed[1].ID)
	}
	tail, err := store.ListObjectsByKind(ctx, identity.PlatformTenantID, kind.Kind, listed[0].ID, 10)
	if err != nil {
		t.Fatalf("list the tail: %v", err)
	}
	if len(tail) != 1 || tail[0].ID != listed[1].ID {
		t.Fatalf("the cursor must page past the first object, got %v", tail)
	}
}

// TestAttachments proves the binding surface: bind, the live-duplicate
// refusal, the per-object and per-anchor listings, the detach with its
// reason, the re-bind after a detach, and the supersession path that closes
// every live binding at once.
func TestAttachments(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx := identity.WithContext(context.Background(), serviceContext(t))
	kind := registerKind(t, store, pool, ctx)
	owner := identity.NewPrincipalID()

	object := newObjectRecord(t, kind.Kind, owner)
	first := newVersionRecord(t, object, 1, objectmodel.ReasonInitial)
	anchor := newAttachmentRecord(t, object, owner)
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.InsertObject(ctx, r, object, first, []objectmodel.Attachment{anchor})
		return err
	})

	byObject, err := store.AttachmentsByObject(ctx, identity.PlatformTenantID, object.ID)
	if err != nil {
		t.Fatalf("list by object: %v", err)
	}
	if len(byObject) != 1 || byObject[0].ID != anchor.ID || byObject[0].IsDetached {
		t.Fatalf("the object must carry one live binding, got %+v", byObject)
	}
	byAnchor, err := store.AttachmentsByAnchor(ctx, identity.PlatformTenantID, objectmodel.AnchorPrincipal, owner)
	if err != nil {
		t.Fatalf("list by anchor: %v", err)
	}
	if len(byAnchor) != 1 || byAnchor[0].Object != object.ID {
		t.Fatalf("the anchor must carry one live binding, got %+v", byAnchor)
	}

	// A second live binding of the same pair is the exists sentinel,
	// whatever role it claims.
	duplicate := newAttachmentRecord(t, object, owner)
	duplicate.Role = objectmodel.AttachmentRole("fixture.other")
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.BindAttachment(ctx, r, duplicate)
		return err
	})
	if !errors.Is(err, objectmodel.ErrAttachmentExists) {
		t.Fatalf("a live duplicate binding must be ErrAttachmentExists, got %v", err)
	}

	// Detach closes the binding with its technical reason and keeps the
	// history.
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.DetachAttachment(ctx, r, identity.PlatformTenantID, anchor.ID, "superseded", now())
	})
	history, err := store.AttachmentsByObject(ctx, identity.PlatformTenantID, object.ID)
	if err != nil {
		t.Fatalf("reload history: %v", err)
	}
	if len(history) != 1 || !history[0].IsDetached || history[0].DetachReason != "superseded" {
		t.Fatalf("the detached binding must keep its history, got %+v", history)
	}
	live, err := store.AttachmentsByAnchor(ctx, identity.PlatformTenantID, objectmodel.AnchorPrincipal, owner)
	if err != nil {
		t.Fatalf("list live by anchor after detach: %v", err)
	}
	if len(live) != 0 {
		t.Fatalf("a detached binding must leave the anchor's live list, got %d", len(live))
	}
	// Detaching a closed binding is not-found.
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.DetachAttachment(ctx, r, identity.PlatformTenantID, anchor.ID, "twice", now())
	})
	if !errors.Is(err, objectmodel.ErrAttachmentNotFound) {
		t.Fatalf("re-detaching must be ErrAttachmentNotFound, got %v", err)
	}

	// A re-bind of the same pair is allowed once the prior binding is
	// history: the unique wall covers the live rows only.
	rebound := newAttachmentRecord(t, object, owner)
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.BindAttachment(ctx, r, rebound)
		return err
	})

	// The supersession path closes every live binding of the object at once.
	second := newAttachmentRecord(t, object, owner)
	second.AnchorRef = identity.NewPrincipalID()
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.BindAttachment(ctx, r, second)
		return err
	})
	var closed int64
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		removed, err := store.DetachAllForObject(ctx, r, identity.PlatformTenantID, object.ID, "superseded", now())
		if err != nil {
			return err
		}
		closed = removed
		return nil
	})
	if closed != 2 {
		t.Fatalf("the supersession must close both live bindings, got %d", closed)
	}
	finalLive, err := store.AttachmentsByAnchor(ctx, identity.PlatformTenantID, objectmodel.AnchorPrincipal, owner)
	if err != nil {
		t.Fatalf("final anchor list: %v", err)
	}
	if len(finalLive) != 0 {
		t.Fatalf("the anchor must carry no live binding after supersession, got %d", len(finalLive))
	}
}

// TestTransfers proves the session surface: insert, load, the expiry
// listing the reconciliation sweeper consumes, the bounded limit, and the
// conditional state flip whose stale transition is refused.
func TestTransfers(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx := identity.WithContext(context.Background(), serviceContext(t))
	kind := registerKind(t, store, pool, ctx)
	owner := identity.NewPrincipalID()

	future := newTransferRecord(t, kind.Kind, owner, now().Add(time.Hour))
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		stored, err := store.InsertTransfer(ctx, r, future)
		if err != nil {
			return err
		}
		if stored.ID != future.ID || stored.State != objectmodel.TransferStaging {
			t.Fatalf("the stored session drifted: %+v", stored)
		}
		return nil
	})
	loaded, err := store.Transfer(ctx, identity.PlatformTenantID, future.ID)
	if err != nil {
		t.Fatalf("load transfer: %v", err)
	}
	if loaded.Kind != kind.Kind || loaded.Owner != owner || loaded.Direction != objectmodel.TransferUpload ||
		loaded.DeclaredSize != future.DeclaredSize {
		t.Fatalf("the loaded session drifted: %+v", loaded)
	}
	if !loaded.DeclaredHash.IsZero() {
		t.Fatalf("an undeclared hash must stay unset, got %s", loaded.DeclaredHash)
	}

	// Nothing has expired yet.
	none, err := store.ExpiredStagingTransfers(ctx, identity.PlatformTenantID, now(), 10)
	if err != nil {
		t.Fatalf("list expired: %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("no session may be expired yet, got %d", len(none))
	}

	// Two sessions pass their expiry; the sweeper's listing is oldest first
	// and bounded by the limit.
	older := newTransferRecord(t, kind.Kind, owner, now().Add(-2*time.Hour))
	newer := newTransferRecord(t, kind.Kind, owner, now().Add(-1*time.Hour))
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		if _, err := store.InsertTransfer(ctx, r, newer); err != nil {
			return err
		}
		_, err := store.InsertTransfer(ctx, r, older)
		return err
	})
	expired, err := store.ExpiredStagingTransfers(ctx, identity.PlatformTenantID, now(), 10)
	if err != nil {
		t.Fatalf("list expired after expiry: %v", err)
	}
	if len(expired) != 2 || expired[0].ID != older.ID || expired[1].ID != newer.ID {
		t.Fatalf("the expired listing must be oldest expiry first, got %+v", expired)
	}
	bounded, err := store.ExpiredStagingTransfers(ctx, identity.PlatformTenantID, now(), 1)
	if err != nil {
		t.Fatalf("bounded expired listing: %v", err)
	}
	if len(bounded) != 1 || bounded[0].ID != older.ID {
		t.Fatalf("the bounded listing must carry only the oldest expiry, got %+v", bounded)
	}

	// The conditional state flip: staging to committed moves, the committed
	// session is immutable, and a missing session answers the state
	// sentinel.
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.SetTransferState(ctx, r, identity.PlatformTenantID, older.ID, objectmodel.TransferStaging, objectmodel.TransferCommitted, now())
	})
	moved, err := store.Transfer(ctx, identity.PlatformTenantID, older.ID)
	if err != nil {
		t.Fatalf("reload committed session: %v", err)
	}
	if moved.State != objectmodel.TransferCommitted {
		t.Fatalf("the session must record the commit, got %s", moved.State)
	}
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.SetTransferState(ctx, r, identity.PlatformTenantID, older.ID, objectmodel.TransferStaging, objectmodel.TransferAbandoned, now())
	})
	if !errors.Is(err, objectmodel.ErrTransferState) {
		t.Fatalf("a committed session must be immutable, got %v", err)
	}
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.SetTransferState(ctx, r, identity.PlatformTenantID, objectmodel.NewTransferID(), objectmodel.TransferStaging, objectmodel.TransferFailed, now())
	})
	if !errors.Is(err, objectmodel.ErrTransferState) {
		t.Fatalf("a missing session's transition must be ErrTransferState, got %v", err)
	}
	if _, err := store.Transfer(ctx, identity.PlatformTenantID, objectmodel.NewTransferID()); !errors.Is(err, objectmodel.ErrTransferNotFound) {
		t.Fatalf("an absent session must be ErrTransferNotFound, got %v", err)
	}
	// The committed session left the sweeper's listing.
	remaining, err := store.ExpiredStagingTransfers(ctx, identity.PlatformTenantID, now(), 10)
	if err != nil {
		t.Fatalf("list expired after the commit: %v", err)
	}
	if len(remaining) != 1 || remaining[0].ID != newer.ID {
		t.Fatalf("only the still-staging session may remain, got %+v", remaining)
	}
}

// TestIntegrityChecks proves the integrity trail's append and its blob
// resolution: a check against a blob that exists lands, and a check against
// one that does not is the blob's not-found sentinel, never a trail row
// with a dangling reference.
func TestIntegrityChecks(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx := identity.WithContext(context.Background(), serviceContext(t))

	blob := newBlobRecord(t, "integrity", 50, now())
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		_, _, err := store.ReferenceBlob(ctx, r, blob)
		return err
	})
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.InsertIntegrityCheck(ctx, r, objectmodel.IntegrityCheck{
			ID:        objectmodel.NewCheckID(),
			Tenant:    identity.PlatformTenantID,
			Blob:      blobRefOf(blob),
			CheckType: objectmodel.CheckTypeRead,
			Outcome:   objectmodel.OutcomePassed,
			Checker:   identity.NewPrincipalID(),
			CheckedAt: now(),
			Detail:    "",
		})
	})
	var recorded int
	if err := pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return r.QueryRow(ctx, "SELECT count(*) FROM object_integrity_checks").Scan(&recorded)
	}); err != nil {
		t.Fatalf("count the trail: %v", err)
	}
	if recorded != 1 {
		t.Fatalf("the trail must carry the one recorded check, got %d", recorded)
	}

	absent := newBlobRecord(t, "integrity-absent", 1, now())
	err = pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		return store.InsertIntegrityCheck(ctx, r, objectmodel.IntegrityCheck{
			ID:        objectmodel.NewCheckID(),
			Tenant:    identity.PlatformTenantID,
			Blob:      blobRefOf(absent),
			CheckType: objectmodel.CheckTypeAudit,
			Outcome:   objectmodel.OutcomeFailed,
			Checker:   identity.NewPrincipalID(),
			CheckedAt: now(),
			Detail:    "",
		})
	})
	if !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("a check against an absent blob must be ErrBlobNotFound, got %v", err)
	}
}

// TestTenantUsageCountsTheCommittedFootprint proves the quota check's
// ground truth: bytes over every blob row of the tenant — the committed
// footprint, because quarantined and orphaned bytes still occupy storage —
// plus the object and version counts.
func TestTenantUsageCountsTheCommittedFootprint(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx := identity.WithContext(context.Background(), serviceContext(t))
	kind := registerKind(t, store, pool, ctx)
	owner := identity.NewPrincipalID()

	blob := newBlobRecord(t, "usage", 100, now())
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		_, _, err := store.ReferenceBlob(ctx, r, blob)
		return err
	})
	usage, err := store.TenantUsage(ctx, identity.PlatformTenantID)
	if err != nil {
		t.Fatalf("usage with one blob: %v", err)
	}
	if usage.Bytes != 100 || usage.Objects != 0 || usage.Versions != 0 {
		t.Fatalf("the usage must count the blob's bytes only, got %+v", usage)
	}

	object := newObjectRecord(t, kind.Kind, owner)
	first := newVersionRecord(t, object, 1, objectmodel.ReasonInitial)
	// The version cites the referenced blob: the drift check's ground truth
	// counts exactly these citations.
	first.BlobHash = blob.Hash
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.InsertObject(ctx, r, object, first, nil)
		return err
	})
	second := newVersionRecord(t, object, 2, objectmodel.ReasonRevision)
	second.BlobHash = blob.Hash
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.AppendObjectVersion(ctx, r, second, 1)
		return err
	})
	usage, err = store.TenantUsage(ctx, identity.PlatformTenantID)
	if err != nil {
		t.Fatalf("usage with the object: %v", err)
	}
	if usage.Bytes != 100 || usage.Objects != 1 || usage.Versions != 2 {
		t.Fatalf("the usage must count the committed footprint, got %+v", usage)
	}

	// The committed-footprint choice: a quarantined blob and a released
	// blob still count — the orphan class is transient housekeeping, not a
	// discount.
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		if err := store.SetBlobState(ctx, r, blobRefOf(blob), objectmodel.BlobQuarantined, now()); err != nil {
			return err
		}
		return store.ReleaseBlob(ctx, r, blobRefOf(blob), now())
	})
	usage, err = store.TenantUsage(ctx, identity.PlatformTenantID)
	if err != nil {
		t.Fatalf("usage after quarantine: %v", err)
	}
	if usage.Bytes != 100 {
		t.Fatalf("quarantined and orphaned bytes must still count, got %+v", usage)
	}
	// The version rows' citations are the drift check's ground truth: the
	// stored count moved to zero while one version still cites the hash.
	count, err := store.CountBlobReferences(ctx, identity.PlatformTenantID, blobRefOf(blob))
	if err != nil {
		t.Fatalf("recount after release: %v", err)
	}
	if count == 0 {
		t.Fatal("the recount must see the citing version rows")
	}
}

// TestForeignTenantSeesNothing proves the tenant wall the identity way: a
// second context of a foreign tenant asks for the platform tenant's data by
// its own tenant parameter and every read answers the not-found sentinel or
// the empty list — the wall holds on every read path, not just the obvious
// ones. A read whose tenant parameter claims a tenant the context does not
// hold is refused with the wrong-tenant fault, and a non-service context is
// refused on the write surface before any SQL runs.
func TestForeignTenantSeesNothing(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx := identity.WithContext(context.Background(), serviceContext(t))
	kind := registerKind(t, store, pool, ctx)
	owner := identity.NewPrincipalID()

	object := newObjectRecord(t, kind.Kind, owner)
	first := newVersionRecord(t, object, 1, objectmodel.ReasonInitial)
	anchor := newAttachmentRecord(t, object, owner)
	blob := newBlobRecord(t, "walls", 10, now())
	transfer := newTransferRecord(t, kind.Kind, owner, now().Add(-time.Hour))
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		if _, _, err := store.ReferenceBlob(ctx, r, blob); err != nil {
			return err
		}
		if _, err := store.InsertTransfer(ctx, r, transfer); err != nil {
			return err
		}
		_, err := store.InsertObject(ctx, r, object, first, []objectmodel.Attachment{anchor})
		return err
	})

	foreignSec := foreignServiceContext(t)
	foreign := identity.WithContext(context.Background(), foreignSec)
	// A read whose tenant parameter claims a tenant the context does not
	// hold is the wrong-tenant fault: the tenant is resolved by the
	// system, never claimed by the caller.
	if _, err := store.Object(foreign, identity.PlatformTenantID, object.ID); err == nil {
		t.Fatal("a read claiming the platform tenant from a foreign context must be refused")
	} else if code, ok := faults.CodeOf(err); !ok || code != codeWrongTenant {
		t.Fatalf("a tenant the context does not hold must be the wrong-tenant fault, got %v", err)
	}

	// The wall itself: the foreign context asks by its own tenant and
	// every read answers the not-found sentinel or the empty list.
	foreignTenant := foreignSec.Tenant()
	if _, err := store.Blob(foreign, objectmodel.BlobRef{Tenant: foreignTenant, Algorithm: objectmodel.AlgorithmSHA256, Hash: blob.Hash}); !errors.Is(err, objectmodel.ErrBlobNotFound) {
		t.Fatalf("a foreign tenant's blob read must be not-found, got %v", err)
	}
	if _, err := store.Object(foreign, foreignTenant, object.ID); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		t.Fatalf("a foreign tenant's object read must be not-found, got %v", err)
	}
	if _, err := store.ObjectVersion(foreign, foreignTenant, object.ID, 1); !errors.Is(err, objectmodel.ErrVersionNotFound) {
		t.Fatalf("a foreign tenant's version read must be not-found, got %v", err)
	}
	if _, err := store.CurrentVersion(foreign, foreignTenant, object.ID); !errors.Is(err, objectmodel.ErrVersionNotFound) {
		t.Fatalf("a foreign tenant's current version must be not-found, got %v", err)
	}
	if _, err := store.Transfer(foreign, foreignTenant, transfer.ID); !errors.Is(err, objectmodel.ErrTransferNotFound) {
		t.Fatalf("a foreign tenant's session read must be not-found, got %v", err)
	}
	if bindings, err := store.AttachmentsByObject(foreign, foreignTenant, object.ID); err != nil || len(bindings) != 0 {
		t.Fatalf("a foreign tenant's object must carry no visible bindings, got %v err=%v", bindings, err)
	}
	if anchors, err := store.AttachmentsByAnchor(foreign, foreignTenant, objectmodel.AnchorPrincipal, owner); err != nil || len(anchors) != 0 {
		t.Fatalf("a foreign tenant's anchor must carry no visible bindings, got %v err=%v", anchors, err)
	}
	if sample, err := store.BlobsForAudit(foreign, foreignTenant, 10); err != nil || len(sample) != 0 {
		t.Fatalf("a foreign tenant's audit sample must be empty, got %v err=%v", sample, err)
	}
	if listed, err := store.ListObjectsByKind(foreign, foreignTenant, kind.Kind, objectmodel.ObjectID{}, 10); err != nil || len(listed) != 0 {
		t.Fatalf("a foreign tenant's listing must be empty, got %v err=%v", listed, err)
	}
	if expired, err := store.ExpiredStagingTransfers(foreign, foreignTenant, now(), 10); err != nil || len(expired) != 0 {
		t.Fatalf("a foreign tenant's expired listing must be empty, got %v err=%v", expired, err)
	}
	usage, err := store.TenantUsage(foreign, foreignTenant)
	if err != nil {
		t.Fatalf("a foreign tenant's usage read must answer cleanly, got %v", err)
	}
	if usage.Bytes != 0 || usage.Objects != 0 || usage.Versions != 0 {
		t.Fatalf("a foreign tenant's usage must be zero, got %+v", usage)
	}

	// A write whose record claims the platform tenant is refused with the
	// wrong-tenant fault before any SQL runs: the foreign context may
	// write its own tenant's blobs, never another's.
	claimed := newBlobRecord(t, "walls-claimed", 10, now())
	err = pool.WithRunnerTx(foreign, func(ctx context.Context, r persistence.Runner) error {
		_, _, err := store.ReferenceBlob(ctx, r, claimed)
		return err
	})
	if code, ok := faults.CodeOf(err); !ok || code != codeWrongTenant {
		t.Fatalf("a record claiming a tenant the context does not hold must be the wrong-tenant fault, got %v", err)
	}

	// A non-service context is denied on the write surface with the clean
	// authorization fault before any SQL runs.
	student := identity.WithContext(context.Background(), subjectContext(t, owner))
	err = pool.WithRunnerTx(student, func(ctx context.Context, r persistence.Runner) error {
		_, _, err := store.ReferenceBlob(ctx, r, blob)
		return err
	})
	if code, ok := faults.CodeOf(err); !ok || code != codeDenied {
		t.Fatalf("a non-service write must be the denied fault, got %v", err)
	}
}

// TestOwnerPolicyServesTheOwnersRows proves the DDL's owner policies end to
// end: a subject context reads its own object and its own anchor's live
// bindings through the store, and another principal's rows are
// indistinguishable from rows that never existed.
func TestOwnerPolicyServesTheOwnersRows(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx := identity.WithContext(context.Background(), serviceContext(t))
	kind := registerKind(t, store, pool, ctx)
	owner := identity.NewPrincipalID()
	other := identity.NewPrincipalID()

	owned := newObjectRecord(t, kind.Kind, owner)
	ownedVersion := newVersionRecord(t, owned, 1, objectmodel.ReasonInitial)
	ownedAnchor := newAttachmentRecord(t, owned, owner)
	notOwned := newObjectRecord(t, kind.Kind, other)
	notOwnedVersion := newVersionRecord(t, notOwned, 1, objectmodel.ReasonInitial)
	committed(t, pool, ctx, func(ctx context.Context, r persistence.Runner) error {
		if _, err := store.InsertObject(ctx, r, owned, ownedVersion, []objectmodel.Attachment{ownedAnchor}); err != nil {
			return err
		}
		_, err := store.InsertObject(ctx, r, notOwned, notOwnedVersion, nil)
		return err
	})

	subject := identity.WithContext(context.Background(), subjectContext(t, owner))
	visible, err := store.Object(subject, identity.PlatformTenantID, owned.ID)
	if err != nil {
		t.Fatalf("the owner must read their own object: %v", err)
	}
	if visible.ID != owned.ID || visible.Owner != owner {
		t.Fatalf("the owner's read must carry their own object, got %+v", visible)
	}
	bindings, err := store.AttachmentsByAnchor(subject, identity.PlatformTenantID, objectmodel.AnchorPrincipal, owner)
	if err != nil {
		t.Fatalf("the owner must list their own anchor: %v", err)
	}
	if len(bindings) != 1 || bindings[0].Object != owned.ID {
		t.Fatalf("the owner's anchor must carry their own binding, got %+v", bindings)
	}
	if _, err := store.Object(subject, identity.PlatformTenantID, notOwned.ID); !errors.Is(err, objectmodel.ErrObjectNotFound) {
		t.Fatalf("another principal's object must be not-found, got %v", err)
	}
	if anchors, err := store.AttachmentsByAnchor(subject, identity.PlatformTenantID, objectmodel.AnchorPrincipal, other); err != nil || len(anchors) != 0 {
		t.Fatalf("another principal's anchor must carry nothing visible, got %v err=%v", anchors, err)
	}
}

// TestRowLevelSecurityDeniesUnstampedAccess proves the database's wall
// directly: through the shared pool, outside the store, an unstamped
// statement over the objectstore tables sees no rows — a clean deny, never
// an error — while a stamped transaction sees the rows its stamp is allowed
// to see, on both a tenant table and the global kind registry. This is the
// wall underneath the store's typed enforcement.
func TestRowLevelSecurityDeniesUnstampedAccess(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx := context.Background()
	service := identity.WithContext(ctx, serviceContext(t))
	kind := registerKind(t, store, pool, service)
	owner := identity.NewPrincipalID()
	object := newObjectRecord(t, kind.Kind, owner)
	first := newVersionRecord(t, object, 1, objectmodel.ReasonInitial)
	committed(t, pool, service, func(ctx context.Context, r persistence.Runner) error {
		_, err := store.InsertObject(ctx, r, object, first, nil)
		return err
	})

	// Unstamped, outside any transaction: no rows, no error — on the pool's
	// own application-role connection, the non-superuser owner the FORCE
	// clause binds.
	for _, probe := range []struct {
		statement string
		table     string
	}{
		{"SELECT count(*) FROM object_records", "object_records"},
		{"SELECT count(*) FROM object_kinds", "object_kinds"},
		{"SELECT count(*) FROM object_blobs", "object_blobs"},
		{"SELECT count(*) FROM object_versions", "object_versions"},
		{"SELECT count(*) FROM object_attachments", "object_attachments"},
		{"SELECT count(*) FROM object_transfers", "object_transfers"},
		{"SELECT count(*) FROM object_integrity_checks", "object_integrity_checks"},
	} {
		var unstamped int
		if err := pool.QueryRow(ctx, probe.statement).Scan(&unstamped); err != nil {
			t.Fatalf("unstamped count over %s: %v", probe.table, err)
		}
		if unstamped != 0 {
			t.Fatalf("an unstamped statement over %s must see no rows, saw %d", probe.table, unstamped)
		}
	}

	// Unstamped inside a transaction: still no rows.
	var unstampedTx int
	err = pool.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM object_records").Scan(&unstampedTx)
	})
	if err != nil {
		t.Fatalf("unstamped transactional count: %v", err)
	}
	if unstampedTx != 0 {
		t.Fatalf("an unstamped transaction must see no rows, saw %d", unstampedTx)
	}

	// Stamped as the service: the tenant's rows appear, and the global kind
	// registry appears for the service actor kind.
	stamp := identity.StampOf(serviceContext(t))
	var stampedObjects, stampedKinds int
	err = pool.WithTx(persistence.WithStamp(ctx, stamp), func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM object_records").Scan(&stampedObjects); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT count(*) FROM object_kinds").Scan(&stampedKinds)
	})
	if err != nil {
		t.Fatalf("stamped counts: %v", err)
	}
	if stampedObjects != 1 {
		t.Fatalf("the service-stamped transaction must see the tenant's object, saw %d", stampedObjects)
	}
	if stampedKinds != 1 {
		t.Fatalf("the service-stamped transaction must see the kind registry, saw %d", stampedKinds)
	}

	// A stamp of a foreign tenant sees nothing of the platform tenant's
	// rows, and the kind registry still appears: the registry's wall is the
	// actor kind, not the tenant.
	foreign := identity.StampOf(foreignServiceContext(t))
	var foreignObjects, foreignKinds int
	err = pool.WithTx(persistence.WithStamp(ctx, foreign), func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM object_records").Scan(&foreignObjects); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT count(*) FROM object_kinds").Scan(&foreignKinds)
	})
	if err != nil {
		t.Fatalf("foreign-stamped counts: %v", err)
	}
	if foreignObjects != 0 {
		t.Fatalf("a foreign tenant's stamp must see no objects, saw %d", foreignObjects)
	}
	if foreignKinds != 1 {
		t.Fatalf("the kind registry is global for service actors, saw %d", foreignKinds)
	}

	// A subject stamp sees exactly its own rows: the owner policy.
	subject := identity.StampOf(subjectContext(t, owner))
	var owned int
	err = pool.WithTx(persistence.WithStamp(ctx, subject), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM object_records").Scan(&owned)
	})
	if err != nil {
		t.Fatalf("subject-stamped count: %v", err)
	}
	if owned != 1 {
		t.Fatalf("a subject stamp must see exactly its own object row, saw %d", owned)
	}
}

// TestPoliciesUseTheStampedSettings proves the migration policies read the
// same session variable names the persistence stamp writes, so the two
// halves of the wall cannot drift apart silently — the identity suite's
// probe, over the objectstore's four steps.
func TestPoliciesUseTheStampedSettings(t *testing.T) {
	joined := migrationObjectstoreV1 + migrationObjectstoreV2 +
		migrationObjectstoreV3 + migrationObjectstoreV4
	for _, name := range []string{
		stampTenantName,
		stampPrincipalName,
		stampActorKindName,
	} {
		if !strings.Contains(joined, name) {
			t.Errorf("the objectstore migrations must read the stamped setting %s", name)
		}
	}
}

// TestTablesCarryForcedSecurityAndPolicies proves the walls on the live
// catalog: every one of the seven tables carries ENABLE and FORCE row-level
// security and at least one policy, and every service policy's own
// expression reads the stamped settings it must read.
func TestTablesCarryForcedSecurityAndPolicies(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	for _, table := range []string{
		"object_kinds", "object_blobs", "object_records", "object_versions",
		"object_attachments", "object_transfers", "object_integrity_checks",
	} {
		var enabled, forced bool
		// PostgreSQL 18 renames the catalog's force flag to relforcerowsecurity
		// and makes owner-subject row security the default; the migrations'
		// ENABLE and FORCE clauses set both flags, and the unstamped-access
		// probe proves the force semantics behaviourally: the pool connects as
		// the tables' own non-superuser owner and still sees nothing
		// unstamped.
		if err := pool.QueryRow(ctx,
			"SELECT relrowsecurity, relforcerowsecurity FROM pg_class WHERE relname = $1", table).
			Scan(&enabled, &forced); err != nil {
			t.Fatalf("probe %s: %v", table, err)
		}
		if !enabled || !forced {
			t.Errorf("table %s must carry ENABLE and FORCE row level security", table)
		}
		var policies int
		if err := pool.QueryRow(ctx,
			"SELECT count(*) FROM pg_policies WHERE tablename = $1", table).Scan(&policies); err != nil {
			t.Fatalf("count policies on %s: %v", table, err)
		}
		if policies == 0 {
			t.Errorf("table %s must carry at least one row-level security policy", table)
		}
	}

	// The per-policy probe: each policy's USING and WITH CHECK expressions
	// read exactly the stamped settings its table's wall is built on.
	probes := []struct {
		table  string
		policy string
		reads  []string
	}{
		{"object_kinds", "object_kinds_service", []string{stampActorKindName}},
		{"object_blobs", "object_blobs_service", []string{stampTenantName, stampActorKindName}},
		{"object_records", "object_records_service", []string{stampTenantName, stampActorKindName}},
		{"object_records", "object_records_owner", []string{stampTenantName, stampPrincipalName}},
		{"object_versions", "object_versions_service", []string{stampTenantName, stampActorKindName}},
		{"object_attachments", "object_attachments_service", []string{stampTenantName, stampActorKindName}},
		{"object_attachments", "object_attachments_owner", []string{stampTenantName, stampPrincipalName}},
		{"object_transfers", "object_transfers_service", []string{stampTenantName, stampActorKindName}},
		{"object_integrity_checks", "object_integrity_checks_service", []string{stampTenantName, stampActorKindName}},
	}
	for _, probe := range probes {
		var expression string
		if err := pool.QueryRow(ctx,
			"SELECT qual || ' ' || coalesce(with_check, '') FROM pg_policies WHERE tablename = $1 AND policyname = $2",
			probe.table, probe.policy).Scan(&expression); err != nil {
			t.Fatalf("read policy %s on %s: %v", probe.policy, probe.table, err)
		}
		for _, setting := range probe.reads {
			if !strings.Contains(expression, setting) {
				t.Errorf("policy %s on %s must read the stamped setting %s", probe.policy, probe.table, setting)
			}
		}
	}
}

// TestContractSuite runs the shared contract suite against two stores over
// one pool and one database, isolation probes included: the pair's
// transaction surface is the pool's own Runner transaction, the one agreed
// way the service's commit paths span the store's statements. Each section's
// factory call provisions its own fresh database — the suite's sections are
// born with their state — and the test's own driver owns the provisioning,
// because the pool harness here is typed against testing.TB while the
// factory receives the suite's structural TB.
func TestContractSuite(t *testing.T) {
	storetest.RunContract(t, func(storetest.TB) storetest.StorePair {
		pool := newTestPool(t)
		primary, err := New(pool)
		if err != nil {
			t.Fatalf("new primary store: %v", err)
		}
		peer, err := New(pool)
		if err != nil {
			t.Fatalf("new peer store: %v", err)
		}
		return storetest.StorePair{Primary: primary, Peer: peer, InTx: pool.WithRunnerTx}
	}, now)
}
