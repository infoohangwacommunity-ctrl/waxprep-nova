package logging_test

import (
	"context"
	"strings"
	"testing"

	otelbaggage "go.opentelemetry.io/otel/baggage"
	oteltrace "go.opentelemetry.io/otel/trace"

	"log/slog"
)

// Test vocabulary of the correlation tests: the two fixed keys the context
// handler adds, sample identifiers, and the baggage member a smuggle attempt
// carries.
const (
	testTraceIDKey = "trace_id"
	testSpanIDKey  = "span_id"

	sampleTraceIDHex = "4bf92f3577b34da6a3ce929d0e0e4736"
	sampleSpanIDHex  = "00f067aa0ba902b7"

	baggageStudentKey = "student-id"
)

// fixedSpan answers SpanContext with a fixed value and delegates everything
// else to the no-op span a context without a span carries: the correlation
// step reads nothing but the span context, so this is the whole double it
// needs.
type fixedSpan struct {
	oteltrace.Span
	sc oteltrace.SpanContext
}

// SpanContext returns the fixed span context under test.
func (f fixedSpan) SpanContext() oteltrace.SpanContext { return f.sc }

// noopSpan returns the span a context without one carries.
func noopSpan() oteltrace.Span {
	return oteltrace.SpanFromContext(context.Background())
}

// sampleSpanContext builds the valid, sampled span context the tests inject.
func sampleSpanContext() oteltrace.SpanContext {
	traceID, err := oteltrace.TraceIDFromHex(sampleTraceIDHex)
	if err != nil {
		panic(err)
	}
	spanID, err := oteltrace.SpanIDFromHex(sampleSpanIDHex)
	if err != nil {
		panic(err)
	}
	return oteltrace.NewSpanContext(oteltrace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: oteltrace.FlagsSampled,
	})
}

// TestTraceHandlerAddsIdentifiersWithValidSpan proves the correlation
// convention end to end: a record logged through a context carrying a valid
// span context gains the trace and span identifiers, exactly once, in the
// record the pipeline emits.
func TestTraceHandlerAddsIdentifiersWithValidSpan(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	ctx := oteltrace.ContextWithSpan(context.Background(),
		fixedSpan{Span: noopSpan(), sc: sampleSpanContext()})
	logger.Info(ctx, "traced.event")
	out := buf.String()
	assertNoCanaries(t, out)
	record := findRecord(t, decodeRecords(t, out), "traced.event")
	if got := record[testTraceIDKey]; got != sampleTraceIDHex {
		t.Fatalf("trace_id = %v, want %s", got, sampleTraceIDHex)
	}
	if got := record[testSpanIDKey]; got != sampleSpanIDHex {
		t.Fatalf("span_id = %v, want %s", got, sampleSpanIDHex)
	}
}

// TestTraceHandlerAddsNothingWithoutSpan proves the correlation step stays
// silent when there is no span to correlate: an untraced record carries no
// correlation keys at all.
func TestTraceHandlerAddsNothingWithoutSpan(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	logger.Info(context.Background(), "untraced.event")
	out := buf.String()
	assertNoCanaries(t, out)
	record := findRecord(t, decodeRecords(t, out), "untraced.event")
	for _, key := range []string{testTraceIDKey, testSpanIDKey} {
		if _, present := record[key]; present {
			t.Fatalf("untraced record carries %q: %v", key, record)
		}
	}
}

// TestTraceHandlerIgnoresInvalidSpanContext proves an invalid span context —
// a zero one, as a partially-built span produces — adds nothing: identifiers
// are only ever complete or absent, never half.
func TestTraceHandlerIgnoresInvalidSpanContext(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	ctx := oteltrace.ContextWithSpan(context.Background(),
		fixedSpan{Span: noopSpan(), sc: oteltrace.SpanContext{}})
	logger.Info(ctx, "invalid.span")
	out := buf.String()
	assertNoCanaries(t, out)
	record := findRecord(t, decodeRecords(t, out), "invalid.span")
	for _, key := range []string{testTraceIDKey, testSpanIDKey} {
		if _, present := record[key]; present {
			t.Fatalf("record with an invalid span carries %q: %v", key, record)
		}
	}
}

// TestTraceHandlerAddsNoBaggage proves the correlation step copies identifiers
// only: baggage riding in the context — where untrusted input could smuggle
// keys and where student identifiers must never travel — contributes nothing
// to the record, while the identifiers still correlate.
func TestTraceHandlerAddsNoBaggage(t *testing.T) {
	logger, buf := newLogger(t, slog.LevelInfo)
	member, err := otelbaggage.NewMember(baggageStudentKey, studentCanary)
	if err != nil {
		t.Fatalf("the baggage member could not be built: %v", err)
	}
	bag, err := otelbaggage.New(member)
	if err != nil {
		t.Fatalf("the baggage could not be built: %v", err)
	}
	ctx := otelbaggage.ContextWithBaggage(
		oteltrace.ContextWithSpan(context.Background(),
			fixedSpan{Span: noopSpan(), sc: sampleSpanContext()}),
		bag)
	logger.Info(ctx, "baggage.smuggled")
	out := buf.String()
	if strings.Contains(out, studentCanary) {
		t.Fatalf("baggage content reached the record: %s", out)
	}
	if strings.Contains(out, baggageStudentKey) {
		t.Fatalf("a baggage key reached the record: %s", out)
	}
	record := findRecord(t, decodeRecords(t, out), "baggage.smuggled")
	if got := record[testTraceIDKey]; got != sampleTraceIDHex {
		t.Fatalf("trace_id = %v, want %s even with baggage riding along", got, sampleTraceIDHex)
	}
	if _, present := record[baggageStudentKey]; present {
		t.Fatalf("the record carries a baggage member as a key: %v", record)
	}
}
