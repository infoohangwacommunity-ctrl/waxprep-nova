// Package provenance implements the Layer 1 content boundary: student-authored
// and student-derived content is carried in opaque types whose raw value can
// only be revealed through a governed access boundary. It does not decide what
// student content means, does not classify it, does not store it and does not
// own transport.
package provenance

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
)

// Package identifies the module-relative package path that calls the governed
// access boundary, for example "internal/modelgateway".
type Package string

// Access is the governed list of packages permitted to reveal raw content.
// It is constructed from `.wax/provenance-access.json`; a nil Access denies
// every request.
type Access struct {
	allowed map[Package]struct{}
}

// NewAccess builds an Access from an explicit allow list.
func NewAccess(packages ...Package) *Access {
	a := &Access{allowed: make(map[Package]struct{}, len(packages))}
	for _, p := range packages {
		if p != "" {
			a.allowed[p] = struct{}{}
		}
	}
	return a
}

// Allows reports whether caller may reveal raw content.
func (a *Access) Allows(caller Package) bool {
	if a == nil {
		return false
	}
	_, ok := a.allowed[caller]
	return ok
}

// DeniedError reports a refused reveal request. It never contains content.
type DeniedError struct {
	Caller Package
}

func (e *DeniedError) Error() string {
	if e.Caller == "" {
		return "provenance: reveal denied: caller not identified"
	}
	return fmt.Sprintf("provenance: reveal denied for package %q", string(e.Caller))
}

// ErrEmptyAccess is returned when a reveal is attempted with no Access.
var ErrEmptyAccess = errors.New("provenance: reveal denied: no governed access supplied")

func reveal(raw string, caller Package, access *Access) (string, error) {
	if access == nil {
		return "", ErrEmptyAccess
	}
	if !access.Allows(caller) {
		return "", &DeniedError{Caller: caller}
	}
	return raw, nil
}

func redacted(raw string) string {
	return fmt.Sprintf("[student-content redacted: %d bytes]", len(raw))
}

// StudentMessage is an original message authored by a student. Its raw value is
// unexported and every default formatting path is redacted.
type StudentMessage struct{ raw string }

// NewStudentMessage wraps original student message text without interpreting it.
func NewStudentMessage(raw string) StudentMessage { return StudentMessage{raw: raw} }

// Reveal returns the raw text only when caller is permitted by access.
func (m StudentMessage) Reveal(caller Package, access *Access) (string, error) {
	return reveal(m.raw, caller, access)
}

// Bytes reports the size of the message without revealing its content.
func (m StudentMessage) Bytes() int { return len(m.raw) }

func (m StudentMessage) String() string   { return redacted(m.raw) }
func (m StudentMessage) GoString() string { return redacted(m.raw) }

// LogValue implements slog.LogValuer so structured logging stays redacted.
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

// Reveal returns the raw document only when caller is permitted by access.
func (d StudentDocument) Reveal(caller Package, access *Access) (string, error) {
	return reveal(d.raw, caller, access)
}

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

// Reveal returns the raw attribute only when caller is permitted by access.
func (a StudentAttribute) Reveal(caller Package, access *Access) (string, error) {
	return reveal(a.raw, caller, access)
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

// ModelInterpretation is content produced by a model about a student. It is not
// a fact about the student and carries the same governed reveal boundary.
type ModelInterpretation struct{ raw string }

// NewModelInterpretation wraps model-generated content.
func NewModelInterpretation(raw string) ModelInterpretation { return ModelInterpretation{raw: raw} }

// Reveal returns the raw interpretation only when caller is permitted by access.
func (i ModelInterpretation) Reveal(caller Package, access *Access) (string, error) {
	return reveal(i.raw, caller, access)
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

// Reveal returns the raw statement only when caller is permitted by access.
func (k EvidenceBackedKnowledge) Reveal(caller Package, access *Access) (string, error) {
	return reveal(k.raw, caller, access)
}

func (k EvidenceBackedKnowledge) String() string       { return redacted(k.raw) }
func (k EvidenceBackedKnowledge) GoString() string     { return redacted(k.raw) }
func (k EvidenceBackedKnowledge) LogValue() slog.Value { return slog.StringValue(redacted(k.raw)) }
func (k EvidenceBackedKnowledge) MarshalJSON() ([]byte, error) {
	return json.Marshal(redacted(k.raw))
}
func (k EvidenceBackedKnowledge) MarshalText() ([]byte, error) { return []byte(redacted(k.raw)), nil }
