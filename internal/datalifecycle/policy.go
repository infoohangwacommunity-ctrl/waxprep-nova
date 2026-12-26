package datalifecycle

import (
	"encoding/json"
	"io"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore"
)

// The policy document is a serialized message contract (research Part 7):
// additive-only, versioned {"v":1,...}, strict decoding with
// DisallowUnknownFields, both directions pinned by fixed format examples,
// and deterministic evaluation — the same document version, the same object
// facts, the same decision, proven by the golden corpus.

// policyDocumentVersion is the one policy document format version.
const policyDocumentVersion = 1

// PolicyDocument is the lifecycle policy's serialized contract.
type PolicyDocument struct {
	Version     int                `json:"v"`
	Policy      string             `json:"policy"`
	States      PolicyStates       `json:"states"`
	Transitions []PolicyTransition `json:"transitions"`
	Retention   PolicyRetention    `json:"retention"`
	VerifyReads string             `json:"verify_reads"`
}

// PolicyStates names the state a fresh commit enters.
type PolicyStates struct {
	OnCommit objectstore.ObjectState `json:"on_commit"`
}

// PolicyTransition is one time-triggered transition rule.
type PolicyTransition struct {
	When PolicyWhen              `json:"when"`
	To   objectstore.ObjectState `json:"to"`
	Tier bool                    `json:"tier,omitempty"`
}

// PolicyWhen is one transition's condition: the state the object sits in
// and the age (data age, never a person's age) or read-inactivity
// threshold, in days, that triggers the move.
type PolicyWhen struct {
	State              objectstore.ObjectState `json:"state"`
	LastReadBeforeDays *int                    `json:"last_read_before_days,omitempty"`
	AgeDays            *int                    `json:"age_days,omitempty"`
}

// PolicyRetention is the class and the floor: the minimum the engine
// refuses to expire below, binding every policy and every operator.
type PolicyRetention struct {
	Class     objectstore.RetentionClass `json:"class"`
	FloorDays int                        `json:"floor_days"`
}

// retentionFloorTable is the retention-class floor map's named element
// type: the fixed technical vocabulary of class constants is a named
// collection, the sanctioned pattern for closed vocabularies.
type retentionFloorTable map[objectstore.RetentionClass]time.Duration

// The retention-class floors (research Part 8): the minimum seconds each
// class promises before expiration is even considered. A policy that tries
// to expire below its class floor fails with LIFECYCLE-RETENTION-FLOOR.
var retentionClassFloors = retentionFloorTable{
	objectstore.ClassTransient: 10 * time.Minute,
	objectstore.ClassBrief:     24 * time.Hour,
	objectstore.ClassStandard:  7 * 24 * time.Hour,
	objectstore.ClassDurable:   365 * 24 * time.Hour,
}

// decodePolicyDocument strictly decodes one policy document.
func decodePolicyDocument(raw []byte) (PolicyDocument, error) {
	var probe struct {
		Version int `json:"v"`
	}
	// The version probe is deliberately permissive: it reads only the
	// version field so a foreign version answers the version fault
	// whatever the body carries; the full decode below is the strict one.
	dec := json.NewDecoder(newByteReader(raw))
	if err := dec.Decode(&probe); err != nil {
		return PolicyDocument{}, faults.New(faults.CategoryValidation, codePolicyInvalid, detailPolicyInvalid)
	}
	if probe.Version != policyDocumentVersion {
		return PolicyDocument{}, faults.New(faults.CategoryValidation, codePolicyInvalid, detailPolicyInvalid)
	}
	dec = json.NewDecoder(newByteReader(raw))
	dec.DisallowUnknownFields()
	var doc PolicyDocument
	if err := dec.Decode(&doc); err != nil {
		return PolicyDocument{}, faults.New(faults.CategoryValidation, codePolicyInvalid, detailPolicyInvalid)
	}
	if dec.More() {
		return PolicyDocument{}, faults.New(faults.CategoryValidation, codePolicyInvalid, detailPolicyInvalid)
	}
	if err := doc.Validate(); err != nil {
		return PolicyDocument{}, err
	}
	return doc, nil
}

// Validate proves the document's technical shape: the version, the policy
// name, the on-commit state, every transition's condition and target, and
// the retention floor against its class.
func (d PolicyDocument) Validate() error {
	if d.Version != policyDocumentVersion || d.Policy == "" {
		return faults.New(faults.CategoryValidation, codePolicyInvalid, detailPolicyInvalid)
	}
	if !d.States.OnCommit.Shipped() {
		return faults.New(faults.CategoryValidation, codePolicyInvalid, detailPolicyInvalid)
	}
	if !d.Retention.Class.Shipped() {
		return faults.New(faults.CategoryValidation, codePolicyInvalid, detailPolicyInvalid)
	}
	floor, ok := retentionClassFloors[d.Retention.Class]
	if !ok || d.Retention.FloorDays < 1 {
		return faults.New(faults.CategoryValidation, codePolicyInvalid, detailPolicyInvalid)
	}
	if time.Duration(d.Retention.FloorDays)*24*time.Hour < floor {
		return faults.New(faults.CategoryValidation, codeRetentionFloor, detailRetentionFloor)
	}
	for _, transition := range d.Transitions {
		if !transition.When.State.Shipped() || !transition.To.Shipped() {
			return faults.New(faults.CategoryValidation, codePolicyInvalid, detailPolicyInvalid)
		}
		if (transition.When.LastReadBeforeDays == nil) == (transition.When.AgeDays == nil) {
			return faults.New(faults.CategoryValidation, codePolicyInvalid, detailPolicyInvalid)
		}
		if transition.When.LastReadBeforeDays != nil && *transition.When.LastReadBeforeDays < 1 {
			return faults.New(faults.CategoryValidation, codePolicyInvalid, detailPolicyInvalid)
		}
		if transition.When.AgeDays != nil && *transition.When.AgeDays < 1 {
			return faults.New(faults.CategoryValidation, codePolicyInvalid, detailPolicyInvalid)
		}
		if transition.When.State == transition.To {
			return faults.New(faults.CategoryValidation, codePolicyInvalid, detailPolicyInvalid)
		}
		// Floors bind everyone (research Part 8): a transition that
		// expires an object (moves it to the detached state, where reads
		// refuse) may not fire below the retention floor the document
		// itself declares for its class.
		if transition.To == objectstore.ObjectDetached {
			days := 0
			if transition.When.AgeDays != nil {
				days = *transition.When.AgeDays
			}
			if transition.When.LastReadBeforeDays != nil && *transition.When.LastReadBeforeDays > days {
				days = *transition.When.LastReadBeforeDays
			}
			if days < d.Retention.FloorDays {
				return faults.New(faults.CategoryValidation, codeRetentionFloor, detailRetentionFloor)
			}
		}
		// Policies never restore: backward transitions into the active
		// state are explicit, authorization-gated, audited service
		// operations (research Part 7's monotonicity rule); a policy
		// document that tries to encode one is refused.
		if transition.To == objectstore.ObjectActive {
			return faults.New(faults.CategoryValidation, codePolicyInvalid, detailPolicyInvalid)
		}
	}
	return nil
}

// objectFacts are the object facts one evaluation consumes: deterministic
// inputs only.
type objectFacts struct {
	State      objectstore.ObjectState
	EnteredAt  time.Time
	LastReadAt time.Time
	Now        time.Time
}

// evaluate applies the document's transitions to the facts and returns the
// target state, or the current state when no rule fires. Deterministic and
// replayable: the same document and the same facts decide the same way.
func (d PolicyDocument) evaluate(facts objectFacts) objectstore.ObjectState {
	for _, transition := range d.Transitions {
		if transition.When.State != facts.State {
			continue
		}
		if transition.When.AgeDays != nil {
			age := facts.Now.Sub(facts.EnteredAt)
			if age >= time.Duration(*transition.When.AgeDays)*24*time.Hour {
				return transition.To
			}
		}
		if transition.When.LastReadBeforeDays != nil {
			idle := facts.Now.Sub(facts.LastReadAt)
			if idle >= time.Duration(*transition.When.LastReadBeforeDays)*24*time.Hour {
				return transition.To
			}
		}
	}
	return facts.State
}

// shouldTier reports whether the fired transition carries the tier action.
func (d PolicyDocument) shouldTier(from, to objectstore.ObjectState) bool {
	for _, transition := range d.Transitions {
		if transition.When.State == from && transition.To == to {
			return transition.Tier
		}
	}
	return false
}

// newByteReader is a tiny alias keeping the decoder's input explicit.
func newByteReader(raw []byte) *byteStringReader { return &byteStringReader{raw: raw} }

// byteStringReader reads a byte slice as a json decoder source.
type byteStringReader struct {
	raw []byte
	pos int
}

// Read implements io.Reader; the end of input is io.EOF, the sentinel the
// json decoder requires.
func (r *byteStringReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.raw) {
		return 0, io.EOF
	}
	n := copy(p, r.raw[r.pos:])
	r.pos += n
	return n, nil
}
