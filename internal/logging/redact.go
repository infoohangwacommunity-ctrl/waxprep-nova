package logging

import (
	"context"
	"log/slog"
)

// defectNilHandler is the panic text for wrapping no handler at all: there is
// nothing to delegate to, and a handler that would silently drop every record
// is a programming defect that must surface at construction, not in a missing
// log line during an incident.
const defectNilHandler = "logging: NewRedactingHandler requires a non-nil handler"

// NewRedactingHandler wraps next with the redacting sanitizer: attributes are
// sanitized when they are attached (WithAttrs) and again when a record is
// handled (Handle), so stored and per-record attributes are both covered,
// including records that reach the handler preformatted by other logging
// code. Group names pass through unchanged. It is exported so the
// repository's own tests and future packages can compose the same redaction
// around any slog.Handler. The returned handler is safe for concurrent use.
func NewRedactingHandler(next slog.Handler) slog.Handler {
	if next == nil {
		panic(defectNilHandler)
	}
	return &redactingHandler{next: next}
}

// redactingHandler decorates one slog.Handler with the sanitizer. It holds no
// mutable state: WithAttrs and WithGroup derive new handlers instead of
// mutating, so one value serves any number of goroutines.
type redactingHandler struct {
	next slog.Handler
}

// Enabled reports whether the wrapped handler accepts records at the given
// level; filtering belongs to the destination, not to the sanitizer.
func (h *redactingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle sanitizes every attribute of the record — including attributes a
// logger built around this handler preformatted — and delegates the rebuilt
// record, with time, level, message slot and program counter preserved, to the
// wrapped handler. The original record is never mutated, because callers may
// share it.
func (h *redactingHandler) Handle(ctx context.Context, r slog.Record) error {
	sanitized := make([]slog.Attr, 0, r.NumAttrs())
	r.Attrs(func(attr slog.Attr) bool {
		sanitized = append(sanitized, sanitizeAttr(attr))
		return true
	})
	clean := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	clean.AddAttrs(sanitized...)
	return h.next.Handle(ctx, clean)
}

// WithAttrs sanitizes the attributes immediately and stores the sanitized
// form with the wrapped handler: a secret attached at With time never
// survives to a record, and the wrapped handler's preformatted bytes stay
// clean for the rest of its life.
func (h *redactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	sanitized := make([]slog.Attr, 0, len(attrs))
	for _, attr := range attrs {
		sanitized = append(sanitized, sanitizeAttr(attr))
	}
	return &redactingHandler{next: h.next.WithAttrs(sanitized)}
}

// WithGroup passes the group name through unchanged, so the wrapped handler
// owns how subsequent keys are qualified.
func (h *redactingHandler) WithGroup(name string) slog.Handler {
	return &redactingHandler{next: h.next.WithGroup(name)}
}
