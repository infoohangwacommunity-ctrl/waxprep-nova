package logging

import (
	"context"
	"log/slog"

	oteltrace "go.opentelemetry.io/otel/trace"
)

// Correlation keys of the context-aware handler. They are the application's
// one correlation convention: every package that logs through a context
// carrying a span gets these identifiers for free, and no package defines its
// own trace-correlation keys.
const (
	keyTraceID = "trace_id"
	keySpanID  = "span_id"
)

// defectNilTraceHandler is the panic text of a programming defect: wrapping
// no handler is the same defect NewRedactingHandler refuses.
const defectNilTraceHandler = "logging: NewTraceHandler requires a non-nil handler"

// NewTraceHandler wraps next with the correlation step: a record logged
// through a context that carries a valid OpenTelemetry span context gains
// the trace and span identifiers, so an engineer can find the trace a log
// line belongs to without reconstructing the relationship by hand. Only the
// identifiers are added, and only when the span context is valid: no
// baggage, no span attributes and no other context values ever reach the
// record, because a correlation step that copied content would be a leak
// channel, not a diagnostic.
//
// The added identifiers are fixed-format read-only facts (lowercase
// hexadecimal) that the wrapped redacting handler still sees, so they pass
// through the same pipeline as every other attribute.
func NewTraceHandler(next slog.Handler) slog.Handler {
	if next == nil {
		panic(defectNilTraceHandler)
	}
	return &traceHandler{next: next}
}

// traceHandler is the stateless correlation decorator; it derives its
// replacements through WithAttrs and WithGroup, so it is safe for
// concurrent use.
type traceHandler struct {
	next slog.Handler
}

// Enabled delegates the level decision unchanged.
func (h *traceHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle decorates one record with the active span identifiers before the
// wrapped handler renders it. The incoming record is never mutated: the
// attributes are added on the copy slog semantics hand over, the same way
// the redacting handler rebuilds its record.
func (h *traceHandler) Handle(ctx context.Context, r slog.Record) error {
	sc := oteltrace.SpanFromContext(ctx).SpanContext()
	if sc.IsValid() {
		r.AddAttrs(
			slog.String(keyTraceID, sc.TraceID().String()),
			slog.String(keySpanID, sc.SpanID().String()),
		)
	}
	return h.next.Handle(ctx, r)
}

// WithAttrs derives a handler whose attached attributes pass to the wrapped
// handler's own WithAttrs, unchanged: the redacting handler in the pipeline
// sanitizes them at attach time.
func (h *traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &traceHandler{next: h.next.WithAttrs(attrs)}
}

// WithGroup derives a handler with the group opened on the wrapped handler.
func (h *traceHandler) WithGroup(name string) slog.Handler {
	return &traceHandler{next: h.next.WithGroup(name)}
}
