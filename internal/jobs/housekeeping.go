package jobs

import (
	"log/slog"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/internal/jobmodel"
)

// reaperLoop recovers lapsed leases every heartbeat tick: running jobs whose
// leases expired return to pending when their effect safety allows a repeat
// and to uncertain when it does not. Any number of engines may reap
// concurrently — every recovery raises the fence, so a worker returning to a
// recovered job finds its completion rejected.
func (e *Engine) reaperLoop() {
	defer close(e.reaperDone)
	defer e.loopExits.Add(1)
	ticker := time.NewTicker(e.settings.Heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-e.root.Done():
			return
		case <-ticker.C:
			e.reapPass()
		}
	}
}

// reapPass runs one recovery pass and records what it moved: repeated
// recoveries are leases observed as lost (in a crash no worker is alive to
// count them, so the reaper is the honest reporter), and uncertain recoveries
// count on their own counter.
func (e *Engine) reapPass() {
	repeated, uncertain, err := e.store.RecoverLapsed(e.root, jobmodel.RecoverRequest{
		Now:   e.now(),
		Limit: e.settings.BatchSize,
	})
	if err != nil {
		e.withdrawStoreHealth()
		e.logger.Warn(e.root, eventRecoveryFailed, slog.Any(attrFault, err))
		return
	}
	e.restoreStoreHealth()
	if repeated > 0 {
		e.telemetry.recordLostLeases(e.root, int64(repeated))
	}
	if uncertain > 0 {
		e.telemetry.recordUncertain(e.root, int64(uncertain))
	}
}

// maintenanceLoop self-enqueues the engine's housekeeping job every
// maintenance interval. The idempotent enqueue absorbs the repeats: while
// the record exists no second one is created, exactly the cross-server
// behaviour the idempotency key exists for.
func (e *Engine) maintenanceLoop() {
	defer close(e.maintenanceDone)
	defer e.loopExits.Add(1)
	ticker := time.NewTicker(e.settings.MaintenanceInterval)
	defer ticker.Stop()
	for {
		select {
		case <-e.root.Done():
			return
		case <-ticker.C:
			e.maintenanceTick()
		}
	}
}

// maintenanceTick enqueues one maintenance job. A missing maintenance
// registration is a wiring defect — logged, never a store failure; a store
// failure withdraws readiness like every other store interaction.
func (e *Engine) maintenanceTick() {
	_, err := e.Enqueue(e.root, EnqueueRequest{
		Kind:           KindMaintenance,
		PayloadVersion: maintenancePayloadVersion,
		Payload:        []byte(maintenancePayloadJSON),
		RunAt:          e.now(),
		IdempotencyKey: maintenanceIdempotencyKey,
	})
	if err == nil {
		return
	}
	if code, ok := faults.CodeOf(err); ok && code == codeUnknownKind {
		e.logger.Warn(e.root, eventMaintenanceFailed, slog.String(attrCode, code))
		return
	}
	e.withdrawStoreHealth()
	e.logger.Warn(e.root, eventMaintenanceFailed, slog.Any(attrFault, err))
}
