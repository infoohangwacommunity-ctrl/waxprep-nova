// The data lifecycle service's behavior tests: the engine over the real
// PostgreSQL lifecycle store and a real objectstore service, on a fresh
// non-superuser database carrying the full approved migration list — the
// same shape the composition root wires. The suite proves the review
// round's corrected seams end to end: the commit fact's anchor set feeds
// the policy resolution's anchor-role stage (live bindings govern,
// detached history does not, and the anchor role outranks the kind), the
// event log's per-object sequence is assigned by the store inside the
// append's own transaction (a same-transaction run of events continues
// the count with no outside read shaping it), the lineage duty appends
// its continuing events, the tenant-level audit facts ride the single
// sequence value, the integrity fan-out walks the citing objects' live
// edges — one derivation.invalidated event per downstream derivation —
// and the sweep leaves an orphan record due instead of poisoning the
// pass.

package datalifecycle

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	metricnoop "go.opentelemetry.io/otel/metric/noop"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// testDSNEnvName carries the connection URL for the test database service;
// the local development default matches the workflow's service shape.
const testDSNEnvName = "WAXPREP_TEST_DATABASE_URL"

// testDSNDefault is the local development default.
const testDSNDefault = "postgres://waxprep@127.0.0.1:5432/postgres?sslmode=disable"

// testRolePassword is the dedicated application role's test credential: it
// matches the workflow's test service credential shape, exists only inside
// per-test databases, and is never a production secret.
const testRolePassword = "waxprep"

// dbCounter keeps every test on its own database.
var dbCounter atomic.Int64

// databaseDSN reads the test database service connection URL.
func databaseDSN(tb testing.TB) string {
	tb.Helper()
	dsn := os.Getenv(testDSNEnvName)
	if dsn == "" {
		dsn = testDSNDefault
	}
	return dsn
}

// createTestDatabase provisions one empty database for the test, owned by
// a dedicated non-superuser application role, and returns the role's
// connection URL. The role is the point: superusers bypass row-level
// security unconditionally, so a pool connected as one would prove nothing
// about the walls the engine's writes pass through.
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
	name := fmt.Sprintf("waxprep_test_lifecycle_engine_%d", dbCounter.Add(1))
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
	parsed, err := url.Parse(base)
	if err != nil {
		tb.Fatalf("parse base url: %v", err)
	}
	parsed.User = url.UserPassword(role, testRolePassword)
	parsed.Path = name
	return parsed.String()
}

// withDatabase copies the parsed config with a different database name.
func withDatabase(cfg *pgx.ConnConfig, database string) *pgx.ConnConfig {
	copied := cfg.Copy()
	copied.Database = database
	return copied
}

// testScopes resolves one vault carrying both consumers' requirements —
// the objectstore's key-encryption-key and the pool's connection URL — so
// both services consume their credentials the way production does.
func testScopes(tb testing.TB, dsn string) (poolScope, serviceScope *secrets.Scope) {
	tb.Helper()
	source := secrets.NewEnvSource(func() []string {
		return []string{
			"WAXPREP_SECRET_OBJECTSTORE_KEK=kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk",
			"WAXPREP_SECRET_DATABASE_URL=" + dsn,
		}
	})
	policy := secrets.Policy{AllowEnvironmentSource: true}
	vault, err := secrets.Resolve(context.Background(), source, policy,
		objectstore.KERequirement(), persistence.Requirement())
	if err != nil {
		tb.Fatalf("resolve vault: %v", err)
	}
	tb.Cleanup(func() { _ = vault.Close() })
	poolScope, err = vault.For(persistence.Consumer)
	if err != nil {
		tb.Fatalf("persistence scope: %v", err)
	}
	serviceScope, err = vault.For(objectstore.Consumer)
	if err != nil {
		tb.Fatalf("objectstore scope: %v", err)
	}
	return poolScope, serviceScope
}

// poolSettings are tuned for tests: small, fast and bounded.
func poolSettings() persistence.Settings {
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

// testLogger builds the shared logger writing to the test's discard
// stream.
func testLogger(tb testing.TB) *logging.Logger {
	tb.Helper()
	logger, err := logging.New(slog.LevelInfo, io.Discard)
	if err != nil {
		tb.Fatalf("logger: %v", err)
	}
	return logger
}

// allowDecider is the authorization stand-in: every question answers from
// one injected policy, so the suite exercises the lifecycle engine while
// the identity engine's own behavior stays the identity suite's tested
// surface.
type allowDecider struct{}

// Decide answers the owner rule for every question the objectstore asks.
func (d *allowDecider) Decide(_ context.Context, _ identity.Request) (identity.Decision, error) {
	return identity.Decision{Allow: true, Reason: identity.ReasonOwnerRule}, nil
}

// engineFixture is one wired engine: the pool over the full approved
// migration list, the real objectstore service over the memory provider
// and the PostgreSQL metadata store, the PostgreSQL lifecycle store, and
// the datalifecycle service with the sink wired — the composition root's
// own graph at test scale.
type engineFixture struct {
	pool    *persistence.Pool
	store   Store
	objects *objectstore.Service
	service *Service
	sec     identity.SecurityContext
	ctx     context.Context
}

// newEngineFixture builds the wired graph on a fresh non-superuser
// database. Kind registration stays the owning stage's surface, so the
// fixture drives the lifecycle seams directly: the commit facts, the
// lineage duty and the fan-out seed — exactly the calls the objectstore
// and the producers make.
func newEngineFixture(tb testing.TB) *engineFixture {
	tb.Helper()
	poolScope, serviceScope := testScopes(tb, createTestDatabase(tb))
	logger := testLogger(tb)
	// The approved history, merged the way the composition root merges it:
	// every owner's steps sorted into one version-ascending list.
	merged := append(jobs.Migrations(), scheduler.Migrations()...)
	merged = append(merged, identity.Migrations()...)
	merged = append(merged, objectstore.Migrations()...)
	merged = append(merged, Migrations()...)
	slices.SortFunc(merged, func(a, b persistence.Migration) int {
		return cmp.Compare(a.Version, b.Version)
	})
	pool, err := persistence.New(poolSettings(), poolScope, logger, merged)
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
	clock := func() time.Time { return time.Now().UTC() }
	objects, err := objectstore.New(objectstore.Settings{
		Provider:               objectstore.ProviderMemory,
		MaxObjectBytes:         1 << 20,
		MultipartThresholdByte: 512 << 10,
		MultipartPartBytes:     256 << 10,
		PresignTTL:             time.Minute,
		StagingTTL:             time.Hour,
		Quotas: objectstore.QuotaSettings{
			MaxBytes:             10 << 20,
			MaxObjects:           100,
			MaxVersionsPerObject: 10,
		},
		AuditSampleRate: 1,
	}, serviceScope, logger, pool, &allowDecider{},
		metricnoop.NewMeterProvider().Meter("waxprep-test"), clock)
	if err != nil {
		tb.Fatalf("construct objectstore: %v", err)
	}
	if err := objects.Start(context.Background()); err != nil {
		tb.Fatalf("start objectstore: %v", err)
	}
	tb.Cleanup(func() { _ = objects.Stop(context.Background()) })
	lifecycleStore, err := NewPostgresStore(pool)
	if err != nil {
		tb.Fatalf("construct lifecycle store: %v", err)
	}
	settings := Settings{
		SweepInterval:         time.Minute,
		SweepBatch:            16,
		ArchivalThresholdDays: 90,
		EventLogFloorDays:     90,
		StagingGrace:          time.Hour,
		DrillInterval:         24 * time.Hour,
	}
	if err := settings.Validate(); err != nil {
		tb.Fatalf("settings: %v", err)
	}
	service, err := New(settings, logger, pool, lifecycleStore, &allowDecider{}, objects,
		metricnoop.NewMeterProvider().Meter("waxprep-test"), clock)
	if err != nil {
		tb.Fatalf("construct lifecycle service: %v", err)
	}
	if err := service.Start(context.Background()); err != nil {
		tb.Fatalf("start lifecycle service: %v", err)
	}
	tb.Cleanup(func() { _ = service.Stop(context.Background()) })
	objects.SetSink(service)
	sec, err := identity.NewServiceContext(identity.NewPrincipalID(), identity.PlatformTenantID)
	if err != nil {
		tb.Fatalf("service context: %v", err)
	}
	return &engineFixture{
		pool:    pool,
		store:   lifecycleStore,
		objects: objects,
		service: service,
		sec:     sec,
		ctx:     identity.WithContext(context.Background(), sec),
	}
}

// commit runs fn inside one stamped transaction on the fixture's pool and
// fails the test when it errors: the shape the engine's own commit paths
// use.
func (f *engineFixture) commit(tb testing.TB, fn func(ctx context.Context, r persistence.Runner) error) {
	tb.Helper()
	if err := f.pool.WithRunnerTx(f.ctx, fn); err != nil {
		tb.Fatalf("transaction: %v", err)
	}
}

// testKind is the suite's kind slug; testRole is the anchor role, both
// shaped to their grammars.
const (
	testKind = "note.general"
	testRole = "note.primary"
)

// anchor builds one complete attachment record for the commit facts.
func anchor(tb testing.TB, object objectstore.ObjectID, role string, detached bool) objectstore.Attachment {
	tb.Helper()
	out := objectstore.Attachment{
		ID:         objectstore.NewAttachmentID(),
		Tenant:     identity.PlatformTenantID,
		AnchorKind: objectstore.AnchorPrincipal,
		AnchorRef:  [16]byte{1, 2, 3, 4},
		Object:     object,
		Role:       objectstore.AttachmentRole(role),
		Visibility: objectstore.VisibilityPrivate,
		Binder:     identity.NewPrincipalID(),
		BoundAt:    time.Now().UTC(),
	}
	if detached {
		out.IsDetached = true
		out.DetachedAt = out.BoundAt
		out.DetachReason = "superseded"
	}
	return out
}

// commitFact builds one complete commit fact for the given object.
func commitFact(object objectstore.ObjectID, anchors []objectstore.Attachment) objectstore.CommitFact {
	return objectstore.CommitFact{
		Tenant:      identity.PlatformTenantID,
		Object:      object,
		Version:     1,
		Kind:        testKind,
		Owner:       identity.NewPrincipalID(),
		Reason:      objectstore.ReasonInitial,
		Actor:       identity.NewPrincipalID(),
		Basis:       identity.ReasonOwnerRule,
		Anchors:     anchors,
		Correlation: "engine-test",
		CommittedAt: time.Now().UTC(),
	}
}

// policyDocument builds one well-formed policy document naming its rule.
func policyDocument(name string) []byte {
	return []byte(`{"v":1,"policy":"` + name + `","states":{"on_commit":"active"},"transitions":[],"retention":{"class":"standard","floor_days":90},"verify_reads":"full"}`)
}

// insertPolicy writes one active policy version through the store.
func (f *engineFixture) insertPolicy(tb testing.TB, shape PolicyAppliesShape, value string) PolicyID {
	tb.Helper()
	rec := PolicyRecord{
		PolicyID:      NewPolicyID(),
		Version:       1,
		AppliesShape:  shape,
		AppliesValue:  value,
		Document:      policyDocument(fmt.Sprintf("%s-%s", shape, value)),
		EffectiveFrom: time.Now().UTC().Add(-time.Hour),
		State:         PolicyActive,
		CreatedBy:     f.sec.Principal(),
		CreatedAt:     time.Now().UTC(),
	}
	f.commit(tb, func(ctx context.Context, r persistence.Runner) error {
		_, err := f.store.InsertPolicy(ctx, r, rec)
		return err
	})
	return rec.PolicyID
}

// eventsOf replays one object's events through the store.
func (f *engineFixture) eventsOf(tb testing.TB, object objectstore.ObjectID) []EventRecord {
	tb.Helper()
	out, err := f.store.EventsByObject(f.ctx, identity.PlatformTenantID, object, 0, 100)
	if err != nil {
		tb.Fatalf("replay events: %v", err)
	}
	return out
}

// lifecycleOf reads one object's transition history through the store.
func (f *engineFixture) lifecycleOf(tb testing.TB, object objectstore.ObjectID) []LifecycleRecord {
	tb.Helper()
	out, err := f.store.RecordsByObject(f.ctx, identity.PlatformTenantID, object)
	if err != nil {
		tb.Fatalf("read lifecycle records: %v", err)
	}
	return out
}

// TestOnCommitSeamAppliesThePolicyAndAppendsSequencedEvents proves the
// commit seam: one fact with one live anchor inserts the lifecycle record
// under the seeded system-default policy and appends the object.committed
// and attachment.bound events whose per-object sequence the store assigns
// inside the append's own transaction — the second event of the same
// transaction continues the count.
func TestOnCommitSeamAppliesThePolicyAndAppendsSequencedEvents(t *testing.T) {
	f := newEngineFixture(t)
	object := objectstore.NewObjectID()
	live := anchor(t, object, testRole, false)
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnCommit(ctx, r, commitFact(object, []objectstore.Attachment{live}))
	})
	records := f.lifecycleOf(t, object)
	if len(records) != 1 {
		t.Fatalf("the commit must insert exactly one lifecycle record, got %d", len(records))
	}
	if records[0].State != objectstore.ObjectActive {
		t.Fatalf("the seeded system default assigns the active state, got %s", records[0].State)
	}
	seeded, err := ParsePolicyID("0193d2c6-0000-7000-8000-000000000007")
	if err != nil {
		t.Fatalf("the seeded policy identifier must parse: %v", err)
	}
	if records[0].PolicyRef != seeded {
		t.Fatalf("the commit must resolve the seeded system default, got %s", records[0].PolicyRef)
	}
	events := f.eventsOf(t, object)
	if len(events) != 2 {
		t.Fatalf("the commit must append the committed event and the one bound anchor's event, got %d", len(events))
	}
	if events[0].Seq != 1 || events[0].Type != EventObjectCommitted {
		t.Fatalf("the first event must be the committed event on sequence one: %+v", events[0])
	}
	if events[1].Seq != 2 || events[1].Type != EventAttachmentBound {
		t.Fatalf("the second event must be the anchor's bound event on sequence two: %+v", events[1])
	}
}

// TestPolicyResolutionConsultsLiveAnchorsBeforeKind proves the resolution
// order and the live-binding rule through the commit seam: a live anchor
// carrying the role resolves the anchor-role policy ahead of the kind
// policy, a detached anchor with the same role does not govern, and an
// anchorless object falls to the kind stage.
func TestPolicyResolutionConsultsLiveAnchorsBeforeKind(t *testing.T) {
	f := newEngineFixture(t)
	kindPolicy := f.insertPolicy(t, AppliesKind, testKind)
	rolePolicy := f.insertPolicy(t, AppliesAnchorRole, testRole)

	withLive := objectstore.NewObjectID()
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnCommit(ctx, r, commitFact(withLive, []objectstore.Attachment{anchor(t, withLive, testRole, false)}))
	})
	if records := f.lifecycleOf(t, withLive); len(records) != 1 || records[0].PolicyRef != rolePolicy {
		t.Fatalf("a live anchor must resolve the anchor-role policy ahead of the kind policy: %+v", records)
	}

	withDetached := objectstore.NewObjectID()
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnCommit(ctx, r, commitFact(withDetached, []objectstore.Attachment{anchor(t, withDetached, testRole, true)}))
	})
	if records := f.lifecycleOf(t, withDetached); len(records) != 1 || records[0].PolicyRef != kindPolicy {
		t.Fatalf("a detached anchor is history and must not govern: %+v", records)
	}

	anchorless := objectstore.NewObjectID()
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnCommit(ctx, r, commitFact(anchorless, nil))
	})
	if records := f.lifecycleOf(t, anchorless); len(records) != 1 || records[0].PolicyRef != kindPolicy {
		t.Fatalf("an anchorless object must resolve the kind policy: %+v", records)
	}
}

// TestRecordLineageDutyAppendsTheContinuingSequence proves the lineage
// duty: one declared edge lands with its event continuing the object's
// per-object sequence behind the commit's own events.
func TestRecordLineageDutyAppendsTheContinuingSequence(t *testing.T) {
	f := newEngineFixture(t)
	derived := objectstore.NewObjectID()
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnCommit(ctx, r, commitFact(derived, nil))
	})
	input := objectstore.NewObjectID()
	var inserted LineageRecord
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		edge, err := f.service.RecordLineage(f.ctx, r, lineageInput{
			Tenant:         identity.PlatformTenantID,
			DerivedObject:  derived,
			DerivedVersion: 1,
			InputObject:    input,
			InputVersion:   3,
			BindingMode:    BindingPinned,
			TransformKind:  "note.transform",
			TransformRun:   "run-1",
		})
		inserted = edge
		return err
	})
	if inserted.InputObject != input || inserted.InputVersion != 3 || inserted.BindingMode != BindingPinned {
		t.Fatalf("the edge must land as declared: %+v", inserted)
	}
	edges, err := f.store.LiveEdgesByInput(f.ctx, identity.PlatformTenantID, input)
	if err != nil || len(edges) != 1 || edges[0].ID != inserted.ID {
		t.Fatalf("the edge must be the input's one live edge: %v %+v", err, edges)
	}
	events := f.eventsOf(t, derived)
	if len(events) != 2 || events[1].Type != EventLineageRecorded || events[1].Seq != 2 {
		t.Fatalf("the lineage duty must append its event behind the committed event: %+v", events)
	}
}

// TestQuotaRefusalAndIntegrityFactsRideTheSingleSequence proves the
// tenant-level audit facts: the quota refusal and the passed integrity
// outcome both ride the single sequence value with no object, and the
// passed outcome stops before any quarantine or fan-out.
func TestQuotaRefusalAndIntegrityFactsRideTheSingleSequence(t *testing.T) {
	f := newEngineFixture(t)
	if err := f.service.OnQuotaRefused(f.ctx, objectstore.QuotaFact{
		Tenant: identity.PlatformTenantID, Owner: identity.NewPrincipalID(),
		DeclaredSize: 1 << 20, RefusedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("quota refusal: %v", err)
	}
	quotas, err := f.store.EventsByType(f.ctx, identity.PlatformTenantID, EventQuotaExceeded, EventID{}, 10)
	if err != nil || len(quotas) != 1 {
		t.Fatalf("the quota refusal must land exactly once: %v %+v", err, quotas)
	}
	if !quotas[0].Object.IsZero() || quotas[0].Seq != 1 {
		t.Fatalf("the quota refusal rides the single sequence value with no object: %+v", quotas[0])
	}
	blob := objectstore.BlobRef{Tenant: identity.PlatformTenantID, Algorithm: objectstore.AlgorithmSHA256}
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnIntegrity(f.ctx, r, objectstore.IntegrityFact{
			Tenant: identity.PlatformTenantID, Blob: blob, CheckType: "audit",
			Outcome: objectstore.OutcomePassed, Checker: f.sec.Principal(), CheckedAt: time.Now().UTC(),
		})
	})
	verified, err := f.store.EventsByType(f.ctx, identity.PlatformTenantID, EventIntegrityVerified, EventID{}, 10)
	if err != nil || len(verified) != 1 {
		t.Fatalf("the passed outcome must record exactly one verified rollup: %v %+v", err, verified)
	}
	if !verified[0].Object.IsZero() || verified[0].Seq != 1 {
		t.Fatalf("the integrity rollup rides the single sequence value with no object: %+v", verified[0])
	}
}

// TestIntegrityFanOutWalksTheCitingObjectsLiveEdges proves the
// propagation contract's mechanical fan-out: a citing object with one
// live input edge carries exactly one derivation.invalidated event for
// the derivation it names, a closed edge carries none, and an object with
// no downstream edges fans out to nothing.
func TestIntegrityFanOutWalksTheCitingObjectsLiveEdges(t *testing.T) {
	f := newEngineFixture(t)
	derived := objectstore.NewObjectID()
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.OnCommit(ctx, r, commitFact(derived, nil))
	})
	citing := objectstore.NewObjectID()
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		_, err := f.service.RecordLineage(f.ctx, r, lineageInput{
			Tenant:        identity.PlatformTenantID,
			DerivedObject: derived, DerivedVersion: 1,
			InputObject: citing, InputVersion: 1,
			BindingMode: BindingPinned, TransformKind: "note.transform", TransformRun: "run-2",
		})
		return err
	})
	// A second derivation off the same citing object, then that edge
	// closed: the closed edge is history, so the fan-out must skip it —
	// only the live edge invalidates.
	otherDerived := objectstore.NewObjectID()
	var otherEdge LineageRecord
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		edge, err := f.service.RecordLineage(f.ctx, r, lineageInput{
			Tenant:        identity.PlatformTenantID,
			DerivedObject: otherDerived, DerivedVersion: 1,
			InputObject: citing, InputVersion: 0,
			BindingMode: BindingLatest, TransformKind: "note.transform", TransformRun: "run-3",
		})
		otherEdge = edge
		return err
	})
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.store.CloseEdge(f.ctx, r, identity.PlatformTenantID, otherEdge.ID, time.Now().UTC())
	})
	at := time.Now().UTC()
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.fanOutInvalidations(f.ctx, r, identity.PlatformTenantID, []objectstore.ObjectID{citing}, at)
	})
	first := f.eventsOf(t, derived)
	invalidations := 0
	for _, event := range first {
		if event.Type == EventDerivationInvalidated {
			invalidations++
		}
	}
	if invalidations != 1 {
		t.Fatalf("the live edge must carry exactly one invalidation, got %d: %+v", invalidations, first)
	}
	second := f.eventsOf(t, otherDerived)
	otherInvalidations := 0
	for _, event := range second {
		if event.Type == EventDerivationInvalidated {
			otherInvalidations++
		}
	}
	if otherInvalidations != 0 {
		t.Fatalf("the closed edge is history and must carry no invalidation, got %d: %+v", otherInvalidations, second)
	}
	// An object with no downstream edges fans out to nothing and errors on
	// nobody.
	quiet := objectstore.NewObjectID()
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		return f.service.fanOutInvalidations(f.ctx, r, identity.PlatformTenantID, []objectstore.ObjectID{quiet}, at)
	})
	if events := f.eventsOf(t, quiet); len(events) != 0 {
		t.Fatalf("an object with no downstream edges must fan out to nothing: %+v", events)
	}
}

// TestRunSweepLeavesAnOrphanRecordDue proves the sweep's tolerance: a
// lifecycle record whose object the objectstore never held is skipped —
// its decision-input read fails, the record stays due for the next pass —
// and the sweep neither errors nor transitions anything.
func TestRunSweepLeavesAnOrphanRecordDue(t *testing.T) {
	f := newEngineFixture(t)
	orphan := objectstore.NewObjectID()
	at := time.Now().UTC().Add(-48 * time.Hour)
	seeded, err := ParsePolicyID("0193d2c6-0000-7000-8000-000000000007")
	if err != nil {
		t.Fatalf("the seeded policy identifier must parse: %v", err)
	}
	f.commit(t, func(ctx context.Context, r persistence.Runner) error {
		_, err := f.store.InsertLifecycleRecord(f.ctx, r, LifecycleRecord{
			ID: NewLifecycleRecordID(), Tenant: identity.PlatformTenantID, Object: orphan,
			State: objectstore.ObjectActive, EnteredAt: at, TriggerKind: TriggerPolicy,
			TriggerRef: "engine-test", TriggerRule: "system-default",
			PolicyRef: seeded, PolicyVersion: 1,
		})
		return err
	})
	applied, err := f.service.RunSweep(f.ctx, identity.PlatformTenantID, 16)
	if err != nil {
		t.Fatalf("the sweep must tolerate an orphan record: %v", err)
	}
	if applied != 0 {
		t.Fatalf("the sweep must apply nothing for an orphan record, applied %d", applied)
	}
	if records := f.lifecycleOf(t, orphan); len(records) != 1 || records[0].State != objectstore.ObjectActive {
		t.Fatalf("the orphan record must stay due exactly as it was: %+v", records)
	}
}
