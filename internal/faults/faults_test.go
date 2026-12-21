package faults

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestCategoriesAreClosedSet(t *testing.T) {
	for _, category := range []Category{
		CategoryConfiguration, CategoryValidation, CategoryAuthentication,
		CategoryAuthorization, CategoryDependency, CategoryTimeout,
		CategoryCancelled, CategoryResource, CategoryInternal, CategoryShutdown,
	} {
		if !category.Valid() {
			t.Fatalf("declared category %q must be valid", category)
		}
	}
	for _, invalid := range []Category{"", "unknown", "Config", "temporary", "network"} {
		if invalid.Valid() {
			t.Fatalf("category %q must not be valid", invalid)
		}
	}
}

func TestAdviceIsClosedSet(t *testing.T) {
	for _, advice := range []RetryAdvice{
		RetryNever, RetryPossible, RetryAfter, RetryCancelled, RetryUnknown,
	} {
		if !advice.Valid() {
			t.Fatalf("declared advice %q must be valid", advice)
		}
	}
	if RetryAdvice("always").Valid() {
		t.Fatal("undelcared advice must not be valid")
	}
}

func TestDefaultAdviceTable(t *testing.T) {
	cases := map[Category]RetryAdvice{
		CategoryConfiguration:  RetryNever,
		CategoryValidation:     RetryNever,
		CategoryAuthentication: RetryNever,
		CategoryAuthorization:  RetryNever,
		CategoryDependency:     RetryPossible,
		CategoryTimeout:        RetryPossible,
		CategoryResource:       RetryPossible,
		CategoryCancelled:      RetryCancelled,
		CategoryShutdown:       RetryCancelled,
		CategoryInternal:       RetryUnknown,
	}
	for category, want := range cases {
		if got := DefaultAdvice(category); got != want {
			t.Fatalf("DefaultAdvice(%s) = %q, want %q", category, got, want)
		}
	}
}

func TestNewCarriesCodeCategoryDetail(t *testing.T) {
	f := New(CategoryConfiguration, "CFG-UNKNOWN-SETTING", "setting WAXPREP_LOG_LEVEL not recognized")
	if f.Code() != "CFG-UNKNOWN-SETTING" {
		t.Fatalf("code = %q", f.Code())
	}
	if f.Category() != CategoryConfiguration {
		t.Fatalf("category = %q", f.Category())
	}
	if f.Detail() != "setting WAXPREP_LOG_LEVEL not recognized" {
		t.Fatalf("detail = %q", f.Detail())
	}
	if f.Advice() != RetryNever {
		t.Fatalf("default advice for configuration = %q", f.Advice())
	}
	if f.Error() == "" {
		t.Fatal("Error must render")
	}
}

func TestErrorRendersIdentityNeverCause(t *testing.T) {
	cause := errors.New("private diagnostic with password hunter2")
	f := Wrap(cause, CategoryDependency, "DEPENDENCY-DOWN", "model provider unreachable")
	got := f.Error()
	if strings.Contains(got, "hunter2") {
		t.Fatalf("Error leaked the cause text: %s", got)
	}
	if strings.Contains(got, "private diagnostic") {
		t.Fatalf("Error leaked the cause text: %s", got)
	}
	if !strings.Contains(got, "DEPENDENCY-DOWN") {
		t.Fatalf("Error missing the stable code: %s", got)
	}
	if !strings.Contains(got, "dependency") {
		t.Fatalf("Error missing the category: %s", got)
	}
	// The cause is reachable programmatically, just never rendered.
	if !errors.Is(f, cause) {
		t.Fatal("Unwrap must keep errors.Is working for the cause")
	}
}

func TestErrorWithoutDetail(t *testing.T) {
	f := New(CategoryShutdown, "RUNTIME-DRAINING", "")
	if strings.Contains(f.Error(), ": :") || strings.HasSuffix(f.Error(), ":") {
		t.Fatalf("empty detail must not leave punctuation debris: %q", f.Error())
	}
}

func TestWrapNilReturnsNil(t *testing.T) {
	if Wrap(nil, CategoryInternal, "X-1", "detail") != nil {
		t.Fatal("wrapping nil must return nil")
	}
}

func TestOptionsOverrideAdvice(t *testing.T) {
	f := New(CategoryDependency, "PROVIDER-RATE-LIMIT", "provider asked to slow down", WithAdvice(RetryNever))
	if f.Advice() != RetryNever {
		t.Fatalf("advice override not applied: %q", f.Advice())
	}
}

func TestWithDelayImpliesRetryAfter(t *testing.T) {
	f := New(CategoryDependency, "PROVIDER-THROTTLED", "backoff requested", WithDelay(30*time.Second))
	if f.Advice() != RetryAfter {
		t.Fatalf("WithDelay must set RetryAfter, got %q", f.Advice())
	}
	delay, ok := f.RetryDelay()
	if !ok || delay != 30*time.Second {
		t.Fatalf("RetryDelay = %s, %v", delay, ok)
	}
}

func TestClassifyFaultInChain(t *testing.T) {
	inner := New(CategoryTimeout, "MODEL-REQUEST-DEADLINE", "provider request exceeded budget")
	middle := fmt.Errorf("layer two: %w", inner)
	outer := fmt.Errorf("layer three: %w", middle)
	category, advice, ok := Classify(outer)
	if !ok || category != CategoryTimeout || advice != RetryPossible {
		t.Fatalf("Classify = %s, %s, %v", category, advice, ok)
	}
}

func TestClassifyContextSentinels(t *testing.T) {
	category, advice, ok := Classify(context.DeadlineExceeded)
	if !ok || category != CategoryTimeout || advice != RetryPossible {
		t.Fatalf("deadline: %s, %s, %v", category, advice, ok)
	}
	category, advice, ok = Classify(context.Canceled)
	if !ok || category != CategoryCancelled || advice != RetryCancelled {
		t.Fatalf("cancelled: %s, %s, %v", category, advice, ok)
	}
}

func TestClassifyUnclassifiedErrorStaysUnknown(t *testing.T) {
	if _, _, ok := Classify(errors.New("connection reset by peer")); ok {
		t.Fatal("an unclassified error must not be classified by message guessing")
	}
	if _, _, ok := Classify(nil); ok {
		t.Fatal("nil must not be classified")
	}
}

func TestClassifySentinelThroughWrapping(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	wrapped := fmt.Errorf("operation failed: %w", ctx.Err())
	category, _, ok := Classify(wrapped)
	if !ok || category != CategoryTimeout {
		t.Fatalf("wrapped deadline: %s, %v", category, ok)
	}
}

func TestCodeOfAndClassified(t *testing.T) {
	f := New(CategoryResource, "PORT-BIND-FAILED", "health listener cannot bind")
	wrapped := fmt.Errorf("startup failed: %w", f)
	code, ok := CodeOf(wrapped)
	if !ok || code != "PORT-BIND-FAILED" {
		t.Fatalf("CodeOf = %q, %v", code, ok)
	}
	if !Classified(wrapped) {
		t.Fatal("Classified must find the fault")
	}
	if _, ok := CodeOf(errors.New("plain")); ok {
		t.Fatal("CodeOf must not invent a code")
	}
}

func TestJoinFiltersNilAndKeepsFaults(t *testing.T) {
	one := New(CategoryShutdown, "COMPONENT-A-STOP", "component A missed deadline")
	two := New(CategoryInternal, "COMPONENT-B-STOP", "component B refused")
	joined := Join(nil, one, nil, two, nil)
	if joined == nil {
		t.Fatal("Join must keep the real errors")
	}
	if !strings.Contains(joined.Error(), "COMPONENT-A-STOP") ||
		!strings.Contains(joined.Error(), "COMPONENT-B-STOP") {
		t.Fatalf("Join lost an error: %s", joined.Error())
	}
	if Join() != nil {
		t.Fatal("Join of nothing must be nil")
	}
	if one, two := Join(nil, nil), error(nil); one != two {
		t.Fatal("Join of only nils must be nil")
	}
	category, _, ok := Classify(joined)
	if !ok || category != CategoryShutdown {
		t.Fatalf("Join must stay classifiable, got %s, %v", category, ok)
	}
}

func TestSummarisePrefersStableCode(t *testing.T) {
	cause := errors.New("raw provider body follows")
	f := Wrap(cause, CategoryDependency, "PROVIDER-HTTP-500", "provider returned server error")
	got := Summarise(f)
	if strings.Contains(got, "raw provider body") {
		t.Fatalf("Summarise leaked the cause: %s", got)
	}
	if !strings.Contains(got, "PROVIDER-HTTP-500") {
		t.Fatalf("Summarise missing the code: %s", got)
	}
	plain := Summarise(errors.New("plain operational error"))
	if plain != "plain operational error" {
		t.Fatalf("Summarise of a plain error changed it: %q", plain)
	}
	if Summarise(nil) != "" {
		t.Fatal("Summarise(nil) must be empty")
	}
}

func TestLogValueExposesSafeFieldsOnly(t *testing.T) {
	cause := errors.New("cause text with password hunter2")
	f := Wrap(cause, CategoryAuthentication, "AUTH-TOKEN-REJECTED", "credential rejected by provider")
	rendered := f.LogValue().String()
	if strings.Contains(rendered, "hunter2") || strings.Contains(rendered, "cause text") {
		t.Fatalf("LogValue leaked the cause: %s", rendered)
	}
	for _, want := range []string{"AUTH-TOKEN-REJECTED", "authentication", "never"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("LogValue missing %q: %s", want, rendered)
		}
	}
}

func TestInvalidConstructorInputsPanic(t *testing.T) {
	cases := []struct {
		name string
		call func()
	}{
		{"invalid category", func() { New("sometimes", "X-1", "") }},
		{"empty code", func() { New(CategoryInternal, "", "") }},
		{"prose code", func() { New(CategoryInternal, "the request failed", "") }},
		{"lowercase code", func() { New(CategoryInternal, "cfg-1", "") }},
		{"double hyphen code", func() { New(CategoryInternal, "CFG--1", "") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("%s must panic on the invalid input", tc.name)
				}
			}()
			tc.call()
		})
	}
}

func TestValidCodeBoundaries(t *testing.T) {
	valid := []string{"A", "CFG-1", "RUN-000", "A-B-C"}
	for _, code := range valid {
		if !validCode(code) {
			t.Fatalf("code %q must be valid", code)
		}
	}
	invalid := []string{
		"", "-A", "A-", "A--B", "aB", "A B", "A.B", strings.Repeat("X", 65),
	}
	for _, code := range invalid {
		if validCode(code) {
			t.Fatalf("code %q must be invalid", code)
		}
	}
}

func TestFaultIsComparableByCategoryThroughErrorsAs(t *testing.T) {
	f := New(CategoryValidation, "INPUT-SUBMISSION", "submission failed validation")
	var found *Fault
	if !errors.As(f, &found) {
		t.Fatal("errors.As must find the fault itself")
	}
	if found.Category() != CategoryValidation {
		t.Fatalf("wrong category: %s", found.Category())
	}
}

// FuzzClassifyWrapped feeds arbitrary wrapping chains into Classify and
// ClassOf. Classification must never panic, must stay consistent across
// repeated calls on the same chain, and must never invent a classification
// for a chain that carries no fault.
func FuzzClassifyWrapped(f *testing.F) {
	f.Add("hElLo", 3)
	f.Add("stUdent message", 0)
	f.Add("", 5)
	f.Add("wAxPrEp", 2)
	f.Fuzz(func(t *testing.T, detail string, depth int) {
		if depth < 0 || depth > 8 {
			depth = depth % 9
		}
		var err error
		if depth > 0 {
			err = New(CategoryDependency, "FUZZ-DEPTH", detail)
		} else {
			err = errors.New(detail)
		}
		for i := 0; i < depth; i++ {
			err = fmt.Errorf("layer-%d: %w", i, err)
		}
		category, advice, ok := Classify(err)
		if ok {
			if !category.Valid() {
				t.Fatalf("Classify produced invalid category %q", category)
			}
			if !advice.Valid() {
				t.Fatalf("Classify produced invalid advice %q", advice)
			}
			category2, advice2, ok2 := Classify(err)
			if category2 != category || advice2 != advice || ok2 != ok {
				t.Fatal("Classify is not deterministic across identical chains")
			}
		} else if depth > 0 {
			t.Fatal("a chain containing a fault must classify as that fault")
		}
		_ = Summarise(err)
	})
}

func TestFaultImmutabilityUnderSharedUse(t *testing.T) {
	f := New(CategoryDependency, "SHARED-FAULT", "shared instance")
	done := make(chan struct{}, 4)
	for i := 0; i < 4; i++ {
		go func() {
			_ = f.Error()
			_, _, _ = Classify(f)
			_ = f.LogValue().String()
			done <- struct{}{}
		}()
	}
	for i := 0; i < 4; i++ {
		<-done
	}
	if f.Code() != "SHARED-FAULT" || f.Category() != CategoryDependency {
		t.Fatal("concurrent reads changed the fault")
	}
}
