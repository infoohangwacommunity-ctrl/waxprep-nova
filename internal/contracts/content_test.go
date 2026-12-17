package contracts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStudentTextRedacts(t *testing.T) {
	t.Parallel()
	s := NewStudentText("secret student message")
	if s.ByteLen() != len("secret student message") {
		t.Fatalf("ByteLen = %d", s.ByteLen())
	}
	if s.IsEmpty() {
		t.Fatal("IsEmpty = true")
	}
	if NewStudentText("").IsEmpty() == false {
		t.Fatal("empty text reported non-empty")
	}
	outputs := []string{
		s.String(),
		fmt.Sprint(s),
		fmt.Sprintf("%v %s %q %+v %#v", s, s, s, s, s),
		s.GoString(),
	}
	for _, out := range outputs {
		if strings.Contains(out, "secret") {
			t.Fatalf("output leaked content: %q", out)
		}
	}
	if _, err := s.MarshalJSON(); !errors.Is(err, ErrContentNotSerializable) {
		t.Fatalf("MarshalJSON err = %v", err)
	}
	raw, err := json.Marshal(struct {
		S StudentText `json:"s"`
	}{S: s})
	if err == nil || bytes.Contains(raw, []byte("secret")) {
		t.Fatalf("json marshaling must fail, got %q err=%v", raw, err)
	}
}

func TestModelTextRedacts(t *testing.T) {
	t.Parallel()
	m := NewModelText("model secret answer")
	if m.ByteLen() != len("model secret answer") || m.IsEmpty() {
		t.Fatal("model text accessors are wrong")
	}
	if NewModelText("").IsEmpty() == false {
		t.Fatal("empty model text reported non-empty")
	}
	for _, out := range []string{m.String(), fmt.Sprint(m), fmt.Sprintf("%v %s %q %#v", m, m, m, m), m.GoString()} {
		if strings.Contains(out, "secret") {
			t.Fatalf("output leaked content: %q", out)
		}
	}
	if _, err := m.MarshalJSON(); !errors.Is(err, ErrContentNotSerializable) {
		t.Fatalf("MarshalJSON err = %v", err)
	}
}

func TestOutboundTextProvenance(t *testing.T) {
	t.Parallel()
	m := NewModelText("teaching reply")
	out := OutboundFromModel(m)
	if out.Source() != SourceModel || out.TemplateID() != "" {
		t.Fatalf("source = %v template = %q", out.Source(), out.TemplateID())
	}
	if !out.MatchesModel(m) || out.MatchesModel(NewModelText("other")) {
		t.Fatal("MatchesModel is wrong")
	}
	if strings.Contains(fmt.Sprintf("%v %s %q %#v %s", out, out, out, out, out.GoString()), "teaching") {
		t.Fatal("outbound leaked content")
	}
	if out.String() == "" {
		t.Fatal("String returned empty")
	}
	if _, err := out.MarshalJSON(); !errors.Is(err, ErrContentNotSerializable) {
		t.Fatalf("MarshalJSON err = %v", err)
	}
	tpl, err := NewTemplateOutbound("service-trouble")
	if err != nil {
		t.Fatalf("approved template err = %v", err)
	}
	if tpl.Source() != SourceTemplate || tpl.TemplateID() != "service-trouble" {
		t.Fatalf("template source = %v id = %q", tpl.Source(), tpl.TemplateID())
	}
	if tpl.MatchesModel(m) {
		t.Fatal("template must not match model text")
	}
	if _, err := NewTemplateOutbound("invented-reply"); err == nil {
		t.Fatal("unapproved template was accepted")
	}
	var zero OutboundText
	if zero.Source() != SourceUnknown {
		t.Fatal("zero source is not unknown")
	}
}

func TestPromptRendering(t *testing.T) {
	t.Parallel()
	p := NewPrompt()
	p.AddInstruction("system")
	p.AddStudent(NewStudentText("student"))
	p.AddModel(NewModelText("model"))
	if got := string(p.BytesForProvider()); got != "system\nstudent\nmodel" {
		t.Fatalf("prompt = %q", got)
	}
}

func TestOpaqueCompileFail(t *testing.T) {
	t.Parallel()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go binary not on PATH")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"direct field":       `package main; import c "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/contracts"; func main() { s := c.NewStudentText("x"); _ = s.raw }`,
		"string conversion":  `package main; import c "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/contracts"; func main() { s := c.NewStudentText("x"); _ = string(s) }`,
		"string comparison":  `package main; import c "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/contracts"; func main() { s := c.NewStudentText("x"); if s == "x" {} }`,
		"range over content": `package main; import c "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/contracts"; func main() { s := c.NewStudentText("x"); for range s {} }`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, mkErr := os.MkdirTemp(root, "compilefail-")
			if mkErr != nil {
				t.Fatal(mkErr)
			}
			defer func() { _ = os.RemoveAll(dir) }()
			if writeErr := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o600); writeErr != nil {
				t.Fatal(writeErr)
			}
			cmd := exec.Command(goBin, "build", "./"+filepath.Base(dir))
			cmd.Dir = root
			out, buildErr := cmd.CombinedOutput()
			if buildErr == nil {
				t.Fatalf("snippet compiled; opaque type was unwrapped: %s", out)
			}
		})
	}
}
