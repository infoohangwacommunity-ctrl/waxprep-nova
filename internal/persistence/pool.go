// Package persistence implements the responsibility line "Database
// infrastructure: owns the mechanics of data storage" from
// docs/ARCHITECTURE.md: the connection pool, the transaction runner and the
// migration runner for the tables each stage brings. Stage 05 builds it for
// the job and schedule stores; Stage 06 owns the wider database design
// (schema strategy, integrity, performance and recovery as one system); and
// Stage 07 adds the security stamp — the transaction-local session variables
// the row-level security policies read, written by the Runner into every
// business transaction whose context carries one, so no store can forget
// them and no later stage can bypass them.
//
// It does not own: what the tables mean (the owning stages define their own
// migrations), job execution or scheduling, configuration (it receives a
// validated Settings value), or the credential material itself — the
// connection URL is a secret that arrives through internal/secrets and is
// consumed only inside a Use callback, never stored as a plain field.
//
// The pool is a runtime component: it acquires the connections at Start,
// reports readiness from a live ping, and closes everything at Stop. A failed
// database withdraws readiness, never liveness.
package persistence

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/runtime"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// Persistence fault codes, fixed technical identifiers.
const (
	codeInvalidSettings = "PERSIST-INVALID-SETTINGS"
	codeNilScope        = "PERSIST-NIL-SCOPE"
	codeNilLogger       = "PERSIST-NIL-LOGGER"
	codeNilMigrations   = "PERSIST-NIL-MIGRATIONS"
	codeSecretMissing   = "PERSIST-SECRET-MISSING"
	codeConnectFailed   = "PERSIST-CONNECT-FAILED"
	codePingFailed      = "PERSIST-PING-FAILED"
	codeStopped         = "PERSIST-STOPPED"
	codeStartState      = "PERSIST-START-STATE"
	codeTxFailed        = "PERSIST-TX-FAULT"
	codeTLSRequired     = "PERSIST-TLS-REQUIRED"
	codeStopExceeded    = "PERSIST-STOP-EXCEEDED"
)

// Fault details, fixed technical strings that never carry values.
const (
	detailInvalidSettings = "pool settings must name a positive connection ceiling, a non-negative floor, and positive timeouts and lifetimes"
	detailNilScope        = "a secrets scope is required; the connection URL is a secret"
	detailNilLogger       = "a logger is required; the pool logs through the shared constructed logger"
	detailNilMigrations   = "the migration list must be supplied by the composition root; an empty list is never assumed"
	detailSecretMissing   = "the database-url requirement is not granted to this scope"
	detailConnectFailed   = "the connection URL could not be parsed into a valid pool configuration"
	detailPingFailed      = "the pool connected but the startup ping failed"
	detailStartState      = "start was called on a pool that already started or was stopped"
	detailStopped         = "the pool was stopped; no further statements run on it"
	detailTxFailed        = "the transaction could not be begun or committed"
	detailTLSRequired     = "production requires a connection that verifies the server's identity: sslmode=verify-full, or a root certificate the driver upgrades to it; anything weaker stops startup"
	detailStopExceeded    = "closing the pool did not finish within the shutdown budget; connections were still held when the deadline ended"

	// Report details, fixed technical strings.

	detailReportNotStarted  = "pool not started"
	detailReportUnreachable = "pool unreachable"
	detailReportReady       = "pool reachable"
)

// DatabaseRequirementName is the credential requirement whose secret material
// is the connection URL. The consumer is fixed so the composition root can
// resolve exactly one scope for the pool.
const DatabaseRequirementName = "database-url"

// Consumer is the fixed secrets consumer name for the pool.
const Consumer = "persistence"

// Requirement returns the credential requirement the pool consumes. The
// composition root resolves it against the secrets source; production policy
// is derived from the validated environment.
func Requirement() secrets.Requirement {
	return secrets.Requirement{Name: DatabaseRequirementName, Consumer: Consumer}
}

// MigratorConsumer is the fixed secrets consumer name for the migration
// release step: the credential that may change table design, distinct from
// the application's row-level credential.
const MigratorConsumer = "migrator"

// MigratorRequirementName is the credential requirement whose secret
// material is the migration release step's connection URL.
const MigratorRequirementName = "database-migration-url"

// MigratorRequirement returns the credential requirement the migration
// release step consumes: the same shape as the application's requirement,
// with its own consumer, so the two database users are provisioned and
// audited separately.
func MigratorRequirement() secrets.Requirement {
	return secrets.Requirement{Name: MigratorRequirementName, Consumer: MigratorConsumer}
}

// Settings is the validated pool configuration. It is a value: the composition
// root maps it from the configuration once, and the pool never re-reads the
// environment.
type Settings struct {
	// MinConns is the pool's connection floor.
	MinConns int32
	// MaxConns is the pool's connection ceiling.
	MaxConns int32
	// ConnectTimeout bounds one connection attempt.
	ConnectTimeout time.Duration
	// MaxConnLifetime bounds how long one connection may live.
	MaxConnLifetime time.Duration
	// MaxConnIdleTime bounds how long an unused connection may live.
	MaxConnIdleTime time.Duration
	// StatementTimeout bounds one query on every pool connection, the
	// Stage 06 default of five seconds unless the deployment tunes it.
	StatementTimeout time.Duration
	// LockTimeout bounds how long one statement waits for a row lock,
	// the Stage 06 default of two seconds.
	LockTimeout time.Duration
	// IdleTxTimeout bounds how long a transaction may sit idle before
	// the server cancels its session, the Stage 06 default of ten
	// seconds.
	IdleTxTimeout time.Duration
	// MigrationStatementTimeout bounds one migration statement while the
	// runner holds the schema lock; DDL deserves a budget of its own,
	// far above the query default.
	MigrationStatementTimeout time.Duration
	// MigrationLockTimeout bounds how long the migration runner waits
	// for its own locks, above the query default for the same reason.
	MigrationLockTimeout time.Duration
	// RequireVerifiedTLS refuses to start unless every connection the
	// configuration can open verifies the server's identity. The
	// composition root derives it from the validated environment;
	// production sets it, development does not.
	RequireVerifiedTLS bool
	// MigrationMode selects what Start does with the migration list: apply
	// pending steps (auto) or verify the database's history and
	// compatibility without changing anything (verify). Production
	// applications verify — table design belongs to the migration release
	// step and its own credential — while development pools keep the
	// apply-at-start behaviour. The empty mode is auto.
	MigrationMode MigrationMode
	// CredentialName is the secrets requirement this pool consumes. Empty
	// is the application's requirement; the migration release step sets
	// the migrator's own requirement, so the two database users stay
	// separate credentials end to end.
	CredentialName string
}

// Validate proves the settings are internally consistent. A pool built from
// invalid settings is a construction defect, so validation fails closed.
func (s Settings) Validate() error {
	if s.MaxConns < 1 || s.MinConns < 0 || s.MinConns > s.MaxConns {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailInvalidSettings)
	}
	if s.ConnectTimeout <= 0 || s.MaxConnLifetime <= 0 || s.MaxConnIdleTime <= 0 {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailInvalidSettings)
	}
	// The Stage 06 limits are settings, not ambient defaults: an unset
	// budget is an unbounded query, so validation refuses it here rather
	// than discovering it on the first stuck statement.
	if s.StatementTimeout <= 0 || s.LockTimeout <= 0 || s.IdleTxTimeout <= 0 {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailInvalidSettings)
	}
	if s.MigrationStatementTimeout <= 0 || s.MigrationLockTimeout <= 0 {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailInvalidSettings)
	}
	if !s.MigrationMode.Valid() {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailInvalidSettings)
	}
	return nil
}

// Pool is the governed PostgreSQL connection pool plus the migration runner.
// The zero value is not usable; New constructs it, Start acquires the
// connections and applies the migrations, and Stop closes everything.
//
// The connection URL is consumed exactly once, inside the Use callback of the
// secret: it is parsed into a pool configuration there and never kept as a
// plain string on this struct or in the logs.
type Pool struct {
	settings   Settings
	scope      *secrets.Scope
	logger     *logging.Logger
	migrations []Migration

	mu      sync.RWMutex
	pool    *pgxpool.Pool
	started bool
	stopped bool
}

// New constructs an unstarted pool. The migrations are the composition root's
// approved list, ordered by version; they are applied at Start.
func New(s Settings, scope *secrets.Scope, logger *logging.Logger, migrations []Migration) (*Pool, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	if scope == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilScope, detailNilScope)
	}
	if logger == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilLogger, detailNilLogger)
	}
	if migrations == nil {
		return nil, faults.New(faults.CategoryConfiguration, codeNilMigrations, detailNilMigrations)
	}
	if err := validateMigrationList(migrations); err != nil {
		return nil, err
	}
	return &Pool{settings: s, scope: scope, logger: logger, migrations: migrations}, nil
}

// poolName is the component's stable diagnostic name.
const poolName = "persistence"

// Name returns the component's stable diagnostic name.
func (p *Pool) Name() string { return poolName }

// Start connects the pool and runs the migration step the settings select:
// applying pending migrations, or verifying the database's history and
// compatibility without changing anything. A failed Start owns its own
// cleanup: the pool is closed before the error returns, so no connection is
// leaked by a failed start.
func (p *Pool) Start(ctx context.Context) error {
	p.mu.Lock()
	if p.started || p.stopped {
		p.mu.Unlock()
		return faults.New(faults.CategoryInternal, codeStartState, detailStartState)
	}
	p.mu.Unlock()

	credentialName := p.settings.CredentialName
	if credentialName == "" {
		credentialName = DatabaseRequirementName
	}
	secret, err := p.scope.Secret(credentialName)
	if err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeSecretMissing, detailSecretMissing)
	}

	var pool *pgxpool.Pool
	err = secret.Use(func(material []byte) error {
		cfg, parseErr := pgxpool.ParseConfig(string(material))
		if parseErr != nil {
			return parseErr
		}
		// The Stage 06 transport rule, enforced before a single
		// connection exists: when the deployment requires a verified
		// connection, every configuration the URL can open — the
		// primary and every fallback — must verify the server's
		// identity, so a weaker sslmode or a plaintext fallback stops
		// startup instead of quietly carrying production data.
		if p.settings.RequireVerifiedTLS {
			if tlsErr := verifyServerIdentity(cfg); tlsErr != nil {
				return tlsErr
			}
		}
		applyStatementLimits(cfg.ConnConfig, statementLimits{
			statement: p.settings.StatementTimeout,
			lock:      p.settings.LockTimeout,
			idleTx:    p.settings.IdleTxTimeout,
		})
		cfg.MinConns = p.settings.MinConns
		cfg.MaxConns = p.settings.MaxConns
		cfg.MaxConnLifetime = p.settings.MaxConnLifetime
		cfg.MaxConnIdleTime = p.settings.MaxConnIdleTime
		cfg.ConnConfig.ConnectTimeout = p.settings.ConnectTimeout
		created, createErr := pgxpool.NewWithConfig(ctx, cfg)
		if createErr != nil {
			return createErr
		}
		pool = created
		return nil
	})
	if err != nil {
		// A fault the callback returned — the TLS refusal — is already
		// classified and passes through with its own identity; only the
		// driver's parse and dial failures become connect faults.
		var fault *faults.Fault
		if errors.As(err, &fault) {
			return err
		}
		return faults.Wrap(err, faults.CategoryDependency, codeConnectFailed, detailConnectFailed)
	}

	pingCtx, cancel := context.WithTimeout(ctx, p.settings.ConnectTimeout)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return faults.Wrap(err, faults.CategoryDependency, codePingFailed, detailPingFailed)
	}

	p.mu.Lock()
	if p.started || p.stopped {
		p.mu.Unlock()
		pool.Close()
		return faults.New(faults.CategoryInternal, codeStartState, detailStartState)
	}
	p.pool = pool
	p.started = true
	p.mu.Unlock()

	if err := runMigrations(ctx, pool, p.migrations, statementLimits{
		statement: p.settings.MigrationStatementTimeout,
		lock:      p.settings.MigrationLockTimeout,
		idleTx:    p.settings.IdleTxTimeout,
		pool: migrationRestore{
			statement: p.settings.StatementTimeout,
			lock:      p.settings.LockTimeout,
			idleTx:    p.settings.IdleTxTimeout,
		},
	}, p.settings.MigrationMode); err != nil {
		p.mu.Lock()
		p.pool = nil
		p.started = false
		p.mu.Unlock()
		pool.Close()
		return err
	}

	p.logger.Info(ctx, "pool started",
		slog.Int64("min_conns", int64(p.settings.MinConns)),
		slog.Int64("max_conns", int64(p.settings.MaxConns)),
	)
	return nil
}

// Report describes current readiness: a started pool answers a live ping. A
// failed database withdraws readiness, never liveness, so the health service
// can report the pool as not ready while the process stays alive.
func (p *Pool) Report(ctx context.Context) runtime.Report {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if !p.started {
		return runtime.Report{Ready: false, Detail: detailReportNotStarted}
	}
	pingCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := p.pool.Ping(pingCtx); err != nil {
		return runtime.Report{Ready: false, Detail: detailReportUnreachable}
	}
	return runtime.Report{Ready: true, Detail: detailReportReady}
}

// Stop closes the pool within the caller's budget. It is idempotent:
// stopping a never-started or already-stopped pool succeeds. Closing waits
// for every acquired connection to come home, so a stuck query would hold
// the whole shutdown hostage; instead the close runs to its own completion
// in the background while Stop answers the deadline honestly — on time,
// with the held-connection counts reported and a shutdown fault returned,
// because a pool that ignored its budget is exactly the failure the
// lifecycle rules exist to prevent.
func (p *Pool) Stop(ctx context.Context) error {
	p.mu.Lock()
	pool := p.pool
	p.pool = nil
	p.started = false
	p.stopped = true
	p.mu.Unlock()
	if pool == nil {
		return nil
	}
	closed := make(chan struct{})
	go func() {
		pool.Close()
		close(closed)
	}()
	select {
	case <-closed:
		p.logger.Info(ctx, eventPoolStopped)
		return nil
	case <-ctx.Done():
		stat := pool.Stat()
		p.logger.Warn(ctx, eventPoolStopExceeded,
			slog.Int64("total_conns", int64(stat.TotalConns())),
			slog.Int64("idle_conns", int64(stat.IdleConns())),
			slog.Int64("acquired_conns", int64(stat.AcquiredConns())),
		)
		return faults.Wrap(ctx.Err(), faults.CategoryShutdown, codeStopExceeded, detailStopExceeded)
	}
}

// Event names for the pool's own lifecycle log records, fixed technical
// identifiers.
const (
	eventPoolStopped      = "pool stopped"
	eventPoolStopExceeded = "pool close exceeded the stop budget"
)

// statementLimits is one connection's time budgets, in the form the server
// accepts: milliseconds.
type statementLimits struct {
	statement time.Duration
	lock      time.Duration
	idleTx    time.Duration
	// pool carries the budgets to restore on the migration connection
	// when the run ends, so the runner never leaks its generous DDL
	// budgets back into the pool.
	pool migrationRestore
}

// migrationRestore is the pool-level budget set to put back.
type migrationRestore struct {
	statement time.Duration
	lock      time.Duration
	idleTx    time.Duration
}

// statementMillis renders one budget the way the server's time-based
// settings accept it, as an integer of milliseconds.
func statementMillis(d time.Duration) string {
	return strconv.FormatInt(d.Milliseconds(), 10)
}

// applyStatementLimits installs the query, lock-wait and idle-transaction
// budgets on one connection configuration, so every connection the pool
// can open carries them from its first statement: no query or lock wait
// runs unbounded, and no transaction sits idle past its budget.
func applyStatementLimits(cfg *pgx.ConnConfig, limits statementLimits) {
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	cfg.RuntimeParams["statement_timeout"] = statementMillis(limits.statement)
	cfg.RuntimeParams["lock_timeout"] = statementMillis(limits.lock)
	cfg.RuntimeParams["idle_in_transaction_session_timeout"] = statementMillis(limits.idleTx)
}

// verifyServerIdentity proves every connection configuration the parsed
// URL can open verifies the server's identity: the primary TLS
// configuration must perform full certificate verification, and so must
// every fallback — a plaintext or verification-free fallback is exactly the
// weak path the rule exists to close. The driver's own semantics decide
// what each sslmode produces; this reads the result rather than
// re-deriving it.
func verifyServerIdentity(cfg *pgxpool.Config) error {
	if !verifiesIdentity(cfg.ConnConfig.TLSConfig) {
		return faults.New(faults.CategoryConfiguration, codeTLSRequired, detailTLSRequired)
	}
	for _, fallback := range cfg.ConnConfig.Fallbacks {
		if !verifiesIdentity(fallback.TLSConfig) {
			return faults.New(faults.CategoryConfiguration, codeTLSRequired, detailTLSRequired)
		}
	}
	return nil
}

// verifiesIdentity reports whether one TLS configuration performs full
// verification of the server's certificate chain and name: present, and
// not skipping verification. A nil configuration is no TLS at all; an
// InsecureSkipVerify configuration encrypts but proves nothing.
func verifiesIdentity(tlsConfig *tls.Config) bool {
	return tlsConfig != nil && !tlsConfig.InsecureSkipVerify
}

// Exec runs one statement outside an explicit transaction. A database
// error is translated into the shared fault model here, once, so callers
// never classify driver errors by inspecting them.
func (p *Pool) Exec(ctx context.Context, sql string, args ...any) (int64, error) {
	pool, err := p.current()
	if err != nil {
		return 0, err
	}
	tag, err := pool.Exec(ctx, sql, args...)
	if err != nil {
		return 0, Translate(err)
	}
	return tag.RowsAffected(), nil
}

// QueryRow runs one row-returning statement outside an explicit transaction.
func (p *Pool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	pool, err := p.current()
	if err != nil {
		return errRow{err}
	}
	return pool.QueryRow(ctx, sql, args...)
}

// Query runs a multi-row statement outside an explicit transaction. The
// caller closes the rows; a database error is translated once here, while
// row-scan errors stay the caller's own.
func (p *Pool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	pool, err := p.current()
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, Translate(err)
	}
	return rows, nil
}

// WithTx runs fn inside one transaction: the transaction is begun, rolled
// back on any error or panic, and committed when fn succeeds. The callback's
// own error is returned unwrapped, so its fault classification survives; the
// begin and commit mechanics are translated when the database named the
// failure and classified as transaction faults otherwise.
func (p *Pool) WithTx(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	pool, err := p.current()
	if err != nil {
		return err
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
	// The Stage 07 security stamp: when the context carries one, the
	// transaction opens with the row-level security variables set, in one
	// round trip, transaction-local. A context without a stamp runs
	// unstamped — the system tables' path — and row-level-security tables
	// answer an unstamped query with no rows: a clean deny, never an error.
	if err := stampContextTransaction(ctx, tx); err != nil {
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

// Runner is the shared interface for something that can run SQL: the pool
// itself satisfies it, and so does the transaction adapter WithRunnerTx
// hands out. It is the one agreed way a business operation passes its
// transaction visibly to every store taking part in it — the Stage 06 rule
// that makes a save spanning two owners possible without either owner
// touching the other's tables: the operation owns the transaction, hands
// each owner the Runner, and each owner runs only its own statements
// through it.
type Runner interface {
	// Exec runs one statement and returns the affected-row count.
	Exec(ctx context.Context, sql string, args ...any) (int64, error)
	// QueryRow runs one row-returning statement; the row's error surfaces
	// at Scan.
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	// Query runs a multi-row statement; the caller closes the rows.
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// The pool is the Runner outside any explicit transaction.
var _ Runner = (*Pool)(nil)

// WithRunnerTx runs fn inside one transaction whose statement surface is
// the shared Runner: the transaction is begun, rolled back on any error or
// panic, and committed when fn succeeds, exactly like WithTx, while fn
// receives the transaction as the same interface the pool itself
// implements — so a store written against Runner works unchanged over
// either. The callback's own error is returned unwrapped; only the begin
// and commit mechanics are classified here.
func (p *Pool) WithRunnerTx(ctx context.Context, fn func(ctx context.Context, r Runner) error) error {
	pool, err := p.current()
	if err != nil {
		return err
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
	if err := stampContextTransaction(ctx, tx); err != nil {
		return err
	}
	if err := fn(ctx, txRunner{tx: tx}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return wrapMechanics(err, codeTxFailed, detailTxFailed)
	}
	committed = true
	return nil
}

// txRunner adapts one transaction to the shared Runner interface: the
// affected-row count the interface promises is the command tag's own
// count, and the row and rows surfaces are the transaction's own.
type txRunner struct {
	tx pgx.Tx
}

// The transaction adapter is the Runner inside one transaction.
var _ Runner = txRunner{}

// Exec runs one statement inside the transaction.
func (r txRunner) Exec(ctx context.Context, sql string, args ...any) (int64, error) {
	tag, err := r.tx.Exec(ctx, sql, args...)
	if err != nil {
		return 0, Translate(err)
	}
	return tag.RowsAffected(), nil
}

// QueryRow runs one row-returning statement inside the transaction.
func (r txRunner) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return r.tx.QueryRow(ctx, sql, args...)
}

// Query runs a multi-row statement inside the transaction; the caller
// closes the rows.
func (r txRunner) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := r.tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, Translate(err)
	}
	return rows, nil
}

// Ping proves the pool can reach the database within the caller's budget.
func (p *Pool) Ping(ctx context.Context) error {
	pool, err := p.current()
	if err != nil {
		return err
	}
	return pool.Ping(ctx)
}

// current returns the live pool under the read lock.
func (p *Pool) current() (*pgxpool.Pool, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if !p.started || p.pool == nil {
		return nil, faults.New(faults.CategoryResource, codeStopped, detailStopped)
	}
	return p.pool, nil
}

// errRow is the row returned when the pool is not available, so a QueryRow
// call still fails at Scan without a panic.
type errRow struct{ err error }

// Scan always returns the construction error.
func (r errRow) Scan(dest ...any) error { return r.err }
