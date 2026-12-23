// The live connection-loss and failure-class proofs: the classes whose
// translation rows the fabricated-error tests cannot confirm against the
// server's real error reporting are provoked here on a live PostgreSQL
// service — a serialization conflict, a cancelled statement, a backend
// terminated mid-statement, a connect attempt against an unreachable host,
// and a statement attempted on a connection the driver already closed — so
// every load-bearing arm of the translation is proven against the driver's
// actual error shapes, not only against objects shaped like them.

package persistence

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// TestTranslateSerializationFailureOnTheRealService proves the
// whole-transaction retry class against a real serialization conflict: one
// serializable transaction commits an update to a row another serializable
// transaction has already read, and the reader's commit fails with the
// serialization SQLSTATE, which must translate to PERSIST-COLLISION with
// retry-possible advice.
func TestTranslateSerializationFailureOnTheRealService(t *testing.T) {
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

	if _, err := pool.Exec(ctx, "INSERT INTO conflict_probe (key) VALUES ($1)", "serial-a"); err != nil {
		t.Fatalf("seed: %v", err)
	}

	a, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect first session: %v", err)
	}
	defer func() { _ = a.Close(context.Background()) }()
	b, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect second session: %v", err)
	}
	defer func() { _ = b.Close(context.Background()) }()

	// Both sessions open serializable transactions; the second reads the
	// row first, so its snapshot predates the first session's commit.
	if _, err := a.Exec(ctx, "BEGIN ISOLATION LEVEL SERIALIZABLE"); err != nil {
		t.Fatalf("begin first: %v", err)
	}
	if _, err := b.Exec(ctx, "BEGIN ISOLATION LEVEL SERIALIZABLE"); err != nil {
		t.Fatalf("begin second: %v", err)
	}
	if _, err := b.Exec(ctx, "SELECT bound FROM conflict_probe WHERE key = 'serial-a'"); err != nil {
		t.Fatalf("second reads: %v", err)
	}
	if _, err := a.Exec(ctx, "UPDATE conflict_probe SET bound = bound + 1 WHERE key = 'serial-a'"); err != nil {
		t.Fatalf("first writes: %v", err)
	}
	if _, err := a.Exec(ctx, "COMMIT"); err != nil {
		t.Fatalf("first commits: %v", err)
	}
	// The stale serializable write fails — on current servers at the write
	// itself ("could not serialize access due to concurrent update"), on
	// older ones at the commit — with the same serialization SQLSTATE
	// either way, so both arms are accepted.
	if _, writeErr := b.Exec(ctx, "UPDATE conflict_probe SET bound = bound + 1 WHERE key = 'serial-a'"); writeErr != nil {
		err = writeErr
	} else {
		_, err = b.Exec(ctx, "COMMIT")
	}
	if err == nil {
		t.Fatalf("the stale serializable transaction must fail")
	}

	translated := Translate(err)
	var fault *faults.Fault
	if !errors.As(translated, &fault) {
		t.Fatalf("the serialization failure must translate into a fault, got %T: %v", translated, translated)
	}
	if fault.Code() != codeCollision {
		t.Fatalf("serialization code: want %s, got %s (%s)", codeCollision, fault.Code(), fault.Error())
	}
	if fault.Category() != faults.CategoryDependency {
		t.Fatalf("serialization category: want dependency, got %s", fault.Category())
	}
	if fault.Advice() != faults.RetryPossible {
		t.Fatalf("serialization advice: want possible, got %s", fault.Advice())
	}
}

// TestTranslateStatementCancellationOnTheRealService proves the statement
// budget class against a real server-side cancellation: pg_cancel_backend
// ends a running pg_sleep with the cancelled-statement SQLSTATE, which must
// translate to PERSIST-QUERY-TIMEOUT with retry-possible advice.
func TestTranslateStatementCancellationOnTheRealService(t *testing.T) {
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

	victim, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect victim: %v", err)
	}
	defer func() { _ = victim.Close(context.Background()) }()
	var pid int32
	if err := victim.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatalf("read victim pid: %v", err)
	}

	statement := make(chan error, 1)
	go func() {
		_, err := victim.Exec(ctx, "SELECT pg_sleep(5)")
		statement <- err
	}()
	time.Sleep(200 * time.Millisecond)
	if _, err := pool.Exec(ctx, "SELECT pg_cancel_backend($1)", pid); err != nil {
		t.Fatalf("cancel the victim: %v", err)
	}
	err = <-statement
	if err == nil {
		t.Fatalf("the cancelled statement must fail")
	}

	translated := Translate(err)
	var fault *faults.Fault
	if !errors.As(translated, &fault) {
		t.Fatalf("the cancellation must translate into a fault, got %T: %v", translated, translated)
	}
	if fault.Code() != codeQueryTimeout {
		t.Fatalf("cancellation code: want %s, got %s (%s)", codeQueryTimeout, fault.Code(), fault.Error())
	}
	if fault.Category() != faults.CategoryTimeout {
		t.Fatalf("cancellation category: want timeout, got %s", fault.Category())
	}
	if fault.Advice() != faults.RetryPossible {
		t.Fatalf("cancellation advice: want possible, got %s", fault.Advice())
	}
}

// TestTranslateBackendTerminationIsAnUnknownOutcome proves the class the
// design's privacy and retry rules turn on: a statement whose backend is
// terminated while it runs — the statement was in flight, so whether it took
// effect is genuinely unknown — must translate to PERSIST-UNKNOWN-OUTCOME
// with the unknown retry advice, whichever error shape the driver reports
// the broken connection with.
func TestTranslateBackendTerminationIsAnUnknownOutcome(t *testing.T) {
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

	victim, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect victim: %v", err)
	}
	defer func() { _ = victim.Close(context.Background()) }()
	var pid int32
	if err := victim.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatalf("read victim pid: %v", err)
	}

	statement := make(chan error, 1)
	go func() {
		_, err := victim.Exec(ctx, "SELECT pg_sleep(5)")
		statement <- err
	}()
	time.Sleep(200 * time.Millisecond)
	if _, err := pool.Exec(ctx, "SELECT pg_terminate_backend($1)", pid); err != nil {
		t.Fatalf("terminate the victim: %v", err)
	}
	err = <-statement
	if err == nil {
		t.Fatalf("the terminated statement must fail")
	}

	translated := Translate(err)
	var fault *faults.Fault
	if !errors.As(translated, &fault) {
		t.Fatalf("the terminated statement must translate into a fault, got %T: %v", translated, translated)
	}
	if fault.Code() != codeUnknownEffect {
		t.Fatalf("termination code: want %s, got %s (%s)", codeUnknownEffect, fault.Code(), fault.Error())
	}
	if fault.Advice() != faults.RetryUnknown {
		t.Fatalf("termination advice: want unknown, got %s", fault.Advice())
	}
}

// TestTranslateUnreachableHostIsUnavailable proves the pre-send half of the
// connection-loss split against a real connect failure: an unreachable host
// never receives a statement, so the failure is unavailability with
// retry-possible advice, never an unknown outcome.
func TestTranslateUnreachableHostIsUnavailable(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := pgx.Connect(ctx, "postgres://waxprep@127.0.0.1:1/postgres?sslmode=disable&connect_timeout=1")
	if err == nil {
		t.Fatalf("connecting to the unreachable host must fail")
	}
	translated := Translate(err)
	var fault *faults.Fault
	if !errors.As(translated, &fault) {
		t.Fatalf("the connect failure must translate into a fault, got %T: %v", translated, translated)
	}
	if fault.Code() != codeUnavailable {
		t.Fatalf("unreachable host code: want %s, got %s (%s)", codeUnavailable, fault.Code(), fault.Error())
	}
	if fault.Category() != faults.CategoryDependency {
		t.Fatalf("unreachable host category: want dependency, got %s", fault.Category())
	}
	if fault.Advice() != faults.RetryPossible {
		t.Fatalf("unreachable host advice: want possible, got %s", fault.Advice())
	}
}

// TestTranslateDriverClosedConnectionIsUnavailable proves the sentinel half:
// a statement attempted on a connection the driver already closed provably
// never left the client, so it is unavailability with retry-possible advice
// — the identity the closed-connection sentinel fix carries.
func TestTranslateDriverClosedConnectionIsUnavailable(t *testing.T) {
	dsn := createTestDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}
	_, err = conn.Exec(ctx, "SELECT 1")
	if err == nil {
		t.Fatalf("a statement on the closed connection must fail")
	}
	translated := Translate(err)
	var fault *faults.Fault
	if !errors.As(translated, &fault) {
		t.Fatalf("the closed-connection failure must translate into a fault, got %T: %v", translated, translated)
	}
	if fault.Code() != codeUnavailable {
		t.Fatalf("closed connection code: want %s, got %s (%s)", codeUnavailable, fault.Code(), fault.Error())
	}
	if fault.Advice() != faults.RetryPossible {
		t.Fatalf("closed connection advice: want possible, got %s", fault.Advice())
	}
}
