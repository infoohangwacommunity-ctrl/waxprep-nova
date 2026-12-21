// Package faults owns the shared operational error classification and retry
// advice for the whole application, the responsibility line "Fault
// classification: owns the stable operational error vocabulary and the retry
// dispositions every component must share" in docs/ARCHITECTURE.md. It
// implements the Stage 03 fault model: failures carry a stable, typed category
// and a machine-readable code, not a message another component has to parse.
//
// It does not own: logging (internal/logging renders faults), configuration
// (internal/config classifies configuration faults it creates), retry
// execution (Stage 05 owns retry policy and scheduling), or the decision of
// whether any particular operation should be retried by a caller.
//
// Privacy rules the package enforces by construction:
//   - a Fault's rendered text never includes the wrapped cause; the cause is
//     reachable only programmatically through Unwrap, so a log line that prints
//     the fault cannot leak whatever a private diagnostic chain carries;
//   - the detail given at construction is operational text only; constructors
//     never copy an underlying error's message into it.
//
// A Fault is immutable after construction and safe for concurrent use.
package faults

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// Category is the stable operational classification of a failure. The set is
// closed: a category outside the constants below is a programming fault, and
// consumers must reject it rather than guess its meaning.
type Category string

// Fault categories. They are identifiers, not prose: the words must not be
// treated as content, and no consumer may infer a category by searching error
// messages for them.
const (
	// CategoryConfiguration means the operational configuration was invalid,
	// missing or contradictory. Not retryable: the configuration itself must
	// change.
	CategoryConfiguration Category = "configuration"
	// CategoryValidation means an operation received data that did not
	// satisfy its required conditions. Retrying the same input cannot help.
	CategoryValidation Category = "validation"
	// CategoryAuthentication means a credential or identity decision
	// prevented an operation.
	CategoryAuthentication Category = "authentication"
	// CategoryAuthorization means an access decision prevented an operation.
	CategoryAuthorization Category = "authorization"
	// CategoryDependency means an internal or external dependency was
	// unavailable or misbehaved. Often transient, but only the owner of the
	// dependency can judge.
	CategoryDependency Category = "dependency"
	// CategoryTimeout means a defined operation exceeded its deadline.
	CategoryTimeout Category = "timeout"
	// CategoryCancelled means the operation was intentionally cancelled by
	// its caller. Cancellation is never an instruction to retry.
	CategoryCancelled Category = "cancelled"
	// CategoryResource means a required resource was exhausted or
	// unavailable: a file, a listener port, a buffer budget.
	CategoryResource Category = "resource"
	// CategoryInternal means an unexpected failure inside the application:
	// a programming defect surfaced at runtime.
	CategoryInternal Category = "internal"
	// CategoryShutdown means the operation was interrupted because the
	// application was terminating.
	CategoryShutdown Category = "shutdown"
)

// Valid reports whether c is one of the declared categories.
func (c Category) Valid() bool {
	switch c {
	case CategoryConfiguration,
		CategoryValidation,
		CategoryAuthentication,
		CategoryAuthorization,
		CategoryDependency,
		CategoryTimeout,
		CategoryCancelled,
		CategoryResource,
		CategoryInternal,
		CategoryShutdown:
		return true
	default:
		return false
	}
}

// RetryAdvice is the retry disposition of a failure: what a caller may do
// with an operation that failed this way. Stage 03 classifies; it does not
// run retries. Stage 05 owns the retry engine and must consume this advice
// rather than inventing incompatible meanings.
type RetryAdvice string

// Retry dispositions.
const (
	// RetryNever means a retry cannot succeed without something else
	// changing: invalid configuration, invalid input, an access decision.
	RetryNever RetryAdvice = "never"
	// RetryPossible means the failure may be transient; whether and when to
	// retry belongs to the caller's policy.
	RetryPossible RetryAdvice = "possible"
	// RetryAfter means the failure carried a recommended delay, such as a
	// rate-limit response; a caller choosing to retry should honour it.
	RetryAfter RetryAdvice = "after-delay"
	// RetryCancelled means the caller cancelled the operation; starting
	// another attempt is never the right response.
	RetryCancelled RetryAdvice = "caller-cancelled"
	// RetryUnknown means the evidence does not justify any advice. Unknown
	// errors are not automatically retryable.
	RetryUnknown RetryAdvice = "unknown"
)

// Valid reports whether a is one of the declared dispositions.
func (a RetryAdvice) Valid() bool {
	switch a {
	case RetryNever, RetryPossible, RetryAfter, RetryCancelled, RetryUnknown:
		return true
	default:
		return false
	}
}

// DefaultAdvice returns the retry disposition a fault of this category
// carries unless its constructor overrides it. Cancellation never becomes a
// retry instruction, and unknown remains unknown: silence is never upgraded
// into optimism.
func DefaultAdvice(c Category) RetryAdvice {
	switch c {
	case CategoryConfiguration, CategoryValidation,
		CategoryAuthentication, CategoryAuthorization:
		return RetryNever
	case CategoryDependency, CategoryTimeout, CategoryResource:
		return RetryPossible
	case CategoryCancelled, CategoryShutdown:
		return RetryCancelled
	default:
		// CategoryInternal and anything unrecognised: insufficient evidence
		// for a recommendation.
		return RetryUnknown
	}
}

// Fault is the application's classified operational error. Code is a stable
// machine-readable identifier (the repository's technical rule vocabulary,
// such as CFG-UNKNOWN-SETTING); Detail is operational context that must never
// contain student content, credentials or private payloads; Cause is the
// underlying error, reachable only through Unwrap and never rendered by
// Error.
type Fault struct {
	category Category
	code     string
	detail   string
	cause    error
	advice   RetryAdvice
	delay    time.Duration
	hasDelay bool
}

// Option adjusts one constructed fault. Options never downgrade privacy: the
// cause is still unreachable through rendered text.
type Option func(*Fault)

// WithAdvice overrides the category's default retry disposition.
func WithAdvice(a RetryAdvice) Option {
	return func(f *Fault) { f.advice = a }
}

// WithDelay records a recommended retry delay. It implies advice
// RetryAfter, because a delay without the disposition that carries it is
// unusable by callers.
func WithDelay(d time.Duration) Option {
	return func(f *Fault) {
		f.delay = d
		f.hasDelay = true
		f.advice = RetryAfter
	}
}

// New constructs a fault with no underlying cause. The category must be
// valid; an invalid category is itself a programming fault and panics, the
// same way a type assertion to the wrong type does.
func New(category Category, code, detail string, opts ...Option) *Fault {
	return build(nil, category, code, detail, opts)
}

// Wrap classifies an existing error. Wrapping nil returns nil so the caller
// that checked the error first is never handed a fault for a non-failure;
// an unchecked nil stays the caller's defect to catch elsewhere.
func Wrap(err error, category Category, code, detail string, opts ...Option) *Fault {
	if err == nil {
		return nil
	}
	return build(err, category, code, detail, opts)
}

func build(cause error, category Category, code, detail string, opts []Option) *Fault {
	if !category.Valid() {
		panic("faults: invalid fault category " + string(category))
	}
	if !validCode(code) {
		panic("faults: invalid fault code " + code)
	}
	f := &Fault{
		category: category,
		code:     code,
		detail:   detail,
		cause:    cause,
		advice:   DefaultAdvice(category),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(f)
		}
	}
	return f
}

// validCode accepts the repository's technical code vocabulary: uppercase
// letters, digits and single hyphens, beginning and ending with a letter or
// digit. It rejects prose, so a code cannot quietly become a message that
// carries content.
func validCode(code string) bool {
	if code == "" || len(code) > 64 {
		return false
	}
	if c := code[0]; !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
		return false
	}
	prevHyphen := false
	for i := 0; i < len(code); i++ {
		c := code[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			prevHyphen = false
		case c == '-':
			if prevHyphen {
				return false
			}
			prevHyphen = true
		default:
			return false
		}
	}
	return !prevHyphen
}

// Error renders the stable, privacy-safe identity of the fault: code,
// category and detail. It never renders the cause, whose text belongs to
// private diagnostics, not to an ordinary error chain a caller might print.
func (f *Fault) Error() string {
	if f.detail == "" {
		return fmt.Sprintf("waxprep fault %s: category=%s", f.code, string(f.category))
	}
	return fmt.Sprintf("waxprep fault %s: category=%s: %s", f.code, string(f.category), f.detail)
}

// Unwrap exposes the underlying cause for errors.Is and errors.As. The cause
// is intentionally absent from Error: reachability is not visibility.
func (f *Fault) Unwrap() error { return f.cause }

// Category returns the fault's stable classification.
func (f *Fault) Category() Category { return f.category }

// Code returns the stable machine-readable code.
func (f *Fault) Code() string { return f.code }

// Detail returns the operational detail supplied at construction.
func (f *Fault) Detail() string { return f.detail }

// Advice returns the retry disposition for a caller deciding what to do
// with the failed operation.
func (f *Fault) Advice() RetryAdvice { return f.advice }

// RetryDelay returns the recommended delay and whether one was recorded.
func (f *Fault) RetryDelay() (time.Duration, bool) { return f.delay, f.hasDelay }

// LogValue renders the fault for structured logging as its safe fields
// only: code, category, detail and advice. The cause is never part of the
// logging representation, so a fault reaching any logger stays private even
// before the redacting handler sees it.
func (f *Fault) LogValue() slog.Value {
	attrs := []slog.Attr{
		slog.String("code", f.code),
		slog.String("category", string(f.category)),
		slog.String("advice", string(f.advice)),
	}
	if f.detail != "" {
		attrs = append(attrs, slog.String("detail", f.detail))
	}
	if f.hasDelay {
		attrs = append(attrs, slog.Duration("retry_delay", f.delay))
	}
	return slog.GroupValue(attrs...)
}

// Classify inspects an error chain and returns the stable classification.
// A fault anywhere in the chain answers with its own category and advice.
// Without one, only the two canonical context sentinels are mapped, because
// guessing beyond them is how fragile string matching starts. The final
// boolean reports whether the error was classified at all.
func Classify(err error) (Category, RetryAdvice, bool) {
	if err == nil {
		return "", "", false
	}
	var f *Fault
	if errors.As(err, &f) {
		return f.category, f.advice, true
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return CategoryTimeout, RetryPossible, true
	case errors.Is(err, context.Canceled):
		return CategoryCancelled, RetryCancelled, true
	default:
		return "", "", false
	}
}

// Classified reports whether err carries a stable category anywhere in its
// chain.
func Classified(err error) bool {
	_, _, ok := Classify(err)
	return ok
}

// CodeOf returns the stable code of the first fault in the chain and
// whether one exists.
func CodeOf(err error) (string, bool) {
	var f *Fault
	if errors.As(err, &f) {
		return f.code, true
	}
	return "", false
}

// Join collects shutdown-style failures without losing any of them. It is
// errors.Join with a nil filter, so callers can pass cleanup results
// directly; the result classifies as the first fault it contains, if any.
func Join(errs ...error) error {
	var kept []error
	for _, err := range errs {
		if err != nil {
			kept = append(kept, err)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return errors.Join(kept...)
}

// Summarise renders a safe one-line summary of an error for an operational
// report: the fault code when one exists, otherwise the error's own text.
// It never walks a fault's cause chain.
func Summarise(err error) string {
	if err == nil {
		return ""
	}
	var f *Fault
	if errors.As(err, &f) {
		return f.Error()
	}
	return strings.TrimSpace(err.Error())
}
