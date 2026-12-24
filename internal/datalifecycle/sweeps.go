package datalifecycle

import (
	"context"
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
	objects, err := s.objects.ListByKind(ctx, objectstore.KindQuery{Tenant: tenant, Limit: sample})
	if err != nil {
		return RecoveryOutcomeSummary{}, err
	}
	now := s.now()
	manifest := make([]byte, 0, 1024)
	verified := 0
	for _, summary := range objects {
		stream, _, err := s.objects.Read(ctx, summary.Ref, objectstore.RangeSpec{}, objectstore.VerifyFull)
		if err != nil {
			continue
		}
		if err := stream.Close(); err != nil {
			continue
		}
		verified++
		manifest = append(manifest, []byte(summary.Ref.Object.String()+"\n")...)
	}
	outcome := lifecyclemodel.OutcomeSucceeded
	if len(objects) > 0 && verified < len(objects) {
		outcome = lifecyclemodel.OutcomeFailed
	}
	err = s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
		inserted, err := s.store.InsertRecoveryRecord(ctx, r, lifecyclemodel.RecoveryRecord{
			ID: lifecyclemodel.NewRecoveryID(), ManifestKind: lifecyclemodel.ManifestDrill,
			Manifest: manifest, StartedAt: now,
		})
		if err != nil {
			return err
		}
		return s.store.FinishRecoveryRecord(ctx, r, inserted.ID, outcome, s.now(), "")
	})
	if err != nil {
		return RecoveryOutcomeSummary{}, err
	}
	return RecoveryOutcomeSummary{Sampled: len(objects), Verified: verified, Outcome: string(outcome)}, nil
}

// RecoveryOutcomeSummary is the drill's report.
type RecoveryOutcomeSummary struct {
	Sampled  int
	Verified int
	Outcome  string
}
