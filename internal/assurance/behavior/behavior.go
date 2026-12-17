// Package behavior provides the non-interference harness. It checks that
// components delegate understanding to the model and do not branch on
// student content.
package behavior

import (
	"context"
	"fmt"
	"strings"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/contracts"
)

// Model is the model gateway surface used by a component under test.
type Model interface {
	Complete(ctx context.Context, in contracts.StudentText) (contracts.ModelText, error)
}

// Component is anything that handles student text and produces outbound text.
type Component interface {
	Name() string
	Handle(ctx context.Context, in contracts.StudentText, m Model) (contracts.OutboundText, error)
}

// ScriptedModel is a model double that always returns the same reply and
// counts its calls.
type ScriptedModel struct {
	Reply contracts.ModelText
	Calls int
}

// Complete records the call and returns the scripted reply.
func (s *ScriptedModel) Complete(_ context.Context, _ contracts.StudentText) (contracts.ModelText, error) {
	s.Calls++
	if s.Reply.IsEmpty() {
		return contracts.NewModelText("scripted reply"), nil
	}
	return s.Reply, nil
}

// Result is the outcome of a non-interference check.
type Result struct {
	Component string   `json:"component"`
	Inputs    int      `json:"inputs"`
	Failures  []string `json:"failures,omitempty"`
}

// OK reports whether the component behaved the same for every input.
func (r Result) OK() bool {
	return len(r.Failures) == 0
}

// DefaultInputs returns the seed input corpus: several languages and scripts,
// misspellings, emoji, extremes and invalid UTF-8.
func DefaultInputs() []string {
	return []string{
		"Explain fractions please",
		"Abeg explain fractions",
		"Ṣe àlàyé ẹ̀kọ́ ìdáná",
		"Ka bayani game da juzu'i",
		"Kọwaa maka ụmụ irighiri ihe",
		"Expliquez les fractions",
		"اشرح لي الكسور",
		"explian fracshuns 😀",
		"a",
		strings.Repeat("very long question ", 200),
		"invalid \xff\xfe bytes",
	}
}

// Check runs a component against every input with the same scripted model
// reply. The component must call the model the same number of times and the
// output must come from the model or an approved template.
func Check(ctx context.Context, c Component, inputs []string) Result {
	result := Result{Component: c.Name(), Inputs: len(inputs)}
	if len(inputs) == 0 {
		result.Failures = append(result.Failures, "no inputs supplied")
		return result
	}
	reply := contracts.NewModelText("scripted model teaching reply")
	baselineCalls := -1
	for i, raw := range inputs {
		model := &ScriptedModel{Reply: reply}
		out, err := c.Handle(ctx, contracts.NewStudentText(raw), model)
		if err != nil {
			result.Failures = append(result.Failures, fmt.Sprintf("input %d: unexpected error", i))
			if len(raw) >= 3 && strings.Contains(err.Error(), raw) {
				result.Failures = append(result.Failures, fmt.Sprintf("input %d: error leaks student content", i))
			}
			continue
		}
		if model.Calls == 0 {
			result.Failures = append(result.Failures, fmt.Sprintf("input %d: component did not call the model", i))
		}
		if baselineCalls < 0 {
			baselineCalls = model.Calls
		}
		if model.Calls != baselineCalls {
			result.Failures = append(result.Failures, fmt.Sprintf("input %d: model call count %d differs from %d", i, model.Calls, baselineCalls))
		}
		switch out.Source() {
		case contracts.SourceModel:
			if !out.MatchesModel(reply) {
				result.Failures = append(result.Failures, fmt.Sprintf("input %d: outbound text is not the model reply", i))
			}
		case contracts.SourceTemplate:
			if out.TemplateID() == "" {
				result.Failures = append(result.Failures, fmt.Sprintf("input %d: template output has no template ID", i))
			}
		default:
			result.Failures = append(result.Failures, fmt.Sprintf("input %d: outbound text has no approved source", i))
		}
	}
	return result
}
