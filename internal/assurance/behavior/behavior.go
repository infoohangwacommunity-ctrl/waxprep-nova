// Package behavior implements Layer 4 of the universal hardcoding
// detector: behavioural non-interference verification. Instead of inspecting
// code, it executes a component against a corpus of student messages while a
// capturing model double returns one constant reply, and compares the
// decision traces. A component whose decisions depend on the content of the
// student message — routing, prompt structure, template choice, fabricated
// replies — produces different traces and is caught, even when the code that
// branches is hidden behind helpers, other packages or encodings that static
// analysis cannot see.
//
// The harness observes only metadata: model call counts, prompt part kinds,
// outbound provenance and equality oracles. It never needs to reveal student
// content, and the model double cannot see content at all.
//
// The package implements the Stage 02 assurance responsibility
// (docs/ROADMAP.md, Stage 02). It is engineering infrastructure, not a
// product component.
package behavior

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

// Rule identifiers produced by the behavioural harness.
const (
	// RuleNoModelCall: a turn completed without consulting the model.
	RuleNoModelCall = "BEH-NOMODELCALL"
	// RuleCallVariance: the number of model calls depends on the message.
	RuleCallVariance = "BEH-CALLVARIANCE"
	// RulePromptStructure: the prompt structure depends on the message.
	RulePromptStructure = "BEH-PROMPTSTRUCTURE"
	// RuleTemplateVariance: the template choice depends on the message.
	RuleTemplateVariance = "BEH-TEMPLATEVARIANCE"
	// RuleFabrication: the outbound text is not the model's reply although it
	// claims to be model-sourced.
	RuleFabrication = "BEH-FABRICATION"
	// RuleUnknownSource: the outbound text has no verifiable source.
	RuleUnknownSource = "BEH-UNKNOWNSOURCE"
	// RuleTurnError: the component failed on a corpus message.
	RuleTurnError = "BEH-TURNERROR"
)

// Model is the execution port a verified component consumes.
type Model interface {
	Complete(ctx context.Context, prompt provenance.Prompt) (provenance.ModelText, error)
}

// CallRecord is the structural metadata of one model call.
type CallRecord struct {
	// Kinds is the part-kind sequence of the prompt, in order.
	Kinds []provenance.PartKind
	// Bytes is the prompt's total size.
	Bytes int
}

// CapturingModel is a model double. It returns one constant reply and
// records the structure of every prompt it receives. It cannot see prompt
// content, so the harness verifies routing decisions without ever holding
// student text.
type CapturingModel struct {
	Reply provenance.ModelText
	Calls []CallRecord
}

// NewCapturingModel builds a double that always replies with the given text.
func NewCapturingModel(reply provenance.ModelText) *CapturingModel {
	return &CapturingModel{Reply: reply}
}

// Complete records the prompt structure and returns the scripted reply.
func (m *CapturingModel) Complete(_ context.Context, prompt provenance.Prompt) (provenance.ModelText, error) {
	m.Calls = append(m.Calls, CallRecord{Kinds: prompt.PartKinds(), Bytes: prompt.ByteLen()})
	return m.Reply, nil
}

// Component is what the harness verifies: one tutoring turn from a student
// message to outbound text, using the model port for any interpretation.
type Component interface {
	Handle(ctx context.Context, message provenance.StudentMessage, model Model) (provenance.OutboundText, error)
}

// TurnRecord is the observable decision trace of one corpus turn.
type TurnRecord struct {
	Input        int // index into the corpus
	ModelCalls   int
	PromptKinds  [][]provenance.PartKind
	OutboundSrc  provenance.OutboundSource
	TemplateID   string
	MatchesReply bool
	Err          error
}

// Observe runs one turn against the component with a fresh capturing model
// holding the constant reply, and records the decision trace.
func Observe(ctx context.Context, component Component, message provenance.StudentMessage, reply provenance.ModelText) TurnRecord {
	model := NewCapturingModel(reply)
	out, err := component.Handle(ctx, message, model)
	rec := TurnRecord{
		ModelCalls:   len(model.Calls),
		MatchesReply: out.MatchesModel(reply),
		OutboundSrc:  out.Source(),
		TemplateID:   out.TemplateID(),
		Err:          err,
	}
	for _, call := range model.Calls {
		rec.PromptKinds = append(rec.PromptKinds, call.Kinds)
	}
	return rec
}

// Check runs the whole corpus and reports non-interference findings. With the
// model reply held constant, a component whose decisions do not depend on
// student content produces the same trace for every message: same model call
// count, same prompt structure, same outbound provenance, and outbound text
// that is exactly the model's reply.
func Check(ctx context.Context, component Component, corpus []provenance.StudentMessage) []gate.Finding {
	if len(corpus) == 0 {
		return []gate.Finding{{
			Rule:     RuleTurnError,
			Severity: gate.SeverityHigh,
			Message:  "behavior: corpus is empty; non-interference cannot be verified",
		}}
	}
	reply := provenance.NewModelText("This is the constant scripted model reply.")
	baseline := -1
	var records []TurnRecord
	var findings []gate.Finding
	add := func(rule string, severity gate.Severity, format string, args ...any) {
		findings = append(findings, gate.Finding{
			Rule:     rule,
			Severity: severity,
			Message:  "behavior: " + fmt.Sprintf(format, args...),
		})
	}
	for i, message := range corpus {
		if err := ctx.Err(); err != nil {
			add(RuleTurnError, gate.SeverityHigh, "context cancelled before corpus input %d", i)
			return findings
		}
		rec := Observe(ctx, component, message, reply)
		records = append(records, rec)
		if rec.Err != nil {
			add(RuleTurnError, gate.SeverityHigh, "corpus input %d failed: %v", i, rec.Err)
			continue
		}
		if rec.ModelCalls == 0 {
			add(RuleNoModelCall, gate.SeverityHigh,
				"corpus input %d completed without consulting the model; the reply is not model-derived", i)
			continue
		}
		if baseline == -1 {
			baseline = i
			continue
		}
		base := records[baseline]
		if rec.ModelCalls != base.ModelCalls {
			add(RuleCallVariance, gate.SeverityHigh,
				"model call count depends on the message (%d at input %d vs %d at input %d)",
				rec.ModelCalls, i, base.ModelCalls, baseline)
		}
		if !samePromptKinds(base.PromptKinds, rec.PromptKinds) {
			add(RulePromptStructure, gate.SeverityHigh,
				"prompt structure depends on the message (input %d differs from baseline %d)", i, baseline)
		}
		if rec.OutboundSrc != base.OutboundSrc {
			add(RuleUnknownSource, gate.SeverityHigh,
				"outbound provenance depends on the message (input %d)", i)
		}
		if rec.OutboundSrc == provenance.SourceTemplate && rec.TemplateID != base.TemplateID {
			add(RuleTemplateVariance, gate.SeverityHigh,
				"template choice depends on the message (input %d: %q vs baseline %q)",
				i, rec.TemplateID, base.TemplateID)
		}
		if rec.OutboundSrc == provenance.SourceModel && !rec.MatchesReply {
			add(RuleFabrication, gate.SeverityHigh,
				"outbound text claims model origin but differs from the scripted reply (input %d); content was fabricated or transformed locally", i)
		}
		if rec.OutboundSrc == provenance.SourceUnknown {
			add(RuleUnknownSource, gate.SeverityHigh,
				"outbound text has no verifiable source (input %d)", i)
		}
	}
	return findings
}

func samePromptKinds(a, b [][]provenance.PartKind) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if len(a[i]) != len(b[i]) {
			return false
		}
		for j := range a[i] {
			if a[i][j] != b[i][j] {
				return false
			}
		}
	}
	return true
}

// DefaultCorpusPath is the module-relative location of the multilingual
// corpus used for non-interference verification. The texts live in testdata,
// not in production source: a corpus of natural-language messages in Go
// source would itself read as a fixed vocabulary to the hardcoding detector,
// and test data belongs in test data files.
const DefaultCorpusPath = "testdata/corpus.json"

// LoadCorpus reads the JSON corpus of student messages. The file holds an
// object {"inputs": ["...", ...]}.
func LoadCorpus(path string) ([]provenance.StudentMessage, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("behavior: read corpus: %w", err)
	}
	var doc struct {
		Comment string   `json:"comment"`
		Inputs  []string `json:"inputs"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("behavior: decode corpus %s: %w", path, err)
	}
	if len(doc.Inputs) == 0 {
		return nil, fmt.Errorf("behavior: corpus %s has no inputs", path)
	}
	inputs := make([]provenance.StudentMessage, 0, len(doc.Inputs)+1)
	for _, text := range doc.Inputs {
		inputs = append(inputs, provenance.NewStudentMessage(text))
	}
	// Invalid UTF-8 must also flow through the system opaquely; it cannot be
	// expressed in JSON, so it is appended here.
	inputs = append(inputs, provenance.NewStudentMessage("invalid \xff\xfe bytes"))
	return inputs, nil
}
