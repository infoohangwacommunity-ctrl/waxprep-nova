// Package persistence implements the responsibility line "Database
// infrastructure: owns the mechanics of data storage" from
// docs/ARCHITECTURE.md: the connection pool, the transaction runner and the
// migration runner for the tables each stage brings. Stage 05 builds it for
// the job and schedule stores; Stage 06 owns the wider database design
// (schema strategy, integrity, performance and recovery as one system).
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
	"log/slog"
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

// Start connects the pool and applies the migrations. A failed Start owns its
// own cleanup: the pool is closed before the error returns, so no connection
// is leaked by a failed start.
func (p *Pool) Start(ctx context.Context) error {
	p.mu.Lock()
	if p.started || p.stopped {
		p.mu.Unlock()
		return faults.New(faults.CategoryInternal, codeStartState, detailStartState)
	}
	p.mu.Unlock()

	secret, err := p.scope.Secret(DatabaseRequirementName)
	if err != nil {
		return faults.Wrap(err, faults.CategoryDependency, codeSecretMissing, detailSecretMissing)
	}

	var pool *pgxpool.Pool
	err = secret.Use(func(material []byte) error {
		cfg, parseErr := pgxpool.ParseConfig(string(material))
		if parseErr != nil {
			return parseErr
		}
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

	if err := runMigrations(ctx, pool, p.migrations); err != nil {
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

// Stop closes the pool. It is idempotent: stopping a never-started or
// already-stopped pool succeeds.
func (p *Pool) Stop(ctx context.Context) error {
	p.mu.Lock()
	pool := p.pool
	p.pool = nil
	p.started = false
	p.stopped = true
	p.mu.Unlock()
	if pool != nil {
		pool.Close()
		p.logger.Info(ctx, "pool stopped")
	}
	return nil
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
	if err := fn(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return wrapMechanics(err, codeTxFailed, detailTxFailed)
	}
	committed = true
	return nil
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
