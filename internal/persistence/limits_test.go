// The Stage 06 limit tests: the query, lock-wait and idle-transaction
// budgets the pool installs must be live on the connections the pool
// actually opens; the production transport rule must refuse every weaker
// sslmode before a connection exists; and Stop must honour the caller's
// budget and report what was stuck instead of waiting forever.

package persistence

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// limitedSettings are the budget-bearing settings the limit tests use:
// distinctive values, so a passing assertion cannot be an accident of
// defaults matching.
func limitedSettings() Settings {
	s := testSettings()
	s.StatementTimeout = 7 * time.Second
	s.LockTimeout = 3 * time.Second
	s.IdleTxTimeout = 21 * time.Second
	return s
}

// TestStatementLimitsAreLiveOnPoolConnections proves the budgets the pool
// installs reach the server: a connection acquired from the started pool
// reports the configured statement, lock and idle-transaction budgets in
// its own session settings, read back from pg_settings so the check is the
// server's word, not the client's intention.
func TestStatementLimitsAreLiveOnPoolConnections(t *testing.T) {
	dsn := createTestDatabase(t)
	pool, err := New(limitedSettings(), testScope(t, dsn), testLogger(t), tinyMigrations())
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

	rows := []struct {
		setting string
		want    int64
	}{
		{"statement_timeout", (7 * time.Second).Milliseconds()},
		{"lock_timeout", (3 * time.Second).Milliseconds()},
		{"idle_in_transaction_session_timeout", (21 * time.Second).Milliseconds()},
	}
	for _, row := range rows {
		var setting string
		err := pool.QueryRow(context.Background(),
			"SELECT setting FROM pg_settings WHERE name = $1", row.setting).Scan(&setting)
		if err != nil {
			t.Fatalf("read %s: %v", row.setting, err)
		}
		var got int64
		if _, err := parseInt(setting, &got); err != nil || got != row.want {
			t.Fatalf("%s = %q (parsed %d), want %d ms", row.setting, setting, got, row.want)
		}
	}
}

// parseInt is the tiny integer parser the assertion above needs, without
// importing strconv twice around the test file's shape.
func parseInt(text string, out *int64) (int64, error) {
	neg := false
	digits := text
	if len(digits) > 0 && (digits[0] == '-' || digits[0] == '+') {
		neg = digits[0] == '-'
		digits = digits[1:]
	}
	if digits == "" {
		return 0, errors.New("empty number")
	}
	var value int64
	for i := 0; i < len(digits); i++ {
		c := digits[i]
		if c < '0' || c > '9' {
			return 0, errors.New("not a digit")
		}
		value = value*10 + int64(c-'0')
	}
	if neg {
		value = -value
	}
	*out = value
	return value, nil
}

// TestStartRefusesUnverifiedTransportWhenRequired proves the production
// transport rule fails closed before a connection exists: sslmode=disable,
// an unspecified mode (the driver's prefer default) and sslmode=require
// all refuse to start with the TLS fault, because none of them verify the
// server's identity. The refusal happens at configuration time, so no TLS
// server is needed to prove it.
func TestStartRefusesUnverifiedTransportWhenRequired(t *testing.T) {
	cases := []struct {
		name string
		uri  string
	}{
		{"disable", "postgres://waxprep@127.0.0.1:5432/postgres?sslmode=disable"},
		{"unspecified prefer default", "postgres://waxprep@127.0.0.1:5432/postgres"},
		{"require without verification", "postgres://waxprep@127.0.0.1:5432/postgres?sslmode=require"},
		{"verify-ca without hostname", "postgres://waxprep@127.0.0.1:5432/postgres?sslmode=verify-ca"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings := testSettings()
			settings.RequireVerifiedTLS = true
			pool, err := New(settings, testScope(t, tc.uri), testLogger(t), tinyMigrations())
			if err != nil {
				t.Fatalf("new: %v", err)
			}
			startErr := pool.Start(context.Background())
			if startErr == nil {
				_ = pool.Stop(context.Background())
				t.Fatalf("start must refuse the unverified connection")
			}
			var fault *faults.Fault
			if !errors.As(startErr, &fault) {
				t.Fatalf("the refusal must be a fault, got %T: %v", startErr, startErr)
			}
			if fault.Code() != codeTLSRequired {
				t.Fatalf("refusal code: want %s, got %s", codeTLSRequired, fault.Code())
			}
			if fault.Category() != faults.CategoryConfiguration {
				t.Fatalf("refusal category: want configuration, got %s", fault.Category())
			}
		})
	}
}

// TestStartAllowsVerifiedTransportPastTheRule proves a verify-full URL
// passes the transport rule and fails later, at the dial or the ping — a
// different fault — so the rule refuses weakness without refusing TLS
// itself. The local test service speaks no TLS, which is exactly what
// makes the later failure distinguishable.
func TestStartAllowsVerifiedTransportPastTheRule(t *testing.T) {
	settings := testSettings()
	settings.RequireVerifiedTLS = true
	uri := "postgres://waxprep@127.0.0.1:5432/postgres?sslmode=verify-full"
	pool, err := New(settings, testScope(t, uri), testLogger(t), tinyMigrations())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	startErr := pool.Start(context.Background())
	if startErr == nil {
		t.Fatalf("the verify-full URL must still fail: the local service speaks no TLS")
	}
	var fault *faults.Fault
	if !errors.As(startErr, &fault) {
		t.Fatalf("the later failure must still be a fault, got %T: %v", startErr, startErr)
	}
	if fault.Code() == codeTLSRequired {
		t.Fatalf("verify-full must pass the transport rule, got the TLS refusal instead")
	}
}

// TestStartRefusesAWeakFallbackHost proves the transport rule checks every
// host a multi-host URL can open, not only the first: a verify-full primary
// with a unix-socket fallback — whose TLS configuration is nil, no TLS at
// all — refuses with the same TLS fault. Losing the fallback loop would
// pass the primary check and let a comma-separated production URL silently
// open its plaintext fallback, so this is the regression guard for the
// loop itself. The refusal happens at configuration time; the socket path
// never needs to exist.
func TestStartRefusesAWeakFallbackHost(t *testing.T) {
	settings := testSettings()
	settings.RequireVerifiedTLS = true
	uri := "postgres://waxprep@127.0.0.1:5432,/var/run/postgresql?sslmode=verify-full"
	pool, err := New(settings, testScope(t, uri), testLogger(t), tinyMigrations())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	startErr := pool.Start(context.Background())
	if startErr == nil {
		_ = pool.Stop(context.Background())
		t.Fatalf("start must refuse the unix-socket fallback")
	}
	var fault *faults.Fault
	if !errors.As(startErr, &fault) {
		t.Fatalf("the refusal must be a fault, got %T: %v", startErr, startErr)
	}
	if fault.Code() != codeTLSRequired {
		t.Fatalf("refusal code: want %s, got %s", codeTLSRequired, fault.Code())
	}
}

// TestStartAllowsTheSystemRootCertificateUpgrade proves sslmode=require
// with sslrootcert=system passes the transport rule: the driver upgrades
// that combination to full verification against the system store. The
// start must still fail later — the local service speaks no TLS — but with
// a connection fault, never the TLS refusal.
func TestStartAllowsTheSystemRootCertificateUpgrade(t *testing.T) {
	settings := testSettings()
	settings.RequireVerifiedTLS = true
	uri := "postgres://waxprep@127.0.0.1:5432/postgres?sslmode=require&sslrootcert=system"
	pool, err := New(settings, testScope(t, uri), testLogger(t), tinyMigrations())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	startErr := pool.Start(context.Background())
	if startErr == nil {
		_ = pool.Stop(context.Background())
		t.Fatalf("the system-root certificate URL must still fail: the local service speaks no TLS")
	}
	var fault *faults.Fault
	if !errors.As(startErr, &fault) {
		t.Fatalf("the later failure must be a fault, got %T: %v", startErr, startErr)
	}
	if fault.Code() == codeTLSRequired {
		t.Fatalf("require with the system root store must pass the transport rule, got the TLS refusal instead")
	}
}

// TestStartRefusesAFileRootCertificateWithoutHostnameVerification proves
// sslmode=require with a root certificate file still refuses: the driver
// treats that combination as verify-ca — the chain is checked but the
// hostname is not — and only full identity verification passes the rule.
// The certificate is minted in the test so no fixture file is trusted.
func TestStartRefusesAFileRootCertificateWithoutHostnameVerification(t *testing.T) {
	root := writeSelfSignedCertificate(t)
	settings := testSettings()
	settings.RequireVerifiedTLS = true
	uri := "postgres://waxprep@127.0.0.1:5432/postgres?sslmode=require&sslrootcert=" + root
	pool, err := New(settings, testScope(t, uri), testLogger(t), tinyMigrations())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	startErr := pool.Start(context.Background())
	if startErr == nil {
		_ = pool.Stop(context.Background())
		t.Fatalf("start must refuse verify-ca: the hostname is not verified")
	}
	var fault *faults.Fault
	if !errors.As(startErr, &fault) {
		t.Fatalf("the refusal must be a fault, got %T: %v", startErr, startErr)
	}
	if fault.Code() != codeTLSRequired {
		t.Fatalf("refusal code: want %s, got %s", codeTLSRequired, fault.Code())
	}
}

// writeSelfSignedCertificate mints one self-signed certificate, PEM-encoded
// into a temporary file, and returns its path: a parseable root-certificate
// file the driver will accept at configuration time.
func writeSelfSignedCertificate(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "waxprep-test-root"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		IsCA:         true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	path := filepath.Join(t.TempDir(), "root.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	return path
}

// TestStopHonoursTheBudgetAndReportsStuckConnections proves Stop answers
// the shutdown deadline instead of waiting for a stuck query: a connection
// held by a long statement keeps the pool from closing, Stop returns the
// stop-budget fault promptly, and the pool is stopped afterwards, so a
// second Stop is the idempotent success.
func TestStopHonoursTheBudgetAndReportsStuckConnections(t *testing.T) {
	dsn := createTestDatabase(t)
	pool, err := New(testSettings(), testScope(t, dsn), testLogger(t), tinyMigrations())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := pool.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}

	queryDone := make(chan error, 1)
	go func() {
		_, err := pool.Exec(context.Background(), "SELECT pg_sleep(2)")
		queryDone <- err
	}()
	// Let the statement take its connection before the stop races it.
	time.Sleep(300 * time.Millisecond)

	stopCtx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	stopErr := pool.Stop(stopCtx)
	if stopErr == nil {
		<-queryDone
		t.Fatalf("stop must report the budget expiry while a connection is stuck")
	}
	var fault *faults.Fault
	if !errors.As(stopErr, &fault) {
		t.Fatalf("the budget expiry must be a fault, got %T: %v", stopErr, stopErr)
	}
	if fault.Code() != codeStopExceeded {
		t.Fatalf("stop code: want %s, got %s", codeStopExceeded, fault.Code())
	}
	if fault.Category() != faults.CategoryShutdown {
		t.Fatalf("stop category: want shutdown, got %s", fault.Category())
	}

	// The stuck statement finishes on its own; a pool that already answered
	// its budget must still be stopped, so the second Stop succeeds
	// idempotently.
	if err := <-queryDone; err != nil {
		t.Logf("the stuck statement ended with %v, expected on a closing pool", err)
	}
	if err := pool.Stop(context.Background()); err != nil {
		t.Fatalf("second stop must succeed idempotently, got %v", err)
	}
}

// TestSettingsValidateRejectsMissingLimits proves the new budgets are
// mandatory: an otherwise valid pool with any unset limit is a
// construction fault, because an unbounded budget is the failure the
// limits exist to prevent.
func TestSettingsValidateRejectsMissingLimits(t *testing.T) {
	rows := []struct {
		name   string
		mutate func(*Settings)
	}{
		{"statement timeout", func(s *Settings) { s.StatementTimeout = 0 }},
		{"lock timeout", func(s *Settings) { s.LockTimeout = 0 }},
		{"idle transaction timeout", func(s *Settings) { s.IdleTxTimeout = 0 }},
		{"migration statement timeout", func(s *Settings) { s.MigrationStatementTimeout = 0 }},
		{"migration lock timeout", func(s *Settings) { s.MigrationLockTimeout = 0 }},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			settings := testSettings()
			row.mutate(&settings)
			err := settings.Validate()
			var fault *faults.Fault
			if !errors.As(err, &fault) {
				t.Fatalf("the unset limit must fault, got %T: %v", err, err)
			}
			if fault.Code() != codeInvalidSettings {
				t.Fatalf("fault code: want %s, got %s", codeInvalidSettings, fault.Code())
			}
		})
	}
}
