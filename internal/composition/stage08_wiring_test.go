// The Stage 08 sweep wiring's own tests: the four kinds register exactly
// once beside the Stage 05 kinds (the registration order the production
// root uses, lifecycle configuration assigned before the registration so
// the holder's write-once rule holds), the sweep payload contract refuses
// every malformed shape, and the maintenance pass enqueues the sweep kinds
// on their period boundaries — the kind-tenant-period idempotency key
// absorbing repeats inside one period and minting the next job at the next
// boundary, with an unconfigured cadence scheduling nothing.

package composition

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/datalifecycle"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/identity"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs"
	jobsMemstore "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/jobs/memstore"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
)

// stage08LifecycleSettings are the wired sweep settings the cadence tests
// use: an hourly sweep and a daily drill.
func stage08LifecycleSettings() datalifecycle.Settings {
	return datalifecycle.Settings{
		SweepInterval:         time.Hour,
		SweepBatch:            16,
		ArchivalThresholdDays: 90,
		EventLogFloorDays:     90,
		StagingGrace:          time.Hour,
		DrillInterval:         24 * time.Hour,
	}
}

// TestStage08KindsRegisterExactlyOnce pins the registration discipline:
// the four Stage 08 kinds register cleanly on a fresh registry behind the
// Stage 05 kinds — with the lifecycle configuration assigned first, the
// production root's own order — and a repeated registration is the
// engine's duplicate-kind fault.
func TestStage08KindsRegisterExactlyOnce(t *testing.T) {
	logger, err := logging.New(slog.LevelInfo, io.Discard)
	if err != nil {
		t.Fatalf("building the test logger failed: %v", err)
	}
	registry := jobs.NewRegistry()
	holder := &maintenanceTargets{}
	if err := registerStage05Kinds(registry, logger, holder); err != nil {
		t.Fatalf("registering the Stage 05 kinds failed: %v", err)
	}
	holder.lifecycleCfg = stage08LifecycleSettings()
	if err := registerStage08Kinds(registry, holder); err != nil {
		t.Fatalf("registering the Stage 08 kinds on a fresh registry must succeed: %v", err)
	}
	duplicated := registerStage08Kinds(registry, holder)
	if duplicated == nil {
		t.Fatal("a repeated registration must fail with the engine's duplicate-kind fault")
	}
	assertFaultCode(t, duplicated, codeDuplicateKind)
}

// TestDecodeSweepPayloadContracts pins the sweep payload's serialized
// contract: version 1 only, the body exactly the declared shape, and no
// unknown field, no trailing data and no foreign version survives.
func TestDecodeSweepPayloadContracts(t *testing.T) {
	decoded, err := decodeSweepPayload(sweepPayloadVersion, []byte(`{"v":1,"batch":16}`))
	if err != nil {
		t.Fatalf("the well-formed payload must decode: %v", err)
	}
	payload, ok := decoded.(sweepPayload)
	if !ok || payload.Version != sweepPayloadVersion || payload.Batch != 16 {
		t.Fatalf("the decoded payload must carry its facts: %+v", decoded)
	}
	versionFault, err := decodeSweepPayload(sweepPayloadVersion+1, []byte(`{"v":1,"batch":16}`))
	if err == nil || versionFault != nil {
		t.Fatalf("a foreign envelope version must refuse, got %v %+v", err, versionFault)
	}
	assertFaultCode(t, err, codeSweepPayload)
	shapeFault, err := decodeSweepPayload(sweepPayloadVersion, []byte(`{"v":1,"batch":16,"extra":true}`))
	if err == nil || shapeFault != nil {
		t.Fatalf("an unknown field must refuse, got %v %+v", err, shapeFault)
	}
	assertFaultCode(t, err, codeSweepPayload)
	trailingFault, err := decodeSweepPayload(sweepPayloadVersion, []byte(`{"v":1,"batch":16}{"v":1}`))
	if err == nil || trailingFault != nil {
		t.Fatalf("trailing data must refuse, got %v %+v", err, trailingFault)
	}
	assertFaultCode(t, err, codeSweepPayload)
	bodyFault, err := decodeSweepPayload(sweepPayloadVersion, []byte(`{"v":2,"batch":16}`))
	if err == nil || bodyFault != nil {
		t.Fatalf("a foreign body version must refuse, got %v %+v", err, bodyFault)
	}
	assertFaultCode(t, err, codeSweepPayload)
}

// TestMaintenanceEnqueuesSweepsOnTheirPeriodBoundaries proves the cadence
// design: the maintenance pass's enqueue mints one record per sweep kind
// for the period the wall clock falls in, absorbs the repeat inside the
// same period, and mints the next period's records at the next boundary —
// the drill's long period unchanged by the sweep's boundary — while an
// unconfigured cadence schedules nothing.
func TestMaintenanceEnqueuesSweepsOnTheirPeriodBoundaries(t *testing.T) {
	ctx := context.Background()
	logger, err := logging.New(slog.LevelInfo, io.Discard)
	if err != nil {
		t.Fatalf("building the test logger failed: %v", err)
	}
	jobStore, err := jobsMemstore.New(time.Now)
	if err != nil {
		t.Fatalf("building the jobs memstore double failed: %v", err)
	}
	registry := jobs.NewRegistry()
	holder := &maintenanceTargets{}
	if err := registerStage05Kinds(registry, logger, holder); err != nil {
		t.Fatalf("registering the Stage 05 kinds failed: %v", err)
	}
	holder.lifecycleCfg = stage08LifecycleSettings()
	if err := registerStage08Kinds(registry, holder); err != nil {
		t.Fatalf("registering the Stage 08 kinds failed: %v", err)
	}
	engine, err := jobs.New(backgroundJobsSettings(backgroundConfig(t).Background()), jobStore, registry,
		logger, metricnoop.NewMeterProvider().Meter(testMeterScope))
	if err != nil {
		t.Fatalf("building the harness engine failed: %v", err)
	}
	settings := stage08LifecycleSettings()
	now := time.Date(2026, 12, 26, 10, 30, 0, 0, time.UTC)
	if err := enqueueDueSweeps(ctx, engine, settings, identity.PlatformTenantID, now); err != nil {
		t.Fatalf("the first enqueue pass must succeed: %v", err)
	}
	if got := countAllStates(t, engine); got != 4 {
		t.Fatalf("four sweep kinds mint one record each, got %d", got)
	}
	// The repeat inside the same period is absorbed by the idempotency key.
	if err := enqueueDueSweeps(ctx, engine, settings, identity.PlatformTenantID, now.Add(5*time.Minute)); err != nil {
		t.Fatalf("the in-period repeat must succeed: %v", err)
	}
	if got := countAllStates(t, engine); got != 4 {
		t.Fatalf("the in-period repeat must be absorbed, got %d records", got)
	}
	// The next sweep boundary mints the three sweep-family records; the
	// drill's daily period is unchanged inside the same day.
	if err := enqueueDueSweeps(ctx, engine, settings, identity.PlatformTenantID, now.Add(time.Hour)); err != nil {
		t.Fatalf("the next-boundary pass must succeed: %v", err)
	}
	if got := countAllStates(t, engine); got != 7 {
		t.Fatalf("the next sweep boundary mints three records and the drill none, got %d", got)
	}
	// An unconfigured cadence schedules nothing.
	zeroed := stage08LifecycleSettings()
	zeroed.SweepInterval = 0
	zeroed.DrillInterval = 0
	if err := enqueueDueSweeps(ctx, engine, zeroed, identity.PlatformTenantID, now.Add(2*time.Hour)); err != nil {
		t.Fatalf("the zero-cadence pass must succeed: %v", err)
	}
	if got := countAllStates(t, engine); got != 7 {
		t.Fatalf("a zero cadence must enqueue nothing, got %d", got)
	}
}

// countAllStates counts every job record the store holds, across states.
func countAllStates(t *testing.T, engine *jobs.Engine) int {
	t.Helper()
	counts, err := engine.Store().CountByState(context.Background())
	if err != nil {
		t.Fatalf("counting the store's records failed: %v", err)
	}
	total := 0
	for _, count := range counts {
		total += count
	}
	return total
}
