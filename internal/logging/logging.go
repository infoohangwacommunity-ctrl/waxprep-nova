// Package logging owns structured operational logging for the application,
// the Stage 03 operational-infrastructure responsibility "structured logging
// and redaction" (docs/ROADMAP.md, Stage 03): every record is emitted as a
// line-delimited JSON object, and every attribute is passed through a deep,
// recursive redacting sanitizer before the destination sees it. The sanitizer
// redacts credential material (internal/secrets) wherever it hides — top
// level, behind pointers, inside slices, maps, structs and nested containers —
// renders faults through their safe fields only, and preserves the redaction
// that the provenance types and secrets enforce on themselves. Errors without
// a fault anywhere in their chain never render their own text: an
// unclassified error appears as its classification and type only, so a
// foreign error carrying credentials or private content cannot leak through
// a log line.
//
// The pipeline also owns the application's trace-correlation convention: a
// record logged through a context carrying a valid OpenTelemetry span context
// gains the trace_id and span_id keys (see NewTraceHandler). Later messaging
// and channel components inherit the convention by logging through the
// context they are handed, and no package needs to define its own
// correlation keys.
//
// It does not own configuration (internal/config decides the level and the
// destination), telemetry (internal/observability owns metrics and traces),
// or the provenance types (internal/assurance/provenance defines what student
// content is and how it renders); this package enforces their redaction in
// every log record and adds the type-aware structural redaction of its own.
//
// Loggers are constructed with New and injected by the caller. There is no
// package-level logger, and this package never reads or replaces
// slog.Default.
package logging

import (
	"context"
	"io"
	"log/slog"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Fault codes and operational details for construction failures, declared as
// named constants: the repository's technical vocabulary.
const (
	faultCodeNilWriter   = "LOG-NIL-WRITER"
	faultDetailNilWriter = "log destination writer is nil"
)

// Logger is the application's structured logger. Each record is one
// line-delimited JSON object whose attributes passed through the redacting
// sanitizer, both the ones attached per event and the ones attached with With.
// A Logger is safe for concurrent use; the zero Logger is not usable and must
// be constructed with New.
type Logger struct {
	inner *slog.Logger
}

// New builds the application logger: JSON records to out at the given level,
// with every attribute passed through the redacting sanitizer and every
// record correlated with the active trace through the context-aware handler.
// A nil out is a configuration fault: there is no destination to log to, and
// inventing a silent one would hide the misconfiguration from the operator.
func New(level slog.Level, out io.Writer) (*Logger, error) {
	if out == nil {
		return nil, faults.New(faults.CategoryConfiguration, faultCodeNilWriter, faultDetailNilWriter)
	}
	records := slog.NewJSONHandler(out, &slog.HandlerOptions{Level: level})
	return &Logger{inner: slog.New(NewTraceHandler(NewRedactingHandler(records)))}, nil
}

// Enabled reports whether an event at the given level would be written, so a
// caller can skip building expensive attributes for discarded events.
func (l *Logger) Enabled(level slog.Level) bool {
	return l.inner.Enabled(context.Background(), level)
}

// Debug logs the event and its attributes at LevelDebug. The event name is a
// technical identifier carried in the record's message slot, and every
// attribute is sanitized before it reaches the destination.
func (l *Logger) Debug(ctx context.Context, event string, attrs ...slog.Attr) {
	l.inner.LogAttrs(ctx, slog.LevelDebug, event, attrs...)
}

// Info logs the event and its attributes at LevelInfo. The event name is a
// technical identifier carried in the record's message slot, and every
// attribute is sanitized before it reaches the destination.
func (l *Logger) Info(ctx context.Context, event string, attrs ...slog.Attr) {
	l.inner.LogAttrs(ctx, slog.LevelInfo, event, attrs...)
}

// Warn logs the event and its attributes at LevelWarn. The event name is a
// technical identifier carried in the record's message slot, and every
// attribute is sanitized before it reaches the destination.
func (l *Logger) Warn(ctx context.Context, event string, attrs ...slog.Attr) {
	l.inner.LogAttrs(ctx, slog.LevelWarn, event, attrs...)
}

// Error logs the event and its attributes at LevelError. The event name is a
// technical identifier carried in the record's message slot, and every
// attribute is sanitized before it reaches the destination.
func (l *Logger) Error(ctx context.Context, event string, attrs ...slog.Attr) {
	l.inner.LogAttrs(ctx, slog.LevelError, event, attrs...)
}

// With returns a Logger that carries the given attributes on every record.
// The attributes are sanitized immediately, at construction time, so
// credential material attached here never survives into any record. The
// returned Logger is independent of the receiver.
func (l *Logger) With(attrs ...slog.Attr) *Logger {
	if len(attrs) == 0 {
		return l
	}
	// slog consumes a boxed Attr in a key position as one whole attribute.
	boxed := make([]any, len(attrs))
	for i, attr := range attrs {
		boxed[i] = attr
	}
	return &Logger{inner: l.inner.With(boxed...)}
}

// WithGroup returns a Logger whose subsequent attributes are qualified by the
// given group name, which passes through unchanged: group names are technical
// keys owned by the caller.
func (l *Logger) WithGroup(name string) *Logger {
	return &Logger{inner: l.inner.WithGroup(name)}
}
