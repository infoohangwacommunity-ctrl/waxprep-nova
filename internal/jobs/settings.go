package jobs

import (
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Fault code and details for engine settings validation, fixed technical
// strings.
const (
	codeInvalidSettings = "JOBS-INVALID-SETTINGS"

	detailSettingsSlots     = "the worker slot count must be positive"
	detailSettingsQueues    = "the queue list must name at least one non-empty queue, each once"
	detailSettingsLease     = "the lease duration must be positive"
	detailSettingsHeartbeat = "the heartbeat interval must be positive and shorter than the lease"
	detailSettingsPoll      = "the poll interval must be positive"
	detailSettingsBatch     = "the claim batch size must be positive"
	detailSettingsDrain     = "the drain reserve must be non-negative and shorter than the lease"
	detailSettingsSnooze    = "the snooze limit must allow at least one snooze"
	detailSettingsMaint     = "the maintenance interval must be positive"
	detailSettingsRetention = "the retention window must be positive"
)

// Settings is the engine's validated operating configuration: how many
// workers it runs, which queues it serves, how leases and heartbeats beat,
// how it polls and drains, how often it self-enqueues maintenance and how
// long finished records survive. The composition root maps it from the
// validated configuration once; the engine never re-reads the environment.
type Settings struct {
	// Slots is the number of concurrent handler runs; a job is claimed only
	// when a slot is free.
	Slots int
	// Queues lists the queues this engine serves, each named once.
	Queues []Queue
	// Lease is how long a claim holds before a reaper may recover it.
	Lease time.Duration
	// Heartbeat is the lease renewal interval and the reaper's pass
	// interval; it must be shorter than the lease.
	Heartbeat time.Duration
	// Poll is the claimer's tick.
	Poll time.Duration
	// BatchSize bounds how many jobs one poll tick claims.
	BatchSize int
	// DrainReserve is the part of the Stop budget held back after the
	// drain deadline, for releasing jobs and closing the store.
	DrainReserve time.Duration
	// SnoozeLimit bounds consecutive snoozes before the job fails.
	SnoozeLimit int
	// MaintenanceInterval is how often the engine self-enqueues the
	// maintenance job.
	MaintenanceInterval time.Duration
	// Retention is how long finished records survive before pruning.
	Retention time.Duration
}

// Validate proves the settings are internally consistent. An engine built
// from invalid settings cannot honour its own lease and drain promises, so
// construction fails closed with a JOBS-INVALID-SETTINGS fault.
func (s Settings) Validate() error {
	if s.Slots < 1 {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailSettingsSlots)
	}
	if err := validateQueues(s.Queues); err != nil {
		return err
	}
	if s.Lease <= 0 {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailSettingsLease)
	}
	if s.Heartbeat <= 0 || s.Heartbeat >= s.Lease {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailSettingsHeartbeat)
	}
	if s.Poll <= 0 {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailSettingsPoll)
	}
	if s.BatchSize < 1 {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailSettingsBatch)
	}
	if s.DrainReserve < 0 || s.DrainReserve >= s.Lease {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailSettingsDrain)
	}
	if s.SnoozeLimit < 1 {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailSettingsSnooze)
	}
	if s.MaintenanceInterval <= 0 {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailSettingsMaint)
	}
	if s.Retention <= 0 {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailSettingsRetention)
	}
	return nil
}

// validateQueues proves the engine serves at least one queue, that no queue
// name is empty and that each queue is named once: a duplicated queue would
// silently skew depth accounting and claims.
func validateQueues(queues []Queue) error {
	if len(queues) < 1 {
		return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailSettingsQueues)
	}
	seen := make(map[Queue]bool, len(queues))
	for _, queue := range queues {
		if queue == "" || seen[queue] {
			return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detailSettingsQueues)
		}
		seen[queue] = true
	}
	return nil
}
