// The registry tests prove the registration gate: the composition root is
// the only registrar, and every way a job kind could smuggle student content
// or an unusable contract into the engine must fail closed at registration,
// before the engine ever decodes a payload.

package jobs

import (
	"context"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// completeRegistration returns a registration with every piece present, so
// each rejection test can break exactly one thing.
func completeRegistration() Registration {
	return kindRegistration(testKind, technicalPolicy(), doneHandler())
}

// TestRegisterAcceptsTechnicalPayload proves the gate's positive case: a
// clean technical payload shape with identifiers, counts and byte slices
// registers fine.
func TestRegisterAcceptsTechnicalPayload(t *testing.T) {
	registry := NewRegistry()
	if err := registry.Register(completeRegistration()); err != nil {
		t.Fatalf("technical payload must register, got %v", err)
	}
	if _, ok := registry.lookup(testKind); !ok {
		t.Fatal("registered kind is not resolvable in the registry")
	}
}

// TestRegisterRejectsMissingPieces proves an incomplete contract cannot be
// registered: the payload type, the decoder and the handler are all load
// bearing, and an empty kind names nothing.
func TestRegisterRejectsMissingPieces(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Registration)
	}{
		{"empty kind", func(r *Registration) { r.Kind = "" }},
		{"nil payload type", func(r *Registration) { r.PayloadType = nil }},
		{"nil decoder", func(r *Registration) { r.Decode = nil }},
		{"nil handler", func(r *Registration) { r.Handle = nil }},
		{"payload type returning nil", func(r *Registration) {
			r.PayloadType = func() any { return nil }
		}},
	}
	for _, c := range cases {
		registration := completeRegistration()
		c.mutate(&registration)
		err := NewRegistry().Register(registration)
		if code, ok := faults.CodeOf(err); !ok || code != "JOBS-INCOMPLETE-REGISTRATION" {
			t.Fatalf("registration must reject %s with JOBS-INCOMPLETE-REGISTRATION, got (%q, %v)", c.name, code, err)
		}
	}
}

// TestRegisterRejectsDuplicateKind proves a kind is registered exactly once:
// a second registration of the same kind is an internal fault.
func TestRegisterRejectsDuplicateKind(t *testing.T) {
	registry := NewRegistry()
	if err := registry.Register(completeRegistration()); err != nil {
		t.Fatalf("first registration: %v", err)
	}
	err := registry.Register(completeRegistration())
	faultCodeOf(t, err, "JOBS-DUPLICATE-KIND")
}

// TestRegisterRejectsInvalidPolicy proves the policy's own validation is part
// of the registration gate.
func TestRegisterRejectsInvalidPolicy(t *testing.T) {
	broken := technicalPolicy()
	broken.Timeout = 0
	registration := kindRegistration(Kind("test.bad-policy"), broken, doneHandler())
	err := NewRegistry().Register(registration)
	if code, ok := faults.CodeOf(err); !ok || code != "JOBS-INVALID-POLICY" {
		t.Fatalf("registration must reject an invalid policy with JOBS-INVALID-POLICY, got (%q, %v)", code, err)
	}
}

// payloadWithInterpretation is the deliberate violation the registration
// check exists for: a provenance-typed field would carry student content into
// job records, at any depth of the payload shape.
type payloadWithInterpretation struct {
	Interpretation provenance.ModelInterpretation
}

// payloadWithBody is the second violation shape: a content-named field of
// the predeclared string type bypasses the provenance boundary, so the
// reflection walk rejects it too.
type payloadWithBody struct {
	Body string
}

// payloadWithNestedInterpretation hides the provenance field behind a pointer
// and a slice, proving the walk reaches any depth.
type payloadWithNestedInterpretation struct {
	History []struct {
		Note *provenance.ModelInterpretation
	}
}

// contentRegistration builds a registration whose payload type carries the
// given violation.
func contentRegistration(kind Kind, payloadType func() any) Registration {
	return Registration{
		Kind:        kind,
		Policy:      technicalPolicy(),
		PayloadType: payloadType,
		Decode:      func(int, []byte) (any, error) { return nil, nil },
		Handle:      func(context.Context, Run) Result { return Result{Outcome: OutcomeDone} },
	}
}

// TestRegisterRejectsPayloadContent proves the reflect-based payload gate:
// provenance-typed fields at any depth and content-shaped plain-string
// fields both fail with the payload-content fault, while a distinct named
// string type stays clean.
func TestRegisterRejectsPayloadContent(t *testing.T) {
	cases := []struct {
		name        string
		payloadType func() any
	}{
		{"provenance field", func() any { return payloadWithInterpretation{} }},
		{"provenance field nested behind slice and pointer", func() any {
			return payloadWithNestedInterpretation{}
		}},
		{"content-shaped plain string field named body", func() any { return payloadWithBody{} }},
	}
	for i, c := range cases {
		kind := Kind("test.content")
		if i > 0 {
			kind = Kind("test.content-nested")
		}
		err := NewRegistry().Register(contentRegistration(kind, c.payloadType))
		if err == nil {
			t.Fatalf("%s: expected the registration gate to reject the payload", c.name)
		}
		faultCodeOf(t, err, "JOBS-PAYLOAD-CONTENT")
	}
	// A named technical string type is the sanctioned alternative and must
	// pass the same gate.
	namedRegistration := contentRegistration(Kind("test.named-string"), func() any {
		return struct {
			OwnerID OwnerIDText
		}{}
	})
	if err := NewRegistry().Register(namedRegistration); err != nil {
		t.Fatalf("named string type must register, got %v", err)
	}
}

// OwnerIDText is a distinct named string type, the sanctioned carrier for
// technical identifiers the content-field rule would otherwise suspect.
type OwnerIDText string

// TestRegisterRejectsAfterFreeze proves the registry freezes when the engine
// is constructed: a running engine relies on a stable kind set, so any later
// registration is an internal fault.
func TestRegisterRejectsAfterFreeze(t *testing.T) {
	h := buildEngine(t, engineParts{regs: []Registration{
		kindRegistration(testKind, technicalPolicy(), doneHandler()),
	}})
	err := h.engine.registry.Register(kindRegistration(
		Kind("test.late"), technicalPolicy(), doneHandler()))
	faultCodeOf(t, err, "JOBS-REGISTRY-FROZEN")
	if _, ok := h.engine.registry.lookup(Kind("test.late")); ok {
		t.Fatal("a rejected late registration must not enter the registry")
	}
}

// TestRegisterFaultCategories proves the rejection classes carry their stable
// categories: duplicate and frozen are internal programming faults, the
// incomplete and content rejections are validation faults.
func TestRegisterFaultCategories(t *testing.T) {
	registry := NewRegistry()
	if err := registry.Register(completeRegistration()); err != nil {
		t.Fatalf("first registration: %v", err)
	}
	duplicate := registry.Register(completeRegistration())
	category, _, classified := faults.Classify(duplicate)
	if !classified || category != faults.CategoryInternal {
		t.Fatalf("duplicate kind category = %q classified=%v, want internal", category, classified)
	}
	late := Registration{Kind: Kind("test.late"), Policy: technicalPolicy()}
	incomplete := registry.Register(late)
	category, _, classified = faults.Classify(incomplete)
	if !classified || category != faults.CategoryValidation {
		t.Fatalf("incomplete registration category = %q classified=%v, want validation", category, classified)
	}
}
