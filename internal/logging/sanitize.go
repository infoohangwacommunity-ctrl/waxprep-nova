package logging

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

// Redaction bounds and fixed replacement tokens, declared as named constants:
// they are technical states of the sanitizer, not prose.
const (
	// maxResolveDepth bounds how many LogValue calls one attribute value may
	// trigger while its LogValuer chain resolves. A chain that still calls
	// itself after that many steps (a self-returning LogValuer, for example)
	// is pathological and is replaced by redactedBoundToken, never handed to
	// slog's own much wider internal resolution limit.
	maxResolveDepth = 8

	// maxWalkDepth bounds the structural walk: walkValue descends at most
	// maxWalkDepth levels below the value it starts from. Every descent into
	// a pointer, element, entry or field costs one level; unwrapping an
	// interface is free, because interface boxing is not a nesting decision
	// by the value's author.
	maxWalkDepth = 4

	// maxWalkWidth bounds how many elements, map entries or exported fields
	// one container may contribute to a walk. A wider container replaces the
	// whole value, not just the overflow, so the bounded output is
	// deterministic and no partial value is ever shipped.
	maxWalkWidth = 32

	// redactedBoundToken replaces any value whose resolution or walk
	// exceeded a bound: a LogValuer chain that resolves too far, a structure
	// nested or wide beyond the walk bounds, or a cycle. It is the fail-safe
	// answer of a diagnostics system that must never grow without limit.
	redactedBoundToken = "[redacted:bound]"

	// nilErrorToken replaces an error value that is a typed nil pointer: its
	// Error method would panic, and a log statement must never panic.
	nilErrorToken = "[error: nil]"

	// deadlineExceededToken and contextCancelledToken are the fixed
	// renderings of the two canonical context sentinels: the only non-fault
	// errors whose own text is a stable, contentless stdlib string, safe to
	// carry into a log record verbatim.
	deadlineExceededToken = "[error: context deadline exceeded]"
	contextCancelledToken = "[error: context cancelled]"

	// Keys and vocabulary of the safe rendering an unclassified error
	// receives: its classification and its Go type, and nothing else.
	keyClassification = "classification"
	keyErrorType      = "error_type"
	classUnclassified = "unclassified"
)

// sanitizeAttr returns attr with its value passed through the sanitizer. The
// key and the group shape are preserved exactly as slog defines them — an
// empty-key group still inlines its children, and an empty attribute still
// elides downstream — so the wrapped handler keeps its own conventions.
func sanitizeAttr(attr slog.Attr) slog.Attr {
	return slog.Attr{Key: attr.Key, Value: sanitizeValue(attr.Value)}
}

// sanitizeValue resolves the value within maxResolveDepth LogValue calls,
// then dispatches by kind: groups sanitize their children recursively, a
// value in the opaque-any slot is type-checked and structurally walked, and
// every scalar kind passes through unchanged — the provenance types, faults
// and secrets render their own redacted forms there, by their contracts.
func sanitizeValue(v slog.Value) slog.Value {
	resolved, ok := resolveBounded(v)
	if !ok {
		return slog.StringValue(redactedBoundToken)
	}
	return dispatchValue(resolved)
}

// resolveBounded resolves a LogValuer chain with at most maxResolveDepth
// LogValue calls. It reports false when the chain still asks for another
// resolution after that budget, and the caller replaces the whole value with
// redactedBoundToken. slog's Value.Resolve resolves up to one hundred steps
// internally and cannot be bounded from the outside, so the bound is
// implemented here, one observable step at a time, with the same semantics:
// a value may resolve through further LogValuers until the budget is spent.
func resolveBounded(v slog.Value) (slog.Value, bool) {
	for i := 0; i < maxResolveDepth; i++ {
		if v.Kind() != slog.KindLogValuer {
			return v, true
		}
		// A LogValuer-typed nil pointer would panic on the value-receiver
		// LogValue call below; it renders as the null it is.
		if rv := reflect.ValueOf(v.Any()); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return slog.AnyValue(nil), true
		}
		v = logValueStep(v.LogValuer())
	}
	if v.Kind() != slog.KindLogValuer {
		return v, true
	}
	return slog.StringValue(redactedBoundToken), false
}

// logValueStep performs one LogValue call, converting a panic in foreign code
// into the fail-safe bound token: one misbehaving value must never take down
// the caller's log statement.
func logValueStep(lv slog.LogValuer) (v slog.Value) {
	defer func() {
		if recover() != nil {
			v = slog.StringValue(redactedBoundToken)
		}
	}()
	return lv.LogValue()
}

// dispatchValue sanitizes a fully resolved value by its kind. A group
// sanitizes every child attribute recursively; a KindAny value (or a
// KindLogValuer that slipped past resolution) goes through type-aware
// sanitization; every scalar kind is already the caller's own operational
// value and passes through unchanged.
func dispatchValue(v slog.Value) slog.Value {
	switch v.Kind() {
	case slog.KindGroup:
		children := v.Group()
		sanitized := make([]slog.Attr, 0, len(children))
		for _, child := range children {
			sanitized = append(sanitized, sanitizeAttr(child))
		}
		return slog.GroupValue(sanitized...)
	case slog.KindAny, slog.KindLogValuer:
		return sanitizeAnyValue(v.Any())
	default:
		return v
	}
}

// sanitizeAnyValue sanitizes the value stored in an opaque slot, in the
// priority order the redaction contract fixes: an exact secrets.Secret (or a
// pointer to one) renders through the secret's own redacted LogValue; an
// error renders through its sanctioned surface only; everything else is
// structurally walked into a JSON-renderable copy.
//
// slog boxes a value whose type implements slog.LogValuer as KindLogValuer, so
// a top-level secret normally resolves through its own LogValue before this
// function is reached; the exact-type checks are defensive depth for the
// redaction contract, keeping this branch correct even if a value arrives by
// a path that no longer boxes it that way.
func sanitizeAnyValue(x any) slog.Value {
	switch typed := x.(type) {
	case secrets.Secret:
		return typed.LogValue()
	case *secrets.Secret:
		if typed == nil {
			return slog.AnyValue(nil)
		}
		return typed.LogValue()
	}
	if err, isErr := x.(error); isErr {
		return errorValue(err)
	}
	sanitized, ok := newWalker().walkAny(x)
	if !ok {
		return slog.StringValue(redactedBoundToken)
	}
	return slog.AnyValue(sanitized)
}

// errorValue renders err through its sanctioned surfaces only: a fault
// anywhere in the chain answers with the fault's safe group (code, category,
// advice, detail — the cause is unreachable there by construction); the two
// canonical context sentinels answer with their fixed tokens; any other
// error answers with a safe group carrying its classification and its Go
// type, never its text.
//
// An unclassified error's own text is never rendered, because no redaction
// pass can judge an arbitrary string: an ordinary error from a foreign
// library may carry a URL with embedded credentials, a provider's echo of a
// request, a database error quoting a query, or an accidental copy of a
// student's message. The underlying cause stays reachable through the
// programmatic error chain (errors.Is, errors.As, Unwrap), where a caller
// inspects it deliberately; ordinary application logs only ever see the
// safe operational identity above.
func errorValue(err error) slog.Value {
	var f *faults.Fault
	if errors.As(err, &f) && f != nil {
		return f.LogValue()
	}
	if isNilError(err) {
		return slog.StringValue(nilErrorToken)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return slog.StringValue(deadlineExceededToken)
	}
	if errors.Is(err, context.Canceled) {
		return slog.StringValue(contextCancelledToken)
	}
	return slog.GroupValue(
		slog.String(keyClassification, classUnclassified),
		slog.String(keyErrorType, reflect.TypeOf(err).String()),
	)
}

// isNilError reports whether err is a typed nil pointer: a non-nil interface
// holding a nil pointer, whose methods would dereference nothing.
func isNilError(err error) bool {
	rv := reflect.ValueOf(err)
	return rv.Kind() == reflect.Pointer && rv.IsNil()
}

// walker carries the state of one structural walk: the set of pointers
// already visited. Any pointer seen twice is treated as a cycle — fail-safe,
// and it also bounds the cost of shared references, because each pointer is
// walked at most once and no subtree is walked twice.
type walker struct {
	visited map[uintptr]struct{}
}

// newWalker starts a walk with no pointers visited yet.
func newWalker() *walker { return &walker{} }

// walkAny sanitizes the value behind x, which may be nil.
func (w *walker) walkAny(x any) (any, bool) {
	return w.walkValue(reflect.ValueOf(x), 0)
}

// walkValue returns a JSON-renderable sanitized copy of rv at the given
// depth. ok=false reports that a bound was exceeded somewhere at or below
// rv, and the caller replaces the whole value with redactedBoundToken.
//
// Detection order: a secrets.Secret or *secrets.Secret anywhere becomes the
// redaction marker; a nil pointer or interface renders as null; a nested value
// implementing slog.LogValuer renders through its own LogValue (that is how a
// provenance value keeps its redaction inside a container); a nested error
// renders through its sanctioned surface, never its internals; containers are
// copied entry by entry, bounded by maxWalkDepth and maxWalkWidth; scalar
// leaves pass through unchanged, except channel, function, complex and
// unsafe-pointer leaves, which encoding/json cannot render and which become
// null so the rest of the record survives.
func (w *walker) walkValue(rv reflect.Value, depth int) (any, bool) {
	if depth > maxWalkDepth {
		return nil, false
	}
	if !rv.IsValid() {
		return nil, true
	}
	t := rv.Type()
	if t == reflect.TypeFor[secrets.Secret]() {
		return secrets.RedactedMarker, true
	}
	if t == reflect.TypeFor[*secrets.Secret]() {
		if rv.IsNil() {
			return nil, true
		}
		return secrets.RedactedMarker, true
	}
	if (t.Kind() == reflect.Pointer || t.Kind() == reflect.Interface) && rv.IsNil() {
		return nil, true
	}
	if t.Implements(reflect.TypeFor[slog.LogValuer]()) {
		if !rv.CanInterface() {
			return nil, true
		}
		return goValueOf(sanitizeValue(logValueStep(rv.Interface().(slog.LogValuer)))), true
	}
	if t.Implements(reflect.TypeFor[error]()) {
		if !rv.CanInterface() {
			return nil, true
		}
		return goValueOf(errorValue(rv.Interface().(error))), true
	}
	switch t.Kind() {
	case reflect.Pointer:
		addr := rv.Pointer()
		if _, seen := w.visited[addr]; seen {
			return nil, false
		}
		if w.visited == nil {
			w.visited = make(map[uintptr]struct{})
		}
		w.visited[addr] = struct{}{}
		return w.walkValue(rv.Elem(), depth+1)
	case reflect.Interface:
		return w.walkValue(rv.Elem(), depth)
	case reflect.Slice, reflect.Array:
		if t.Kind() == reflect.Slice && rv.IsNil() {
			return nil, true
		}
		if rv.Len() > maxWalkWidth {
			return nil, false
		}
		out := make([]any, 0, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			element, ok := w.walkValue(rv.Index(i), depth+1)
			if !ok {
				return nil, false
			}
			out = append(out, element)
		}
		return out, true
	case reflect.Map:
		if rv.IsNil() {
			return nil, true
		}
		if rv.Len() > maxWalkWidth {
			return nil, false
		}
		out := make(map[string]any, rv.Len())
		for _, key := range rv.MapKeys() {
			sanKey, ok := w.walkValue(key, depth+1)
			if !ok {
				return nil, false
			}
			sanVal, ok := w.walkValue(rv.MapIndex(key), depth+1)
			if !ok {
				return nil, false
			}
			out[renderKey(sanKey)] = sanVal
		}
		return out, true
	case reflect.Struct:
		exported := 0
		for i := 0; i < rv.NumField(); i++ {
			if rv.Type().Field(i).PkgPath == "" {
				exported++
			}
		}
		if exported > maxWalkWidth {
			return nil, false
		}
		out := make(map[string]any, exported)
		for i := 0; i < rv.NumField(); i++ {
			if rv.Type().Field(i).PkgPath != "" {
				// Unexported fields are invisible to the walk exactly as
				// they are to encoding/json: what cannot be read cannot leak.
				continue
			}
			field, ok := w.walkValue(rv.Field(i), depth+1)
			if !ok {
				return nil, false
			}
			out[rv.Type().Field(i).Name] = field
		}
		return out, true
	default:
		return leafValue(rv), true
	}
}

// leafValue renders a scalar leaf. Channel, function, unsafe-pointer and
// complex values cannot be encoded by the JSON handler at all, so they
// become null: the record survives even when one field is unloggable.
func leafValue(rv reflect.Value) any {
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.UnsafePointer,
		reflect.Complex64, reflect.Complex128:
		return nil
	}
	if !rv.CanInterface() {
		return nil
	}
	return rv.Interface()
}

// renderKey renders a sanitized map key as the string key that encoding/json
// requires. Keys that are not strings use their default rendering; two
// distinct keys may therefore collide in the sanitized map, which loses a
// duplicate diagnostic but never content.
func renderKey(sanitized any) string {
	if key, ok := sanitized.(string); ok {
		return key
	}
	return fmt.Sprintf("%v", sanitized)
}

// goValueOf converts a sanitized slog value into the plain Go value the
// structural walk composes into its containers: scalars unwrap to their Go
// value, and a group flattens into a map, with empty-key groups inlined the
// same way the built-in handlers inline them.
func goValueOf(v slog.Value) any {
	switch v.Kind() {
	case slog.KindGroup:
		out := make(map[string]any)
		mergeGroup(out, v)
		return out
	default:
		return v.Any()
	}
}

// mergeGroup folds a sanitized group's children into dst, inlining empty-key
// groups so the flattened shape matches what the JSON handler would render.
func mergeGroup(dst map[string]any, v slog.Value) {
	for _, child := range v.Group() {
		if child.Value.Kind() == slog.KindGroup && child.Key == "" {
			mergeGroup(dst, child.Value)
			continue
		}
		dst[child.Key] = goValueOf(child.Value)
	}
}
