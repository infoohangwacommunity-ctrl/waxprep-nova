// The migration release step's tests: the real construction path applies
// the approved list through the migrator credential and is idempotent, the
// step fails closed when the credential is missing, its own input contract
// is checked, and the hostile constructor path proves its failure
// handling.

package composition

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/config"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// testEnvSecretMigratorURL is the environment key the release step's
// credential is provisioned under, duplicated from the secrets namespace
// deliberately: the executable's tests drive the real environment shape.
const testEnvSecretMigratorURL = "WAXPREP_SECRET_DATABASE_MIGRATION_URL"

// migrateTestConfig loads a development configuration from a map source,
// so the process environment's own WAXPREP_ keys never leak into the step
// under test.
func migrateTestConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Load(context.Background(), config.Map{"WAXPREP_ENV": "development"})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	return cfg
}

// migrateStepBuilders builds the release step's construction plan with the
// real persistence constructor and a vault resolved over a fixed
// environment carrying exactly the supplied credential pairs, so the step
// runs its real path without touching the process environment.
func migrateStepBuilders(pairs ...string) migrateBuilders {
	return migrateBuilders{
		newLogger: logging.New,
		newVault: func(ctx context.Context, source secrets.Source, policy secrets.Policy, requirements ...secrets.Requirement) (*secrets.Vault, error) {
			return secrets.Resolve(ctx, secrets.NewEnvSource(func() []string { return pairs }), policy, requirements...)
		},
		newPersistence: persistence.New,
	}
}

// TestRunMigrationsAppliesTheApprovedList proves the release step's real
// path: with the migrator credential provisioned, the step applies exactly
// the approved migration list — the job store's schema, the schedule
// store's schema — records the history with owners and fingerprints, and a
// second run is the idempotent no-op.
func TestRunMigrationsAppliesTheApprovedList(t *testing.T) {
	dsn := createCompositionTestDatabase(t)
	cfg := migrateTestConfig(t)
	settings := MigrateSettings{Config: cfg, LogWriter: io.Discard}
	plan := migrateStepBuilders(testEnvSecretMigratorURL + "=" + dsn)

	if err := runMigrationsStep(context.Background(), settings, plan); err != nil {
		t.Fatalf("the release step must apply the approved list: %v", err)
	}

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	for _, table := range []string{"job_records", "job_attempts", "schedule_records", "schedule_revisions", "schedule_occurrences"} {
		var exists bool
		if err := conn.QueryRow(ctx,
			"SELECT to_regclass($1) IS NOT NULL", "public."+table).Scan(&exists); err != nil {
			t.Fatalf("probe %s: %v", table, err)
		}
		if !exists {
			t.Fatalf("the release step must create %s", table)
		}
	}
	var count int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM waxprep_migrations").Scan(&count); err != nil {
		t.Fatalf("count history: %v", err)
	}
	if count != len(Migrations()) {
		t.Fatalf("the history must record every approved step: want %d, got %d", len(Migrations()), count)
	}
	var incomplete int
	if err := conn.QueryRow(ctx,
		"SELECT count(*) FROM waxprep_migrations WHERE fingerprint = '' OR owner = ''").Scan(&incomplete); err != nil {
		t.Fatalf("probe fingerprints: %v", err)
	}
	if incomplete != 0 {
		t.Fatalf("every recorded step must carry its owner and fingerprint, %d do not", incomplete)
	}

	// The second run is the idempotent no-op.
	if err := runMigrationsStep(context.Background(), settings, plan); err != nil {
		t.Fatalf("the release step must restart idempotently: %v", err)
	}
}

// TestRunMigrationsRequiresTheMigratorCredential proves the step fails
// closed when its own credential is unprovisioned: the release step never
// falls back to the application's credential, because using the migrator
// database user is the point.
func TestRunMigrationsRequiresTheMigratorCredential(t *testing.T) {
	cfg := migrateTestConfig(t)
	err := runMigrationsStep(context.Background(),
		MigrateSettings{Config: cfg, LogWriter: io.Discard}, migrateStepBuilders())
	if err == nil {
		t.Fatalf("the release step must fail without the migrator credential")
	}
	var fault *faults.Fault
	if !errors.As(err, &fault) {
		t.Fatalf("the failure must be a fault, got %T: %v", err, err)
	}
}

// TestRunMigrationsRejectsMissingInputs proves the step's own contract
// checks: no configuration and no log destination are construction faults.
func TestRunMigrationsRejectsMissingInputs(t *testing.T) {
	cfg := migrateTestConfig(t)
	plan := migrateStepBuilders()
	deadline, cancel := context.WithCancel(context.Background())
	cancel()
	if err := runMigrationsStep(deadline, MigrateSettings{Config: cfg, LogWriter: io.Discard}, plan); !hasCompositionCode(t, err, codeContextCancelled) {
		t.Fatalf("a dead context must fault before construction, got %v", err)
	}
	if err := runMigrationsStep(context.Background(), MigrateSettings{}, plan); !hasCompositionCode(t, err, codeNilConfig) {
		t.Fatalf("a nil configuration must fault, got %v", err)
	}
	if err := runMigrationsStep(context.Background(), MigrateSettings{Config: cfg}, plan); !hasCompositionCode(t, err, codeNilWriter) {
		t.Fatalf("a nil log writer must fault, got %v", err)
	}
}

// TestRunMigrationsRejectsIncompletePlans proves the release step's plan is
// validated before any constructor runs: a missing logger, vault or
// persistence constructor is the stable fault of that step, never a nil
// function panic.
func TestRunMigrationsRejectsIncompletePlans(t *testing.T) {
	cfg := migrateTestConfig(t)
	settings := MigrateSettings{Config: cfg, LogWriter: io.Discard}

	plan := migrateStepBuilders()
	plan.newLogger = nil
	if err := runMigrationsStep(context.Background(), settings, plan); !hasCompositionCode(t, err, codeMissingLogger) {
		t.Fatalf("a missing logger constructor must fault, got %v", err)
	}
	plan = migrateStepBuilders()
	plan.newVault = nil
	if err := runMigrationsStep(context.Background(), settings, plan); !hasCompositionCode(t, err, codeMissingVault) {
		t.Fatalf("a missing vault constructor must fault, got %v", err)
	}
	plan = migrateStepBuilders()
	plan.newPersistence = nil
	if err := runMigrationsStep(context.Background(), settings, plan); !hasCompositionCode(t, err, codeMissingPool) {
		t.Fatalf("a missing persistence constructor must fault, got %v", err)
	}
}

// TestRunMigrationsHostileConstructorFailsClosed proves a hostile
// persistence constructor's fault is surfaced verbatim — the release step
// never substitutes a default implementation — and a hostile vault
// constructor fails the step the same way.
func TestRunMigrationsHostileConstructorFailsClosed(t *testing.T) {
	cfg := migrateTestConfig(t)
	settings := MigrateSettings{Config: cfg, LogWriter: io.Discard}

	hostileFault := faults.New(faults.CategoryDependency, "MIGRATE-HOSTILE-POOL", "hostile persistence constructor")
	dsn := createCompositionTestDatabase(t)
	plan := migrateStepBuilders(testEnvSecretMigratorURL + "=" + dsn)
	plan.newPersistence = func(s persistence.Settings, scope *secrets.Scope, logger *logging.Logger, list []persistence.Migration) (*persistence.Pool, error) {
		return nil, hostileFault
	}
	err := runMigrationsStep(context.Background(), settings, plan)
	if !errors.Is(err, hostileFault) {
		t.Fatalf("the hostile constructor's fault must surface verbatim, got %v", err)
	}

	plan = migrateStepBuilders()
	plan.newLogger = func(slog.Level, io.Writer) (*logging.Logger, error) {
		return nil, faults.New(faults.CategoryDependency, "MIGRATE-HOSTILE-LOGGER", "hostile logger constructor")
	}
	err = runMigrationsStep(context.Background(), settings, plan)
	if !hasCompositionCode(t, err, "MIGRATE-HOSTILE-LOGGER") {
		t.Fatalf("the hostile logger's fault must surface, got %v", err)
	}

	plan = migrateStepBuilders()
	plan.newVault = func(ctx context.Context, source secrets.Source, policy secrets.Policy, requirements ...secrets.Requirement) (*secrets.Vault, error) {
		return nil, nil
	}
	err = runMigrationsStep(context.Background(), settings, plan)
	if !hasCompositionCode(t, err, codeMissingVault) {
		t.Fatalf("an empty vault handover must fault, got %v", err)
	}

	plan = migrateStepBuilders()
	plan.newVault = func(ctx context.Context, source secrets.Source, policy secrets.Policy, requirements ...secrets.Requirement) (*secrets.Vault, error) {
		return nil, faults.New(faults.CategoryDependency, "MIGRATE-HOSTILE-VAULT", "hostile vault constructor")
	}
	err = runMigrationsStep(context.Background(), settings, plan)
	if !hasCompositionCode(t, err, "MIGRATE-HOSTILE-VAULT") {
		t.Fatalf("the hostile vault's fault must surface, got %v", err)
	}

	plan = migrateStepBuilders(testEnvSecretMigratorURL + "=postgres://postgres@127.0.0.1:1/postgres?sslmode=disable")
	err = runMigrationsStep(context.Background(), settings, plan)
	if err == nil {
		t.Fatal("a real pool that cannot start must fail the release step")
	}

	plan = migrateStepBuilders(testEnvSecretMigratorURL + "=" + dsn)
	resolveThenClose := plan.newVault
	plan.newVault = func(ctx context.Context, source secrets.Source, policy secrets.Policy, requirements ...secrets.Requirement) (*secrets.Vault, error) {
		vault, err := resolveThenClose(ctx, source, policy, requirements...)
		if vault != nil {
			_ = vault.Close()
		}
		return vault, err
	}
	err = runMigrationsStep(context.Background(), settings, plan)
	if code, ok := faults.CodeOf(err); !ok || code != "SECRET-VAULT-CLOSED" {
		t.Fatalf("the closed vault's scope refusal must surface, got %v", err)
	}
}

// hasCompositionCode proves err carries a fault with the wanted code.
func hasCompositionCode(t *testing.T, err error, code string) bool {
	t.Helper()
	if err == nil {
		return false
	}
	var fault *faults.Fault
	if !errors.As(err, &fault) {
		return false
	}
	return fault.Code() == code
}

// TestRunMigrationsDefaultPathApplies proves the exported release step —
// the command's own entry — runs the real construction plan end to end:
// the migrator credential resolved from the process environment, the
// approved list applied, the pool closed.
func TestRunMigrationsDefaultPathApplies(t *testing.T) {
	dsn := createCompositionTestDatabase(t)
	t.Setenv(testEnvSecretMigratorURL, dsn)
	cfg, err := config.Load(context.Background(), config.Map{"WAXPREP_ENV": "development"})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if err := RunMigrations(context.Background(), MigrateSettings{Config: cfg, LogWriter: io.Discard}); err != nil {
		t.Fatalf("the default release step must apply: %v", err)
	}
}

// TestRunMigrationsRejectsHandedOverNothing proves the release step's
// ownership rule for a constructor that hands over nothing with no error:
// the step fails closed with the missing-part fault rather than
// constructing on a nil implementation.
func TestRunMigrationsRejectsHandedOverNothing(t *testing.T) {
	cfg := migrateTestConfig(t)
	settings := MigrateSettings{Config: cfg, LogWriter: io.Discard}

	plan := migrateStepBuilders(testEnvSecretMigratorURL + "=" + createCompositionTestDatabase(t))
	plan.newPersistence = func(s persistence.Settings, scope *secrets.Scope, logger *logging.Logger, list []persistence.Migration) (*persistence.Pool, error) {
		return nil, nil
	}
	if err := runMigrationsStep(context.Background(), settings, plan); !hasCompositionCode(t, err, codeMissingPool) {
		t.Fatalf("a constructor that hands over nothing must fault, got %v", err)
	}
}
