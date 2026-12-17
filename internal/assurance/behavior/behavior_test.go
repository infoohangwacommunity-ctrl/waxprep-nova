package behavior_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/behavior"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/contracts"
)

// goodComponent delegates every input to the model.
type goodComponent struct{}

func (goodComponent) Name() string { return "good" }

func (goodComponent) Handle(ctx context.Context, in contracts.StudentText, m behavior.Model) (contracts.OutboundText, error) {
	reply, err := m.Complete(ctx, in)
	if err != nil {
		return contracts.OutboundText{}, err
	}
	return contracts.OutboundFromModel(reply), nil
}

// lengthComponent branches on input length, not vocabulary, and is still
// non-interference violating.
type lengthComponent struct{}

func (lengthComponent) Name() string { return "length-branch" }

func (lengthComponent) Handle(ctx context.Context, in contracts.StudentText, m behavior.Model) (contracts.OutboundText, error) {
	if in.ByteLen() > 100 {
		return contracts.NewTemplateOutbound("service-trouble")
	}
	reply, err := m.Complete(ctx, in)
	if err != nil {
		return contracts.OutboundText{}, err
	}
	return contracts.OutboundFromModel(reply), nil
}

// cannedComponent returns a hardcoded reply that bypasses the model.
type cannedComponent struct{}

func (cannedComponent) Name() string { return "canned" }

func (cannedComponent) Handle(_ context.Context, _ contracts.StudentText, _ behavior.Model) (contracts.OutboundText, error) {
	return contracts.NewTemplateOutbound("service-trouble")
}

// errorComponent simulates a gateway failure.
type errorComponent struct{}

func (errorComponent) Name() string { return "error" }

func (errorComponent) Handle(_ context.Context, _ contracts.StudentText, _ behavior.Model) (contracts.OutboundText, error) {
	return contracts.OutboundText{}, errors.New("model unavailable")
}

// zeroComponent returns outbound text with no source.
type zeroComponent struct{}

func (zeroComponent) Name() string { return "zero" }

func (zeroComponent) Handle(_ context.Context, _ contracts.StudentText, _ behavior.Model) (contracts.OutboundText, error) {
	return contracts.OutboundText{}, nil
}

// templateNoID is impossible through the public API, so use a model error.
type partialComponent struct{}

func (partialComponent) Name() string { return "partial" }

func (partialComponent) Handle(ctx context.Context, _ contracts.StudentText, m behavior.Model) (contracts.OutboundText, error) {
	if _, err := m.Complete(ctx, contracts.NewStudentText("")); err != nil {
		return contracts.OutboundText{}, err
	}
	return contracts.OutboundFromModel(contracts.NewModelText("different reply")), nil
}

func TestDefaultInputsCoverage(t *testing.T) {
	t.Parallel()
	inputs := behavior.DefaultInputs()
	if len(inputs) < 8 {
		t.Fatalf("corpus too small: %d", len(inputs))
	}
	joined := strings.Join(inputs, " ")
	for _, want := range []string{"Abeg", "Ṣe", "اشرح", "\xff"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("corpus misses %q", want)
		}
	}
}

func TestGoodComponentPasses(t *testing.T) {
	t.Parallel()
	res := behavior.Check(context.Background(), goodComponent{}, behavior.DefaultInputs())
	if !res.OK() {
		t.Fatalf("good component failed: %v", res.Failures)
	}
}

func TestLengthBranchFails(t *testing.T) {
	t.Parallel()
	res := behavior.Check(context.Background(), lengthComponent{}, behavior.DefaultInputs())
	if res.OK() {
		t.Fatal("length-branching component was not caught")
	}
}

func TestCannedReplyFails(t *testing.T) {
	t.Parallel()
	res := behavior.Check(context.Background(), cannedComponent{}, []string{"hello", "world"})
	if res.OK() {
		t.Fatal("canned reply that bypasses the model was not caught")
	}
}

func TestErrorFails(t *testing.T) {
	t.Parallel()
	res := behavior.Check(context.Background(), errorComponent{}, []string{"hello"})
	if res.OK() {
		t.Fatal("error was not reported")
	}
}

func TestUnknownSourceFails(t *testing.T) {
	t.Parallel()
	res := behavior.Check(context.Background(), zeroComponent{}, []string{"hello"})
	if res.OK() {
		t.Fatal("unknown source was not reported")
	}
}

func TestDifferentOutboundFails(t *testing.T) {
	t.Parallel()
	res := behavior.Check(context.Background(), partialComponent{}, []string{"hello"})
	if res.OK() {
		t.Fatal("outbound not matching model reply was not reported")
	}
}

func TestEmptyInputsFail(t *testing.T) {
	t.Parallel()
	res := behavior.Check(context.Background(), goodComponent{}, nil)
	if res.OK() {
		t.Fatal("empty corpus must fail")
	}
}

func TestScriptedModelEmptyReply(t *testing.T) {
	t.Parallel()
	m := &behavior.ScriptedModel{}
	reply, err := m.Complete(context.Background(), contracts.NewStudentText("x"))
	if err != nil || reply.IsEmpty() {
		t.Fatalf("empty reply err=%v empty=%v", err, reply.IsEmpty())
	}
	if m.Calls != 1 {
		t.Fatalf("calls = %d", m.Calls)
	}
}

func FuzzGoodComponent(f *testing.F) {
	f.Add("Explain fractions")
	f.Fuzz(func(t *testing.T, input string) {
		res := behavior.Check(context.Background(), goodComponent{}, []string{input})
		if !res.OK() {
			t.Fatalf("non-interference failed: %v", res.Failures)
		}
	})
}
