package persistence

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Stamp fault codes, fixed technical identifiers.
const (
	codeStampFailed = "PERSIST-STAMP-FAULT"
	codeNoStamp     = "PERSIST-NO-SECURITY-STAMP"
)

// Fault details, fixed technical strings.
const (
	detailStampFailed = "the row-level security stamp could not be written into the transaction"
	detailNoStamp     = "the operation requires a security stamp; a business transaction without one is a configuration fault, never a fallback to full access"
)

// Stamp is the row-level security stamp the Runner writes into every
// business transaction: the tenant boundary, the acting principal and the
// principal's kind, as transaction-local session variables the database's
// row-level security policies read. The values are technical identifiers
// only — never content, never key material — and the stamp dies with the
// transaction that carries it, so a pooled connection can never hand the
// next borrower another principal's identity.
//
// The stamp is the Stage 07 answer to the measured pool hazard: setting a
// tenant variable on a pooled connection outside a transaction leaked
// another customer's rows in 193 of 400 requests in a published comparison,
// while set_config inside the transaction with the local flag was correct
// everywhere and PgBouncer-safe. This package implements only the measured
// safe form.
type Stamp struct {
	// TenantID is the tenant boundary's identifier in its canonical UUID
	// form.
	TenantID string
	// PrincipalID is the acting principal's identifier in its canonical UUID
	// form.
	PrincipalID string
	// ActorKind is the acting principal's kind, a fixed technical
	// vocabulary value the service-grant policies match.
	ActorKind string
}

// Validate proves the stamp is internally consistent: both identifiers must
// be present and UUID-shaped, and the actor kind must be non-empty. The
// stamp travels to SQL, so an incomplete stamp is a configuration fault, not
// a best-effort value.
func (s Stamp) Validate() error {
	if !isUUIDForm(s.TenantID) || !isUUIDForm(s.PrincipalID) {
		return faults.New(faults.CategoryConfiguration, codeNoStamp, detailNoStamp)
	}
	if s.ActorKind == "" {
		return faults.New(faults.CategoryConfiguration, codeNoStamp, detailNoStamp)
	}
	return nil
}

// The stamp statements, one named constant each, transaction-local: the
// third argument true makes the setting die with the transaction, which is
// the entire defence.
const (
	sqlStampTenant    = "select set_config('wax.tenant_id', $1, true)"
	sqlStampPrincipal = "select set_config('wax.principal_id', $1, true)"
	sqlStampActorKind = "select set_config('wax.actor_kind', $1, true)"
)

// stampKey is the unexported context key type for the stamp: only this
// package attaches and reads it, and only a validated stamp ever enters a
// context through WithStamp.
type stampKey struct{}

// WithStamp returns a context that carries the validated security stamp.
// The identity package's context attach calls this with the stamp rendered
// from its security context, so one attach carries both halves; stores that
// stamp themselves call it directly with their service stamp.
func WithStamp(ctx context.Context, s Stamp) context.Context {
	return context.WithValue(ctx, stampKey{}, s)
}

// StampFrom returns the stamp the context carries, if any. An absent stamp
// is not an error here: system-table statements legitimately run without
// one, and the stores that require a stamp enforce that themselves — or call
// WithStampedTx, which refuses without one.
func StampFrom(ctx context.Context) (Stamp, bool) {
	s, ok := ctx.Value(stampKey{}).(Stamp)
	return s, ok
}

// stampTransaction writes the stamp into one open transaction as its first
// statements, in a single round trip: three transaction-local set_config
// calls, batched. The transaction-local flag means the settings cannot
// survive COMMIT or ROLLBACK, so no later borrower of the pooled connection
// can inherit another principal's identity.
func stampTransaction(ctx context.Context, tx pgx.Tx, s Stamp) error {
	if err := s.Validate(); err != nil {
		return err
	}
	batch := &pgx.Batch{}
	batch.Queue(sqlStampTenant, s.TenantID)
	batch.Queue(sqlStampPrincipal, s.PrincipalID)
	batch.Queue(sqlStampActorKind, s.ActorKind)
	results := tx.SendBatch(ctx, batch)
	defer results.Close()
	for range batch.Len() {
		var applied string
		if err := results.QueryRow().Scan(&applied); err != nil {
			return wrapMechanics(err, codeStampFailed, detailStampFailed)
		}
	}
	return nil
}

// stampContextTransaction stamps the transaction when the context carries a
// stamp, and returns immediately when it does not: system-table statements
// and maintenance paths run unstamped by design, and unstamped access to
// row-level-security tables is a clean deny — the policy's missing setting
// renders no rows, never an error.
func stampContextTransaction(ctx context.Context, tx pgx.Tx) error {
	stamp, ok := StampFrom(ctx)
	if !ok {
		return nil
	}
	return stampTransaction(ctx, tx, stamp)
}

// WithStampedTx runs fn inside one transaction that must carry a security
// stamp: the stamp is read from the context, and its absence is a
// configuration fault — the fail-closed rule at the single choke point,
// because a business transaction over row-level-security tables without an
// identity is exactly the request that must not fall back to full access.
// The transaction is begun, stamped, rolled back on any error or panic, and
// committed when fn succeeds, exactly like WithTx.
func (p *Pool) WithStampedTx(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	pool, err := p.current()
	if err != nil {
		return err
	}
	stamp, ok := StampFrom(ctx)
	if !ok {
		return faults.New(faults.CategoryConfiguration, codeNoStamp, detailNoStamp)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return wrapMechanics(err, codeTxFailed, detailTxFailed)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()
	if err := stampTransaction(ctx, tx, stamp); err != nil {
		return err
	}
	if err := fn(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return wrapMechanics(err, codeTxFailed, detailTxFailed)
	}
	committed = true
	return nil
}

// isUUIDForm reports whether the value is a canonical UUID string: the
// stamp's identifiers are rendered identifiers, and a malformed one is a
// construction defect, not a value to pass to SQL.
func isUUIDForm(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i, c := range value {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
			if !isHex {
				return false
			}
		}
	}
	return true
}
