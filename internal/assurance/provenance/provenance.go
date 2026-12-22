// Package provenance implements the Layer 1 content boundary of the Stage 02
// assurance system (docs/ROADMAP.md, Stage 02). Student-authored and
// student-derived content is carried in opaque types: the raw value is
// unexported, every formatting, logging and serialisation path is redacted, and
// the only way raw content can leave the boundary is a governed reveal whose
// caller identity is verified from the call stack, not self-declared.
//
// It does not decide what student content means, does not classify it, does not
// store it and does not own transport. It is engineering infrastructure, not a
// product component.
package provenance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"strings"
)

// PackagePath is the import path of a package that may be granted reveal
// access, for example "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/modelgateway".
// Matching is exact: a sub-package of an allowed package is not allowed.
type PackagePath string

// Access is the governed allow list of packages permitted to reveal raw
// content. A nil Access denies every request.
type Access struct {
	allowed map[PackagePath]struct{}
}

// NewAccess builds an Access from an explicit allow list. Empty entries are
// ignored. The assurance architecture check restricts who may call this
// outside the provenance package itself; runtime caller verification makes a
// forged entry useless.
func NewAccess(packages ...PackagePath) *Access {
	a := &Access{allowed: make(map[PackagePath]struct{}, len(packages))}
	for _, p := range packages {
		if p != "" {
			a.allowed[p] = struct{}{}
		}
	}
	return a
}

// LoadAccessFile reads the governed allow list from
// `.wax/provenance-access.json`, a protected path under owner review. The
// format is {"allow": ["full/import/path", ...]} with strict decoding.
func LoadAccessFile(ctx context.Context, path string) (*Access, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("provenance: load access: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("provenance: read access file: %w", err)
	}
	var doc struct {
		Allow []PackagePath `json:"allow"`
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("provenance: decode access file %s: %w", path, err)
	}
	return NewAccess(doc.Allow...), nil
}

// GovernedAccess is the one sanctioned way the application obtains the
// reveal access instance to hand to an allow-listed consumer: it loads the
// owner-governed allow list from the configured path, with the same strict
// decoding as LoadAccessFile. It exists because the access constructors are
// architecture-gated to this package — including this name, so no component
// can build its own allow list — while a deployed binary runs outside the
// repository and must be told where the owner-governed file lives. The
// stack-verified reveal still decides per caller, so a wider file never
// grants anything to a package the owner has not listed.
func GovernedAccess(ctx context.Context, path string) (*Access, error) {
	return LoadAccessFile(ctx, path)
}

// Allows reports whether caller may reveal raw content.
func (a *Access) Allows(caller PackagePath) bool {
	if a == nil {
		return false
	}
	_, ok := a.allowed[caller]
	return ok
}

// DeniedError reports a refused reveal request. It never contains content.
type DeniedError struct {
	Caller PackagePath
}

func (e *DeniedError) Error() string {
	if e.Caller == "" {
		return "provenance: reveal denied: caller could not be identified"
	}
	return fmt.Sprintf("provenance: reveal denied for package %q", string(e.Caller))
}

// ErrEmptyAccess is returned when a reveal is attempted with no Access.
var ErrEmptyAccess = errors.New("provenance: reveal denied: no governed access supplied")

const selfPackage = "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

// callerPackage returns the import path of the first caller outside this
// package on the current call stack. Identity is verified, not declared, so a
// package cannot borrow another package's name.
func callerPackage() PackagePath {
	pcs := make([]uintptr, 64)
	n := runtime.Callers(3, pcs) // skip Callers, callerPackage and reveal.
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		if frame.Function == "" {
			continue
		}
		pkg, ok := packageOfFunction(frame.Function)
		if !ok {
			continue
		}
		if pkg != selfPackage && !strings.HasPrefix(pkg, selfPackage+" [test]") {
			return PackagePath(pkg)
		}
		if !more {
			break
		}
	}
	return ""
}

// packageOfFunction derives the import path from a fully qualified function
// name such as "github.com/x/y/internal/p.(*T).M" or "main.main".
func packageOfFunction(fn string) (string, bool) {
	if slash := strings.LastIndex(fn, "/"); slash >= 0 {
		if dot := strings.Index(fn[slash+1:], "."); dot >= 0 {
			return fn[:slash+1+dot], true
		}
		return "", false
	}
	if dot := strings.Index(fn, "."); dot >= 0 {
		return fn[:dot], true
	}
	return "", false
}

// reveal returns raw content only when the verified caller is permitted.
func reveal(raw string, access *Access) (string, error) {
	if access == nil {
		return "", ErrEmptyAccess
	}
	caller := callerPackage()
	if !access.Allows(caller) {
		return "", &DeniedError{Caller: caller}
	}
	return raw, nil
}

func redacted(raw string) string {
	return fmt.Sprintf("[student-content redacted: %d bytes]", len(raw))
}

// StudentMessage is an original message authored by a student. Its raw value
// is unexported and every default formatting path is redacted.
type StudentMessage struct{ raw string }

// NewStudentMessage wraps original student message text without interpreting it.
func NewStudentMessage(raw string) StudentMessage { return StudentMessage{raw: raw} }

// Reveal returns the raw text only when the verified caller is permitted.
func (m StudentMessage) Reveal(access *Access) (string, error) { return reveal(m.raw, access) }

// Bytes reports the size of the message without revealing its content.
func (m StudentMessage) Bytes() int { return len(m.raw) }

func (m StudentMessage) String() string       { return redacted(m.raw) }
func (m StudentMessage) GoString() string     { return redacted(m.raw) }
func (m StudentMessage) LogValue() slog.Value { return slog.StringValue(redacted(m.raw)) }

// MarshalJSON keeps accidental serialisation redacted.
func (m StudentMessage) MarshalJSON() ([]byte, error) {
	return json.Marshal(redacted(m.raw))
}

// MarshalText keeps accidental text serialisation redacted.
func (m StudentMessage) MarshalText() ([]byte, error) {
	return []byte(redacted(m.raw)), nil
}

// StudentDocument is a student-authored document (for example an uploaded note).
type StudentDocument struct{ raw string }

// NewStudentDocument wraps student-authored document content.
func NewStudentDocument(raw string) StudentDocument { return StudentDocument{raw: raw} }

// Reveal returns the raw document only when the verified caller is permitted.
func (d StudentDocument) Reveal(access *Access) (string, error) { return reveal(d.raw, access) }

// Bytes reports the size of the document without revealing its content.
func (d StudentDocument) Bytes() int { return len(d.raw) }

func (d StudentDocument) String() string       { return redacted(d.raw) }
func (d StudentDocument) GoString() string     { return redacted(d.raw) }
func (d StudentDocument) LogValue() slog.Value { return slog.StringValue(redacted(d.raw)) }
func (d StudentDocument) MarshalJSON() ([]byte, error) {
	return json.Marshal(redacted(d.raw))
}
func (d StudentDocument) MarshalText() ([]byte, error) { return []byte(redacted(d.raw)), nil }

// StudentAttribute is an attribute derived from student information (for
// example a self-reported name or preference).
type StudentAttribute struct{ raw string }

// NewStudentAttribute wraps a student-derived attribute.
func NewStudentAttribute(raw string) StudentAttribute { return StudentAttribute{raw: raw} }

// Reveal returns the raw attribute only when the verified caller is permitted.
func (a StudentAttribute) Reveal(access *Access) (string, error) {
	return reveal(a.raw, access)
}

// Bytes reports the size of the attribute without revealing its content.
func (a StudentAttribute) Bytes() int { return len(a.raw) }

func (a StudentAttribute) String() string       { return redacted(a.raw) }
func (a StudentAttribute) GoString() string     { return redacted(a.raw) }
func (a StudentAttribute) LogValue() slog.Value { return slog.StringValue(redacted(a.raw)) }
func (a StudentAttribute) MarshalJSON() ([]byte, error) {
	return json.Marshal(redacted(a.raw))
}
func (a StudentAttribute) MarshalText() ([]byte, error) { return []byte(redacted(a.raw)), nil }

// ModelInterpretation is content produced by a model about a student. It is
// not a fact about the student and carries the same governed reveal boundary.
type ModelInterpretation struct{ raw string }

// NewModelInterpretation wraps model-generated content about a student.
func NewModelInterpretation(raw string) ModelInterpretation { return ModelInterpretation{raw: raw} }

// Reveal returns the raw interpretation only when the verified caller is permitted.
func (i ModelInterpretation) Reveal(access *Access) (string, error) {
	return reveal(i.raw, access)
}

// Bytes reports the size of the interpretation without revealing its content.
func (i ModelInterpretation) Bytes() int { return len(i.raw) }

func (i ModelInterpretation) String() string       { return redacted(i.raw) }
func (i ModelInterpretation) GoString() string     { return redacted(i.raw) }
func (i ModelInterpretation) LogValue() slog.Value { return slog.StringValue(redacted(i.raw)) }
func (i ModelInterpretation) MarshalJSON() ([]byte, error) {
	return json.Marshal(redacted(i.raw))
}
func (i ModelInterpretation) MarshalText() ([]byte, error) { return []byte(redacted(i.raw)), nil }

// ModelText is a model-generated response. It is opaque for the same reason as
// student content: components must pass it through, not inspect and branch on
// it. Provenance comparisons are offered as boolean oracles instead.
type ModelText struct{ raw string }

// NewModelText wraps model-generated response text.
func NewModelText(raw string) ModelText { return ModelText{raw: raw} }

// Reveal returns the raw text only when the verified caller is permitted.
func (t ModelText) Reveal(access *Access) (string, error) { return reveal(t.raw, access) }

// Bytes reports the size without revealing content.
func (t ModelText) Bytes() int { return len(t.raw) }

func (t ModelText) String() string       { return redacted(t.raw) }
func (t ModelText) GoString() string     { return redacted(t.raw) }
func (t ModelText) LogValue() slog.Value { return slog.StringValue(redacted(t.raw)) }
func (t ModelText) MarshalJSON() ([]byte, error) {
	return json.Marshal(redacted(t.raw))
}
func (t ModelText) MarshalText() ([]byte, error) { return []byte(redacted(t.raw)), nil }

// Equal reports whether two model texts have identical content, without
// exposing either. It exists so equality can be checked without a reveal.
func (t ModelText) Equal(other ModelText) bool { return t.raw == other.raw }

// EvidenceBackedKnowledge is knowledge about a student that cites the
// evidence it came from. The evidence references are not content themselves.
type EvidenceBackedKnowledge struct {
	raw      string
	evidence []string
}

// NewEvidenceBackedKnowledge wraps a knowledge statement and its evidence ids.
func NewEvidenceBackedKnowledge(raw string, evidenceIDs []string) EvidenceBackedKnowledge {
	ids := append([]string(nil), evidenceIDs...)
	return EvidenceBackedKnowledge{raw: raw, evidence: ids}
}

// Evidence returns a copy of the evidence identifiers supporting the statement.
func (k EvidenceBackedKnowledge) Evidence() []string {
	return append([]string(nil), k.evidence...)
}

// Reveal returns the raw statement only when the verified caller is permitted.
func (k EvidenceBackedKnowledge) Reveal(access *Access) (string, error) {
	return reveal(k.raw, access)
}

// Bytes reports the size without revealing content.
func (k EvidenceBackedKnowledge) Bytes() int { return len(k.raw) }

func (k EvidenceBackedKnowledge) String() string       { return redacted(k.raw) }
func (k EvidenceBackedKnowledge) GoString() string     { return redacted(k.raw) }
func (k EvidenceBackedKnowledge) LogValue() slog.Value { return slog.StringValue(redacted(k.raw)) }
func (k EvidenceBackedKnowledge) MarshalJSON() ([]byte, error) {
	return json.Marshal(redacted(k.raw))
}
func (k EvidenceBackedKnowledge) MarshalText() ([]byte, error) {
	return []byte(redacted(k.raw)), nil
}

// OutboundSource records where an outbound text came from.
type OutboundSource string

// Outbound sources. SourceUnknown is the zero value and is never valid.
const (
	SourceUnknown  OutboundSource = ""
	SourceModel    OutboundSource = "model"
	SourceTemplate OutboundSource = "template"
)

// OutboundText is text on its way out of the system to a student. It can be
// created only from model output or from an owner-approved template, so a
// component cannot fabricate a reply out of fixed local text without declaring
// a template, and cannot build it from raw string surgery at all.
type OutboundText struct {
	raw        string
	source     OutboundSource
	templateID string
}

// OutboundFromModel wraps model output for delivery.
func OutboundFromModel(m ModelText) OutboundText {
	return OutboundText{raw: m.raw, source: SourceModel}
}

// Template is one owner-approved outbound template. Template text is declared
// system content, reviewed like code, not student-derived content.
type Template struct {
	ID   string
	Text string
}

// TemplateSet is an immutable set of owner-approved templates. There is no
// global registry: whoever needs templates holds a set built at composition
// time, so no global mutable state exists.
type TemplateSet struct {
	templates map[string]Template
}

// NewTemplateSet builds a set from pairs; duplicate IDs are rejected.
func NewTemplateSet(templates ...Template) (TemplateSet, error) {
	set := TemplateSet{templates: make(map[string]Template, len(templates))}
	for _, t := range templates {
		if t.ID == "" {
			return TemplateSet{}, errors.New("provenance: template with empty ID")
		}
		if _, dup := set.templates[t.ID]; dup {
			return TemplateSet{}, fmt.Errorf("provenance: duplicate template ID %q", t.ID)
		}
		set.templates[t.ID] = t
	}
	return set, nil
}

// Outbound produces an outbound text from the template with the given ID.
func (s TemplateSet) Outbound(id string) (OutboundText, error) {
	t, ok := s.templates[id]
	if !ok {
		return OutboundText{}, fmt.Errorf("provenance: unknown template ID %q", id)
	}
	return OutboundText{raw: t.Text, source: SourceTemplate, templateID: t.ID}, nil
}

// Source reports where the outbound text came from.
func (o OutboundText) Source() OutboundSource { return o.source }

// TemplateID reports the template used, or "" when the source is not a template.
func (o OutboundText) TemplateID() string { return o.templateID }

// MatchesModel reports whether the outbound text equals the given model output,
// without exposing either.
func (o OutboundText) MatchesModel(m ModelText) bool {
	return o.source == SourceModel && o.raw == m.raw
}

// Bytes reports the size without revealing content.
func (o OutboundText) Bytes() int { return len(o.raw) }

func (o OutboundText) String() string       { return redacted(o.raw) }
func (o OutboundText) GoString() string     { return redacted(o.raw) }
func (o OutboundText) LogValue() slog.Value { return slog.StringValue(redacted(o.raw)) }
func (o OutboundText) MarshalJSON() ([]byte, error) {
	return json.Marshal(redacted(o.raw))
}
func (o OutboundText) MarshalText() ([]byte, error) { return []byte(redacted(o.raw)), nil }

// PartKind classifies one part of a prompt by who authored it. It is metadata,
// not content: the harness and transport may observe kinds and sizes but never
// the text itself.
type PartKind string

// Prompt part kinds.
const (
	PartInstruction PartKind = "instruction"
	PartStudent     PartKind = "student"
	PartModel       PartKind = "model"
)

type promptPart struct {
	kind PartKind
	text string
}

// Prompt assembles a model request from instructions and opaque content.
// Parts are added in order; there is deliberately no way to read the assembled
// text back out of the package boundary except ProviderRequest, which yields
// an opaque ProviderRequest rather than a string.
type Prompt struct {
	parts []promptPart
}

// NewPrompt starts a prompt with one system instruction. Instructions are
// declared system policy, authored and reviewed in the repository like code.
func NewPrompt(instruction string) Prompt {
	return Prompt{parts: []promptPart{{kind: PartInstruction, text: instruction}}}
}

// AddInstruction appends a system instruction and returns the new prompt.
func (p Prompt) AddInstruction(instruction string) Prompt {
	p.parts = append(p.parts, promptPart{kind: PartInstruction, text: instruction})
	return p
}

// AddStudent appends opaque student content.
func (p Prompt) AddStudent(m StudentMessage) Prompt {
	p.parts = append(p.parts, promptPart{kind: PartStudent, text: m.raw})
	return p
}

// AddStudentDocument appends opaque student-authored document content.
func (p Prompt) AddStudentDocument(d StudentDocument) Prompt {
	p.parts = append(p.parts, promptPart{kind: PartStudent, text: d.raw})
	return p
}

// AddModelText appends opaque model-generated text.
func (p Prompt) AddModelText(t ModelText) Prompt {
	p.parts = append(p.parts, promptPart{kind: PartModel, text: t.raw})
	return p
}

// AddModelInterpretation appends opaque model-generated interpretation.
func (p Prompt) AddModelInterpretation(i ModelInterpretation) Prompt {
	p.parts = append(p.parts, promptPart{kind: PartModel, text: i.raw})
	return p
}

// PartKinds reports the kind of every part, in order, without content.
func (p Prompt) PartKinds() []PartKind {
	kinds := make([]PartKind, len(p.parts))
	for i, part := range p.parts {
		kinds[i] = part.kind
	}
	return kinds
}

// PartCount reports how many parts the prompt has.
func (p Prompt) PartCount() int { return len(p.parts) }

// ByteLen reports the total size of the assembled prompt without content.
func (p Prompt) ByteLen() int {
	n := 0
	for _, part := range p.parts {
		n += len(part.text)
	}
	return n
}

// ProviderRequest is a serialised model request whose payload is unexported.
// It is the only path by which prompt content leaves the provenance boundary,
// and it exposes no string or byte-slice accessor: transport writes it to a
// provider connection with WriteTo and never sees the content.
type ProviderRequest struct {
	payload []byte
}

// ProviderRequest serialises the prompt for a provider. The payload is built
// inside this package; the caller receives only an opaque value.
func (p Prompt) ProviderRequest() ProviderRequest {
	type wirePart struct {
		Kind PartKind `json:"kind"`
		Text string   `json:"text"`
	}
	wire := make([]wirePart, len(p.parts))
	for i, part := range p.parts {
		wire[i] = wirePart{Kind: part.kind, Text: part.text}
	}
	payload, err := json.Marshal(struct {
		Parts []wirePart `json:"parts"`
	}{Parts: wire})
	if err != nil {
		// json.Marshal of these plain types cannot fail; an error would be a
		// programmer bug, so the empty request fails loudly downstream.
		return ProviderRequest{}
	}
	return ProviderRequest{payload: payload}
}

// Len reports the payload size without revealing content.
func (r ProviderRequest) Len() int { return len(r.payload) }

// WriteTo writes the payload to w. This is the sanctioned transport edge: a
// provider adapter writes the request body and never holds the content as a
// value it can inspect or branch on.
func (r ProviderRequest) WriteTo(w io.Writer) (int64, error) {
	n, err := w.Write(r.payload)
	return int64(n), err
}

func (r ProviderRequest) String() string   { return redacted(string(r.payload)) }
func (r ProviderRequest) GoString() string { return redacted(string(r.payload)) }

// MarshalJSON refuses: a provider request leaves the process only through
// WriteTo, and failing loudly here catches accidental serialisation in review
// instead of silently shipping content.
func (r ProviderRequest) MarshalJSON() ([]byte, error) {
	return nil, errors.New("provenance: provider request is not serialisable; use WriteTo")
}

// MarshalText refuses for the same reason as MarshalJSON.
func (r ProviderRequest) MarshalText() ([]byte, error) {
	return nil, errors.New("provenance: provider request is not serialisable; use WriteTo")
}
