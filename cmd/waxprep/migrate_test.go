// The migration release step's executable tests: the real process, this
// same binary, runs `waxprep migrate` against a fresh test database with
// the migrator credential provisioned through the environment source —
// applying the approved list, restarting idempotently, and failing closed
// without the credential.

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Test vocabulary for the release step's executable proof: the test
// database URL's environment variable and local default, matching the
// repository's shared service shape.
const (
	migrateEnvTestDatabaseURL = "WAXPREP_TEST_DATABASE_URL"
	migrateDefaultDatabaseURL = "postgres://waxprep@127.0.0.1:5432/postgres?sslmode=disable"
	migrateEnvSecretURL       = "WAXPREP_SECRET_DATABASE_MIGRATION_URL"
	migrateEnvEnvironment     = "WAXPREP_ENV"
	migrateEnvDevelopment     = "development"
	migrateChildBudget        = 30 * time.Second
)

// migrateDatabaseURL reads the test database service URL.
func migrateDatabaseURL() string {
	if dsn := os.Getenv(migrateEnvTestDatabaseURL); dsn != "" {
		return dsn
	}
	return migrateDefaultDatabaseURL
}

// createMigrateTestDatabase provisions one empty database for the child to
// migrate and returns its connection URL, dropped when the test ends.
func createMigrateTestDatabase(t *testing.T) string {
	t.Helper()
	base := migrateDatabaseURL()
	cfg, err := pgx.ParseConfig(base)
	if err != nil {
		t.Fatalf("parse test dsn: %v", err)
	}
	adminDatabase := cfg.Database
	if adminDatabase == "" {
		adminDatabase = "postgres"
	}
	name := fmt.Sprintf("waxprep_test_cmd_migrate_%d", time.Now().UnixNano())
	admin, err := pgx.ConnectConfig(context.Background(), withMigrateDatabase(cfg, adminDatabase))
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = admin.Exec(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", name))
		_ = admin.Close(ctx)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := admin.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s", name)); err != nil {
		t.Fatalf("create database: %v", err)
	}
	if idx := lastIndexByte(base, '/'); idx >= 0 {
		return base[:idx+1] + name
	}
	return base
}

// withMigrateDatabase copies the parsed config with a different database.
func withMigrateDatabase(cfg *pgx.ConnConfig, database string) *pgx.ConnConfig {
	copied := *cfg
	copied.Database = database
	return &copied
}

// lastIndexByte is strings.LastIndex for one byte, kept local so the test
// file's imports stay the executable's own shape.
func lastIndexByte(s string, b byte) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == b {
			return i
		}
	}
	return -1
}

// startMigrateChild launches this binary as `waxprep migrate` with the
// given environment and captures its stderr.
func startMigrateChild(t *testing.T, settings map[string]string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("test binary path could not be discovered: %v", err)
	}
	cmd := exec.Command(executable, argMigrate)
	cmd.Env = childEnv(settings)
	stderr := new(bytes.Buffer)
	cmd.Stderr = stderr
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("child could not be started: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	return cmd, stderr
}

// TestMigrateCommandAppliesTheApprovedList proves the executable's release
// step end to end: the child process applies the approved migration list
// to a fresh database, exits cleanly, a second run is the idempotent
// no-op, and the history carries fingerprints.
func TestMigrateCommandAppliesTheApprovedList(t *testing.T) {
	dsn := createMigrateTestDatabase(t)
	settings := map[string]string{
		envWaxprepInternal:    envWaxprepInternalOn,
		migrateEnvEnvironment: migrateEnvDevelopment,
		migrateEnvSecretURL:   dsn,
	}

	cmd, stderr := startMigrateChild(t, settings)
	if code := waitChild(t, cmd, stderr, migrateChildBudget); code != exitClean {
		t.Fatalf("the migrate child must exit cleanly, got %d; stderr:\n%s", code, stderr.String())
	}

	cmd, stderr = startMigrateChild(t, settings)
	if code := waitChild(t, cmd, stderr, migrateChildBudget); code != exitClean {
		t.Fatalf("the second migrate child must exit cleanly, got %d; stderr:\n%s", code, stderr.String())
	}

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	var exists bool
	if err := conn.QueryRow(ctx, "SELECT to_regclass('public.job_records') IS NOT NULL").Scan(&exists); err != nil || !exists {
		t.Fatalf("the child must have created the job store's table, err=%v exists=%v", err, exists)
	}
	var count int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM waxprep_migrations").Scan(&count); err != nil {
		t.Fatalf("count history: %v", err)
	}
	if count == 0 {
		t.Fatalf("the child must have recorded the applied history")
	}
	var incomplete int
	if err := conn.QueryRow(ctx,
		"SELECT count(*) FROM waxprep_migrations WHERE fingerprint = '' OR owner = ''").Scan(&incomplete); err != nil || incomplete != 0 {
		t.Fatalf("every recorded step must carry its owner and fingerprint, err=%v incomplete=%d", err, incomplete)
	}
}

// TestMigrateCommandFailsClosedWithoutTheCredential proves the child exits
// with the failure code when the migrator credential is not provisioned —
// the release step never borrows the application's credential.
func TestMigrateCommandFailsClosedWithoutTheCredential(t *testing.T) {
	cmd, stderr := startMigrateChild(t, map[string]string{
		envWaxprepInternal:    envWaxprepInternalOn,
		migrateEnvEnvironment: migrateEnvDevelopment,
	})
	if code := waitChild(t, cmd, stderr, migrateChildBudget); code != exitFailed {
		t.Fatalf("the migrate child without a credential must exit %d, got %d; stderr:\n%s", exitFailed, code, stderr.String())
	}
}
