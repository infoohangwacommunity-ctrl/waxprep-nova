// The settings tests prove the engine's operating configuration validates
// every combination it cannot honour at run time: slots, queues, lease and
// heartbeat cadence, poll and batch sizing, the drain reserve, the snooze
// limit, and the maintenance and retention windows.

package jobs

import (
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// mutateSettings mutates a valid Settings into one specific invalid shape.
type mutateSettings func(*Settings)

// TestSettingsValidateAcceptsValid proves the reference settings the engine
// tests run with are internally consistent.
func TestSettingsValidateAcceptsValid(t *testing.T) {
	if err := testSettings().Validate(); err != nil {
		t.Fatalf("engine test settings must validate, got %v", err)
	}
}

// TestSettingsValidateRejectsInvalidCombinations proves every inconsistent
// combination fails closed with the engine's stable settings fault code.
func TestSettingsValidateRejectsInvalidCombinations(t *testing.T) {
	cases := []struct {
		name   string
		mutate mutateSettings
	}{
		{"zero slots", func(s *Settings) { s.Slots = 0 }},
		{"negative slots", func(s *Settings) { s.Slots = -1 }},
		{"no queues", func(s *Settings) { s.Queues = nil }},
		{"empty queue name", func(s *Settings) { s.Queues = []Queue{"", testQueue} }},
		{"duplicated queue", func(s *Settings) { s.Queues = []Queue{testQueue, testQueue} }},
		{"zero lease", func(s *Settings) { s.Lease = 0 }},
		{"zero heartbeat", func(s *Settings) { s.Heartbeat = 0 }},
		{"heartbeat equals lease", func(s *Settings) { s.Heartbeat = s.Lease }},
		{"heartbeat beyond lease", func(s *Settings) { s.Heartbeat = s.Lease + time.Second }},
		{"zero poll", func(s *Settings) { s.Poll = 0 }},
		{"zero batch size", func(s *Settings) { s.BatchSize = 0 }},
		{"negative drain reserve", func(s *Settings) { s.DrainReserve = -time.Second }},
		{"drain reserve equals lease", func(s *Settings) { s.DrainReserve = s.Lease }},
		{"drain reserve beyond lease", func(s *Settings) { s.DrainReserve = s.Lease + time.Second }},
		{"zero snooze limit", func(s *Settings) { s.SnoozeLimit = 0 }},
		{"zero maintenance interval", func(s *Settings) { s.MaintenanceInterval = 0 }},
		{"zero retention", func(s *Settings) { s.Retention = 0 }},
	}
	for _, c := range cases {
		settings := testSettings()
		c.mutate(&settings)
		err := settings.Validate()
		if code, ok := faults.CodeOf(err); !ok || code != "JOBS-INVALID-SETTINGS" {
			t.Fatalf("settings must reject %s with JOBS-INVALID-SETTINGS, got (%q, %v)", c.name, code, err)
		}
	}
}
