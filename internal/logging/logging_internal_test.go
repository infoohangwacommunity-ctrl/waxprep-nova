// White-box tests for the redaction internals that the public API cannot
// reach on its own: the defensive exact-type branches, the typed-nil
// surfaces, the fail-safe recover paths, the key and leaf renderings, and the
// constructor defect for wrapping no handler at all.
package logging

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

func TestSanitizeAnyValueCatchesExactSecretTypes(t *testing.T) {
	marker := secrets.RedactedMarker
	if got := sanitizeAnyValue(secrets.New("api", []byte("x"))); got.Kind() != slog.KindString || got.String() != marker {
		t.Fatalf("exact secret rendered as %v", got)
	}
	secret := secrets.New("api", []byte("x"))
	if got := sanitizeAnyValue(&secret); got.Kind() != slog.KindString || got.String() != marker {
		t.Fatalf("secret pointer rendered as %v", got)
	}
	nilSecret := sanitizeAnyValue((*secrets.Secret)(nil))
	if nilSecret.Kind() != slog.KindAny || nilSecret.Any() != nil {
		t.Fatalf("nil secret pointer rendered as %v", nilSecret)
	}
}

func TestResolveBoundedHandlesNilPointerLogValuer(t *testing.T) {
	resolved, ok := resolveBounded(slog.AnyValue((*secrets.Secret)(nil)))
	if !ok {
		t.Fatal("a nil LogValuer pointer must resolve, not hit the bound")
	}
	if resolved.Any() != nil {
		t.Fatalf("nil LogValuer pointer resolved to %v", resolved.Any())
	}
}

// panicValuer always panics inside LogValue, the way hostile or buggy foreign
// code might.
type panicValuer struct{}

func (panicValuer) LogValue() slog.Value { panic("boom") }

func TestLogValueStepConvertsPanicToBoundToken(t *testing.T) {
	got := logValueStep(panicValuer{})
	if got.Kind() != slog.KindString || got.String() != redactedBoundToken {
		t.Fatalf("panicking LogValue rendered as %v", got)
	}
}

func TestErrorValueSurfaces(t *testing.T) {
	fault := faults.New(faults.CategoryResource, "RES-PORT-BUSY", "listener port already bound")
	group := errorValue(fault)
	if group.Kind() != slog.KindGroup {
		t.Fatalf("fault rendered as %v, want its group", group)
	}
	var code string
	for _, child := range group.Group() {
		if child.Key == "code" {
			code = child.Value.String()
		}
	}
	if code != "RES-PORT-BUSY" {
		t.Fatalf("fault group carries code %q", code)
	}
	// An unclassified error renders its classification and type, never its
	// own text: the text of a foreign error is untrusted content.
	plain := errorValue(errors.New("disk quota exhausted"))
	if plain.Kind() != slog.KindGroup {
		t.Fatalf("plain error rendered as %v, want the unclassified group", plain)
	}
	var classification, errorType string
	for _, child := range plain.Group() {
		switch child.Key {
		case keyClassification:
			classification = child.Value.String()
		case keyErrorType:
			errorType = child.Value.String()
		}
	}
	if classification != classUnclassified || errorType != "*errors.errorString" {
		t.Fatalf("plain error rendered as classification=%q type=%q", classification, errorType)
	}
	// The two canonical context sentinels keep their fixed contentless
	// tokens, even wrapped in a longer chain.
	cancelled := errorValue(fmt.Errorf("layer: %w", context.Canceled))
	if cancelled.Kind() != slog.KindString || cancelled.String() != contextCancelledToken {
		t.Fatalf("wrapped cancellation rendered as %v", cancelled)
	}
	expired := errorValue(fmt.Errorf("layer: %w", context.DeadlineExceeded))
	if expired.Kind() != slog.KindString || expired.String() != deadlineExceededToken {
		t.Fatalf("wrapped deadline rendered as %v", expired)
	}
	// A typed nil fault pointer matches errors.As with a nil fault, so the
	// nil guard must answer before any method call can panic.
	typedNil := errorValue((*faults.Fault)(nil))
	if typedNil.Kind() != slog.KindString || typedNil.String() != nilErrorToken {
		t.Fatalf("typed nil fault rendered as %v", typedNil)
	}
}

func TestGoValueOfFlattensInlineGroups(t *testing.T) {
	inline := slog.GroupValue(
		slog.Attr{Value: slog.GroupValue(slog.String("inner", "1"))},
		slog.String("outer", "2"),
	)
	got, ok := goValueOf(inline).(map[string]any)
	if !ok {
		t.Fatalf("group flattened to %T", got)
	}
	if got["inner"] != "1" || got["outer"] != "2" || len(got) != 2 {
		t.Fatalf("group flattened to %v", got)
	}
}

func TestRenderKeyPassesStringsAndFormatsOthers(t *testing.T) {
	if got := renderKey("name"); got != "name" {
		t.Fatalf("string key rendered as %q", got)
	}
	if got := renderKey(int64(3)); got != "3" {
		t.Fatalf("int key rendered as %q", got)
	}
}

func TestLeafValueDropsUnrenderableKinds(t *testing.T) {
	if got := leafValue(reflect.ValueOf(make(chan int))); got != nil {
		t.Fatalf("channel leaf rendered as %v", got)
	}
	if got := leafValue(reflect.ValueOf(3.5)); got != 3.5 {
		t.Fatalf("scalar leaf rendered as %v", got)
	}
}

func TestNewRedactingHandlerRejectsNil(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("wrapping a nil handler must panic")
		}
		if panicText, ok := r.(string); !ok || panicText != defectNilHandler {
			t.Fatalf("panic text = %v", r)
		}
	}()
	NewRedactingHandler(nil)
}

func TestWalkSkipsUnexportedFields(t *testing.T) {
	// hidden holds canary-like material in an unexported field: reflect
	// cannot read it, encoding/json cannot render it, and the walk must not
	// try either.
	type guarded struct {
		hidden  string
		Visible string
	}
	got, ok := newWalker().walkAny(guarded{hidden: "PRIVATE-unreachable", Visible: "public"})
	if !ok {
		t.Fatal("a small struct must walk within bounds")
	}
	object, isMap := got.(map[string]any)
	if !isMap {
		t.Fatalf("struct walked to %T", got)
	}
	if len(object) != 1 || object["Visible"] != "public" {
		t.Fatalf("unexported field must stay invisible, walked to %v", object)
	}
}

// TestNewTraceHandlerRequiresNext pins the correlation step's constructor
// defect guard: wrapping no handler is the same programming defect the
// redacting handler's constructor refuses, with the same shape of answer.
func TestNewTraceHandlerRequiresNext(t *testing.T) {
	defer func() {
		recovered := recover()
		if recovered == nil {
			t.Fatal("wrapping no handler must panic")
		}
		if recovered != defectNilTraceHandler {
			t.Fatalf("panic text = %v, want %q", recovered, defectNilTraceHandler)
		}
	}()
	_ = NewTraceHandler(nil)
}
