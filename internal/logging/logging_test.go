// Package logging_test verifies the redacting logger from outside the
// package, the way every other package in the module experiences it. The
// invariant under test is one sentence: neither the credential canary nor the
// student-content canary ever appears in any byte of log output, no matter
// where inside a logged value the material hides.
package logging_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/logging"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// Canary material for the two content classes the sanitizer must contain:
// credential material and student content. A canary found in any output line
// is a leak, by construction of these tests.
const (
	probeCanary   = "canary-8e22c1f7-probe-material"
	studentCanary = "CANARY-7b31d9e0-STUDENT"

	// walkWidthLimit mirrors the sanitizer's documented per-container bound, so
	// the width-bound tests fail if the production constant drifts.
	walkWidthLimit = 32
)

// lockedBuffer is a bytes.Buffer behind a mutex, as every shared log
// destination in these tests must be.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

// newLogger builds a logger at the given level over a guarded buffer.
func newLogger(t *testing.T, level slog.Level) (*logging.Logger, *lockedBuffer) {
	t.Helper()
	buf := &lockedBuffer{}
	logger, err := logging.New(level, buf)
	if err != nil {
		t.Fatalf("construct logger: %v", err)
	}
	return logger, buf
}

// decodeRecords parses every output line as a JSON object; a line that does
// not decode is a failure, because the destination contract is
// line-delimited JSON.
func decodeRecords(t *testing.T, out string) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("output line is not valid JSON: %v: %s", err, line)
		}
		records = append(records, record)
	}
	return records
}

// findRecord returns the record whose message slot equals event.
func findRecord(t *testing.T, records []map[string]any, event string) map[string]any {
	t.Helper()
	for _, record := range records {
		if record["msg"] == event {
			return record
		}
	}
	t.Fatalf("no record for event %q among %d records", event, len(records))
	return nil
}

// asObject decodes a nested JSON value as an object.
func asObject(t *testing.T, value any) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("value %v is not a JSON object", value)
	}
	return object
}

// asArray decodes a nested JSON value as an array.
func asArray(t *testing.T, value any) []any {
	t.Helper()
	array, ok := value.([]any)
	if !ok {
		t.Fatalf("value %v is not a JSON array", value)
	}
	return array
}

// assertNoCanaries fails when either canary appears anywhere in the output.
func assertNoCanaries(t *testing.T, out string) {
	t.Helper()
	for _, canary := range []string{probeCanary, studentCanary} {
		if strings.Contains(out, canary) {
			t.Fatalf("log output leaks canary %q:\n%s", canary, out)
		}
	}
}

// opError is a plain error type whose Error method has a pointer receiver, so
// a typed nil *opError is a non-nil error value whose Error method would
// panic if called.
type opError struct{}

func (e *opError) Error() string { return "storage operation failed" }

func TestRecordShapeCarriesEventLevelTime(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	logger.Info(context.Background(), "turn.started",
		slog.String("channel", "whatsapp"), slog.Int("attempt", 2))
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	if len(records) != 1 {
		t.Fatalf("want 1 record, got %d", len(records))
	}
	record := records[0]
	if record["msg"] != "turn.started" {
		t.Fatalf("event name must occupy the message slot: %v", record["msg"])
	}
	if record["level"] != "INFO" {
		t.Fatalf("level = %v", record["level"])
	}
	stamp, ok := record["time"].(string)
	if !ok || stamp == "" {
		t.Fatalf("time must be present: %v", record["time"])
	}
	if _, err := time.Parse(time.RFC3339, stamp); err != nil {
		t.Fatalf("time %q is not RFC3339: %v", stamp, err)
	}
	if record["channel"] != "whatsapp" {
		t.Fatalf("channel = %v", record["channel"])
	}
	if record["attempt"] != float64(2) {
		t.Fatalf("attempt = %v", record["attempt"])
	}
}

func TestNewRejectsNilWriterAsConfigurationFault(t *testing.T) {
	logger, err := logging.New(slog.LevelInfo, nil)
	if err == nil {
		t.Fatal("a nil destination must fail construction")
	}
	if logger != nil {
		t.Fatal("no logger is returned for a nil destination")
	}
	var fault *faults.Fault
	if !errors.As(err, &fault) {
		t.Fatalf("construction failure must be a fault, got %T", err)
	}
	if fault.Code() != "LOG-NIL-WRITER" {
		t.Fatalf("fault code = %q", fault.Code())
	}
	if fault.Category() != faults.CategoryConfiguration {
		t.Fatalf("fault category = %q", fault.Category())
	}
}

func TestLevelFilteringDropsBelowLevel(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	if logger.Enabled(slog.LevelDebug) {
		t.Fatal("debug must be disabled at info level")
	}
	if !logger.Enabled(slog.LevelWarn) {
		t.Fatal("warn must be enabled at info level")
	}
	// The canary rides in a filtered-out record: if the filter ever breaks,
	// the no-canary assertion below turns the regression into a failure.
	logger.Debug(context.Background(), "diagnostic.dump", slog.String("trace", probeCanary))
	if buf.Len() != 0 {
		t.Fatalf("a below-level record must not be written: %s", buf.String())
	}
	logger.Warn(context.Background(), "retry.scheduled", slog.Int("delay_ms", 250))
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	if len(records) != 1 {
		t.Fatalf("want 1 record, got %d", len(records))
	}
	if records[0]["level"] != "WARN" {
		t.Fatalf("level = %v", records[0]["level"])
	}
}

func TestTopLevelSecretRedactedByOwnLogValue(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelDebug)
	credential := secrets.New("provider-api-key", []byte(probeCanary))
	logger.Info(context.Background(), "provider.auth", slog.Any("credential", credential))
	// The name is operational metadata and passes; the material never does.
	logger.Info(context.Background(), "provider.named", slog.String("provider", credential.Name()))
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	if got := findRecord(t, records, "provider.auth")["credential"]; got != secrets.RedactedMarker {
		t.Fatalf("credential rendered as %v, want %q", got, secrets.RedactedMarker)
	}
	if got := findRecord(t, records, "provider.named")["provider"]; got != "provider-api-key" {
		t.Fatalf("secret name rendered as %v", got)
	}
	// Only typed values are detectable. slog.String holds a plain string, and
	// no code path can put the material into one: the material leaves the
	// secrets type only inside Use. A plain string attr is therefore
	// operational by contract — the type system, not string sniffing, is the
	// boundary — and there is deliberately no substring scan for material.
}

func TestSecretsRedactedInsideEveryContainerKind(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelDebug)
	credential := secrets.New("storage-key", []byte(probeCanary))
	logger.Info(context.Background(), "secrets.slice", slog.Any("ring", []secrets.Secret{credential}))
	logger.Info(context.Background(), "secrets.mapvalue",
		slog.Any("ring", map[string]secrets.Secret{"primary": credential}))
	// The value type cannot be a map key (it holds a byte slice), so the key
	// position is exercised through a pointer to a secret.
	logger.Info(context.Background(), "secrets.mapkey",
		slog.Any("ring", map[*secrets.Secret]string{&credential: "in-use"}))
	type vault struct {
		Token  *secrets.Secret
		Backup secrets.Secret
	}
	logger.Info(context.Background(), "secrets.struct",
		slog.Any("ring", vault{Token: &credential, Backup: credential}))
	type layer struct {
		Holders []map[string]secrets.Secret
	}
	logger.Info(context.Background(), "secrets.nested",
		slog.Any("ring", layer{Holders: []map[string]secrets.Secret{{"one": credential}}}))
	logger.Info(context.Background(), "secrets.group",
		slog.Group("outer", slog.Any("credential", credential), slog.Int("count", 1)))
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	marker := secrets.RedactedMarker
	if got := asArray(t, findRecord(t, records, "secrets.slice")["ring"]); len(got) != 1 || got[0] != marker {
		t.Fatalf("slice element rendered as %v", got)
	}
	if got := asObject(t, findRecord(t, records, "secrets.mapvalue")["ring"])["primary"]; got != marker {
		t.Fatalf("map value rendered as %v", got)
	}
	if got, ok := asObject(t, findRecord(t, records, "secrets.mapkey")["ring"])[marker]; !ok || got != "in-use" {
		t.Fatalf("map key rendered without the marker: %v", got)
	}
	vaultRecord := asObject(t, findRecord(t, records, "secrets.struct")["ring"])
	if got := vaultRecord["Token"]; got != marker {
		t.Fatalf("struct pointer field rendered as %v", got)
	}
	if got := vaultRecord["Backup"]; got != marker {
		t.Fatalf("struct field rendered as %v", got)
	}
	nested := asArray(t, asObject(t, findRecord(t, records, "secrets.nested")["ring"])["Holders"])
	if got := asObject(t, nested[0])["one"]; got != marker {
		t.Fatalf("nested struct-slice-map element rendered as %v", got)
	}
	group := asObject(t, findRecord(t, records, "secrets.group")["outer"])
	if got := group["credential"]; got != marker {
		t.Fatalf("group member rendered as %v", got)
	}
	if got := group["count"]; got != float64(1) {
		t.Fatalf("group member count rendered as %v", got)
	}
}

func TestProvenanceTypesKeepTheirOwnRedaction(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	note := provenance.NewStudentMessage(studentCanary)
	want := fmt.Sprintf("[student-content redacted: %d bytes]", len(studentCanary))
	logger.Info(context.Background(), "note.recorded", slog.Any("note", note))
	// Inside a container the walk renders the opaque value through its own
	// LogValue, so the provenance redaction survives nesting too.
	holder := struct{ Note provenance.StudentMessage }{Note: note}
	logger.Info(context.Background(), "note.nested", slog.Any("holder", holder))
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	if got := findRecord(t, records, "note.recorded")["note"]; got != want {
		t.Fatalf("provenance value rendered as %v, want %q", got, want)
	}
	if got := asObject(t, findRecord(t, records, "note.nested")["holder"])["Note"]; got != want {
		t.Fatalf("nested provenance value rendered as %v, want %q", got, want)
	}
}

func TestFaultRenderingNeverExposesCause(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	cause := fmt.Errorf("provider rejected credential %s", probeCanary)
	fault := faults.Wrap(cause, faults.CategoryDependency, "DEP-UPSTREAM-5XX", "provider call failed")
	logger.Info(context.Background(), "provider.failed", slog.Any("fault", fault))
	// An ordinary error whose chain contains a fault renders the fault's safe
	// group as well, through errors.As.
	wrapped := fmt.Errorf("operation failed: %w", fault)
	logger.Warn(context.Background(), "operation.failed", slog.Any("err", wrapped))
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	for _, event := range []string{"provider.failed", "operation.failed"} {
		key := "fault"
		if event == "operation.failed" {
			key = "err"
		}
		rendered := asObject(t, findRecord(t, records, event)[key])
		if rendered["code"] != "DEP-UPSTREAM-5XX" {
			t.Fatalf("%s: fault code = %v", event, rendered["code"])
		}
		if rendered["category"] != "dependency" {
			t.Fatalf("%s: fault category = %v", event, rendered["category"])
		}
		if rendered["advice"] != "possible" {
			t.Fatalf("%s: fault advice = %v", event, rendered["advice"])
		}
		if rendered["detail"] != "provider call failed" {
			t.Fatalf("%s: fault detail = %v", event, rendered["detail"])
		}
	}
}

// TestPlainErrorNeverRendersOwnText is the privacy boundary for unclassified
// errors: a foreign error's text can carry credentials, provider echoes or a
// student's message, so the record carries the error's classification and
// type only. Both canaries ride in the hostile error's text; neither may
// appear anywhere in the output.
func TestPlainErrorNeverRendersOwnText(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	hostile := fmt.Errorf("gateway refused key %s while answering student %s",
		probeCanary, studentCanary)
	logger.Error(context.Background(), "storage.failed", slog.Any("err", hostile))
	logger.Info(context.Background(), "storage.again", slog.Any("err", hostile))
	out := buf.String()
	assertNoCanaries(t, out)
	if strings.Contains(out, "gateway refused") {
		t.Fatalf("the error's own text reached the output: %s", out)
	}
	for _, event := range []string{"storage.failed", "storage.again"} {
		rendered := asObject(t, findRecord(t, decodeRecords(t, out), event)["err"])
		if got := rendered["classification"]; got != "unclassified" {
			t.Fatalf("%s: classification = %v, want unclassified", event, got)
		}
		if got := rendered["error_type"]; got != "*errors.errorString" {
			t.Fatalf("%s: error_type = %v, want the errorString type", event, got)
		}
	}
}

// TestContextSentinelsRenderFixedTokens pins the two non-fault errors whose
// own text is a fixed contentless stdlib string: they render their tokens,
// and the programmatic chain keeps carrying the real sentinel for callers.
func TestContextSentinelsRenderFixedTokens(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	cancelled := fmt.Errorf("layer: %w", context.Canceled)
	expired := fmt.Errorf("layer: %w", context.DeadlineExceeded)
	logger.Warn(context.Background(), "op.cancelled", slog.Any("err", cancelled))
	logger.Warn(context.Background(), "op.expired", slog.Any("err", expired))
	if !errors.Is(cancelled, context.Canceled) {
		t.Fatal("the wrapped cancellation no longer wraps the sentinel")
	}
	if !errors.Is(expired, context.DeadlineExceeded) {
		t.Fatal("the wrapped deadline no longer wraps the sentinel")
	}
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	if got := findRecord(t, records, "op.cancelled")["err"]; got != "[error: context cancelled]" {
		t.Fatalf("wrapped cancellation rendered as %v", got)
	}
	if got := findRecord(t, records, "op.expired")["err"]; got != "[error: context deadline exceeded]" {
		t.Fatalf("wrapped deadline rendered as %v", got)
	}
}

func TestTypedNilErrorsNeverPanic(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	// A nil *faults.Fault is a LogValuer-typed nil pointer: it renders as
	// null, not as a panic from its value-receiver methods.
	var nilFault *faults.Fault
	logger.Error(context.Background(), "storage.nilfault", slog.Any("err", nilFault))
	// A typed nil pointer of a plain error type renders the nil marker.
	var nilOp *opError
	logger.Error(context.Background(), "storage.nilop", slog.Any("err", nilOp))
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	if got, present := findRecord(t, records, "storage.nilfault")["err"]; !present || got != nil {
		t.Fatalf("typed nil fault rendered as %v", got)
	}
	if got := findRecord(t, records, "storage.nilop")["err"]; got != "[error: nil]" {
		t.Fatalf("typed nil error rendered as %v", got)
	}
}

// chainValuer resolves through `remaining` further LogValuer hops before a
// terminal string value.
type chainValuer struct {
	remaining int
	terminal  string
}

func (c chainValuer) LogValue() slog.Value {
	if c.remaining == 0 {
		return slog.StringValue(c.terminal)
	}
	return slog.AnyValue(chainValuer{remaining: c.remaining - 1, terminal: c.terminal})
}

func TestLogValuerChainResolvesWithinBound(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	logger.Info(context.Background(), "chain.resolved",
		slog.Any("event_id", chainValuer{remaining: 5, terminal: "hop-complete"}))
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	if got := findRecord(t, records, "chain.resolved")["event_id"]; got != "hop-complete" {
		t.Fatalf("chain of depth 5 must resolve, rendered as %v", got)
	}
}

func TestLogValuerChainBoundaryIsExact(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	// Eight LogValue calls stay inside maxResolveDepth; nine exceed it.
	logger.Info(context.Background(), "chain.edge",
		slog.Any("event_id", chainValuer{remaining: 7, terminal: "edge-complete"}))
	logger.Info(context.Background(), "chain.over",
		slog.Any("event_id", chainValuer{remaining: 8, terminal: "never-reached"}))
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	if got := findRecord(t, records, "chain.edge")["event_id"]; got != "edge-complete" {
		t.Fatalf("chain needing 8 calls must resolve, rendered as %v", got)
	}
	if got := findRecord(t, records, "chain.over")["event_id"]; got != "[redacted:bound]" {
		t.Fatalf("chain needing 9 calls must hit the bound, rendered as %v", got)
	}
}

// selfValuer returns itself from every resolution step.
type selfValuer struct{}

func (selfValuer) LogValue() slog.Value { return slog.AnyValue(selfValuer{}) }

func TestSelfReturningLogValuerHitsBound(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	logger.Info(context.Background(), "chain.loopy", slog.Any("event_id", selfValuer{}))
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	if got := findRecord(t, records, "chain.loopy")["event_id"]; got != "[redacted:bound]" {
		t.Fatalf("self-returning LogValuer rendered as %v", got)
	}
}

// ringNode points to itself, so the walk meets one pointer twice.
type ringNode struct {
	Label string
	Next  *ringNode
}

func TestCyclicStructureBoundedWithoutHang(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	node := &ringNode{Label: "root"}
	node.Next = node
	done := make(chan struct{})
	go func() {
		defer close(done)
		logger.Info(context.Background(), "structure.inspected", slog.Any("ring", node))
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("walking a cyclic structure must terminate")
	}
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	if got := findRecord(t, records, "structure.inspected")["ring"]; got != "[redacted:bound]" {
		t.Fatalf("cyclic structure rendered as %v", got)
	}
}

func TestWidthBoundCapsContainers(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	ring := make([]secrets.Secret, 40)
	for i := range ring {
		ring[i] = secrets.New(fmt.Sprintf("credential-%02d", i), []byte(probeCanary))
	}
	logger.Info(context.Background(), "credentials.rotated", slog.Any("ring", ring))
	// The bound is content-independent: a plain over-wide container is
	// replaced too, so the cost of any logged value stays bounded.
	logger.Info(context.Background(), "counters.dump", slog.Any("ring", make([]int, 40)))
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	if got := findRecord(t, records, "credentials.rotated")["ring"]; got != "[redacted:bound]" {
		t.Fatalf("40 secrets rendered as %v", got)
	}
	if got := findRecord(t, records, "counters.dump")["ring"]; got != "[redacted:bound]" {
		t.Fatalf("40 ints rendered as %v", got)
	}
}

func TestDepthBoundCapsDeepNesting(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	// Seven nested containers hold the credential; the walk descends at most
	// maxWalkDepth levels below the value it starts from.
	deep := any(secrets.New("deep", []byte(probeCanary)))
	for range 7 {
		deep = map[string]any{"inner": deep}
	}
	logger.Info(context.Background(), "nesting.deep", slog.Any("holder", deep))
	// Within the bound, the same chain redacts the credential by the walk.
	shallow := map[string]any{
		"a": map[string]any{
			"b": map[string]any{"c": secrets.New("shallow", []byte(probeCanary))},
		},
	}
	logger.Info(context.Background(), "nesting.shallow", slog.Any("holder", shallow))
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	if got := findRecord(t, records, "nesting.deep")["holder"]; got != "[redacted:bound]" {
		t.Fatalf("beyond-bound nesting rendered as %v", got)
	}
	leaf := asObject(t, asObject(t, asObject(t,
		findRecord(t, records, "nesting.shallow")["holder"])["a"])["b"])["c"]
	if leaf != secrets.RedactedMarker {
		t.Fatalf("within-bound nesting rendered the credential as %v", leaf)
	}
}

func TestWithSanitizesAtConstructionTime(t *testing.T) {
	base, buf := newLogger(t, slog.LevelInfo)
	if empty := base.With(); empty != base {
		t.Fatal("With without attributes must return the receiver")
	}
	logger := base.With(slog.Any("credential", secrets.New("session", []byte(probeCanary))),
		slog.String("component", "runtime"))
	logger.Info(context.Background(), "component.started")
	// Groups nest, and an attribute attached after a group lands inside it.
	grouped := logger.WithGroup("http").With(slog.Int("port", 8080))
	grouped = grouped.WithGroup("tls")
	grouped.Info(context.Background(), "listener.ready", slog.Bool("active", true))
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	started := findRecord(t, records, "component.started")
	if got := started["credential"]; got != secrets.RedactedMarker {
		t.Fatalf("With-time credential rendered as %v", got)
	}
	if got := started["component"]; got != "runtime" {
		t.Fatalf("With-time component rendered as %v", got)
	}
	ready := findRecord(t, records, "listener.ready")
	httpGroup := asObject(t, ready["http"])
	if got := httpGroup["port"]; got != float64(8080) {
		t.Fatalf("grouped attribute rendered as %v", got)
	}
	tlsGroup := asObject(t, httpGroup["tls"])
	if got := tlsGroup["active"]; got != true {
		t.Fatalf("nested group attribute rendered as %v", got)
	}
}

func TestWalkRendersNilsAndBoundedStructures(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	credential := secrets.New("storage", []byte(probeCanary))
	type sparse struct {
		Missing *secrets.Secret
		Gone    []*ringNode
		Nothing map[string]secrets.Secret
		Next    *sparse
	}
	logger.Info(context.Background(), "nils.observed", slog.Any("holder", sparse{}))
	logger.Info(context.Background(), "nils.pointers",
		slog.Any("holder", []*secrets.Secret{nil, &credential}))
	// A cycle reached through one container member replaces the whole value.
	node := &ringNode{Label: "root"}
	node.Next = node
	logger.Info(context.Background(), "ring.slice", slog.Any("holder", []any{node}))
	logger.Info(context.Background(), "ring.mapval", slog.Any("holder", map[string]any{"entry": node}))
	// A struct with more exported fields than maxWalkWidth is replaced whole.
	fields := make([]reflect.StructField, walkWidthLimit+1)
	for i := range fields {
		fields[i].Name = fmt.Sprintf("Field%02d", i)
		fields[i].Type = reflect.TypeOf("")
	}
	wide := reflect.New(reflect.StructOf(fields)).Elem()
	logger.Info(context.Background(), "wide.struct", slog.Any("holder", wide.Interface()))
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	observed := asObject(t, findRecord(t, records, "nils.observed")["holder"])
	for _, field := range []string{"Missing", "Gone", "Nothing", "Next"} {
		if value, present := observed[field]; !present || value != nil {
			t.Fatalf("nil field %s rendered as %v", field, value)
		}
	}
	pointers := asArray(t, findRecord(t, records, "nils.pointers")["holder"])
	if len(pointers) != 2 || pointers[0] != nil || pointers[1] != secrets.RedactedMarker {
		t.Fatalf("nil and live pointers rendered as %v", pointers)
	}
	for _, event := range []string{"ring.slice", "ring.mapval", "wide.struct"} {
		if got := findRecord(t, records, event)["holder"]; got != "[redacted:bound]" {
			t.Fatalf("%s rendered as %v", event, got)
		}
	}
}

func TestNestedErrorRendersThroughSanctionedSurface(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	type outcome struct{ Err error }
	logger.Info(context.Background(), "operation.nested",
		slog.Any("holder", outcome{Err: errors.New("disk quota exhausted")}))
	out := buf.String()
	assertNoCanaries(t, out)
	if strings.Contains(out, "disk quota exhausted") {
		t.Fatalf("the nested error's own text reached the output: %s", out)
	}
	records := decodeRecords(t, out)
	nested := asObject(t, asObject(t, findRecord(t, records, "operation.nested")["holder"])["Err"])
	if got := nested["classification"]; got != "unclassified" {
		t.Fatalf("nested error classification = %v, want unclassified", got)
	}
	if got := nested["error_type"]; got != "*errors.errorString" {
		t.Fatalf("nested error type = %v", got)
	}
}

func TestWidthBoundCapsWideMaps(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	wide := make(map[string]int, walkWidthLimit+1)
	for i := 0; i <= walkWidthLimit; i++ {
		wide[fmt.Sprintf("counter-%02d", i)] = i
	}
	logger.Info(context.Background(), "counters.snapshot", slog.Any("holder", wide))
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	if got := findRecord(t, records, "counters.snapshot")["holder"]; got != "[redacted:bound]" {
		t.Fatalf("33-entry map rendered as %v", got)
	}
}

func TestConcurrentLoggingCountsEveryRecord(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	const workers = 16
	const perWorker = 50
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			// Each goroutine derives its own logger, so With and Handle run
			// concurrently against the same destination.
			local := logger.With(slog.Int("worker", worker))
			for i := 0; i < perWorker; i++ {
				local.Info(context.Background(), "worker.progress",
					slog.Int("step", i),
					slog.Any("credential", secrets.New("session", []byte(probeCanary))))
			}
		}(worker)
	}
	wg.Wait()
	out := buf.String()
	assertNoCanaries(t, out)
	records := decodeRecords(t, out)
	if len(records) != workers*perWorker {
		t.Fatalf("want %d records, got %d", workers*perWorker, len(records))
	}
	seen := make(map[float64]bool)
	for _, record := range records {
		if record["msg"] != "worker.progress" {
			t.Fatalf("unexpected event %v", record["msg"])
		}
		if record["credential"] != secrets.RedactedMarker {
			t.Fatalf("concurrent credential rendered as %v", record["credential"])
		}
		if worker, ok := record["worker"].(float64); ok {
			seen[worker] = true
		}
	}
	if len(seen) != workers {
		t.Fatalf("want %d distinct worker ids, got %d", workers, len(seen))
	}
}

func TestRedactingHandlerComposesAroundAnyHandler(t *testing.T) {
	// The sanitizer is a decorator over any slog.Handler, not only the JSON
	// destination New builds; a text destination must receive the same
	// redaction.
	buf := &lockedBuffer{}
	handler := logging.NewRedactingHandler(slog.NewTextHandler(buf, nil))
	logger := slog.New(handler)
	logger.Info("provider.auth", slog.Any("credential", secrets.New("api", []byte(probeCanary))))
	out := buf.String()
	assertNoCanaries(t, out)
	if !strings.Contains(out, secrets.RedactedMarker) {
		t.Fatalf("composed text output must carry the redaction marker: %s", out)
	}
}

func FuzzSanitizeValue(f *testing.F) {
	f.Add([]byte("seed-bytes"), "seed-token", 7)
	f.Add([]byte{}, "", 0)
	f.Fuzz(func(t *testing.T, blob []byte, token string, count int) {
		buf := &lockedBuffer{}
		logger, err := logging.New(slog.LevelDebug, buf)
		if err != nil {
			t.Fatalf("construct logger: %v", err)
		}
		material := append(append([]byte{}, blob...), []byte(probeCanary)...)
		payload := map[string]any{
			"token":  token,
			"count":  count,
			"digest": blob,
			"secret": secrets.New("fuzz-credential", material),
		}
		logger.Info(context.Background(), "fuzz.event",
			slog.Any("payload", payload), slog.Int("count", count))
		out := buf.String()
		if buf.Len() == 0 {
			t.Fatal("a record at the enabled level must be written")
		}
		if strings.Contains(out, probeCanary) {
			t.Fatalf("fuzz output leaked the credential canary: %s", out)
		}
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			if line == "" {
				continue
			}
			var decoded map[string]any
			if err := json.Unmarshal([]byte(line), &decoded); err != nil {
				t.Fatalf("fuzz output line is not valid JSON: %v: %s", err, line)
			}
		}
	})
}
