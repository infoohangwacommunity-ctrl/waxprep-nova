package jobs

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Fault codes and details for registration failures, fixed technical
// strings.
const (
	codeDuplicateKind      = "JOBS-DUPLICATE-KIND"
	codeIncompleteRegister = "JOBS-INCOMPLETE-REGISTRATION"
	codePayloadContent     = "JOBS-PAYLOAD-CONTENT"
	codeRegistryFrozen     = "JOBS-REGISTRY-FROZEN"

	detailDuplicateKind      = "each job kind is registered exactly once"
	detailIncompleteRegister = "a registration needs a kind, a payload type, a decoder and a handler"
	detailPayloadContent     = "job payload types must not carry student content; pass identifiers and technical values, never provenance types or content-shaped plain strings"
	detailRegistryFrozen     = "the registry freezes when the engine is constructed; kinds cannot change while the engine runs"
)

// KindMaintenance is the fixed kind of the engine's own housekeeping job,
// which prunes old records on a schedule. The composition root registers its
// handler and policy before the engine is constructed; the engine only
// self-enqueues the record.
const KindMaintenance Kind = "jobs-maintenance"

// Decoder turns one versioned payload into the typed value the handler
// receives. Decoding failures are permanent faults: a payload the decoder
// cannot read can never be read by a later attempt.
type Decoder func(version int, payload []byte) (any, error)

// Handler runs one claimed job. It returns a Result whose verdict is the
// handler's own decision; a handler that fails returns the fault through
// Result.Fault and the engine follows the fault's retry advice.
type Handler func(ctx context.Context, run Run) Result

// Run is the handler's view of one claimed job: the record, the decoded
// payload and the effect gate.
type Run struct {
	// Job is the claimed record, with the lease held by this engine.
	Job Job
	// Payload is the decoded, versioned payload value.
	Payload any
	// BeginEffect records that an irreversible effect is starting, BEFORE
	// the handler acts. It persists the flag through the store; on error
	// the handler must not act and should return the fault.
	BeginEffect func() error
}

// Outcome is the handler's verdict for a run, a distinct type with named
// constants so no plain string ever carries a decision.
type Outcome string

// Handler verdicts.
const (
	// OutcomeDone means the work is complete, including "nothing needed
	// doing".
	OutcomeDone Outcome = "done"
	// OutcomeSnooze means run again later without spending an attempt,
	// within the snooze limit.
	OutcomeSnooze Outcome = "snooze"
)

// Result is the handler's answer for one run. A fault takes precedence over
// the verdict: a handler that both fails and claims a verdict is failing.
type Result struct {
	// Outcome is the handler's verdict; Done or Snooze for a clean run.
	Outcome Outcome
	// SnoozeFor is the snooze delay, honoured only for OutcomeSnooze.
	SnoozeFor time.Duration
	// Fault carries the handler's error; the engine classifies it with
	// faults.Classify and follows its retry advice. Handlers report failures
	// here because the verdict alone cannot express an error chain, and the
	// engine never guesses one from the context.
	Fault error
}

// Registration is one job kind's complete contract: its policy, its payload
// shape, its decoder and its handler. The composition root is the only
// registrar, and it registers before the engine is constructed.
type Registration struct {
	// Kind selects the handler contract; values are fixed technical
	// tokens.
	Kind Kind
	// Policy is the kind's execution contract.
	Policy Policy
	// PayloadType returns the zero value of the typed payload; its shape is
	// checked at registration so student content cannot hide in it.
	PayloadType func() any
	// Decode turns the stored payload into the typed value.
	Decode Decoder
	// Handle runs one claimed job.
	Handle Handler
}

// Registry holds the registered job kinds in registration order. It is
// frozen by the engine's constructor: afterwards registration is a fault,
// so a running engine can rely on a stable kind set. The zero value is not
// usable; NewRegistry constructs one. It is safe for concurrent use.
type Registry struct {
	mu     sync.Mutex
	kinds  map[Kind]Registration
	order  []Kind
	frozen bool
}

// NewRegistry constructs an empty, mutable registry.
func NewRegistry() *Registry {
	return &Registry{kinds: make(map[Kind]Registration)}
}

// Register adds one job kind. It rejects an empty or duplicated kind, an
// invalid policy, a missing payload type, decoder or handler, a payload
// shape that carries student content, and any registration after the
// registry froze. The payload-shape check runs on the type the handler
// would receive, before the engine ever decodes a payload, so no job record
// can be created with a content-carrying shape.
func (r *Registry) Register(reg Registration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.frozen {
		return faults.New(faults.CategoryInternal, codeRegistryFrozen, detailRegistryFrozen)
	}
	if reg.Kind == "" || reg.PayloadType == nil || reg.Decode == nil || reg.Handle == nil {
		return faults.New(faults.CategoryValidation, codeIncompleteRegister, detailIncompleteRegister)
	}
	if _, exists := r.kinds[reg.Kind]; exists {
		return faults.New(faults.CategoryInternal, codeDuplicateKind, detailDuplicateKind)
	}
	if err := reg.Policy.Validate(); err != nil {
		return err
	}
	zero := reg.PayloadType()
	if zero == nil {
		return faults.New(faults.CategoryValidation, codeIncompleteRegister, detailIncompleteRegister)
	}
	if reason := payloadContentDefect(reflect.TypeOf(zero), make(map[reflect.Type]bool)); reason != "" {
		return faults.New(faults.CategoryValidation, codePayloadContent, detailPayloadContent)
	}
	r.kinds[reg.Kind] = reg
	r.order = append(r.order, reg.Kind)
	return nil
}

// lookup returns the registration for a kind; the registry's freeze makes
// the answer stable without a lock copy.
func (r *Registry) lookup(kind Kind) (Registration, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	reg, ok := r.kinds[kind]
	return reg, ok
}

// kindList returns the registered kinds in registration order, a stable
// snapshot for the claimer's filters.
func (r *Registry) kindList() []Kind {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Kind(nil), r.order...)
}

// freeze makes the registry immutable; the engine's constructor is the only
// caller, and a second freeze is a no-op.
func (r *Registry) freeze() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.frozen = true
}

// provenancePackagePath is the import path of the provenance package, whose
// types are the only sanctioned carriers of student content — and therefore
// never allowed inside a job payload.
const provenancePackagePath = "github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/assurance/provenance"

// predeclaredStringName is the reflect name of the predeclared string type:
// a field of exactly that type is a plain string, and a distinct named type
// is the sanctioned alternative.
const predeclaredStringName = "string"

// contentFieldSet is a distinct named type: the declared technical registry
// of field names that mark content, mirroring the architecture rule the
// whole repository is checked against. When a payload type declares one of
// these names as a plain string, content would bypass the provenance
// boundary, so registration rejects it here first.
type contentFieldSet map[string]bool

// contentShapedNames is the fixed content-shaped field-name registry,
// initialized once and only ever read.
var contentShapedNames = contentFieldSet{
	"msg":            true,
	"message":        true,
	"text":           true,
	"content":        true,
	"body":           true,
	"prompt":         true,
	"reply":          true,
	"utterance":      true,
	"question":       true,
	"answer":         true,
	"studentmessage": true,
	"studenttext":    true,
	"studentcontent": true,
}

// payloadContentDefect walks a payload type and reports why it carries
// student content, or the empty string when it does not. Two shapes are
// rejected: any field (at any depth) of a provenance package type, and any
// content-shaped field of the predeclared string type. Distinct named types
// and byte slices for encoded data stay clean, exactly the sanctioned
// patterns.
func payloadContentDefect(t reflect.Type, seen map[reflect.Type]bool) string {
	if t == nil {
		return ""
	}
	if seen[t] {
		return ""
	}
	seen[t] = true
	if t.PkgPath() == provenancePackagePath {
		return "a provenance-typed field would carry student content into job records"
	}
	switch t.Kind() {
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			field := t.Field(i)
			if field.PkgPath != "" {
				// Unexported fields cannot be filled by a decoder.
				continue
			}
			if contentShapedNames[strings.ToLower(field.Name)] &&
				field.Type.Kind() == reflect.String &&
				field.Type.Name() == predeclaredStringName {
				return "a content-shaped plain-string field would carry student content into job records"
			}
			if defect := payloadContentDefect(field.Type, seen); defect != "" {
				return defect
			}
		}
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return payloadContentDefect(t.Elem(), seen)
	case reflect.Map:
		if defect := payloadContentDefect(t.Key(), seen); defect != "" {
			return defect
		}
		return payloadContentDefect(t.Elem(), seen)
	}
	return ""
}
