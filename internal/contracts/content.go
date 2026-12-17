// Package contracts owns shared data shapes, including the opaque content
// types for student and model text. It does not own teaching, storage,
// retrieval or model execution.
package contracts

import (
	"errors"
	"fmt"
	"strings"
)

// ErrContentNotSerializable is returned when code tries to encode content
// as JSON. Content may leave the process only through a reviewed edge.
var ErrContentNotSerializable = errors.New("content cannot be serialized")

const redacted = "[redacted content]"

// StudentText is opaque student-authored content. Its raw value is private
// to this package, so other packages cannot read, compare or iterate it.
type StudentText struct {
	raw string
}

// NewStudentText wraps raw student text in an opaque value.
func NewStudentText(raw string) StudentText {
	return StudentText{raw: raw}
}

// ByteLen reports the stored byte length without exposing the content.
func (s StudentText) ByteLen() int {
	return len(s.raw)
}

// IsEmpty reports whether the value holds no bytes.
func (s StudentText) IsEmpty() bool {
	return s.raw == ""
}

// String always returns a redacted placeholder.
func (s StudentText) String() string {
	return redacted
}

// Format always writes a redacted placeholder, whatever verb is used.
func (s StudentText) Format(state fmt.State, _ rune) {
	_, _ = state.Write([]byte(redacted))
}

// GoString always returns a redacted placeholder.
func (s StudentText) GoString() string {
	return "contracts.StudentText(" + redacted + ")"
}

// MarshalJSON refuses to encode content.
func (s StudentText) MarshalJSON() ([]byte, error) {
	return nil, ErrContentNotSerializable
}

// ModelText is opaque model-generated content. Its raw value is private to
// this package.
type ModelText struct {
	raw string
}

// NewModelText wraps model output in an opaque value. Only the model
// gateway and tests may call it.
func NewModelText(raw string) ModelText {
	return ModelText{raw: raw}
}

// ByteLen reports the stored byte length without exposing the content.
func (m ModelText) ByteLen() int {
	return len(m.raw)
}

// IsEmpty reports whether the value holds no bytes.
func (m ModelText) IsEmpty() bool {
	return m.raw == ""
}

// String always returns a redacted placeholder.
func (m ModelText) String() string {
	return redacted
}

// Format always writes a redacted placeholder, whatever verb is used.
func (m ModelText) Format(state fmt.State, _ rune) {
	_, _ = state.Write([]byte(redacted))
}

// GoString always returns a redacted placeholder.
func (m ModelText) GoString() string {
	return "contracts.ModelText(" + redacted + ")"
}

// MarshalJSON refuses to encode content.
func (m ModelText) MarshalJSON() ([]byte, error) {
	return nil, ErrContentNotSerializable
}

// OutboundSource names where outbound text came from.
type OutboundSource uint8

const (
	// SourceUnknown is the zero value and is rejected by the harness.
	SourceUnknown OutboundSource = iota
	// SourceModel means the text came from model output.
	SourceModel
	// SourceTemplate means the text came from an approved system template.
	SourceTemplate
)

// OutboundText is opaque text that may be shown to a student. It can only
// be created from model output or an approved system template.
type OutboundText struct {
	raw        string
	source     OutboundSource
	templateID string
}

// templateText returns the reviewed system message for an approved ID.
// Add a case only with owner approval.
func templateText(templateID string) (string, bool) {
	switch templateID {
	case "service-trouble":
		return "We are having trouble right now. Please try again shortly.", true
	default:
		return "", false
	}
}

// OutboundFromModel creates outbound text from model output.
func OutboundFromModel(m ModelText) OutboundText {
	return OutboundText{raw: m.raw, source: SourceModel}
}

// NewTemplateOutbound creates outbound text from an approved template ID.
func NewTemplateOutbound(templateID string) (OutboundText, error) {
	text, ok := templateText(templateID)
	if !ok {
		return OutboundText{}, fmt.Errorf("unapproved system template %q", templateID)
	}
	return OutboundText{raw: text, source: SourceTemplate, templateID: templateID}, nil
}

// Source reports where the text came from.
func (o OutboundText) Source() OutboundSource {
	return o.source
}

// TemplateID reports the template ID for template text.
func (o OutboundText) TemplateID() string {
	return o.templateID
}

// MatchesModel reports whether this outbound text is exactly the supplied
// model output. It exists for provenance checks in the behavioral harness.
func (o OutboundText) MatchesModel(m ModelText) bool {
	return o.source == SourceModel && o.raw == m.raw
}

// String always returns a redacted placeholder.
func (o OutboundText) String() string {
	return redacted
}

// Format always writes a redacted placeholder, whatever verb is used.
func (o OutboundText) Format(state fmt.State, _ rune) {
	_, _ = state.Write([]byte(redacted))
}

// GoString always returns a redacted placeholder.
func (o OutboundText) GoString() string {
	return "contracts.OutboundText(" + redacted + ")"
}

// MarshalJSON refuses to encode content.
func (o OutboundText) MarshalJSON() ([]byte, error) {
	return nil, ErrContentNotSerializable
}

// Prompt is an ordered prompt built from instructions, student text and
// model text. Only the model gateway may render it for a provider.
type Prompt struct {
	parts []string
}

// NewPrompt creates an empty prompt.
func NewPrompt() *Prompt {
	return &Prompt{}
}

// AddInstruction appends a system instruction or approved template text.
func (p *Prompt) AddInstruction(text string) {
	p.parts = append(p.parts, text)
}

// AddStudent appends opaque student text.
func (p *Prompt) AddStudent(text StudentText) {
	p.parts = append(p.parts, text.raw)
}

// AddModel appends opaque model text.
func (p *Prompt) AddModel(text ModelText) {
	p.parts = append(p.parts, text.raw)
}

// BytesForProvider renders the prompt at the provider trust boundary. Only
// the model gateway may call it.
func (p *Prompt) BytesForProvider() []byte {
	return []byte(strings.Join(p.parts, "\n"))
}
