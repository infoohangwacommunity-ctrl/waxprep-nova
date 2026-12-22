package scheduler

import "time"

// Settings bounds the firing loop and the self-service schedule operations.
// Every value is a technical policy: how often due schedules are collected,
// how the recovery pass staggers its re-dispatches, and the per-owner
// limits that keep one owner from exhausting the schedule tables.
type Settings struct {
	// Poll is the firing loop's interval: every Poll the loop collects the
	// due schedules, applies the missed-run policies and dispatches.
	Poll time.Duration
	// RecoveryGrace is how long a recorded occurrence waits before the
	// recovery pass may re-dispatch it.
	RecoveryGrace time.Duration
	// RecoverySpread is the window the recovery pass staggers its
	// re-dispatches within, so recovering servers do not stampede.
	RecoverySpread time.Duration
	// RecoveryBatch bounds how many occurrences one recovery pass
	// re-dispatches.
	RecoveryBatch int
	// MaxSchedulesPerOwner caps one owner's active schedules.
	MaxSchedulesPerOwner int
	// MaxRulesPerRevision caps the rules in one revision of a schedule.
	MaxRulesPerRevision int
	// MaxOwnerChangesPerDay caps the owner's revision changes in a rolling
	// day.
	MaxOwnerChangesPerDay int
	// MinGap is the smallest allowed distance between two firings of one
	// schedule.
	MinGap time.Duration
	// Horizon bounds how far the recurrence grammar searches for the next
	// occurrence.
	Horizon time.Duration
	// UsefulnessWindowDefault is the default window past a due instant
	// within which an occurrence is still worth running.
	UsefulnessWindowDefault time.Duration
	// PreviewCount is how many next runs a preview returns.
	PreviewCount int
}

// Validate rejects settings the firing loop could not run with: every
// interval must be positive, every batch and limit at least one.
func (s Settings) Validate() error {
	return unwired()
}
