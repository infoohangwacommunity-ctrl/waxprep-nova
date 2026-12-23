// The Stage 06 integrity proofs for the schedule tables: the migration v4
// rules — schedule and occurrence state vocabularies, revision policies,
// a skipped occurrence's declared reason, and the occurrence-to-revision
// foreign key — refuse impossible rows at the database, through the pool's
// own statement surface, so the translation table and the integrity rules
// are proven together.

package pgstore

import (
	"context"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// TestIntegrityConstraintsRefuseImpossibleRows proves the migration v4
// rules bite: an impossible schedule or occurrence state, an undeclared
// missed policy, a skipped occurrence without a declared reason, and an
// occurrence pointing at a revision that does not exist are all refused
// by the database itself, while the valid baseline rows land.
func TestIntegrityConstraintsRefuseImpossibleRows(t *testing.T) {
	pool := newTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	seedSchedule := func(state string) error {
		_, err := pool.Exec(ctx, `INSERT INTO schedule_records
(id, owner, state, revision_number, next_due, fired_count, skipped_count, created_at, updated_at)
VALUES (gen_random_uuid(), 'integrity-owner', $1, 1, now(), 0, 0, now(), now())`, state)
		return err
	}
	if err := seedSchedule("active"); err != nil {
		t.Fatalf("the valid baseline schedule must insert, got %v", err)
	}
	if err := seedSchedule("hibernating"); err == nil {
		t.Fatalf("the impossible schedule state must be refused")
	} else {
		assertIntegrityFault(t, err)
	}

	// A revision's declared policy vocabulary.
	seedRevision := func(missedPolicy string, number int) error {
		_, err := pool.Exec(ctx, `INSERT INTO schedule_revisions
(schedule_id, number, zone_name, rules_json, instruction, missed_policy, overlap_policy, usefulness_interval, created_at)
VALUES ((SELECT id FROM schedule_records LIMIT 1), $1, 'UTC', '{}', 'instruction', $2, 'skip', 3600000000000, now())`, number, missedPolicy)
		return err
	}
	if err := seedRevision("run-once-late", 1); err != nil {
		t.Fatalf("the valid baseline revision must insert, got %v", err)
	}
	if err := seedRevision("sometimes", 2); err == nil {
		t.Fatalf("the undeclared missed policy must be refused")
	} else {
		assertIntegrityFault(t, err)
	}
	if err := seedRevision("skip", 0); err == nil {
		t.Fatalf("the zero revision number must be refused")
	} else {
		assertIntegrityFault(t, err)
	}

	// An occurrence's state vocabulary, its skipped reason, and its
	// revision pointer.
	seedOccurrence := func(state, skipReason string, revisionNumber int) error {
		_, err := pool.Exec(ctx, `INSERT INTO schedule_occurrences
(id, schedule_id, revision_number, due, state, skip_reason, created_at, dispatched_at)
VALUES (gen_random_uuid(), (SELECT id FROM schedule_records LIMIT 1), $1, now(), $2, $3, now(), now())`,
			revisionNumber, state, skipReason)
		return err
	}
	if err := seedOccurrence("recorded", "", 1); err != nil {
		t.Fatalf("the valid baseline occurrence must insert, got %v", err)
	}
	if err := seedOccurrence("skipped", "", 1); err == nil {
		t.Fatalf("a skipped occurrence without a declared reason must be refused")
	} else {
		assertIntegrityFault(t, err)
	}
	if err := seedOccurrence("skipped", "usefulness-window", 1); err != nil {
		t.Fatalf("a skipped occurrence with a declared reason must insert, got %v", err)
	}
	if err := seedOccurrence("drifting", "", 1); err == nil {
		t.Fatalf("the impossible occurrence state must be refused")
	} else {
		assertIntegrityFault(t, err)
	}
	if err := seedOccurrence("recorded", "", 99); err == nil {
		t.Fatalf("an occurrence pointing at a revision that does not exist must be refused")
	} else {
		assertIntegrityFault(t, err)
	}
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
