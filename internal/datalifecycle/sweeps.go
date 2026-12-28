package datalifecycle

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle/internal/lifecyclemodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// RetentionTargets are the owner-provided technical-record prune operations
// the retention sweep drives (research Part 8.3, decision D4): the identity
// security-event prune and the scheduler's ended-schedule prune. Jobs'
// finished-record retention stays the jobs housekeeping's own mechanic; the
// lifecycle engine is the policy authority, the owners stay the mechanics.
type RetentionTargets struct {
	// PruneSecurityEvents removes security events that occurred before the
	// cutoff; identity's deliberate, service-principal-only addition.
	PruneSecurityEvents func(ctx context.Context, before time.Time) (int64, error)
	// PruneEnded removes ended schedules before the cutoff; the scheduler's
	// owner-provided operation.
	PruneEnded func(ctx context.Context, before time.Time) (int64, error)
	// SecurityEventRetention is the configured budget for the security-event
	// prune (WAXPREP_IDENTITY_SECURITY_EVENT_RETENTION).
	SecurityEventRetention time.Duration
	// ScheduleRetention is the ended-schedule retention window.
	ScheduleRetention time.Duration
}

// RunRetentionSweep prunes the technical records whose retention budgets
// the configuration already recorded: security events and ended schedules
// older than their configured windows. This is system-record hygiene
// through the owners' own operations — never student-data deletion, and
// the line between the two is the review round's to check.
func (s *Service) RunRetentionSweep(ctx context.Context, targets RetentionTargets) (int64, error) {
	sec, ok := identity.FromContext(ctx)
	if !ok {
		return 0, faults.New(faults.CategoryValidation, codeNoContext, detailNoContext)
	}
	if sec.Kind() != identity.KindService {
		return 0, faults.New(faults.CategoryAuthorization, codePolicyInactive, detailPolicyInactive)
	}
	now := s.now()
	var total int64
	if targets.PruneSecurityEvents != nil && targets.SecurityEventRetention > 0 {
		removed, err := targets.PruneSecurityEvents(ctx, now.Add(-targets.SecurityEventRetention))
		if err != nil {
			return total, err
		}
		total += removed
	}
	if targets.PruneEnded != nil && targets.ScheduleRetention > 0 {
		removed, err := targets.PruneEnded(ctx, now.Add(-targets.ScheduleRetention))
		if err != nil {
			return total, err
		}
		total += removed
	}
	return total, nil
}

// RunRestoreDrill practises the backup promise on the owner's cadence: it
// samples committed objects, restores their bytes through the public read
// path, hashes them against the recorded content addresses, records one
// recovery record with the outcome, and abandons the drill bytes to the
// orphan reaper's housekeeping — a drill that deletes nothing itself.
func (s *Service) RunRestoreDrill(ctx context.Context, tenant identity.TenantID, sample int) (RecoveryOutcomeSummary, error) {
	sec, ok := identity.FromContext(ctx)
	if !ok {
		return RecoveryOutcomeSummary{}, faults.New(faults.CategoryValidation, codeNoContext, detailNoContext)
	}
	if sec.Tenant() != tenant {
		return RecoveryOutcomeSummary{}, faults.New(faults.CategoryAuthorization, codeWrongTenant, detailWrongTenant)
	}
	// The sample crosses every kind: the drill samples committed objects,
	// not one kind's — the all-kinds sample read answers it.
	objects, err := s.objects.Sample(ctx, tenant, sample)
	if err != nil {
		return RecoveryOutcomeSummary{}, err
	}
	now := s.now()
	// The manifest is the drill's own evidence document: the sampled
	// object versions with each sample's outcome. The record's own columns
	// carry the start, the finish and the outcome; the document carries the
	// sampled evidence set — never a duplicate of the columns, because a
	// second home for a fact is drift surface for zero evidence value.
	entries := make([]drillSample, 0, len(objects))
	verified := 0
	for _, summary := range objects {
		entry := drillSample{Object: summary.Ref.Object.String(), Version: int(summary.Ref.Version)}
		stream, stat, err := s.objects.Read(ctx, summary.Ref, objectstore.RangeSpec{}, objectstore.VerifyFull)
		if err != nil {
			entry.Outcome = objectstore.OutcomeFailed
			entries = append(entries, entry)
			continue
		}
		// The drill drains the restored bytes and hashes them itself
		// against the recorded content address — the manifest's promise is
		// the drill's own proof, never the read path's side row.
		hasher := sha256.New()
		_, copyErr := io.Copy(hasher, stream)
		closeErr := stream.Close()
		if copyErr != nil || closeErr != nil || !bytes.Equal(hasher.Sum(nil), stat.Blob.Hash[:]) {
			entry.Outcome = objectstore.OutcomeFailed
			entries = append(entries, entry)
			continue
		}
		entry.Hash = stat.Blob.Hash.String()
		entry.Outcome = objectstore.OutcomePassed
		entries = append(entries, entry)
		verified++
	}
	outcome := lifecyclemodel.OutcomeSucceeded
	if len(objects) > 0 && verified < len(objects) {
		outcome = lifecyclemodel.OutcomeFailed
	}
	manifest, err := json.Marshal(drillManifest{Version: drillManifestVersion, Sampled: entries})
	if err != nil {
		return RecoveryOutcomeSummary{}, err
	}
	var recordID lifecyclemodel.RecoveryID
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		inserted, err := s.store.InsertRecoveryRecord(ctx, r, lifecyclemodel.RecoveryRecord{
			ID: lifecyclemodel.NewRecoveryID(), ManifestKind: lifecyclemodel.ManifestDrill,
			Manifest: manifest, StartedAt: now, Outcome: lifecyclemodel.OutcomeRunning,
		})
		if err != nil {
			return err
		}
		recordID = inserted.ID
		// The finished row is the evidence document's home: the reference is
		// the row's own identifier, the drill-log scheme the record's own.
		return s.store.FinishRecoveryRecord(ctx, r, inserted.ID, outcome, s.now(),
			drillEvidenceScheme+inserted.ID.String())
	})
	if err != nil {
		return RecoveryOutcomeSummary{}, err
	}
	s.noteDrillOutcome(string(outcome), s.now())
	return RecoveryOutcomeSummary{Record: recordID, Sampled: len(objects), Verified: verified, Outcome: string(outcome)}, nil
}

// RecoveryOutcomeSummary is the drill's report: the recovery record's
// identifier, the sample counts and the outcome token.
type RecoveryOutcomeSummary struct {
	Record   lifecyclemodel.RecoveryID
	Sampled  int
	Verified int
	Outcome  string
}

// drillManifest is the restore drill's evidence document (version 1): the
// sampled object versions with each sample's outcome. The manifest is a
// serialized technical document — identifiers, version numbers, content
// addresses and outcome tokens, never content.
type drillManifest struct {
	Version int           `json:"v"`
	Sampled []drillSample `json:"sampled"`
}

// drillSample is one sampled object's drill outcome.
type drillSample struct {
	Object  string `json:"object"`
	Version int    `json:"version"`
	Hash    string `json:"hash,omitempty"`
	Outcome string `json:"outcome"`
}

// The drill document's version gate and the evidence scheme, named once so
// the encoder, the manifest and the record's evidence reference agree.
const (
	drillManifestVersion = 1
	drillEvidenceScheme  = "drill-log://"
)
