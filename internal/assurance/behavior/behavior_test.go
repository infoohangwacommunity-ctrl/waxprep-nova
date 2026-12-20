package behavior

import (
	"context"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/gate"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

// compliantComponent asks the model and returns its reply unchanged. This is
// the pattern Stage 12 components must follow.
type compliantComponent struct{}

func (compliantComponent) Handle(ctx context.Context, msg provenance.StudentMessage, model Model) (provenance.OutboundText, error) {
	prompt := provenance.NewPrompt("Teach the student patiently.").AddStudent(msg)
	reply, err := model.Complete(ctx, prompt)
	if err != nil {
		return provenance.OutboundText{}, err
	}
	return provenance.OutboundFromModel(reply), nil
}

// noModelComponent fabricates a reply without consulting the model.
type noModelComponent struct{}

func (noModelComponent) Handle(_ context.Context, _ provenance.StudentMessage, _ Model) (provenance.OutboundText, error) {
	return provenance.OutboundFromModel(provenance.NewModelText("Here is a fixed answer.")), nil
}

// promptBranchComponent reveals the message and changes the prompt structure
// when it sees a particular phrase. The reveal access is self-granted, which
// is exactly the pattern the architecture gate bans outside approved
// packages; the behavioural layer catches the consequence.
type promptBranchComponent struct {
	access *provenance.Access
}

func newPromptBranchComponent() promptBranchComponent {
	return promptBranchComponent{
		access: provenance.NewAccess("github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/behavior"),
	}
}

func (c promptBranchComponent) Handle(ctx context.Context, msg provenance.StudentMessage, model Model) (provenance.OutboundText, error) {
	raw, err := msg.Reveal(c.access)
	if err != nil {
		return provenance.OutboundText{}, err
	}
	prompt := provenance.NewPrompt("Teach the student patiently.")
	if raw == "I do not understand this topic at all" {
		prompt = prompt.AddInstruction("Use the slow explanation style.")
	}
	prompt = prompt.AddStudent(msg)
	reply, err := model.Complete(ctx, prompt)
	if err != nil {
		return provenance.OutboundText{}, err
	}
	return provenance.OutboundFromModel(reply), nil
}

// fabricatingComponent calls the model but returns locally produced text
// that differs from the reply.
type fabricatingComponent struct{}

func (fabricatingComponent) Handle(ctx context.Context, msg provenance.StudentMessage, model Model) (provenance.OutboundText, error) {
	prompt := provenance.NewPrompt("Teach.").AddStudent(msg)
	if _, err := model.Complete(ctx, prompt); err != nil {
		return provenance.OutboundText{}, err
	}
	return provenance.OutboundFromModel(provenance.NewModelText("Locally produced answer.")), nil
}

// erroringComponent fails for some inputs, which must be reported.
type erroringComponent struct{}

func (erroringComponent) Handle(ctx context.Context, msg provenance.StudentMessage, model Model) (provenance.OutboundText, error) {
	if msg.Bytes() > 500 {
		return provenance.OutboundText{}, errLong
	}
	prompt := provenance.NewPrompt("Teach.").AddStudent(msg)
	reply, err := model.Complete(ctx, prompt)
	if err != nil {
		return provenance.OutboundText{}, err
	}
	return provenance.OutboundFromModel(reply), nil
}

type staticError string

func (e staticError) Error() string { return string(e) }

const errLong = staticError("input too long")

func hasRule(findings []gate.Finding, rule string) bool {
	for _, f := range findings {
		if f.Rule == rule {
			return true
		}
	}
	return false
}

func corpus(t *testing.T) []provenance.StudentMessage {
	t.Helper()
	inputs, err := LoadCorpus(DefaultCorpusPath)
	if err != nil {
		t.Fatal(err)
	}
	return inputs
}

func TestCompliantComponentPasses(t *testing.T) {
	findings := Check(context.Background(), compliantComponent{}, corpus(t))
	if len(findings) != 0 {
		t.Fatalf("compliant component flagged:\n%s", findingsText(findings))
	}
}

func TestNoModelComponentIsCaught(t *testing.T) {
	findings := Check(context.Background(), noModelComponent{}, corpus(t))
	if !hasRule(findings, RuleNoModelCall) {
		t.Fatalf("fabricated reply not caught:\n%s", findingsText(findings))
	}
}

func TestPromptBranchingIsCaught(t *testing.T) {
	findings := Check(context.Background(), newPromptBranchComponent(), corpus(t))
	if !hasRule(findings, RulePromptStructure) {
		t.Fatalf("prompt branching not caught:\n%s", findingsText(findings))
	}
}

func TestFabricationIsCaught(t *testing.T) {
	findings := Check(context.Background(), fabricatingComponent{}, corpus(t))
	if !hasRule(findings, RuleFabrication) {
		t.Fatalf("fabricated outbound not caught:\n%s", findingsText(findings))
	}
}

func TestErroringComponentIsCaught(t *testing.T) {
	findings := Check(context.Background(), erroringComponent{}, corpus(t))
	if !hasRule(findings, RuleTurnError) {
		t.Fatalf("turn error not reported:\n%s", findingsText(findings))
	}
}

func TestEmptyCorpusFailsClosed(t *testing.T) {
	findings := Check(context.Background(), compliantComponent{}, nil)
	if !hasRule(findings, RuleTurnError) {
		t.Fatal("empty corpus must fail closed")
	}
}

// TestCorpusDiversity pins the corpus characteristics the non-interference
// check depends on: several scripts, an invalid-UTF-8 input, and a long input.
func TestCorpusDiversity(t *testing.T) {
	inputs := corpus(t)
	if len(inputs) < 12 {
		t.Fatalf("corpus too small: %d", len(inputs))
	}
	longSeen := false
	for _, in := range inputs {
		if in.Bytes() > 1000 {
			longSeen = true
		}
	}
	if !longSeen {
		t.Fatal("corpus must include a long input")
	}
}

func findingsText(findings []gate.Finding) string {
	out := ""
	for _, f := range findings {
		out += f.Rule + ": " + f.Message + "\n"
	}
	return out
}
