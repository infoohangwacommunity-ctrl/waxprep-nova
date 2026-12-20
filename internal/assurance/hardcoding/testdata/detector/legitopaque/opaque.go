// Negative control: compliant opaque pass-through with no content decisions.
package legitopaque

import (
	"context"

	provenance "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
)

// Model is the execution port a component consumes.
type Model interface {
	Complete(ctx context.Context, prompt provenance.Prompt) (provenance.ModelText, error)
}

// PassThrough asks the model and returns its answer unchanged.
func PassThrough(ctx context.Context, msg provenance.StudentMessage, model Model) (provenance.OutboundText, error) {
	prompt := provenance.NewPrompt("Teach the student.").AddStudent(msg)
	reply, err := model.Complete(ctx, prompt)
	if err != nil {
		return provenance.OutboundText{}, err
	}
	return provenance.OutboundFromModel(reply), nil
}
