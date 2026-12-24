package persistence

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestStampValidateBranches proves the stamp's validation refuses every
// incomplete shape and accepts the complete one.
func TestStampValidateBranches(t *testing.T) {
	valid := Stamp{
		TenantID:    "0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c",
		PrincipalID: "0193d2c6-0000-7000-8000-000000000001",
		ActorKind:   "service",
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("a complete stamp must validate: %v", err)
	}
	invalid := []Stamp{
		{},
		{TenantID: "not-a-uuid", PrincipalID: "0193d2c6-0000-7000-8000-000000000001", ActorKind: "service"},
		{TenantID: "", PrincipalID: "0193d2c6-0000-7000-8000-000000000001", ActorKind: "service"},
		{TenantID: "0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c", PrincipalID: "0193d2c6-0000-7000-8000-00000000", ActorKind: "service"},
		{TenantID: "0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c", PrincipalID: "0193d2c6-0000-7000-8000-000000000001"},
	}
	for i, stamp := range invalid {
		if err := stamp.Validate(); err == nil {
			t.Errorf("stamp %d must be refused: %+v", i, stamp)
		}
	}
}

// TestStampContextRoundTrip proves the stamp rides the context and comes
// back unchanged, and that an unstamped context reports absence.
func TestStampContextRoundTrip(t *testing.T) {
	ctx := context.Background()
	if _, ok := StampFrom(ctx); ok {
		t.Fatal("a bare context must report no stamp")
	}
	stamp := Stamp{TenantID: "0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c", PrincipalID: "0193d2c6-0000-7000-8000-000000000001", ActorKind: "service"}
	stamped := WithStamp(ctx, stamp)
	loaded, ok := StampFrom(stamped)
	if !ok || loaded != stamp {
		t.Fatalf("the stamp must round-trip through the context: %+v", loaded)
	}
	overridden := WithStamp(stamped, Stamp{TenantID: "0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c", PrincipalID: "0193d2c6-0000-7000-8000-000000000002", ActorKind: "worker"})
	again, _ := StampFrom(overridden)
	if again.PrincipalID == stamp.PrincipalID {
		t.Fatal("a second attach must replace the first")
	}
}

// TestWithStampedTxFailsClosedWithoutAStamp proves the choke point refuses
// to open a stamped transaction without one: a business transaction without
// an identity is a configuration fault, never a fallback to full access.
func TestWithStampedTxFailsClosedWithoutAStamp(t *testing.T) {
	pool := newTestPool(t, []Migration{})
	err := pool.WithStampedTx(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
		return nil
	})
	if err == nil {
		t.Fatal("a stamped transaction without a stamp must fail closed")
	}
	if code, ok := codeOf(err); !ok || code != codeNoStamp {
		t.Fatalf("expected %s, got %v", codeNoStamp, err)
	}
	// An invalid stamp attached to the context fails the same way.
	invalid := WithStamp(context.Background(), Stamp{})
	err = pool.WithStampedTx(invalid, func(ctx context.Context, tx pgx.Tx) error {
		return nil
	})
	if err == nil {
		t.Fatal("an invalid stamp must fail the stamped transaction")
	}
}

// TestWithStampedTxRunsTheStampedTransaction proves the stamped path opens,
// stamps and commits: the settings the stamp writes are visible inside the
// transaction and gone after it, which is the entire pool-leak defence.
func TestWithStampedTxRunsTheStampedTransaction(t *testing.T) {
	pool := newTestPool(t, []Migration{})
	stamp := Stamp{TenantID: "0193d2c5-8f1a-7a4e-9b6c-1d2e3f4a5b6c", PrincipalID: "0193d2c6-0000-7000-8000-000000000001", ActorKind: "service"}
	ctx := WithStamp(context.Background(), stamp)
	var tenant, principal, kind string
	err := pool.WithStampedTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT current_setting('wax.tenant_id', true)").Scan(&tenant); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT current_setting('wax.principal_id', true)").Scan(&principal); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT current_setting('wax.actor_kind', true)").Scan(&kind)
	})
	if err != nil {
		t.Fatalf("the stamped transaction failed: %v", err)
	}
	if tenant != stamp.TenantID || principal != stamp.PrincipalID || kind != stamp.ActorKind {
		t.Fatalf("the stamp's settings must be visible inside the transaction: %q %q %q", tenant, principal, kind)
	}
	var survivor string
	err = pool.WithTx(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT current_setting('wax.tenant_id', true)").Scan(&survivor)
	})
	if err != nil {
		t.Fatalf("the unstamped follow-up failed: %v", err)
	}
	if survivor != "" {
		t.Fatalf("the tenant setting must die with its transaction, saw %q", survivor)
	}
}

// codeOf extracts a fault's code.
func codeOf(err error) (string, bool) {
	type coder interface{ Code() string }
	c, ok := err.(coder)
	if !ok {
		return "", false
	}
	return c.Code(), true
}
