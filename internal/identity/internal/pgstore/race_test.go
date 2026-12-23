package pgstore

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity/internal/identitymodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// raceIterations is the number of transactions each racing principal runs
// against the shared pool. The published measurement that motivates this
// test saw 193 of 400 requests leak another tenant's rows with the
// session-variable-on-pool approach; this test runs the same shape of load
// through the transaction-local stamp and proves zero cross-seen rows.
const raceIterations = 500

// TestPoolLeakRaceProvesTransactionLocalStamping is the one property that is
// a breach when wrong: two principals, concurrent transactions, thousands of
// round trips through one shared pool, zero rows seen across the tenant
// boundary. The stamp is transaction-local, so it dies with every
// transaction and no later borrower of a pooled connection can inherit
// another principal's identity; this test proves that empirically, under the
// race detector in the nightly suite and without it everywhere else.
func TestPoolLeakRaceProvesTransactionLocalStamping(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx := context.Background()
	service := identitymodel.WithContext(ctx, serviceContext(t))

	// The second tenant arrives through the same stamped path production
	// would use: a service transaction inserts the tenant row (the tenants
	// policies grant service principals), and its principal row follows.
	secondTenant := identitymodel.TenantID{0x22}
	seedStamp := persistence.Stamp{
		TenantID:    identitymodel.PlatformTenantID.String(),
		PrincipalID: serviceContext(t).Principal().String(),
		ActorKind:   string(identitymodel.KindService),
	}
	err = pool.WithTx(persistence.WithStamp(ctx, seedStamp), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO tenants (id, created_at, version) VALUES ($1, $2, 1)",
			secondTenant.String(), now()); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seeding the second tenant: %v", err)
	}

	// One principal row per tenant, created through the store's stamped
	// path: the first in the platform tenant, the second in the new tenant.
	firstPrincipal := newPrincipalRecord(t)
	if _, err := store.CreatePrincipal(service, firstPrincipal); err != nil {
		t.Fatalf("create first principal: %v", err)
	}
	secondStamp := persistence.Stamp{
		TenantID:    secondTenant.String(),
		PrincipalID: identitymodel.NewPrincipalID().String(),
		ActorKind:   string(identitymodel.KindService),
	}
	secondPrincipal := identitymodel.Principal{
		ID:        identitymodel.NewPrincipalID(),
		Kind:      identitymodel.KindStudent,
		Tenant:    secondTenant,
		CreatedAt: now(),
		UpdatedAt: now(),
		Version:   1,
	}
	err = pool.WithTx(persistence.WithStamp(ctx, secondStamp), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			"INSERT INTO principals (id, kind, tenant_id, created_at, updated_at, version) VALUES ($1, $2, $3, $4, $5, $6)",
			secondPrincipal.ID.String(), string(secondPrincipal.Kind), secondPrincipal.Tenant.String(),
			secondPrincipal.CreatedAt, secondPrincipal.UpdatedAt, secondPrincipal.Version)
		return err
	})
	if err != nil {
		t.Fatalf("seeding the second tenant's principal: %v", err)
	}

	// The two racers: each opens transactions stamped with its own tenant,
	// counts the principals it can see, and reads back the stamp's own
	// session variable — any leak across the pooled connections shows up as
	// a wrong count or a wrong setting.
	racers := []struct {
		name  string
		stamp persistence.Stamp
		want  int
	}{
		{name: "platform", stamp: seedStamp, want: 1},
		{name: "second", stamp: secondStamp, want: 1},
	}
	var leaked atomic.Int64
	var wrongSetting atomic.Int64
	var failures atomic.Int64
	var wg sync.WaitGroup
	for _, racer := range racers {
		wg.Add(1)
		go func(racer struct {
			name  string
			stamp persistence.Stamp
			want  int
		}) {
			defer wg.Done()
			stamped := persistence.WithStamp(ctx, racer.stamp)
			for i := 0; i < raceIterations; i++ {
				var count int
				var setting string
				err := pool.WithTx(stamped, func(ctx context.Context, tx pgx.Tx) error {
					if err := tx.QueryRow(ctx, "SELECT count(*) FROM principals").Scan(&count); err != nil {
						return err
					}
					return tx.QueryRow(ctx, "SELECT current_setting('wax.tenant_id', true)").Scan(&setting)
				})
				if err != nil {
					failures.Add(1)
					return
				}
				if count != racer.want {
					leaked.Add(1)
				}
				if setting != racer.stamp.TenantID {
					wrongSetting.Add(1)
				}
			}
		}(racer)
	}
	wg.Wait()

	if failures.Load() != 0 {
		t.Fatalf("%d transactions failed during the race; the pool must hold under concurrent stamped load", failures.Load())
	}
	if leaked.Load() != 0 {
		t.Fatalf("%d transactions saw rows across the tenant boundary: the transaction-local stamp leaked", leaked.Load())
	}
	if wrongSetting.Load() != 0 {
		t.Fatalf("%d transactions read a foreign tenant setting: the stamp is not transaction-local", wrongSetting.Load())
	}
}

// TestStampDiesWithTheTransaction proves the setting cannot outlive the
// transaction that wrote it: the next transaction on the same pool, opened
// without a stamp, sees the setting gone — which is exactly why an
// unstamped business query returns no rows instead of another principal's.
func TestStampDiesWithTheTransaction(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	stamp := persistence.Stamp{
		TenantID:    identitymodel.PlatformTenantID.String(),
		PrincipalID: identitymodel.NewPrincipalID().String(),
		ActorKind:   string(identitymodel.KindService),
	}
	err := pool.WithTx(persistence.WithStamp(ctx, stamp), func(ctx context.Context, tx pgx.Tx) error {
		var setting string
		return tx.QueryRow(ctx, "SELECT current_setting('wax.tenant_id', true)").Scan(&setting)
	})
	if err != nil {
		t.Fatalf("the stamped transaction failed: %v", err)
	}
	// An unstamped transaction on the same pool must see the setting gone:
	// transaction-local means it died with the commit.
	var survived bool
	err = pool.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var setting string
		if err := tx.QueryRow(ctx, "SELECT current_setting('wax.tenant_id', true)").Scan(&setting); err != nil {
			return err
		}
		survived = setting != ""
		return nil
	})
	if err != nil {
		t.Fatalf("the unstamped transaction failed: %v", err)
	}
	if survived {
		t.Fatalf("the tenant setting survived its transaction: the stamp is not transaction-local")
	}
}

// TestWithStampedTxFailsClosed proves the choke point: a transaction that
// must carry a stamp refuses to open without one, with the configuration
// fault, never a fallback to full access.
func TestWithStampedTxFailsClosed(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	err := pool.WithStampedTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return nil
	})
	if err == nil {
		t.Fatal("a stamped transaction without a stamp must fail closed")
	}
	if code, ok := faults.CodeOf(err); !ok || code != "PERSIST-NO-SECURITY-STAMP" {
		t.Fatalf("expected the no-stamp fault, got %v", err)
	}
}

// TestStampRejectsIncompleteValues proves an incomplete stamp is refused
// before any SQL runs: the stamp travels to the database, so it is a
// configuration value, not a best-effort value.
func TestStampRejectsIncompleteValues(t *testing.T) {
	invalid := []persistence.Stamp{
		{TenantID: "not-a-uuid", PrincipalID: identitymodel.NewPrincipalID().String(), ActorKind: "service"},
		{TenantID: identitymodel.PlatformTenantID.String(), PrincipalID: "", ActorKind: "service"},
		{TenantID: identitymodel.PlatformTenantID.String(), PrincipalID: identitymodel.NewPrincipalID().String(), ActorKind: ""},
	}
	for _, stamp := range invalid {
		if err := stamp.Validate(); err == nil {
			t.Errorf("an incomplete stamp must be refused: %+v", stamp)
		}
	}
	valid := persistence.Stamp{
		TenantID:    identitymodel.PlatformTenantID.String(),
		PrincipalID: identitymodel.NewPrincipalID().String(),
		ActorKind:   string(identitymodel.KindService),
	}
	if err := valid.Validate(); err != nil {
		t.Errorf("a complete stamp must validate: %v", err)
	}
	// An incomplete stamp attached to a context must fail the transaction,
	// not degrade into an unstamped one.
	pool := newTestPool(t)
	err := pool.WithTx(persistence.WithStamp(context.Background(), invalid[0]), func(ctx context.Context, tx pgx.Tx) error {
		return nil
	})
	if err == nil {
		t.Fatal("an invalid stamp must fail the transaction")
	}
}
