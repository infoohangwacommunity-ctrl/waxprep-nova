package provenance_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/provenance"
)

const secret = "I think I am bad at fractions and I live at 12 Example Street"

func TestRevealRequiresGovernedAccess(t *testing.T) {
	t.Parallel()
	allowed := provenance.NewAccess("internal/modelgateway")

	msg := provenance.NewStudentMessage(secret)
	got, err := msg.Reveal("internal/modelgateway", allowed)
	if err != nil {
		t.Fatalf("expected allowed reveal to succeed: %v", err)
	}
	if got != secret {
		t.Fatalf("allowed reveal returned unexpected content")
	}
	if _, err := msg.Reveal("internal/curriculum", allowed); err == nil {
		t.Fatal("expected reveal from unlisted package to fail")
	} else {
		var de *provenance.DeniedError
		if !errors.As(err, &de) {
			t.Fatalf("expected DeniedError, got %T", err)
		}
		if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "fractions") {
			t.Fatal("denial error leaked student content")
		}
	}
	if _, err := msg.Reveal("internal/modelgateway", nil); !errors.Is(err, provenance.ErrEmptyAccess) {
		t.Fatalf("expected ErrEmptyAccess for nil access, got %v", err)
	}
	var nilAccess *provenance.Access
	if nilAccess.Allows("internal/modelgateway") {
		t.Fatal("nil access must deny")
	}
	if _, err := msg.Reveal("", allowed); err == nil {
		t.Fatal("empty caller must be denied")
	}
}

func TestNilAccessDoesNotPanicOnConstruction(t *testing.T) {
	t.Parallel()
	a := provenance.NewAccess("", "internal/modelgateway")
	if a.Allows("") {
		t.Fatal("empty package must never be authorised")
	}
	if !a.Allows("internal/modelgateway") {
		t.Fatal("listed package must be authorised")
	}
}

func TestDefaultFormattingIsRedactedForEveryOpaqueType(t *testing.T) {
	t.Parallel()
	values := []any{
		provenance.NewStudentMessage(secret),
		provenance.NewStudentDocument(secret),
		provenance.NewStudentAttribute(secret),
		provenance.NewModelInterpretation(secret),
		provenance.NewEvidenceBackedKnowledge(secret, []string{"ev-1"}),
	}
	for _, v := range values {
		checks := map[string]string{
			"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/provenance.StudentMessage": fmt.Sprintf("%v", v),
			"go-syntax": fmt.Sprintf("%#v", v),
			"plus":      fmt.Sprintf("%+v", v),
			"stringer":  fmt.Sprint(v),
			"json":      mustJSON(t, v),
			"text":      mustText(t, v),
		}
		for name, out := range checks {
			if strings.Contains(out, "fractions") || strings.Contains(out, "Example Street") {
				t.Errorf("%s formatting leaked student content: %q", name, out)
			}
		}
		// slog.LogValuer: format through a real logger and assert the record is redacted.
		var buf strings.Builder
		logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		logger.Info("check", "value", v)
		if strings.Contains(buf.String(), "fractions") || strings.Contains(buf.String(), "Example Street") {
			t.Errorf("slog output leaked student content: %q", buf.String())
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

func mustText(t *testing.T, v any) string {
	t.Helper()
	enc, ok := v.(interface{ MarshalText() ([]byte, error) })
	if !ok {
		t.Fatalf("%T has no MarshalText", v)
	}
	b, err := enc.MarshalText()
	if err != nil {
		t.Fatalf("marshal text: %v", err)
	}
	return string(b)
}

func TestOpaqueTypesAreNotConvertibleFromString(t *testing.T) {
	t.Parallel()
	// The boundary is enforceable only if a raw string cannot be converted
	// into an opaque type without going through its constructor. Because the
	// raw field is unexported, reflect reports the string conversion as
	// invalid; a plain `type X string` would report it as valid.
	for _, v := range []any{
		provenance.NewStudentMessage("x"),
		provenance.NewStudentDocument("x"),
		provenance.NewStudentAttribute("x"),
		provenance.NewModelInterpretation("x"),
		provenance.NewEvidenceBackedKnowledge("x", nil),
	} {
		if reflect.TypeOf("").ConvertibleTo(reflect.TypeOf(v)) {
			t.Fatalf("%T is convertible from string; boundary is not opaque", v)
		}
	}
}

func TestEvidenceIsCopied(t *testing.T) {
	t.Parallel()
	ids := []string{"ev-1", "ev-2"}
	k := provenance.NewEvidenceBackedKnowledge("statement", ids)
	ids[0] = "tampered"
	if got := k.Evidence(); got[0] != "ev-1" {
		t.Fatalf("evidence aliased caller slice: %v", got)
	}
	got := k.Evidence()
	got[0] = "tampered"
	if k.Evidence()[0] != "ev-1" {
		t.Fatal("evidence slice was not copied on read")
	}
}

func TestBytesReportsSizeWithoutRevealing(t *testing.T) {
	t.Parallel()
	m := provenance.NewStudentMessage(secret)
	if m.Bytes() != len(secret) {
		t.Fatalf("Bytes = %d, want %d", m.Bytes(), len(secret))
	}
	if strings.Contains(m.String(), "fractions") {
		t.Fatal("String leaked content")
	}
}
