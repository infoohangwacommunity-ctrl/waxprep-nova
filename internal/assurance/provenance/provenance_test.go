// Package provenance_test verifies the Layer 1 content boundary from outside
// the package, exactly the way every other package in the module experiences
// it. The reveal tests must live in this external test package so the runtime
// caller verification sees a real caller from a different package.
package provenance_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

const testSecret = "sensitive student words"

const testPkgPath = "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance_test"

func accessForTest() *provenance.Access {
	return provenance.NewAccess(testPkgPath)
}

func TestRevealAllowedForVerifiedCaller(t *testing.T) {
	msg := provenance.NewStudentMessage(testSecret)
	got, err := msg.Reveal(accessForTest())
	if err != nil {
		t.Fatalf("reveal for allowed caller: %v", err)
	}
	if got != testSecret {
		t.Fatal("reveal returned wrong content")
	}
}

func TestRevealDeniedForUnlistedCaller(t *testing.T) {
	msg := provenance.NewStudentMessage(testSecret)
	access := provenance.NewAccess("github.com/some/other/package")
	_, err := msg.Reveal(access)
	if err == nil {
		t.Fatal("reveal must be denied for a caller that is not on the allow list")
	}
	var denied *provenance.DeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("want DeniedError, got %T", err)
	}
	if strings.Contains(err.Error(), testSecret) {
		t.Fatal("denial error leaks content")
	}
}

func TestRevealDeniedWithNilAccess(t *testing.T) {
	msg := provenance.NewStudentMessage(testSecret)
	if _, err := msg.Reveal(nil); !errors.Is(err, provenance.ErrEmptyAccess) {
		t.Fatalf("want ErrEmptyAccess, got %v", err)
	}
}

func TestRevealIdentityCannotBeDeclared(t *testing.T) {
	// A caller cannot borrow another package's name: identity comes from the
	// call stack. Even an access list naming a different package denies this
	// caller, and there is no parameter to forge.
	msg := provenance.NewStudentMessage(testSecret)
	access := provenance.NewAccess("github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/modelgateway")
	_, err := msg.Reveal(access)
	if err == nil {
		t.Fatal("self-declared identity must not grant access")
	}
}

func everyOpaqueValue(t *testing.T) []fmt.Stringer {
	t.Helper()
	return []fmt.Stringer{
		provenance.NewStudentMessage(testSecret),
		provenance.NewStudentDocument(testSecret),
		provenance.NewStudentAttribute(testSecret),
		provenance.NewModelInterpretation(testSecret),
		provenance.NewModelText(testSecret),
		provenance.NewEvidenceBackedKnowledge(testSecret, []string{"ev-1"}),
	}
}

func TestFormattingNeverLeaksContent(t *testing.T) {
	for _, v := range everyOpaqueValue(t) {
		for _, form := range []string{"%v", "%s", "%q", "%+v", "%#v"} {
			if got := fmt.Sprintf(form, v); strings.Contains(got, testSecret) {
				t.Fatalf("format %s leaked content: %s", form, got)
			}
		}
	}
}

func TestStructuredLoggingStaysRedacted(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	for _, v := range everyOpaqueValue(t) {
		logger.Info("turn", "content", v)
	}
	if strings.Contains(buf.String(), testSecret) {
		t.Fatalf("slog leaked content: %s", buf.String())
	}
}

func TestJSONSerialisationStaysRedacted(t *testing.T) {
	for _, v := range everyOpaqueValue(t) {
		data, err := json.Marshal(struct{ Content fmt.Stringer }{v})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if strings.Contains(string(data), testSecret) {
			t.Fatalf("json leaked content: %s", data)
		}
	}
}

func TestProviderRequestRefusesSerialisation(t *testing.T) {
	req := provenance.NewPrompt("teach").AddStudent(provenance.NewStudentMessage(testSecret)).ProviderRequest()
	if _, err := json.Marshal(req); err == nil {
		t.Fatal("provider request must refuse json serialisation")
	}
	// The transport edge works: WriteTo delivers the payload.
	var buf bytes.Buffer
	if _, err := req.WriteTo(&buf); err != nil {
		t.Fatalf("writeTo: %v", err)
	}
	if !strings.Contains(buf.String(), testSecret) {
		t.Fatal("transport edge must carry the real content")
	}
	if buf.Len() != req.Len() {
		t.Fatalf("Len mismatch: %d vs %d", buf.Len(), req.Len())
	}
}

func TestOpaqueTypesAreNotConvertibleFromString(t *testing.T) {
	stringType := reflect.TypeOf("")
	targets := []any{
		provenance.StudentMessage{}, provenance.StudentDocument{}, provenance.StudentAttribute{},
		provenance.ModelInterpretation{}, provenance.ModelText{}, provenance.EvidenceBackedKnowledge{},
		provenance.OutboundText{}, provenance.ProviderRequest{},
	}
	for _, target := range targets {
		typ := reflect.TypeOf(target)
		if stringType.ConvertibleTo(typ) {
			t.Fatalf("string is convertible to %s; the boundary must be structural", typ)
		}
	}
}

func TestEvidenceIsCopied(t *testing.T) {
	ids := []string{"ev-1"}
	k := provenance.NewEvidenceBackedKnowledge("statement", ids)
	ids[0] = "mutated"
	if got := k.Evidence(); got[0] != "ev-1" {
		t.Fatal("constructor must copy evidence")
	}
	got := k.Evidence()
	got[0] = "mutated"
	if k.Evidence()[0] != "ev-1" {
		t.Fatal("Evidence must return a copy")
	}
}

func TestTemplateSet(t *testing.T) {
	set, err := provenance.NewTemplateSet(provenance.Template{ID: "service-trouble", Text: "Technical difficulty."})
	if err != nil {
		t.Fatalf("newTemplateSet: %v", err)
	}
	out, err := set.Outbound("service-trouble")
	if err != nil {
		t.Fatalf("outbound: %v", err)
	}
	if out.Source() != provenance.SourceTemplate || out.TemplateID() != "service-trouble" {
		t.Fatalf("wrong outbound metadata: %s %s", out.Source(), out.TemplateID())
	}
	if _, err := set.Outbound("missing"); err == nil {
		t.Fatal("unknown template must fail")
	}
	if _, err := provenance.NewTemplateSet(
		provenance.Template{ID: "a", Text: "x"},
		provenance.Template{ID: "a", Text: "y"},
	); err == nil {
		t.Fatal("duplicate IDs must fail")
	}
}

func TestOutboundProvenance(t *testing.T) {
	model := provenance.NewModelText("model answer")
	out := provenance.OutboundFromModel(model)
	if out.Source() != provenance.SourceModel {
		t.Fatal("source must be model")
	}
	if !out.MatchesModel(model) {
		t.Fatal("outbound must match its model source")
	}
	other := provenance.NewModelText("different")
	if out.MatchesModel(other) {
		t.Fatal("outbound must not match different model text")
	}
	var zero provenance.OutboundText
	if zero.Source() != provenance.SourceUnknown {
		t.Fatal("zero value must have unknown source")
	}
}

func TestPromptMetadataWithoutContent(t *testing.T) {
	p := provenance.NewPrompt("teach").
		AddStudent(provenance.NewStudentMessage(testSecret)).
		AddModelText(provenance.NewModelText("prior"))
	kinds := p.PartKinds()
	want := []provenance.PartKind{provenance.PartInstruction, provenance.PartStudent, provenance.PartModel}
	if len(kinds) != len(want) {
		t.Fatalf("part kinds = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("part kinds = %v, want %v", kinds, want)
		}
	}
	if p.PartCount() != 3 {
		t.Fatalf("part count = %d", p.PartCount())
	}
	if p.ByteLen() <= 0 {
		t.Fatal("byte len must be positive")
	}
	if s := p.ProviderRequest().String(); strings.Contains(s, testSecret) {
		t.Fatal("provider request string leaks content")
	}
}

// TestCompileFailCanaries proves at the compiler level that the boundary has no
// unapproved access path. Each snippet must FAIL to build. If `go` is missing
// this test fails, not skips: a canary that cannot run is a canary that does
// not protect anything.
func TestCompileFailCanaries(t *testing.T) {
	goBin := findGo(t)
	snippets := map[string]string{
		"field access": `package main

import "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

func main() {
	s := provenance.NewStudentMessage("x")
	_ = s.raw
}
`,
		"string conversion": `package main

import "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

func main() {
	s := provenance.NewStudentMessage("x")
	_ = string(s)
}
`,
		"string comparison": `package main

import "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

func main() {
	s := provenance.NewStudentMessage("x")
	if s == "hello" {
		panic("unreachable")
	}
}
`,
		"range over content": `package main

import "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

func main() {
	s := provenance.NewStudentMessage("x")
	for range s {
		panic("unreachable")
	}
}
`,
		"provider payload access": `package main

import "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

func main() {
	r := provenance.NewPrompt("x").ProviderRequest()
	_ = r.payload
}
`,
		"outbound raw construction": `package main

import "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

func main() {
	_ = provenance.OutboundText{Raw: "fabricated"}
}
`,
	}
	for name, src := range snippets {
		name, src := name, src
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(goBin, "build", "./...")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=-mod=mod")
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("canary %s compiled; the boundary is broken.\n%s", name, out)
			}
		})
	}
}

func findGo(t *testing.T) string {
	t.Helper()
	if goBin := os.Getenv("WAX_GO_BINARY"); goBin != "" {
		return goBin
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("go binary required for compile canaries: %v", err)
	}
	return goBin
}
