package persistence

import (
	"context"
	"errors"
	"io"
	"net"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Database error translation, the single place database failures become
// the shared fault model. Stage 06's design (Part 9) assigns the mapping:
// the database's own statements are translated once here, and every store
// and every pool operation reports the translated fault, so no consumer
// classifies database errors by searching messages — the fragility the
// fault model exists to prevent.
//
// Privacy rule carried from the design: the translated fault's detail is a
// fixed technical sentence naming the rule, never the database's own
// message, because a PostgreSQL error message can quote the values and
// student-shaped content a statement carried. The original error stays
// reachable through Unwrap for private diagnostics, exactly like every
// other fault.

// Translation fault codes, fixed technical identifiers. They extend the
// PERSIST- vocabulary the pool already owns.
const (
	codeDuplicate     = "PERSIST-DUPLICATE"
	codeIntegrity     = "PERSIST-INTEGRITY"
	codeCollision     = "PERSIST-COLLISION"
	codeContention    = "PERSIST-CONTENTION"
	codeQueryTimeout  = "PERSIST-QUERY-TIMEOUT"
	codeCapacity      = "PERSIST-CAPACITY"
	codeUnavailable   = "PERSIST-UNAVAILABLE"
	codeUnknownEffect = "PERSIST-UNKNOWN-OUTCOME"
)

// Fault details for the translation table, fixed technical strings that
// never carry values, statement text or database messages.
const (
	detailDuplicate     = "the statement violated a uniqueness rule; the operation conflicts with existing data and must not be blindly repeated"
	detailIntegrity     = "the statement broke a declared integrity rule (check, key, type or parent); the input or the code is defective, not the database"
	detailCollision     = "the transaction collided with another transaction (deadlock or serialization conflict); retrying the whole transaction can succeed"
	detailContention    = "the statement gave up waiting for a row lock; the contended resource is busy now and later is the honest answer"
	detailQueryTimeout  = "the statement exceeded the configured statement time limit; whether the operation may retry depends on what it was doing"
	detailCapacity      = "the database reported a capacity limit (connections, disk or memory); back off and alert"
	detailUnavailable   = "the database could not be reached or refused the session; the failure happened before the statement ran, so retrying is safe"
	detailUnknownEffect = "the connection was lost while a statement was in flight; whether it took effect is unknown, and only an idempotency key makes a repeat safe"
)

// PostgreSQL SQLSTATE codes the translation recognises, named as constants
// so the mapping reads as a table rather than magic strings. Anything
// outside the recognised set is left unclassified rather than guessed.
const (
	// Integrity class: uniqueness, declared rules, types, dependencies.
	sqlStateUniqueViolation        = "23505"
	sqlStateCheckViolation         = "23514"
	sqlStateNotNullViolation       = "23502"
	sqlStateForeignKeyViolation    = "23503"
	sqlStateDatatypeMismatch       = "42804"
	sqlStateInvalidTextRepr        = "22P02"
	sqlStateNumericValueOutOfRange = "22003"

	// Collision class: retry the whole transaction.
	sqlStateDeadlockDetected     = "40P01"
	sqlStateSerializationFailure = "40001"

	// Contention class: the lock wait was bounded and lost.
	sqlStateLockNotAvailable = "55P03"

	// Timeout class: the server cancelled the running statement.
	sqlStateQueryCancelled = "57014"

	// Capacity class: the database is at a hard limit.
	sqlStateTooManyConnections = "53300"
	sqlStateDiskFull           = "53100"
	sqlStateOutOfSharedMemory  = "53200"
	sqlStateConfigurationLimit = "53400"

	// Unavailable class: the server or the session went away.
	sqlStateConnectionException    = "08000"
	sqlStateConnectionDoesNotExist = "08003"
	sqlStateConnectionFailure      = "08006"
	sqlStateAdminShutdown          = "57P01"
	sqlStateCrashShutdown          = "57P02"
	sqlStateCannotConnectNow       = "57P03"
)

// Translate maps one database error onto the shared fault model and returns
// it, ready for a caller to return or wrap. Errors it does not recognise —
// nil, already-classified faults, the caller's own context cancellation,
// and SQLSTATEs outside the declared table — are returned unchanged, so the
// caller's generic wrapping still applies and nothing is mislabelled.
//
// The connection-loss distinction is the one the design insists on: a
// failure that is provably from before the statement was sent — the
// driver's safe-to-retry errors, a failed connect attempt, or the
// closed-connection sentinel — is unavailability and safe to retry, while a
// loss during the statement leaves the outcome genuinely unknown and
// carries the unknown retry advice, so only an idempotent operation may
// repeat it.
func Translate(err error) error {
	if err == nil {
		return nil
	}
	var fault *faults.Fault
	if errors.As(err, &fault) {
		// Already classified: translation never rewrites a fault.
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		// The caller's cancellation belongs to the caller.
		return err
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return translateSQLState(err, pgErr.Code)
	}
	if isConnectionLoss(err) {
		// A failure while the connection was still being opened is
		// provably from before any statement was sent: connect
		// errors never carry an in-flight statement, so they are
		// unavailability, the same as the driver's own
		// safe-to-retry errors (including the closed-connection
		// sentinel, whose operations never left the client).
		var connectErr *pgconn.ConnectError
		if pgconn.SafeToRetry(err) || errors.As(err, &connectErr) {
			return faults.Wrap(err, faults.CategoryDependency, codeUnavailable, detailUnavailable)
		}
		return faults.Wrap(err, faults.CategoryDependency, codeUnknownEffect, detailUnknownEffect,
			faults.WithAdvice(faults.RetryUnknown))
	}
	return err
}

// translateSQLState classifies one server-reported SQLSTATE.
func translateSQLState(err error, code string) error {
	switch code {
	// Uniqueness: a duplicate is a conflict, not a retry candidate.
	case sqlStateUniqueViolation:
		return faults.Wrap(err, faults.CategoryValidation, codeDuplicate, detailDuplicate)

	// Declared rules: bad data or a code defect, never the database's mood.
	case sqlStateCheckViolation,
		sqlStateNotNullViolation,
		sqlStateForeignKeyViolation,
		sqlStateDatatypeMismatch,
		sqlStateInvalidTextRepr,
		sqlStateNumericValueOutOfRange:
		return faults.Wrap(err, faults.CategoryValidation, codeIntegrity, detailIntegrity)

	// Collisions: the whole transaction is the retry unit.
	case sqlStateDeadlockDetected, sqlStateSerializationFailure:
		return faults.Wrap(err, faults.CategoryDependency, codeCollision, detailCollision)

	// Contention: busy now, honest about later.
	case sqlStateLockNotAvailable:
		return faults.Wrap(err, faults.CategoryDependency, codeContention, detailContention)

	// The statement budget ended the statement.
	case sqlStateQueryCancelled:
		return faults.Wrap(err, faults.CategoryTimeout, codeQueryTimeout, detailQueryTimeout)

	// Capacity: back off and alert.
	case sqlStateTooManyConnections,
		sqlStateDiskFull,
		sqlStateOutOfSharedMemory,
		sqlStateConfigurationLimit:
		return faults.Wrap(err, faults.CategoryResource, codeCapacity, detailCapacity)

	// The server or session vanished while the statement stood.
	case sqlStateConnectionException,
		sqlStateConnectionDoesNotExist,
		sqlStateConnectionFailure,
		sqlStateAdminShutdown,
		sqlStateCrashShutdown,
		sqlStateCannotConnectNow:
		if pgconn.SafeToRetry(err) {
			return faults.Wrap(err, faults.CategoryDependency, codeUnavailable, detailUnavailable)
		}
		return faults.Wrap(err, faults.CategoryDependency, codeUnknownEffect, detailUnknownEffect,
			faults.WithAdvice(faults.RetryUnknown))

	default:
		// An unrecognised SQLSTATE is left to the caller's generic wrap:
		// guessing is how mislabelled retry advice starts.
		return err
	}
}

// wrapMechanics classifies one pool-mechanics error (begin, commit, ping):
// a database-named failure translates into the table's identity, and
// anything else keeps the caller's fallback identity. It exists so the
// pool's own operations never bypass the single translation.
func wrapMechanics(err error, code, detail string) error {
	if err == nil {
		return nil
	}
	if translated := Translate(err); translated != err {
		return translated
	}
	return faults.Wrap(err, faults.CategoryDependency, code, detail)
}

// isConnectionLoss reports whether err is a client-side connection failure
// — the transport broke, or the connection was closed under the statement —
// as opposed to an answer the server gave. The driver's own
// closed-connection sentinel is matched because a statement attempted on a
// connection the driver already closed never left the client: the loss is
// provably client-side even though the wrapped error shapes vary.
func isConnectionLoss(err error) bool {
	var connectErr *pgconn.ConnectError
	if errors.As(err, &connectErr) {
		return true
	}
	if errors.Is(err, pgconn.ErrConnClosed) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	return false
}
