package objectstore

import (
	"context"
	"errors"
	"io"
	"math"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/crypt"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/persistence"
)

// IntegrityFact carries the audit facts of one integrity outcome to the
// lifecycle seam: which blob, which check, which outcome and when. The
// lifecycle owner appends the integrity rollups, the quarantine and repair
// events, and the invalidation fan-out through the lineage edges.
type IntegrityFact struct {
	Tenant    identity.TenantID
	Blob      objectmodel.BlobRef
	CheckType string
	Outcome   string
	Checker   identity.PrincipalID
	CheckedAt time.Time
	// Check identifies the integrity-check row the fact describes; the
	// lifecycle owner cites it as the integrity trigger's source when the
	// outcome is a verified repair.
	Check objectmodel.CheckID
}

// RunAuditPass samples the tenant's available blobs oldest-verified first,
// fetches each through the provider, re-computes the content hash, and
// records one integrity-check row per pass. A failure quarantines the blob:
// every object version referencing it refuses byte reads, and the lifecycle
// seam records the fan-out. The pass is idempotent and repeatable — the
// registered objectstore-audit job kind drives it on the configured
// cadence.
func (s *Service) RunAuditPass(ctx context.Context, tenant identity.TenantID, limit int) (int, error) {
	sec, err := secured(ctx)
	if err != nil {
		return 0, err
	}
	if err := requireTenant(sec, tenant); err != nil {
		return 0, err
	}
	if _, err := s.decide(ctx, sec, identity.ActionObjectManage, identity.Resource{
		Shape: identity.ResourceTenant, Tenant: sec.Tenant(),
	}); err != nil {
		return 0, err
	}
	keys, provider, store, _, err := s.live()
	if err != nil {
		return 0, err
	}
	candidates, err := store.BlobsForAudit(ctx, tenant, limit)
	if err != nil {
		return 0, err
	}
	// The configured rate bounds what fraction of the batch the pass
	// verifies — the store's oldest-verified-first ordering is the age
	// weighting, the rate the reduction. The reconcile pass applies no
	// rate: it is a consistency walk, not a verification sample.
	candidates = auditSample(candidates, s.settings.AuditSampleRate)
	checked := 0
	for _, ref := range candidates {
		blob, err := store.Blob(ctx, ref)
		if err != nil {
			if errors.Is(err, objectmodel.ErrBlobNotFound) {
				continue
			}
			return checked, err
		}
		outcome, err := s.verifyBlob(ctx, keys, provider, blob)
		if err != nil {
			return checked, err
		}
		checked++
		now := s.now()
		if err := s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
			check := objectmodel.IntegrityCheck{
				ID: objectmodel.NewCheckID(), Tenant: tenant, Blob: ref,
				CheckType: objectmodel.CheckTypeAudit, Outcome: outcome,
				Checker: sec.Principal(), CheckedAt: now,
			}
			if err := store.InsertIntegrityCheck(ctx, r, check); err != nil {
				return err
			}
			if outcome == objectmodel.OutcomePassed {
				return store.TouchBlobVerified(ctx, r, ref, now)
			}
			if err := store.SetBlobState(ctx, r, ref, objectmodel.BlobQuarantined, now); err != nil {
				return err
			}
			if sink := s.sinkOf(); sink != nil {
				return sink.OnIntegrity(ctx, r, IntegrityFact{
					Tenant: tenant, Blob: ref, CheckType: objectmodel.CheckTypeAudit,
					Outcome: objectmodel.OutcomeFailed, Checker: sec.Principal(), CheckedAt: now,
				})
			}
			return nil
		}); err != nil {
			return checked, err
		}
		s.meter.recordAudit(ctx, objectmodel.CheckTypeAudit, outcome)
		if outcome == objectmodel.OutcomeFailed {
			s.meter.quarantines.Add(ctx, 1)
			s.logger.Warn(ctx, eventQuarantine)
			// The repair checkpoint: when the provider's own versioning
			// holds a prior good version of the bytes, re-put from it,
			// verify, and un-quarantine — audited as the repair. Without
			// the capability or a verifying version, the blob stays
			// quarantined — honesty over invention.
			repaired, err := s.repairFromVersions(ctx, keys, provider, store, tenant, ref, blob, sec)
			if err != nil {
				return checked, err
			}
			if repaired {
				s.meter.repairs.Add(ctx, 1)
				s.logger.Info(ctx, eventRepair)
			}
		}
	}
	return checked, nil
}

// RunReconcilePass walks the three metadata/bytes consistency invariants
// for one tenant on the sweeper's cadence: expired staging sessions are
// abandoned and their never-committed bytes reaped; blob rows whose
// provider bytes are absent are quarantined; recomputed reference counts
// that disagree with the stored counts are a fail-loud drift fault, never a
// silent correction — a drift is evidence of a bug or an intrusion and both
// deserve eyes.
func (s *Service) RunReconcilePass(ctx context.Context, tenant identity.TenantID, limit int) (int, error) {
	sec, err := secured(ctx)
	if err != nil {
		return 0, err
	}
	if err := requireTenant(sec, tenant); err != nil {
		return 0, err
	}
	if _, err := s.decide(ctx, sec, identity.ActionObjectManage, identity.Resource{
		Shape: identity.ResourceTenant, Tenant: sec.Tenant(),
	}); err != nil {
		return 0, err
	}
	_, provider, store, _, err := s.live()
	if err != nil {
		return 0, err
	}
	// The footprint gauges ride the reconcile pass — the one pass that
	// already walks the metadata: the counts and the headroom ratio record
	// per pass, and a read failure logs loudly without failing the sweep.
	usage, err := store.TenantUsage(ctx, tenant)
	if err != nil {
		s.logger.Warn(ctx, eventUsageReadFailed)
	} else {
		blobs, countErr := store.CountBlobs(ctx, tenant)
		if countErr != nil {
			s.logger.Warn(ctx, eventBlobsReadFailed)
		} else {
			s.meter.recordFootprint(ctx, usage, blobs, s.settings.Quotas)
		}
	}
	now := s.now()
	reaped := 0
	// Invariant (a): expired staging sessions. The bytes were never data:
	// reaping them is housekeeping, and the reaper is one of exactly three
	// sanctioned call sites of the destructive SPI — all three on
	// session-scoped staging keys, never a content-addressed key.
	expired, err := store.ExpiredStagingTransfers(ctx, tenant, now, limit)
	if err != nil {
		return 0, err
	}
	for _, transfer := range expired {
		if transfer.ProviderUploadID != "" {
			handle := objectmodel.MultipartHandle{UploadID: transfer.ProviderUploadID}
			if err := provider.AbortMultipart(ctx, handle); err != nil && !errors.Is(err, objectmodel.ErrUploadNotFound) {
				return reaped, err
			}
		}
		// The session's staged bytes never became an object, and the
		// session's own staging key is the only key its bytes ever
		// occupied — the reaper never touches a content-addressed key.
		if err := provider.DeleteIfUnreferenced(ctx, stagingKeyOf(transfer.Tenant, transfer.ID)); err != nil {
			return reaped, err
		}
		if err := s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
			return store.SetTransferState(ctx, r, tenant, transfer.ID, objectmodel.TransferStaging, objectmodel.TransferAbandoned, now)
		}); err != nil {
			return reaped, err
		}
		reaped++
	}
	// Invariants (b) and (c): the blob rows the audit sample covers must
	// agree with the provider and with the version rows. Absent provider
	// bytes on a referenced blob quarantine it (dangling); a stored count
	// that disagrees with the recomputed citations is the fail-loud drift
	// fault, never a silent correction.
	candidates, err := store.BlobsForAudit(ctx, tenant, limit)
	if err != nil {
		return reaped, err
	}
	for _, ref := range candidates {
		blob, err := store.Blob(ctx, ref)
		if err != nil {
			if errors.Is(err, objectmodel.ErrBlobNotFound) {
				continue
			}
			return reaped, err
		}
		citations, err := store.CountBlobReferences(ctx, tenant, ref)
		if err != nil {
			return reaped, err
		}
		if citations != blob.RefCount {
			s.meter.recordDrift(ctx)
			s.logger.Warn(ctx, eventDrift)
			return reaped, faults.New(faults.CategoryInternal, codeRefcountDrift, detailRefcountDrift)
		}
		if _, err := provider.Head(ctx, blob.ProviderKey); err != nil {
			if !errors.Is(err, objectmodel.ErrBlobNotFound) {
				return reaped, err
			}
			if err := s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
				if err := store.SetBlobState(ctx, r, ref, objectmodel.BlobQuarantined, now); err != nil {
					return err
				}
				if sink := s.sinkOf(); sink != nil {
					return sink.OnIntegrity(ctx, r, IntegrityFact{
						Tenant: tenant, Blob: ref, CheckType: objectmodel.CheckTypeAudit,
						Outcome: objectmodel.OutcomeFailed, Checker: sec.Principal(), CheckedAt: now,
					})
				}
				return nil
			}); err != nil {
				return reaped, err
			}
			s.meter.quarantines.Add(ctx, 1)
		}
	}
	return reaped, nil
}

// verifyBlob fetches one blob through the provider, decrypts and hashes it,
// and reports the outcome: passed when the recomputed content address
// equals the recorded one, failed otherwise.
func (s *Service) verifyBlob(ctx context.Context, keys *crypt.KeySet, provider objectmodel.Provider, blob objectmodel.BlobRecord) (string, error) {
	stream, _, err := provider.Get(ctx, blob.ProviderKey, objectmodel.RangeSpec{})
	if err != nil {
		if errors.Is(err, objectmodel.ErrBlobNotFound) {
			return objectmodel.OutcomeFailed, nil
		}
		return "", err
	}
	defer stream.Close()
	plain := keys.OpenStream(blob.Tenant, stream, blob.KeyVersion)
	hasher := newHashAccumulator()
	if _, err := io.Copy(hashWriteCloser{hash: hasher}, plain); err != nil {
		return objectmodel.OutcomeFailed, nil
	}
	if !hasher.matches(blob.Hash) {
		return objectmodel.OutcomeFailed, nil
	}
	return objectmodel.OutcomePassed, nil
}

// repairFromVersions attempts the provider-version repair: when the
// provider offers version history, the prior versions of the blob's key
// are walked newest-first, each re-put through the provider's own versioned
// self-copy and re-verified against the recorded content address; the
// first match un-quarantines the blob, records the repair check row and
// hands the lifecycle seam the verified-repair fact. A provider without
// the capability, an empty history, or no version that verifies leaves the
// blob quarantined — the repair is honesty over invention.
func (s *Service) repairFromVersions(ctx context.Context, keys *crypt.KeySet, provider objectmodel.Provider, store objectmodel.Store, tenant identity.TenantID, ref objectmodel.BlobRef, blob objectmodel.BlobRecord, sec identity.SecurityContext) (bool, error) {
	history, ok := provider.(objectmodel.VersionHistory)
	if !ok {
		return false, nil
	}
	versions, err := history.ListVersions(ctx, blob.ProviderKey)
	if err != nil {
		return false, err
	}
	if len(versions) < 2 {
		return false, nil // the current bytes are the only version — nothing to re-put from
	}
	// The newest version is the current bytes; the repair walks the prior
	// ones newest-first and takes the first that verifies.
	for _, version := range versions[1:] {
		if err := history.RestoreVersion(ctx, blob.ProviderKey, version.ID); err != nil {
			return false, err
		}
		outcome, err := s.verifyBlob(ctx, keys, provider, blob)
		if err != nil {
			return false, err
		}
		if outcome != objectmodel.OutcomePassed {
			continue
		}
		now := s.now()
		if err := s.pool.WithRunnerTx(ctx, func(ctx context.Context, r persistence.Runner) error {
			check := objectmodel.IntegrityCheck{
				ID: objectmodel.NewCheckID(), Tenant: tenant, Blob: ref,
				CheckType: objectmodel.CheckTypeRepair, Outcome: objectmodel.OutcomePassed,
				Checker: sec.Principal(), CheckedAt: now,
			}
			if err := store.InsertIntegrityCheck(ctx, r, check); err != nil {
				return err
			}
			if err := store.SetBlobState(ctx, r, ref, objectmodel.BlobAvailable, now); err != nil {
				return err
			}
			if sink := s.sinkOf(); sink != nil {
				return sink.OnIntegrity(ctx, r, IntegrityFact{
					Tenant: tenant, Blob: ref, CheckType: objectmodel.CheckTypeRepair,
					Outcome: objectmodel.OutcomePassed, Checker: sec.Principal(), CheckedAt: now,
					Check: check.ID,
				})
			}
			return nil
		}); err != nil {
			return false, err
		}
		s.meter.recordAudit(ctx, objectmodel.CheckTypeRepair, objectmodel.OutcomePassed)
		return true, nil
	}
	return false, nil
}

// auditSample cuts the oldest-verified-first candidate list to the
// configured fraction: the store's ordering is the age weighting, the rate
// bounds how much of the batch the pass verifies, and at least one
// candidate is always checked when any exist — a rate that rounds to zero
// on a small batch is not a skipped audit.
func auditSample(candidates []objectmodel.BlobRef, rate float64) []objectmodel.BlobRef {
	if len(candidates) == 0 || rate >= 1 {
		return candidates
	}
	count := int(math.Ceil(rate * float64(len(candidates))))
	if count < 1 {
		count = 1
	}
	if count > len(candidates) {
		count = len(candidates)
	}
	return candidates[:count]
}
