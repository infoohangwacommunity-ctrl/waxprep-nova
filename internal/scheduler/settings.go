package scheduler

import (
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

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

// Details for the settings checks. One stable fault code, one fixed technical
// sentence per defect, so a rejected configuration names its constraint
// without ever carrying the offending value.
const (
	detailSettingsPoll         = "the poll interval must be positive"
	detailSettingsGrace        = "the recovery grace must be positive"
	detailSettingsSpread       = "the recovery spread must not be negative"
	detailSettingsBatch        = "the recovery batch must allow at least one occurrence"
	detailSettingsOwnerSched   = "the per-owner schedule cap must allow at least one schedule"
	detailSettingsRules        = "the per-revision rule cap must allow at least one rule"
	detailSettingsOwnerChanges = "the per-owner change cap must allow at least one change"
	detailSettingsMinGap       = "the minimum firing gap must be positive"
	detailSettingsHorizon      = "the recurrence horizon must be positive"
	detailSettingsUsefulness   = "the default usefulness window must be positive"
	detailSettingsPreviewCount = "the preview count must allow at least one run"
)

// Validate rejects settings the firing loop could not run with: every
// interval must be positive (the recovery spread may be zero, because a
// stagger of zero is a legitimate single-server choice), and every batch,
// limit and the preview count must allow at least one. Construction fails
// closed with a SCHED-INVALID-SETTINGS fault.
func (s Settings) Validate() error {
	if s.Poll <= 0 {
		return settingsFault(detailSettingsPoll)
	}
	if s.RecoveryGrace <= 0 {
		return settingsFault(detailSettingsGrace)
	}
	if s.RecoverySpread < 0 {
		return settingsFault(detailSettingsSpread)
	}
	if s.RecoveryBatch < 1 {
		return settingsFault(detailSettingsBatch)
	}
	if s.MaxSchedulesPerOwner < 1 {
		return settingsFault(detailSettingsOwnerSched)
	}
	if s.MaxRulesPerRevision < 1 {
		return settingsFault(detailSettingsRules)
	}
	if s.MaxOwnerChangesPerDay < 1 {
		return settingsFault(detailSettingsOwnerChanges)
	}
	if s.MinGap <= 0 {
		return settingsFault(detailSettingsMinGap)
	}
	if s.Horizon <= 0 {
		return settingsFault(detailSettingsHorizon)
	}
	if s.UsefulnessWindowDefault <= 0 {
		return settingsFault(detailSettingsUsefulness)
	}
	if s.PreviewCount < 1 {
		return settingsFault(detailSettingsPreviewCount)
	}
	return nil
}

// settingsFault builds the settings validation fault under the one stable
// code: settings are configuration, so the fault carries the configuration
// category.
func settingsFault(detail string) error {
	return faults.New(faults.CategoryConfiguration, codeInvalidSettings, detail)
}
