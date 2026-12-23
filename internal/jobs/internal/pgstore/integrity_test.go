// The Stage 06 integrity proofs for the job tables: the migration v3 rules
// — state and effect-safety vocabularies, non-negative counts, a running
// job's mandatory lease owner, attempt outcomes — refuse impossible rows
// at the database, through the pool's own statement surface, so the
// translation table and the integrity rules are proven together.

package pgstore

import (
	"context"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
)

// rawJobColumns is the full job_records column list, in insert order, with
// the placeholders one raw probe needs.
const rawJobColumns = `kind, payload_version, payload, queue, priority, state, run_at, deadline,
    max_attempts, attempts, snoozes, refunds, fence, lease_owner, lease_expires_at,
    idempotency_key, concurrency_key, effect_safety, effect_started, cancel_requested,
    fault_code, trace_parent, created_at, updated_at`

// TestIntegrityConstraintsRefuseImpossibleRows proves the migration v3
// rules bite: an impossible state, a negative count, an unleased running
// job, an undeclared effect safety and an undeclared attempt outcome are
// all refused by the database itself, while the valid baseline row lands.
func TestIntegrityConstraintsRefuseImpossibleRows(t *testing.T) {
	pool := newTestPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	insert := func(state, effectSafety, leaseOwner string, attempts int) error {
		_, err := pool.Exec(ctx, `INSERT INTO job_records (id, `+rawJobColumns+`)
VALUES (gen_random_uuid(), 'integrity-probe', 1, '\x01', 'probe', 0, $1, now(), now() + interval '1 hour',
    3, $2, 0, 0, 0, $3, 'epoch', 'probe-key-' || gen_random_uuid()::text, '',
    $4, false, false, '', '', now(), now())`, state, attempts, leaseOwner, effectSafety)
		return err
	}

	// The valid baseline lands.
	if err := insert("pending", "repeatable", "", 0); err != nil {
		t.Fatalf("the valid baseline row must insert, got %v", err)
	}

	for _, probe := range []struct {
		name         string
		state        string
		effectSafety string
		leaseOwner   string
		attempts     int
	}{
		{"impossible state", "drifting", "repeatable", "", 0},
		{"negative attempts", "pending", "repeatable", "", -1},
		{"running without a lease owner", "running", "repeatable", "", 0},
		{"undeclared effect safety", "pending", "sometimes", "", 0},
	} {
		t.Run(probe.name, func(t *testing.T) {
			err := insert(probe.state, probe.effectSafety, probe.leaseOwner, probe.attempts)
			if err == nil {
				t.Fatalf("the impossible row must be refused")
			}
			assertIntegrityFault(t, err)
		})
	}

	// The attempt table's outcome vocabulary refuses an undeclared outcome.
	job := newJob(t, jobmodel.Kind("integrity-attempt"), jobmodel.Queue("probe"), "integrity", 1, "")
	if err := store.Enqueue(ctx, job); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	claimed, ok, err := store.Claim(ctx, jobmodel.ClaimRequest{Worker: jobmodel.WorkerID("probe"), Queues: []jobmodel.Queue{jobmodel.Queue("probe")}, LeaseDuration: time.Minute})
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO job_attempts
(job_id, attempt, lease_owner, started_at, ended_at, outcome, fault_code)
VALUES ($1, 1, 'probe', now(), now(), 'vanished', '')`, uuidArg(claimed.ID))
	if err == nil {
		t.Fatalf("the undeclared attempt outcome must be refused")
	}
	assertIntegrityFault(t, err)
}

// assertIntegrityFault proves the refused insert surfaces as the
// translated integrity fault through the pool's statement surface.
func assertIntegrityFault(t *testing.T, err error) {
	t.Helper()
	code, ok := faults.CodeOf(err)
	if !ok {
		t.Fatalf("the refused insert must carry a fault, got %T: %v", err, err)
	}
	if code != "PERSIST-INTEGRITY" {
		t.Fatalf("the refused insert must carry PERSIST-INTEGRITY, got %s (%v)", code, err)
	}
}
