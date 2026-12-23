// The translation tests prove the database error table both ways: unit
// tests drive every recognised SQLSTATE through fabricated server errors,
// and the real-database tests provoke the load-bearing classes on a live
// PostgreSQL service — a uniqueness violation, a declared check rule and a
// two-session row-lock deadlock — so the mapping is not trusted on paper
// alone.

package persistence

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// sqlStateCase is one row of the translation table's unit proof.
type sqlStateCase struct {
	name     string
	code     string
	wantCode string
	category faults.Category
	advice   faults.RetryAdvice
}

// translationTable is every SQLSTATE the translation recognises, with the
// fault identity each must produce. The unrecognised default is exercised
// separately: it must stay unclassified rather than guessed.
var translationTable = []sqlStateCase{
	{name: "unique violation", code: sqlStateUniqueViolation, wantCode: codeDuplicate, category: faults.CategoryValidation, advice: faults.RetryNever},
	{name: "check violation", code: sqlStateCheckViolation, wantCode: codeIntegrity, category: faults.CategoryValidation, advice: faults.RetryNever},
	{name: "not-null violation", code: sqlStateNotNullViolation, wantCode: codeIntegrity, category: faults.CategoryValidation, advice: faults.RetryNever},
	{name: "foreign-key violation", code: sqlStateForeignKeyViolation, wantCode: codeIntegrity, category: faults.CategoryValidation, advice: faults.RetryNever},
	{name: "datatype mismatch", code: sqlStateDatatypeMismatch, wantCode: codeIntegrity, category: faults.CategoryValidation, advice: faults.RetryNever},
	{name: "invalid text representation", code: sqlStateInvalidTextRepr, wantCode: codeIntegrity, category: faults.CategoryValidation, advice: faults.RetryNever},
	{name: "numeric value out of range", code: sqlStateNumericValueOutOfRange, wantCode: codeIntegrity, category: faults.CategoryValidation, advice: faults.RetryNever},
	{name: "deadlock detected", code: sqlStateDeadlockDetected, wantCode: codeCollision, category: faults.CategoryDependency, advice: faults.RetryPossible},
	{name: "serialization failure", code: sqlStateSerializationFailure, wantCode: codeCollision, category: faults.CategoryDependency, advice: faults.RetryPossible},
	{name: "lock not available", code: sqlStateLockNotAvailable, wantCode: codeContention, category: faults.CategoryDependency, advice: faults.RetryPossible},
	{name: "query cancelled", code: sqlStateQueryCancelled, wantCode: codeQueryTimeout, category: faults.CategoryTimeout, advice: faults.RetryPossible},
	{name: "too many connections", code: sqlStateTooManyConnections, wantCode: codeCapacity, category: faults.CategoryResource, advice: faults.RetryPossible},
	{name: "disk full", code: sqlStateDiskFull, wantCode: codeCapacity, category: faults.CategoryResource, advice: faults.RetryPossible},
	{name: "out of shared memory", code: sqlStateOutOfSharedMemory, wantCode: codeCapacity, category: faults.CategoryResource, advice: faults.RetryPossible},
	{name: "configuration limit exceeded", code: sqlStateConfigurationLimit, wantCode: codeCapacity, category: faults.CategoryResource, advice: faults.RetryPossible},
	{name: "connection exception", code: sqlStateConnectionException, wantCode: codeUnknownEffect, category: faults.CategoryDependency, advice: faults.RetryUnknown},
	{name: "connection does not exist", code: sqlStateConnectionDoesNotExist, wantCode: codeUnknownEffect, category: faults.CategoryDependency, advice: faults.RetryUnknown},
	{name: "connection failure", code: sqlStateConnectionFailure, wantCode: codeUnknownEffect, category: faults.CategoryDependency, advice: faults.RetryUnknown},
	{name: "admin shutdown", code: sqlStateAdminShutdown, wantCode: codeUnknownEffect, category: faults.CategoryDependency, advice: faults.RetryUnknown},
	{name: "crash shutdown", code: sqlStateCrashShutdown, wantCode: codeUnknownEffect, category: faults.CategoryDependency, advice: faults.RetryUnknown},
	{name: "cannot connect now", code: sqlStateCannotConnectNow, wantCode: codeUnknownEffect, category: faults.CategoryDependency, advice: faults.RetryUnknown},
}

// TestTranslateSQLStateTable drives every recognised SQLSTATE through the
// translation and proves the fault identity it produces: code, category
// and retry advice, with the privacy rule asserted alongside — the fault's
// rendered text must not quote the server's message.
func TestTranslateSQLStateTable(t *testing.T) {
	const serverMessage = "SCRAMBLED OPERATIONAL DETAIL with a 'quoted value'"
	for _, tc := range translationTable {
		t.Run(tc.name, func(t *testing.T) {
			pgErr := &pgconn.PgError{Severity: "ERROR", Code: tc.code, Message: serverMessage}
			translated := Translate(pgErr)
			fault, ok := translated.(*faults.Fault)
			if !ok {
				t.Fatalf("a recognised SQLSTATE must translate into a fault, got %T", translated)
			}
			if fault.Code() != tc.wantCode {
				t.Fatalf("code: want %s, got %s", tc.wantCode, fault.Code())
			}
			if fault.Category() != tc.category {
				t.Fatalf("category: want %s, got %s", tc.category, fault.Category())
			}
			if fault.Advice() != tc.advice {
				t.Fatalf("advice: want %s, got %s", tc.advice, fault.Advice())
			}
			if got := fault.Error(); containsText(got, serverMessage) {
				t.Fatalf("the fault's rendered text must never quote the database message, got %q", got)
			}
			if !errors.Is(translated, pgErr) {
				t.Fatalf("the server error must stay reachable through the chain")
			}
		})
	}
}

// TestTranslateLeavesUnrecognisedAndPrefabricatedAlone proves the
// fail-closed arms: an unrecognised SQLSTATE, an already-classified fault,
// the caller's context cancellation and nil all return unchanged, so
// nothing is relabelled or invented.
func TestTranslateLeavesUnrecognisedAndPrefabricatedAlone(t *testing.T) {
	unknownState := &pgconn.PgError{Severity: "ERROR", Code: "XX999", Message: "unrecognised"}
	if got := Translate(unknownState); got != error(unknownState) {
		t.Fatalf("an unrecognised SQLSTATE must pass through unchanged, got %v", got)
	}
	classified := faults.New(faults.CategoryInternal, "PERSIST-ALREADY-CLASSIFIED", "prefabricated")
	if got := Translate(classified); got != error(classified) {
		t.Fatalf("an already-classified fault must pass through unchanged, got %v", got)
	}
	cancelled := context.Canceled
	if got := Translate(cancelled); got != error(cancelled) {
		t.Fatalf("the caller's cancellation must pass through unchanged, got %v", got)
	}
	if got := Translate(nil); got != nil {
		t.Fatalf("nil must stay nil, got %v", got)
	}
}

// retryableLoss is a connection loss that provably happened before any
// bytes reached the server: it implements the SafeToRetry contract the
// driver's own errors use.
type retryableLoss struct{}

func (retryableLoss) Error() string     { return "transport failed before sending" }
func (retryableLoss) SafeToRetry() bool { return true }
func (retryableLoss) Timeout() bool     { return false }
func (retryableLoss) Temporary() bool   { return true }

// netLoss is a connection loss with no retry evidence at all: a plain
// network error, the shape a broken TCP connection produces mid-statement.
type netLoss struct{}

func (netLoss) Error() string   { return "connection reset" }
func (netLoss) Timeout() bool   { return false }
func (netLoss) Temporary() bool { return false }

// TestTranslateConnectionLossSplit proves the one distinction the design
// insists on: a loss provably before the send is unavailability with
// retry-possible advice, while a loss with no such proof is an unknown
// outcome that only an idempotent operation may repeat.
func TestTranslateConnectionLossSplit(t *testing.T) {
	preSend := Translate(retryableLoss{})
	fault, ok := preSend.(*faults.Fault)
	if !ok {
		t.Fatalf("a pre-send loss must translate into a fault, got %T", preSend)
	}
	if fault.Code() != codeUnavailable {
		t.Fatalf("pre-send loss code: want %s, got %s", codeUnavailable, fault.Code())
	}
	if fault.Advice() != faults.RetryPossible {
		t.Fatalf("pre-send loss advice: want possible, got %s", fault.Advice())
	}

	midStatement := Translate(netLoss{})
	fault, ok = midStatement.(*faults.Fault)
	if !ok {
		t.Fatalf("a mid-statement loss must translate into a fault, got %T", midStatement)
	}
	if fault.Code() != codeUnknownEffect {
		t.Fatalf("mid-statement loss code: want %s, got %s", codeUnknownEffect, fault.Code())
	}
	if fault.Advice() != faults.RetryUnknown {
		t.Fatalf("mid-statement loss advice: want unknown, got %s", fault.Advice())
	}
}

// TestTranslateRealDatabaseClasses provokes the load-bearing classes on a
// live PostgreSQL service: a uniqueness violation and a check violation
// through the pool's own Exec, and a two-session row-lock deadlock through
// the transaction runner, so the table is proven against the server's
// actual error reporting rather than fabricated objects alone.
func TestTranslateRealDatabaseClasses(t *testing.T) {
	dsn := createTestDatabase(t)
	pool, err := New(testSettings(), testScope(t, dsn), testLogger(t), conflictMigrations())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := pool.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := pool.Stop(ctx); err != nil {
			t.Errorf("stop: %v", err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if _, err := pool.Exec(ctx, "INSERT INTO conflict_probe (key) VALUES ($1)", "alpha"); err != nil {
		t.Fatalf("seed insert: %v", err)
	}

	// Uniqueness: the same key twice must arrive as PERSIST-DUPLICATE,
	// already translated by the pool's own statement surface.
	_, err = pool.Exec(ctx, "INSERT INTO conflict_probe (key) VALUES ($1)", "alpha")
	if err == nil {
		t.Fatalf("the duplicate insert must fail")
	}
	assertFault(t, err, codeDuplicate, faults.CategoryValidation)

	// A declared check rule: the impossible value must arrive as
	// PERSIST-INTEGRITY.
	_, err = pool.Exec(ctx, "INSERT INTO conflict_probe (key) VALUES ($1)", "impossible")
	if err == nil {
		t.Fatalf("the check-violating insert must fail")
	}
	assertFault(t, err, codeIntegrity, faults.CategoryValidation)

	// A deadlock: two sessions each hold one row lock and then reach for
	// the other's row. The server breaks the cycle and one session's
	// statement fails with the deadlock SQLSTATE, which must translate to
	// PERSIST-COLLISION with whole-transaction retry advice.
	if _, err := pool.Exec(ctx, "INSERT INTO conflict_probe (key) VALUES ($1), ($2)", "deadlock-a", "deadlock-b"); err != nil {
		t.Fatalf("seed deadlock rows: %v", err)
	}
	err = pool.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		peer, peerErr := pgx.Connect(ctx, dsn)
		if peerErr != nil {
			return peerErr
		}
		defer peer.Close(context.Background())
		if _, peerErr = peer.Exec(ctx, "UPDATE conflict_probe SET bound = 1 WHERE key = 'deadlock-b'"); peerErr != nil {
			return peerErr
		}
		peerTx, peerErr := peer.Begin(ctx)
		if peerErr != nil {
			return peerErr
		}
		defer peerTx.Rollback(context.Background())
		if _, peerErr = peerTx.Exec(ctx, "UPDATE conflict_probe SET bound = 2 WHERE key = 'deadlock-b'"); peerErr != nil {
			return peerErr
		}
		if _, err := tx.Exec(ctx, "UPDATE conflict_probe SET bound = 1 WHERE key = 'deadlock-a'"); err != nil {
			return err
		}
		// Both rows are now locked by their owners; each reaches for the
		// other's row and the cycle forms.
		peerDone := make(chan error, 1)
		go func() {
			_, err := peerTx.Exec(ctx, "UPDATE conflict_probe SET bound = 2 WHERE key = 'deadlock-a'")
			peerDone <- err
		}()
		time.Sleep(150 * time.Millisecond)
		_, err := tx.Exec(ctx, "UPDATE conflict_probe SET bound = 1 WHERE key = 'deadlock-b'")
		if err == nil {
			// This session won the race; the peer is the victim.
			err = <-peerDone
		} else {
			<-peerDone
		}
		return err
	})
	if err == nil {
		t.Fatalf("the deadlock dance must fail one session")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the dance must fail on a database error, not the budget")
	}
	err = Translate(err)
	var fault *faults.Fault
	if !errors.As(err, &fault) {
		t.Fatalf("the deadlock failure must carry a fault, got %T: %v", err, err)
	}
	if fault.Code() != codeCollision {
		t.Fatalf("deadlock code: want %s, got %s (%s)", codeCollision, fault.Code(), fault.Error())
	}
	if fault.Advice() != faults.RetryPossible {
		t.Fatalf("deadlock advice: want possible, got %s", fault.Advice())
	}
}

// assertFault proves err is a fault with the wanted identity.
func assertFault(t *testing.T, err error, wantCode string, wantCategory faults.Category) {
	t.Helper()
	var fault *faults.Fault
	if !errors.As(err, &fault) {
		t.Fatalf("error must carry a fault, got %T: %v", err, err)
	}
	if fault.Code() != wantCode {
		t.Fatalf("code: want %s, got %s", wantCode, fault.Code())
	}
	if fault.Category() != wantCategory {
		t.Fatalf("category: want %s, got %s", wantCategory, fault.Category())
	}
}

// conflictMigrations is the probe schema the class proofs run against.
func conflictMigrations() []Migration {
	return []Migration{
		{
			Version:       1,
			Name:          "translation-probe-v1",
			Owner:         ownerTests,
			Compatibility: CompatibilityCompatible,
			SQL: `CREATE TABLE conflict_probe (
    key text NOT NULL,
    bound integer NOT NULL DEFAULT 0,
    UNIQUE (key),
    CHECK (key <> 'impossible' OR bound > 0)
)`,
		},
	}
}

// containsText is the substring probe for the privacy assertions.
func containsText(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
