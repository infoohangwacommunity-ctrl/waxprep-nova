// The construction and settings tests prove the service's fail-closed
// wiring: every missing collaborator, every invalid settings value and a
// meter that cannot create an instrument is a construction fault under its
// stable code, while a healthy wiring assembles a service that answers with
// its component name and accepts the default injections.

package scheduler

import (
	"bytes"
	"errors"
	"log/slog"
	"testing"
	"time"

	otelmetric "go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/scheduler/memstore"
)

// collaborators assembles the standard construction inputs around
// replaceable parts, so the fault table can vary one at a time.
func collaborators(t *testing.T) (Settings, Store, *fakeDispatcher, *logging.Logger, otelmetric.Meter) {
	t.Helper()
	logger, err := logging.New(slog.LevelDebug, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("construct logger: %v", err)
	}
	mem, err := memstore.New(time.Now)
	if err != nil {
		t.Fatalf("construct memory store: %v", err)
	}
	meter := metricnoop.NewMeterProvider().Meter(testMeterName)
	return testSettings(), Store(mem), &fakeDispatcher{}, logger, meter
}

// TestNewServiceRejectsMissingCollaborators proves construction fails closed
// on each missing collaborator and each missing injected option, with the
// settings judged before the collaborators.
func TestNewServiceRejectsMissingCollaborators(t *testing.T) {
	settings, store, dispatcher, logger, meter := collaborators(t)
	invalid := settings
	invalid.Poll = 0
	cases := []struct {
		name     string
		settings Settings
		store    Store
		disp     Dispatcher
		logger   *logging.Logger
		meter    otelmetric.Meter
		opts     []Option
		want     string
	}{
		{name: "nil-store", settings: settings, disp: dispatcher, logger: logger, meter: meter,
			want: codeNilStore},
		{name: "nil-dispatcher", settings: settings, store: store, logger: logger, meter: meter,
			want: codeNilDispatcher},
		{name: "nil-logger", settings: settings, store: store, disp: dispatcher, meter: meter,
			want: codeNilLogger},
		{name: "nil-meter", settings: settings, store: store, disp: dispatcher, logger: logger,
			want: codeNilMeter},
		{name: "invalid-settings", settings: invalid, store: store, disp: dispatcher,
			logger: logger, meter: meter, want: codeInvalidSettings},
		{name: "settings-judged-before-store", settings: invalid, disp: dispatcher,
			logger: logger, meter: meter, want: codeInvalidSettings},
		{name: "nil-now-option", settings: settings, store: store, disp: dispatcher,
			logger: logger, meter: meter, opts: []Option{WithNow(nil)},
			want: codeInvalidSettings},
		{name: "nil-spread-option", settings: settings, store: store, disp: dispatcher,
			logger: logger, meter: meter, opts: []Option{WithSpread(nil)},
			want: codeInvalidSettings},
	}
	for _, c := range cases {
		_, err := NewService(c.settings, c.store, c.disp, c.logger, c.meter, c.opts...)
		if err == nil {
			t.Fatalf("%s: construction must fail", c.name)
		}
		if code, ok := faults.CodeOf(err); !ok || code != c.want {
			t.Fatalf("%s: fault code = %q (%v), want %q", c.name, code, err, c.want)
		}
	}
}

// TestNewServiceAssemblesOverNoopMeter proves the healthy wiring: a service
// over the noop meter constructs cleanly and answers with its component
// name.
func TestNewServiceAssemblesOverNoopMeter(t *testing.T) {
	settings, store, dispatcher, logger, meter := collaborators(t)
	service, err := NewService(settings, store, dispatcher, logger, meter)
	if err != nil {
		t.Fatalf("construct service: %v", err)
	}
	if service == nil {
		t.Fatal("constructed service must not be nil")
	}
	if service.Name() != componentName {
		t.Fatalf("component name = %q, want %q", service.Name(), componentName)
	}
}

// hostileMeter wraps the noop meter and fails the n-th instrument creation,
// so each instrument's fault path is reachable in turn.
type hostileMeter struct {
	otelmetric.Meter
	calls  int32
	failAt int32
}

// Int64Gauge fails the configured creation call and otherwise delegates.
func (m *hostileMeter) Int64Gauge(name string, opts ...otelmetric.Int64GaugeOption) (otelmetric.Int64Gauge, error) {
	if m.calls++; m.calls == m.failAt {
		return nil, errors.New(testMeterName)
	}
	return m.Meter.Int64Gauge(name, opts...)
}

// Int64Counter fails the configured creation call and otherwise delegates.
func (m *hostileMeter) Int64Counter(name string, opts ...otelmetric.Int64CounterOption) (otelmetric.Int64Counter, error) {
	if m.calls++; m.calls == m.failAt {
		return nil, errors.New(testMeterName)
	}
	return m.Meter.Int64Counter(name, opts...)
}

// TestNewServiceRejectsHostileMeter proves a meter whose instrument creation
// fails withdraws the whole construction under the instrument-init code:
// telemetry wiring is not optional, whichever instrument breaks.
func TestNewServiceRejectsHostileMeter(t *testing.T) {
	settings, store, dispatcher, logger, _ := collaborators(t)
	// The instrument creations run in order: the lag gauge, the occurrences
	// counter, then the recovery-passes counter.
	for failAt := int32(1); failAt <= 3; failAt++ {
		meter := &hostileMeter{
			Meter:  metricnoop.NewMeterProvider().Meter(testMeterName),
			failAt: failAt,
		}
		_, err := NewService(settings, store, dispatcher, logger, meter)
		if err == nil {
			t.Fatalf("instrument %d: construction must fail on a hostile meter", failAt)
		}
		if code, ok := faults.CodeOf(err); !ok || code != codeInstrumentInit {
			t.Fatalf("instrument %d: fault code = %q (%v), want %q", failAt, code, err, codeInstrumentInit)
		}
	}
}

// TestSettingsValidate proves the settings' own bounds: every interval must
// be positive, every batch, limit and count must allow at least one, and the
// recovery spread may be zero because a stagger of zero is a legitimate
// single-server choice.
func TestSettingsValidate(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*Settings)
		wantErr bool
	}{
		{name: "baseline", mutate: func(s *Settings) {}, wantErr: false},
		{name: "zero-spread", mutate: func(s *Settings) { s.RecoverySpread = 0 }, wantErr: false},
		{name: "zero-poll", mutate: func(s *Settings) { s.Poll = 0 }, wantErr: true},
		{name: "negative-poll", mutate: func(s *Settings) { s.Poll = -time.Second }, wantErr: true},
		{name: "zero-grace", mutate: func(s *Settings) { s.RecoveryGrace = 0 }, wantErr: true},
		{name: "negative-grace", mutate: func(s *Settings) { s.RecoveryGrace = -time.Second }, wantErr: true},
		{name: "negative-spread", mutate: func(s *Settings) { s.RecoverySpread = -time.Second }, wantErr: true},
		{name: "zero-batch", mutate: func(s *Settings) { s.RecoveryBatch = 0 }, wantErr: true},
		{name: "negative-batch", mutate: func(s *Settings) { s.RecoveryBatch = -1 }, wantErr: true},
		{name: "zero-schedule-cap", mutate: func(s *Settings) { s.MaxSchedulesPerOwner = 0 }, wantErr: true},
		{name: "zero-rule-cap", mutate: func(s *Settings) { s.MaxRulesPerRevision = 0 }, wantErr: true},
		{name: "zero-change-cap", mutate: func(s *Settings) { s.MaxOwnerChangesPerDay = 0 }, wantErr: true},
		{name: "zero-gap", mutate: func(s *Settings) { s.MinGap = 0 }, wantErr: true},
		{name: "zero-horizon", mutate: func(s *Settings) { s.Horizon = 0 }, wantErr: true},
		{name: "zero-window", mutate: func(s *Settings) { s.UsefulnessWindowDefault = 0 }, wantErr: true},
		{name: "zero-preview-count", mutate: func(s *Settings) { s.PreviewCount = 0 }, wantErr: true},
	}
	for _, c := range cases {
		settings := testSettings()
		c.mutate(&settings)
		err := settings.Validate()
		if !c.wantErr {
			if err != nil {
				t.Fatalf("%s: expected valid settings, got %v", c.name, err)
			}
			continue
		}
		faultCodeOf(t, err, codeInvalidSettings)
	}
}

// TestDefaultInjectionsStayInBounds proves the default clock reads the real
// time in UTC and the default spread draws inside its window, so the default
// options the composition root relies on are honest.
func TestDefaultInjectionsStayInBounds(t *testing.T) {
	before := time.Now()
	now := defaultNow()
	if after := time.Now(); now.Before(before.Add(-time.Minute)) || now.After(after.Add(time.Minute)) {
		t.Fatalf("default clock %v left the window [%v, %v]", now, before, after)
	}
	if now.Location() != time.UTC {
		t.Fatalf("default clock location = %v, want UTC", now.Location())
	}
	if got := defaultSpread(0); got != 0 {
		t.Fatalf("default spread of an empty window = %v, want zero", got)
	}
	const spreadWindow = 50 * time.Millisecond
	for sample := 0; sample < 20; sample++ {
		if got := defaultSpread(spreadWindow); got < 0 || got >= spreadWindow {
			t.Fatalf("default spread %v left the window [0, %v)", got, spreadWindow)
		}
	}
}

// TestSettingsValidateFaultCarriesCategory proves the settings fault is a
// configuration fault, so callers see the operational classification and not
// a validation one.
func TestSettingsValidateFaultCarriesCategory(t *testing.T) {
	settings := testSettings()
	settings.Poll = 0
	err := settings.Validate()
	var fault *faults.Fault
	if !errors.As(err, &fault) {
		t.Fatalf("settings fault must be a *faults.Fault, got %T", err)
	}
	if fault.Category() != faults.CategoryConfiguration {
		t.Fatalf("settings fault category = %q, want configuration", fault.Category())
	}
}

// TestConstructionWithInjectedClockAcceptsOptions proves the clock and spread
// options the harness relies on throughout the suite are accepted by the
// constructor.
func TestConstructionWithInjectedClockAcceptsOptions(t *testing.T) {
	settings, store, dispatcher, logger, meter := collaborators(t)
	clock := newTestClock()
	service, err := NewService(settings, store, dispatcher, logger, meter,
		WithNow(clock.Now), WithSpread(func(cap time.Duration) time.Duration { return 0 }))
	if err != nil {
		t.Fatalf("construct service with injected options: %v", err)
	}
	_ = service
	if !clock.Now().Equal(clockBase) {
		t.Fatalf("injected clock moved: %v", clock.Now())
	}
}
