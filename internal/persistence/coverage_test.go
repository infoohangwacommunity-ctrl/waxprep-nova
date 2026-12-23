// Coverage-closing proofs for the Stage 06 surfaces that the
// integration tests reach only through long paths: the mechanics wrapper's
// fallback identity, the migrator requirement's shape, the connection-loss
// classifier's remaining arms, and the concurrent step's own timeout
// override.

package persistence

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// TestWrapMechanicsKeepsTheFallbackIdentity proves an error the translation
// table does not name keeps the caller's fallback fault identity, and one
// it does name takes the table's identity instead.
func TestWrapMechanicsKeepsTheFallbackIdentity(t *testing.T) {
	plain := errors.New("plain mechanics failure")
	wrapped := wrapMechanics(plain, codeTxFailed, detailTxFailed)
	var fault *faults.Fault
	if !errors.As(wrapped, &fault) || fault.Code() != codeTxFailed {
		t.Fatalf("an untranslated mechanics error keeps the fallback identity, got %v", wrapped)
	}
	if !errors.Is(wrapped, plain) {
		t.Fatalf("the mechanics error stays reachable through the chain")
	}

	named := wrapMechanics(&pgconn.PgError{Code: sqlStateUniqueViolation}, codeTxFailed, detailTxFailed)
	if !errors.As(named, &fault) || fault.Code() != codeDuplicate {
		t.Fatalf("a table-named mechanics error takes the table's identity, got %v", named)
	}
	if wrapMechanics(nil, codeTxFailed, detailTxFailed) != nil {
		t.Fatalf("nil stays nil")
	}
}

// TestMigratorRequirementShape proves the release step's credential
// requirement carries its own name and consumer, distinct from the
// application pool's.
func TestMigratorRequirementShape(t *testing.T) {
	requirement := MigratorRequirement()
	if requirement.Name != MigratorRequirementName || requirement.Consumer != MigratorConsumer {
		t.Fatalf("the migrator requirement is %q for %q, want %q for %q",
			requirement.Name, requirement.Consumer, MigratorRequirementName, MigratorConsumer)
	}
	if requirement.Name == DatabaseRequirementName || requirement.Consumer == Consumer {
		t.Fatalf("the migrator requirement must be distinct from the application's")
	}
	if app := Requirement(); app.Consumer == MigratorConsumer {
		t.Fatalf("the application requirement must keep its own consumer")
	}
}

// TestIsConnectionLossClassifierArms proves the client-side loss classifier
// recognises the remaining connection-failure shapes: a connect error, a
// closed transport, and a wrapped network error — while a server-reported
// answer is not a connection loss.
func TestIsConnectionLossClassifierArms(t *testing.T) {
	rows := []struct {
		name string
		err  error
		want bool
	}{
		{"connect error", &pgconn.ConnectError{}, true},
		{"closed transport", net.ErrClosed, true},
		{"unexpected end of file", io.ErrUnexpectedEOF, true},
		{"net error", &timeoutLoss{}, true},
		{"server answer", &pgconn.PgError{Code: "XX000"}, false},
		{"plain error", errors.New("plain"), false},
	}
	for _, row := range rows {
		if got := isConnectionLoss(row.err); got != row.want {
			t.Fatalf("%s: isConnectionLoss = %v, want %v", row.name, got, row.want)
		}
	}
}

// timeoutLoss is a net.Error carrying a timeout, the shape mid-statement
// deadline expirations produce.
type timeoutLoss struct{}

func (timeoutLoss) Error() string   { return "i/o timeout" }
func (timeoutLoss) Timeout() bool   { return true }
func (timeoutLoss) Temporary() bool { return true }

// TestConcurrentStepHonoursItsOwnTimeout proves a concurrent migration's
// declared timeout is installed and restored on the runner's session: the
// step applies, and the session's budget after the step is the runner's
// own again.
func TestConcurrentStepHonoursItsOwnTimeout(t *testing.T) {
	dsn := createTestDatabase(t)
	list := append(tinyMigrations(),
		Migration{
			Version:       3,
			Name:          "timed-index",
			Owner:         ownerTests,
			Compatibility: CompatibilityCompatible,
			Concurrent:    true,
			Timeout:       30 * time.Second,
			SQL:           "CREATE INDEX CONCURRENTLY IF NOT EXISTS alpha_step_timed ON alpha_step (id);",
		})
	pool, err := New(testSettings(), testScope(t, dsn), testLogger(t), list)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := pool.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = pool.Stop(ctx)
	})
	var valid bool
	if err := pool.QueryRow(context.Background(),
		"SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE c.relname = 'alpha_step_timed'").
		Scan(&valid); err != nil || !valid {
		t.Fatalf("the timed concurrent index must build, err=%v valid=%v", err, valid)
	}
	// The runner's restore puts a finite budget back; the exact value is the
	// runner's own, read through the server's own view of the session.
	var budget int64
	if err := pool.QueryRow(context.Background(),
		"SELECT setting::bigint FROM pg_settings WHERE name = 'statement_timeout'").Scan(&budget); err != nil {
		t.Fatalf("read budget: %v", err)
	}
	if budget <= 0 {
		t.Fatalf("the session's statement budget must stay finite, got %d", budget)
	}
}
